package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 用量计量的保留期与汇总参数（需求文档 §6.9）。
const (
	UsageEventRetention  = 30 * 24 * time.Hour
	UsageRecordRetention = 395 * 24 * time.Hour // 13 个月
	// usageRecompute 是每次汇总时重新计算的最近完整小时数：覆盖晚到的卷用量样本与刚结束的运行区间。
	usageRecompute = 2
	// usageMaxBackfill 是一次汇总最多补算的小时数（控制面长时间停机后分多次补齐）。
	usageMaxBackfill = 14 * 24
)

// UsageService 把原始用量事件按小时汇总到 usage_records（M1b G7）。运行区间与唤醒由数据库触发器记录，
// 卷用量由 Node Agent 上报；报表接口为 P1。
type UsageService struct {
	store  Store
	logger *slog.Logger
}

// NewUsageService 创建 UsageService。
func NewUsageService(s Store, logger *slog.Logger) *UsageService {
	return &UsageService{store: s, logger: logger}
}

// RollupUsage 汇总 now 之前所有尚未汇总的完整小时，并重新计算最近 usageRecompute 个小时（汇总是幂等的）。
// 由 River 的选主节点周期执行。
func (s *UsageService) RollupUsage(ctx context.Context, now time.Time) error {
	current := now.UTC().Truncate(time.Hour)
	var next time.Time
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		last, err := q.GetUsageRollupState(ctx)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			first, err := q.EarliestUsageEvent(ctx, ts(current))
			if err != nil {
				return err
			}
			next = first.Time.UTC().Truncate(time.Hour)
			return nil
		case err != nil:
			return err
		}
		next = last.Time.UTC().Add(time.Hour)
		return nil
	})
	if err != nil {
		return fmt.Errorf("load usage rollup state: %w", err)
	}
	if recompute := current.Add(-usageRecompute * time.Hour); recompute.Before(next) {
		next = recompute
	}
	for n := 0; next.Before(current) && n < usageMaxBackfill; n++ {
		if _, err := s.RollupPeriod(ctx, next); err != nil {
			return err
		}
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			return q.SetUsageRollupState(ctx, ts(next))
		}); err != nil {
			return fmt.Errorf("save usage rollup state: %w", err)
		}
		next = next.Add(time.Hour)
	}
	return nil
}

// RollupPeriod 汇总从 start 开始的一小时，返回写入的记录数。
func (s *UsageService) RollupPeriod(ctx context.Context, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	end := start.Add(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.UsageForPeriod(ctx, sqlc.UsageForPeriodParams{PeriodStart: ts(start), PeriodEnd: ts(end)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := q.UpsertUsageRecord(ctx, sqlc.UpsertUsageRecordParams{
				ID: ids.New(ids.UsageRecord), TenantID: r.TenantID, ProjectID: r.ProjectID, UserID: r.UserID,
				InstanceID: r.InstanceID, TargetID: r.TargetID, TargetScope: "tenant", InstanceClass: r.InstanceClass,
				SandboxLevel: r.SandboxLevel, Metric: r.Metric, Value: r.Value, PeriodStart: ts(start), PeriodEnd: ts(end),
			}); err != nil {
				return err
			}
		}
		n = len(rows)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("roll up usage for %s: %w", start.Format(time.RFC3339), err)
	}
	if n > 0 {
		s.logger.DebugContext(ctx, "usage rolled up", "period_start", start, "records", n)
	}
	return n, nil
}

// PruneUsage 删除超过保留期的原始事件（30 天）与小时汇总（13 个月）。
func PruneUsage(ctx context.Context, s Store, now time.Time) (int64, error) {
	var n int64
	err := s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		a, err := q.PruneUsageEvents(ctx, ts(now.Add(-UsageEventRetention)))
		if err != nil {
			return err
		}
		b, err := q.PruneUsageRecords(ctx, ts(now.Add(-UsageRecordRetention)))
		n = a + b
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune usage: %w", err)
	}
	return n, nil
}
