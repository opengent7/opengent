package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 用量计量的保留期与汇总参数（需求文档 §6.9）。
const (
	// UsageEventRetention 是原始用量事件的保留期，供汇总任务补算晚到数据。
	UsageEventRetention = 30 * 24 * time.Hour
	// UsageRecordRetention 是小时汇总记录的保留期，按 395 天近似 13 个月。
	UsageRecordRetention = 395 * 24 * time.Hour
	// usageRecompute 是每次汇总时重新计算的最近完整小时数：覆盖晚到的卷用量样本与刚结束的运行区间。
	usageRecompute = 2
	// usageMaxBackfill 是一次汇总最多补算的小时数（控制面长时间停机后分多次补齐）。
	usageMaxBackfill = 14 * 24
)

// UsageService 把原始用量事件按小时汇总到 usage_records（M1b G7）。运行区间与唤醒由数据库触发器记录，
// 卷用量由 Node Agent 上报；每日汇总供管理端查询。
type UsageService struct {
	store  Store
	logger *slog.Logger
	audit  *audit.Recorder
}

// NewUsageService 创建 UsageService。
func NewUsageService(s Store, logger *slog.Logger) *UsageService {
	return &UsageService{store: s, logger: logger}
}

// RollupUsage 汇总 now 之前所有尚未汇总的完整小时，并重新计算最近 usageRecompute 个小时（汇总是幂等的）。
// 由 River 的选主节点周期执行。
func (s *UsageService) RollupUsage(ctx context.Context, now time.Time) error {
	current := now.UTC().Truncate(time.Hour)
	// 快照存储没有节点上报，由汇总任务按当前对象存储占用采样（每次汇总一次，小时内取平均）。
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.InsertSnapshotStorageSamples(ctx, ts(now.UTC())); err != nil {
			return err
		}
		// 自定义镜像存储（CI4，plan 5.3）：每个镜像未回收的新增层（按 digest 去重）。
		_, err := q.InsertImageStorageSamples(ctx, ts(now.UTC()))
		return err
	}); err != nil {
		return fmt.Errorf("sample snapshot and image storage: %w", err)
	}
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
		poolTargets, err := q.ListPoolTargetIDs(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			scope := "tenant"
			if slices.Contains(poolTargets, r.TargetID) {
				scope = "platform" // 平台资源池（M6 R），将来计费的依据
			}
			if err := q.UpsertUsageRecord(ctx, sqlc.UpsertUsageRecordParams{
				ID: ids.New(ids.UsageRecord), TenantID: r.TenantID, ProjectID: r.ProjectID, UserID: r.UserID,
				InstanceID: r.InstanceID, TargetID: r.TargetID, TargetScope: scope, InstanceClass: r.InstanceClass,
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

// DailyUsage 是一天的用量合计。
type DailyUsage struct {
	Date                   time.Time
	InstanceRunningSeconds float64
	VCPUSeconds            float64
	MemoryGiBSeconds       float64
	StorageGiBHours        float64
	WakeCount              float64
	WakeDurationMS         float64
	WakeDurationCount      int64
	WakeFailedCount        int64
}

// MaxUsageDays 是每日用量一次最多返回的天数。
const MaxUsageDays = 90

// Daily 返回当前租户最近 days 天（含今天，按 tz 划分日期）的每日用量，没有记录的日期为 0（需求文档 §10.2.1 趋势图）。
// projectID 非空时只统计该项目。只允许租户管理员。
func (s *UsageService) Daily(ctx context.Context, days int, tz, projectID string, now time.Time) ([]DailyUsage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.UsageRead); err != nil {
		return nil, err
	}
	if days == 0 {
		days = 7
	}
	if days < 1 || days > MaxUsageDays {
		return nil, invalidArgument("days", fmt.Errorf("must be between 1 and %d", MaxUsageDays))
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, invalidArgument("tz", errors.New("unknown time zone"))
	}
	local := now.In(loc)
	first := time.Date(local.Year(), local.Month(), local.Day()-days+1, 0, 0, 0, 0, loc)
	out := make([]DailyUsage, days)
	index := map[string]int{}
	for i := range out {
		d := first.AddDate(0, 0, i)
		out[i].Date = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		index[out[i].Date.Format(time.DateOnly)] = i
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
		}
		rows, err := q.DailyUsage(ctx, sqlc.DailyUsageParams{
			Tz: loc.String(), TenantID: sc.TenantID, Since: ts(first.UTC()), ProjectID: optText(projectID),
		})
		if err != nil {
			return err
		}
		for _, r := range rows {
			i, ok := index[r.Day.Time.Format(time.DateOnly)]
			if !ok {
				continue
			}
			switch r.Metric {
			case "instance_running_seconds":
				out[i].InstanceRunningSeconds = r.Total
			case "vcpu_seconds":
				out[i].VCPUSeconds = r.Total
			case "memory_gib_seconds":
				out[i].MemoryGiBSeconds = r.Total
			case "storage_gib_hours":
				out[i].StorageGiBHours = r.Total
			case "wake_count":
				out[i].WakeCount = r.Total
			}
		}
		durations, err := q.DailyWakeDuration(ctx, sqlc.DailyWakeDurationParams{Tz: loc.String(), TenantID: sc.TenantID, Since: ts(first.UTC()), ProjectID: optText(projectID)})
		if err != nil {
			return err
		}
		for _, d := range durations {
			if i, ok := index[d.Day.Time.Format(time.DateOnly)]; ok {
				out[i].WakeDurationMS = d.DurationMs
				out[i].WakeDurationCount = d.SampleCount
				out[i].WakeFailedCount = d.FailedCount
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("daily usage in %s: %w", sc.TenantID, err)
	}
	return out, nil
}
