package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SandboxRenewer 定期为运行中的沙箱实例续期（M2 U7）：E2B 等平台的单次运行有时长上限，到期未续时平台自动暂停沙箱。
// 只处理需要续期的驱动上的实例；续期失败只记录，下一轮重试（平台到期暂停后，下一次进入实例时唤醒）。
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
		cancel()
		if err != nil {
			r.logger.WarnContext(ctx, "renew sandbox", "instance_id", row.ID, "tenant_id", row.TenantID, "target_id", row.TargetID, "error", err)
		}
	}
	return nil
}
