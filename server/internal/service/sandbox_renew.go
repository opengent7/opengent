package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SandboxRenewer 定期为运行中的沙箱实例续期（M2 U7）：E2B 等平台的单次运行有时长上限，到期未续时平台自动暂停沙箱。
// 只处理需要续期的驱动上的实例；若平台侧沙箱已暂停（sandbox.ErrSandboxPaused），把实例同步为休眠以便下次进入时自动唤醒。
type SandboxRenewer struct {
	store   Store
	drivers []string
	renew   func(ctx context.Context, inst provider.Instance) error
	// Interval 是续期间隔，默认 5 分钟（须明显短于驱动的 TTL）。
	Interval time.Duration
	logger   *slog.Logger
}

// NewSandboxRenewer 创建续期器；drivers 是需要续期的驱动名，renew 为单个实例续期（sandbox.Router.Renew）。
func NewSandboxRenewer(s Store, drivers []string, renew func(context.Context, provider.Instance) error, logger *slog.Logger) *SandboxRenewer {
	return &SandboxRenewer{store: s, drivers: drivers, renew: renew, logger: logger}
}

// Run 按间隔续期，直到 ctx 结束。
func (r *SandboxRenewer) Run(ctx context.Context) {
	if len(r.drivers) == 0 {
		return
	}
	interval := r.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := r.RenewOnce(ctx); err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "list sandbox instances to renew", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RenewOnce 为当前所有运行中的沙箱实例续期一次（跨租户读取，只取实例与目标 ID）。
func (r *SandboxRenewer) RenewOnce(ctx context.Context) error {
	var rows []sqlc.ListRenewableSandboxInstancesRow
	err := r.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListRenewableSandboxInstances(ctx, sqlc.ListRenewableSandboxInstancesParams{
			States: []string{string(domain.StateRunning)}, Drivers: r.drivers,
		})
		return err
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		rctx, cancel := context.WithTimeout(ctx, time.Minute)
		err := r.renew(rctx, provider.Instance{ID: row.ID, TenantID: row.TenantID, TargetID: row.TargetID})
		if errors.Is(err, sandbox.ErrSandboxPaused) {
			changed, _, herr := markSandboxHibernated(rctx, r.store, row.TenantID, row.ID)
			cancel()
			if herr != nil {
				r.logger.WarnContext(ctx, "sync paused sandbox to hibernated", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID, "error", herr)
			} else if changed {
				r.logger.InfoContext(ctx, "sandbox paused externally; synced instance to hibernated", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID)
			}
			continue
		}
		cancel()
		if err != nil {
			r.logger.WarnContext(ctx, "renew sandbox", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID, "error", err)
		}
	}
	return nil
}

// markSandboxHibernated 在平台确认沙箱已暂停且实例仍处于 running 且无进行中操作时，把实例同步为 hibernated，
// 避免控制面状态滞后导致客户端反复尝试连接已断开的隧道而无法触发唤醒。返回值包含是否发生变更及锁定后的当前状态。
func markSandboxHibernated(ctx context.Context, s Store, tenantID, instanceID string) (bool, string, error) {
	var changed bool
	var curState string
	err := s.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		curState = inst.State
		if inst.State != string(domain.StateRunning) {
			return nil
		}
		if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: tenantID, InstanceID: instanceID}); err == nil {
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: tenantID, ID: instanceID, State: string(domain.StateHibernated),
			StatusReason: "sandbox_paused", StatusMessage: "sandbox was paused by the platform",
		}); err != nil {
			return err
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: tenantID, ID: instanceID, DesiredState: string(domain.StateHibernated),
		}); err != nil {
			return err
		}
		changed = true
		curState = string(domain.StateHibernated)
		return nil
	})
	return changed, curState, err
}
