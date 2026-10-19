package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// UpgradeResult 是 :upgrade 的结果：运行中的实例以重启立即生效（Operation 非 nil）；休眠或停止的实例只记录待生效版本，
// 下次启动时生效（Operation 为 nil）。
type UpgradeResult struct {
	Instance  sqlc.AgentInstance
	Operation *sqlc.Operation
}

// Upgrade 把实例升级到指定的已发布 Runtime 版本（为空时为平台默认版本）（需求文档 §5.2.1 `:upgrade`、§9.6，M5 V1）。
func (s *InstanceService) Upgrade(ctx context.Context, instanceID, runtimeVersionID, idempotencyKey string) (*UpgradeResult, error) {
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out *UpgradeResult
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionUpgrade)
		if err != nil {
			return err
		}
		var rv sqlc.RuntimeVersion
		if runtimeVersionID == "" {
			rv, err = q.GetDefaultRuntimeVersion(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoDefaultRuntime
			}
		} else {
			rv, err = q.GetRuntimeVersion(ctx, runtimeVersionID)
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
		if rv.ID == inst.RuntimeVersionID {
			return errs.New(errs.CodeInvalidState, "the instance already runs this runtime version").
				WithDetails(map[string]any{"runtime_version_id": rv.ID})
		}
		if inst, err = q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{
			RuntimeVersionID: text(rv.ID), TenantID: inst.TenantID, ID: inst.ID,
		}); err != nil {
			return err
		}
		out = &UpgradeResult{Instance: inst}
		params := map[string]any{"from": inst.RuntimeVersionID, "to": rv.ID, "version": rv.Version}
		if inst.State == string(domain.StateRunning) {
			op, cur, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestart, domain.StateRestarting,
				lifecycle.Actor{UserID: p.UserID}, idempotencyKey)
			if err != nil {
				return err
			}
			out.Instance, out.Operation = cur, &op
			params["operation_id"] = op.ID
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "upgradeInstance", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("upgrade instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}
