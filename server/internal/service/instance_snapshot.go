package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 快照类型（与 snapshots.type 的 CHECK 约束一致）。
const (
	// SnapshotManual 标识成员手动创建的快照。
	SnapshotManual = "manual"
	// SnapshotPreRebuild 标识销毁实例前用于保护现有数据的快照。
	SnapshotPreRebuild = "pre_rebuild"
)

// EnableSnapshots 打开 :snapshot 与 :rebuild（平台配置了对象存储与主密钥时由 app 调用）。
func (s *InstanceService) EnableSnapshots() { s.snapshots = true }

func (s *InstanceService) requireSnapshots() error {
	if !s.snapshots {
		return errs.New(errs.CodeUnavailable, "snapshots require object storage and secrets.master_key to be configured")
	}
	return nil
}

// newSnapshot 登记一份待打包的快照，对象位于租户前缀下 instances/<实例>/snapshots/<快照>/。
func newSnapshot(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, typ, opID, userID string) (sqlc.Snapshot, error) {
	scope, err := objectstore.TenantScope(inst.TenantID)
	if err != nil {
		return sqlc.Snapshot{}, err
	}
	id := ids.New(ids.Snapshot)
	key, err := scope.Key("instances", inst.ID, "snapshots", id)
	if err != nil {
		return sqlc.Snapshot{}, err
	}
	return q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
		ID: id, TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID, OwnerID: inst.OwnerID, Type: typ,
		ObjectKey: key, RuntimeVersionID: text(inst.RuntimeVersionID), OperationID: text(opID), CreatedBy: optText(userID),
	})
}

// checkSnapshotQuota 要求三级存储用量都未达到上限（快照大小在完成前未知）。
func checkSnapshotQuota(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) error {
	if err := q.LockTenantInstances(ctx, project.TenantID); err != nil {
		return err
	}
	limits, err := loadLimits(ctx, q, project, ownerID)
	if err != nil {
		return err
	}
	u, err := instanceUsage(ctx, q, project.TenantID, project.ID, ownerID)
	if err != nil {
		return err
	}
	err = domain.CheckSnapshotQuota(limits.tenant, limits.project, limits.member, u)
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return errs.New(errs.CodeQuotaExceeded, qe.Error()).
			WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
	}
	return err
}

// lockForAction 锁定实例并按状态矩阵校验调用者能否执行 action。
func (s *InstanceService) lockForAction(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, action domain.InstanceAction) (sqlc.AgentInstance, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, errs.NotFound("instance")
	}
	if err != nil {
		return inst, err
	}
	admin, err := instanceAccess(ctx, q, inst, p)
	if err != nil {
		return inst, err
	}
	if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
		return inst, stateErr(err, inst.State)
	}
	return inst, nil
}

// Snapshot 为实例创建手动快照（需求文档 §5.3.7）：实例转 Snapshotting，由生命周期控制器打包上传并回到原状态。
func (s *InstanceService) Snapshot(ctx context.Context, instanceID, idempotencyKey string) (*InstanceOp, error) {
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
	}{instanceID, domain.ActionSnapshot})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, idempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "snapshotInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionSnapshot)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		placed, err := instancePlaced(ctx, q, inst)
		if err != nil {
			return err
		}
		if !placed {
			return errs.New(errs.CodeInvalidState, "the instance has no node or sandbox holding its data").
				WithDetails(map[string]any{"state": inst.State})
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
			return err
		}
		resume := inst.State
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpSnapshot, domain.StateSnapshotting,
			lifecycle.Actor{UserID: p.UserID}, idempotencyKey)
		if err != nil {
			return err
		}
		snap, err := newSnapshot(ctx, q, inst, SnapshotManual, op.ID, p.UserID)
		if err != nil {
			return err
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, SnapshotID: text(snap.ID), ResumeState: resume,
		}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "snapshotInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "snapshot_id": snap.ID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

// reasonDataNotProtected 是重建因无法保全当前数据而被拒绝时 details.reason 的取值（D-079）。
const reasonDataNotProtected = "data_not_protected"

// RebuildInput 是 :rebuild 的参数。
type RebuildInput struct {
	SnapshotID       string
	TargetID         string
	RuntimeVersionID string
	SkipSnapshot     bool
	IdempotencyKey   string
	// ConfirmSnapshotFallback 确认做不出重建前快照时可以从历史快照恢复（租户策略 rebuild_snapshot_fallback=require_confirmation
	// 时需要，待确认第 30 项）。omitempty：不确认的请求与之前的幂等指纹相同。
	ConfirmSnapshotFallback bool `json:",omitempty"`
}

// Rebuild 重建实例（需求文档 §5.3.7）：先创建重建前快照（节点可达且未跳过时），再销毁计算资源与卷、按当前规格重新创建
// 并恢复数据，完成后为 Running。
func (s *InstanceService) Rebuild(ctx context.Context, instanceID string, in RebuildInput) (*InstanceOp, error) {
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Input      RebuildInput
	}{instanceID, domain.ActionRebuild, RebuildInput{
		SnapshotID: in.SnapshotID, TargetID: in.TargetID, RuntimeVersionID: in.RuntimeVersionID, SkipSnapshot: in.SkipSnapshot,
		ConfirmSnapshotFallback: in.ConfirmSnapshotFallback,
	}})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "rebuildInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionRebuild)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := projectActive(project); err != nil {
			return err
		}
		var targetID pgtype.Text
		if in.TargetID != "" {
			if targetID, err = s.rebuildTarget(ctx, q, inst, in.TargetID); err != nil {
				return err
			}
		}
		// 节点失联或已移除时无法打包，只能从已有快照重建。
		placed, err := instancePlaced(ctx, q, inst)
		if err != nil {
			return err
		}
		takeSnapshot := !in.SkipSnapshot && placed && inst.State != string(domain.StateUnavailable)
		// 恢复失败留下的卷可能只有部分数据；重试必须复用最初来源，不能先对它制作“重建前快照”。
		recovery, recoveryErr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if recoveryErr != nil && !errors.Is(recoveryErr, pgx.ErrNoRows) {
			return recoveryErr
		}
		if in.RuntimeVersionID != "" && recoveryErr != nil {
			return errs.New(errs.CodeInvalidState, "changing the recovery runtime requires an unfinished protected recovery")
		}
		if recoveryErr != nil && in.SkipSnapshot && placed && inst.State != string(domain.StateUnavailable) {
			return errs.New(errs.CodeInvalidState, "rebuilding an instance with existing data requires a pre-rebuild snapshot").
				WithDetails(map[string]any{"reason": reasonDataNotProtected})
		}
		var restore pgtype.Text
		if recoveryErr == nil {
			if !recovery.SnapshotID.Valid {
				return errs.New(errs.CodeInvalidState, "the unfinished recovery has lost its source; preserve the existing volumes and repair the recovery reference")
			}
			if in.SnapshotID != "" && in.SnapshotID != recovery.SnapshotID.String {
				return errs.New(errs.CodeInvalidState, "an unfinished recovery must use its original snapshot").
					WithDetails(map[string]any{"snapshot_id": recovery.SnapshotID.String})
			}
			takeSnapshot = false
			restore = recovery.SnapshotID
		}
		switch {
		case restore.Valid:
			snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: restore.String})
			if err != nil {
				return err
			}
			if snap.Status != SnapshotAvailable {
				return errs.New(errs.CodeInvalidState, "the original recovery snapshot is not available")
			}
		case in.SnapshotID != "":
			snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: in.SnapshotID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("snapshot")
			}
			if err != nil {
				return err
			}
			if snap.Status != SnapshotAvailable {
				return errs.New(errs.CodeInvalidState, "the snapshot is not available").
					WithDetails(map[string]any{"snapshot_id": snap.ID, "status": snap.Status})
			}
			restore = text(snap.ID)
		case !takeSnapshot:
			snap, err := q.LatestAvailableSnapshot(ctx, sqlc.LatestAvailableSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeInvalidState, "the instance has no available snapshot to rebuild from").
					WithDetails(map[string]any{"state": inst.State, "reason": reasonDataNotProtected})
			}
			if err != nil {
				return err
			}
			restore = text(snap.ID)
		}
		if takeSnapshot {
			if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
				return err
			}
		}
		// 已经占用计算资源的实例（运行中、节点失联时按原状态计入）重建后不增加运行用量。
		if inst.State != string(domain.StateRunning) && inst.State != string(domain.StateUnavailable) {
			class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
			if err := s.checkQuota(ctx, q, project, inst.OwnerID, class, false); err != nil {
				return err
			}
		}
		previousRuntime := inst.RuntimeVersionID
		if in.RuntimeVersionID != "" {
			rv, err := q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && rv.ID != in.RuntimeVersionID) {
				return errs.NotFound("runtime version")
			}
			if err != nil {
				return err
			}
			if rv.Status != domain.RuntimePublished {
				return errs.New(errs.CodeInvalidState, "the recovery runtime version must be published")
			}
			image := rv.ImageRef
			var build domain.ImageBuildCandidate
			if inst.CustomImageID.Valid {
				// 自定义镜像（CI5）：恢复版本上必须有该镜像已发布修订的构建。
				img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
				if err != nil {
					return err
				}
				instForBuild := inst
				instForBuild.TargetID = targetID
				instForBuild.NodeID = pgtype.Text{}
				b, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, instForBuild, img, rv.ID)
				if err != nil {
					return err
				}
				if !ok {
					return imageNotReady(ctx, q, img, rv.ID, platform)
				}
				image, build = b.ImageRef, b
			}
			inst, err = q.SetInstanceRecoveryRuntime(ctx, sqlc.SetInstanceRecoveryRuntimeParams{
				TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: image,
			})
			if err != nil {
				return err
			}
			if build.BuildID != "" {
				if inst, err = q.SetInstanceImage(ctx, sqlc.SetInstanceImageParams{
					TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: image,
					CustomImageID: inst.CustomImageID, CustomImageBuildID: text(build.BuildID),
				}); err != nil {
					return err
				}
			}
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
			return err
		}
		resume := inst.State
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRebuild, domain.StateRebuilding,
			lifecycle.Actor{UserID: p.UserID}, in.IdempotencyKey)
		if err != nil {
			return err
		}
		var pre pgtype.Text
		if takeSnapshot {
			snap, err := newSnapshot(ctx, q, inst, SnapshotPreRebuild, op.ID, p.UserID)
			if err != nil {
				return err
			}
			pre = text(snap.ID)
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, SnapshotID: pre, RestoreSnapshotID: restore, ResumeState: resume,
			RebuildTargetID: targetID,
		}); err != nil {
			return err
		}
		fallbackAllowed, err := rebuildFallbackAllowed(ctx, q, inst.TenantID, in.ConfirmSnapshotFallback)
		if err != nil {
			return err
		}
		if !fallbackAllowed {
			if err := q.SetOperationRebuildFallbackAllowed(ctx, sqlc.SetOperationRebuildFallbackAllowedParams{
				TenantID: op.TenantID, ID: op.ID, Allowed: false,
			}); err != nil {
				return err
			}
			op.RebuildFallbackAllowed = false
		}
		if !takeSnapshot {
			if err := lifecycle.PinRecovery(ctx, q, inst, restore.String, pgtype.Text{}); err != nil {
				return err
			}
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "rebuildInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"operation_id": op.ID, "snapshot_id": pre.String, "restore_snapshot_id": restore.String,
				"target_id": in.TargetID, "skip_snapshot": in.SkipSnapshot, "from_state": resume,
				"from_runtime_version_id": previousRuntime, "runtime_version_id": inst.RuntimeVersionID,
				"confirm_snapshot_fallback": in.ConfirmSnapshotFallback, "snapshot_fallback_allowed": fallbackAllowed,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("rebuild instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

// rebuildFallbackAllowed 决定这次重建在做不出重建前快照时能否从历史快照恢复（D-079）：租户策略 rebuild_snapshot_fallback
// 为 auto_restore_latest（默认）或请求显式确认时可以。结果在发起时固定在操作上，之后修改策略不影响进行中的重建。
func rebuildFallbackAllowed(ctx context.Context, q *sqlc.Queries, tenantID string, confirmed bool) (bool, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return false, err
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return false, err
	}
	return policy.SnapshotFallbackAllowed(confirmed), nil
}

// rebuildTarget 校验重建或恢复到的执行目标：所属项目可用、实例规格允许该目标类型，且使用自定义镜像时目标支持自定义镜像。
func (s *InstanceService) rebuildTarget(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetID string) (pgtype.Text, error) {
	targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
		TenantID: inst.TenantID, ProjectIds: []string{inst.ProjectID}, TargetID: text(targetID),
	})
	if err != nil {
		return pgtype.Text{}, err
	}
	if len(targets) == 0 {
		return pgtype.Text{}, errs.NotFound("target")
	}
	class, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: inst.TenantID, Key: inst.InstanceClass})
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Text{}, invalidArgument("target_id", errors.New("the instance class was deleted; the instance can only be rebuilt on its current target"))
	}
	if err != nil {
		return pgtype.Text{}, err
	}
	if !domain.TargetTypeAllowed(class.AllowedTargetTypes, targets[0].Type) {
		return pgtype.Text{}, invalidArgument("target_id", domain.ErrTargetTypeNotAllowed)
	}
	pending, _ := domain.ParsePendingImage(inst.PendingImage)
	usesCustomImage := inst.CustomImageID.Valid
	if pending != nil {
		usesCustomImage = pending.CustomImageID != nil && *pending.CustomImageID != ""
	}
	if usesCustomImage {
		ok, err := s.targetRunsCustomImages(ctx, q, inst.TenantID, targetID, targets[0].Type)
		if err != nil {
			return pgtype.Text{}, err
		}
		if !ok {
			return pgtype.Text{}, errCustomImageUnsupported("target_id")
		}
	}
	return text(targetID), nil
}

// SnapshotPresigner 签发单个对象的预签名地址（*objectstore.Store 满足）。
type SnapshotPresigner interface {
	// PresignPutFor 为作用域内的单个对象签发限时上传地址。
	PresignPutFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
	// PresignGetFor 为作用域内的单个对象签发限时下载地址。
	PresignGetFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
	// List 返回作用域内匹配前缀的对象，供快照清理使用。
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	// Delete 幂等删除作用域内的对象，重试清理时允许对象已不存在。
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

// SnapshotStorage 实现 lifecycle.SnapshotStorage：段的预签名地址来自对象存储，数据密钥以主密钥信封封装（D-047）。
type SnapshotStorage struct {
	objects SnapshotPresigner
	box     *secret.Box
}

// NewSnapshotStorage 创建 SnapshotStorage。
func NewSnapshotStorage(objects SnapshotPresigner, box *secret.Box) *SnapshotStorage {
	return &SnapshotStorage{objects: objects, box: box}
}

// SegmentKey 是快照第 i 段的对象键。
func SegmentKey(objectKey string, i int) string { return fmt.Sprintf("%s/%05d", objectKey, i) }

func (s *SnapshotStorage) urls(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration,
	sign func(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error),
) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]string, count)
	for i := range count {
		u, err := sign(ctx, scope, SegmentKey(objectKey, i), ttl)
		if err != nil {
			return nil, err
		}
		out[i] = u.String()
	}
	return out, nil
}

// UploadURLs 返回第 0..count-1 段的预签名 PUT 地址。
func (s *SnapshotStorage) UploadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error) {
	return s.urls(ctx, tenantID, objectKey, count, ttl, s.objects.PresignPutFor)
}

// DownloadURLs 返回第 0..count-1 段的预签名 GET 地址。
func (s *SnapshotStorage) DownloadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error) {
	return s.urls(ctx, tenantID, objectKey, count, ttl, s.objects.PresignGetFor)
}

// PresignKeys 返回各对象键的预签名地址（格式 v2 的 pack 与索引）。
func (s *SnapshotStorage) PresignKeys(ctx context.Context, tenantID string, keys []string, put bool, ttl time.Duration) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	sign := s.objects.PresignGetFor
	if put {
		sign = s.objects.PresignPutFor
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		u, err := sign(ctx, scope, k, ttl)
		if err != nil {
			return nil, err
		}
		out[i] = u.String()
	}
	return out, nil
}

// DeleteKeys 删除对象（幂等）。
func (s *SnapshotStorage) DeleteKeys(ctx context.Context, tenantID string, keys []string) error {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := s.objects.Delete(ctx, scope, k); err != nil {
			return err
		}
	}
	return nil
}

// ListKeys 列出 prefix 目录下的对象键。
func (s *SnapshotStorage) ListKeys(ctx context.Context, tenantID, prefix string) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	objs, err := s.objects.List(ctx, scope, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.Key
	}
	return out, nil
}

func snapshotKeyPurpose(tenantID, snapshotID string) string {
	return "snapshot:" + tenantID + ":" + snapshotID
}

// WrapKey 封装快照的数据密钥（绑定租户与快照，不能挪给其他快照使用）。
func (s *SnapshotStorage) WrapKey(tenantID, snapshotID string, key []byte) ([]byte, error) {
	return s.box.Seal(key, snapshotKeyPurpose(tenantID, snapshotID))
}

// UnwrapKey 解开快照的数据密钥。
func (s *SnapshotStorage) UnwrapKey(tenantID, snapshotID string, wrapped []byte) ([]byte, error) {
	return s.box.Open(wrapped, snapshotKeyPurpose(tenantID, snapshotID))
}

// instancePlaced 报告实例的数据在某处：有节点的目标看节点，沙箱平台目标（没有节点）看目标。
func instancePlaced(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	if inst.NodeID.Valid {
		return true, nil
	}
	if !inst.TargetID.Valid {
		return false, nil
	}
	typ, err := q.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return typ == "sandbox", nil
}

// RestoreInput 是 Restore 的参数。
type RestoreInput struct {
	TargetID       string
	IdempotencyKey string
}

// Restore 恢复归档的实例（需求文档 §5.3.4；M4 R3）：重新调度、创建并从回收快照恢复。配额按新建实例校验（归档实例不计入
// 实例数）；开始恢复后不再适用保留期，回收快照保留为普通快照（恢复失败时可以经 :rebuild 再次恢复）。
func (s *InstanceService) Restore(ctx context.Context, instanceID string, in RestoreInput) (*InstanceOp, error) {
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		TargetID   string
	}{instanceID, domain.ActionRestore, in.TargetID})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "restoreInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionRestore)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := projectActive(project); err != nil {
			return err
		}
		var targetID pgtype.Text
		if in.TargetID != "" {
			if targetID, err = s.rebuildTarget(ctx, q, inst, in.TargetID); err != nil {
				return err
			}
		}
		if !inst.ArchiveSnapshotID.Valid {
			return errs.New(errs.CodeInvalidState, "the archived instance has no reclaim snapshot").WithDetails(map[string]any{"state": inst.State})
		}
		snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: inst.ArchiveSnapshotID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if errors.Is(err, pgx.ErrNoRows) || snap.Status != SnapshotAvailable {
			return errs.New(errs.CodeInvalidState, "the reclaim snapshot is not available").
				WithDetails(map[string]any{"snapshot_id": inst.ArchiveSnapshotID.String})
		}
		class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
		if err := s.checkQuota(ctx, q, project, inst.OwnerID, class, true); err != nil {
			return err
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
			return err
		}
		if err := lifecycle.PinRecovery(ctx, q, inst, snap.ID, pgtype.Text{}); err != nil {
			return err
		}
		if err := q.ClearInstanceArchive(ctx, sqlc.ClearInstanceArchiveParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		// 归档实例不固定构建（plan 5.3）：恢复时按当前已发布修订与 Runtime 重新解析自定义镜像（启动前应用）。
		if inst.CustomImageID.Valid && len(inst.PendingImage) == 0 {
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage(inst.CustomImageID.String),
			}); err != nil {
				return err
			}
		}
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestore, domain.StateProvisioning,
			lifecycle.Actor{UserID: p.UserID}, in.IdempotencyKey)
		if err != nil {
			return err
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, RestoreSnapshotID: text(snap.ID), ResumeState: string(domain.StateArchived),
			RebuildTargetID: targetID,
		}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		inst.ArchiveSnapshotID, inst.ArchiveExpiresAt = pgtype.Text{}, pgtype.Timestamptz{}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "restoreInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "snapshot_id": snap.ID, "target_id": in.TargetID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("restore instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}
