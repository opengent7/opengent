package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// UpgradeResult 是 :upgrade 的结果：运行中的实例以重启立即生效（Operation 非 nil）；休眠或停止的实例只记录待生效版本，
// 下次启动时生效（Operation 为 nil）。WaitingImage 表示镜像在目标版本上的构建尚未就绪，变更已记为待生效（第 76 项）。
type UpgradeResult struct {
	Instance     InstanceView
	Operation    *OperationView
	WaitingImage bool
}

// SetImageBuilds 开启 :upgrade 的"等待镜像构建"（租户策略 upgrade_when_image_not_ready = wait，第 76 项）：构建服务开启时
// 才能排队构建；enqueue 立即触发派发。
func (s *InstanceService) SetImageBuilds(enabled bool, enqueue func(context.Context) error) {
	s.buildEnabled, s.enqueueBuild = enabled, enqueue
}

// upgradeWaitForImage 判断镜像未就绪时能否改为等待（租户策略 wait 且构建服务开启），并按需排队一次构建（与系统发起的升级
// 相同，trigger = runtime_published，不计构建分钟）。不能等待时返回 IMAGE_NOT_READY。
func (s *InstanceService) upgradeWaitForImage(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, t upgradeTarget, rv sqlc.RuntimeVersion) (bool, error) {
	policy, _, err := tenantImageSwitches(ctx, q, t.img.TenantID)
	if err != nil {
		return false, err
	}
	if policy.UpgradeWhenImageNotReady != domain.UpgradeImageNotReadyWait || !s.buildEnabled {
		return false, imageNotReady(ctx, q, t.img, rv.ID, t.platform)
	}
	b, err := queueSystemBuild(ctx, q, rec, t.img, rv, t.platform, domain.BuildTriggerRuntimePublished)
	return b != nil, err
}

// Upgrade 把实例升级到指定的已发布 Runtime 版本（为空时为平台默认版本）（需求文档 §5.2.1 `:upgrade`、§9.6，M5 V1），
// 并可同时换镜像（自定义镜像 CI5，plan 3.2）：in.SetImage 时换到 in.CustomImageID（空串为平台标准镜像）。自定义镜像必须在
// 目标版本上有可用构建（否则 IMAGE_NOT_READY）。版本与镜像都记为待生效，下次启动（运行中的实例立即重启）时生效，持久卷不变。
func (s *InstanceService) Upgrade(ctx context.Context, instanceID string, in UpgradeInput, idempotencyKey string) (*UpgradeResult, error) {
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out    *UpgradeResult
		queued bool
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionUpgrade)
		if err != nil {
			return err
		}
		var rv sqlc.RuntimeVersion
		if in.RuntimeVersionID == "" {
			rv, err = q.GetDefaultRuntimeVersion(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoDefaultRuntime
			}
		} else {
			rv, err = q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("runtime version")
			}
		}
		if err != nil {
			return err
		}
		if rv.Status != domain.RuntimePublished {
			return invalidArgument("runtime_version_id", fmt.Errorf("runtime version %s is %s, not published", rv.Version, rv.Status))
		}
		if !in.SetImage && rv.ID == inst.RuntimeVersionID {
			return errs.New(errs.CodeInvalidState, "the instance already runs this runtime version").
				WithDetails(map[string]any{"runtime_version_id": rv.ID})
		}
		t, err := upgradeImage(ctx, q, p, inst, in, rv)
		if err != nil {
			return err
		}
		target, same := t.imageID, t.same
		if in.SetImage && target != "" && inst.TargetID.Valid {
			// 已放置的实例只回到原目标：换到自定义镜像前确认该目标能运行自定义镜像（沙箱目标按驱动，M7-8）。
			typ, err := q.GetRegistryTargetType(ctx, sqlc.GetRegistryTargetTypeParams{
				ID: inst.TargetID.String, TenantID: inst.TenantID, PoolTenantID: ids.PoolTenant,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				ok, err := s.targetRunsCustomImages(ctx, q, inst.TenantID, inst.TargetID.String, typ)
				if err != nil {
					return err
				}
				if !ok {
					return errCustomImageUnsupported("custom_image_id")
				}
			}
		}
		waiting := false
		if !t.ready {
			if queued, err = s.upgradeWaitForImage(ctx, q, s.audit, t, rv); err != nil {
				return err
			}
			waiting = true
		}
		if same {
			return errs.New(errs.CodeInvalidState, "the instance already runs this runtime version and image").
				WithDetails(map[string]any{"runtime_version_id": rv.ID, "custom_image_id": target})
		}
		pendingRuntime := pgtype.Text{}
		if rv.ID != inst.RuntimeVersionID {
			pendingRuntime = text(rv.ID)
		}
		if inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
			RuntimeVersionID: pendingRuntime, TenantID: inst.TenantID, ID: inst.ID,
		}); err != nil {
			return err
		}
		params := map[string]any{"from": inst.RuntimeVersionID, "to": rv.ID, "version": rv.Version}
		if waiting {
			params["waiting_image"] = true
		}
		if in.SetImage {
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage(target),
			}); err != nil {
				return err
			}
			params["from_custom_image_id"], params["custom_image_id"] = inst.CustomImageID.String, target
		}
		out = &UpgradeResult{Instance: newInstanceView(inst), WaitingImage: waiting}
		if inst.State == string(domain.StateRunning) && !waiting {
			// 沙箱目标上租户要求升级在下一次启动时重建（第 145 项）：改为受保护的重建，否则重启。
			actor := lifecycle.Actor{UserID: p.UserID}
			op, cur, rebuilt, err := s.restartAsRebuild(ctx, q, tx, inst, actor, idempotencyKey)
			if err != nil {
				return err
			}
			if !rebuilt {
				if op, cur, err = lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting,
					actor, idempotencyKey); err != nil {
					return err
				}
			}
			opView := newOperationView(op)
			out.Instance, out.Operation = newInstanceView(cur), &opView
			params["operation_id"] = op.ID
			if rebuilt {
				params["rebuild"] = true
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "upgradeInstance", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("upgrade instance %s: %w", instanceID, instanceErr(err))
	}
	if queued && s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx) // 派发失败不影响已排队的构建：周期清扫任务会再次派发
	}
	return out, nil
}
