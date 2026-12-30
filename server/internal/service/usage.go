package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/tzcache"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	UsageEventRetention  = 30 * 24 * time.Hour
	UsageRecordRetention = 395 * 24 * time.Hour
	usageRecompute       = 2
	usageMaxBackfill     = 14 * 24
	rollupBatchSize      = 1000
)

type UsageService struct {
	store  Store
	logger *slog.Logger
	audit  *audit.Recorder
}

func NewUsageService(s Store, logger *slog.Logger) *UsageService {
	return &UsageService{store: s, logger: logger}
}

func (s *UsageService) RollupUsage(ctx context.Context, now time.Time) error {
	current := now.UTC().Truncate(time.Hour)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.InsertSnapshotStorageSamples(ctx, ts(now.UTC())); err != nil {
			return err
		}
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

func (s *UsageService) RollupPeriod(ctx context.Context, start time.Time) (int, error) {
	start = start.UTC().Truncate(time.Hour)
	end := start.Add(time.Hour)
	var n int
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.UsageForPeriod(ctx, sqlc.UsageForPeriodParams{PeriodStart: ts(start), PeriodEnd: ts(end)})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		poolTargets, err := q.ListPoolTargetIDs(ctx)
		if err != nil {
			return err
		}
		poolSet := make(map[string]struct{}, len(poolTargets))
		for _, id := range poolTargets {
			poolSet[id] = struct{}{}
		}
		capSize := min(len(rows), rollupBatchSize)
		params := sqlc.UpsertUsageRecordsParams{
			Ids:             make([]string, 0, capSize),
			TenantIds:       make([]string, 0, capSize),
			ProjectIds:      make([]string, 0, capSize),
			UserIds:         make([]string, 0, capSize),
			InstanceIds:     make([]string, 0, capSize),
			TargetIds:       make([]string, 0, capSize),
			TargetScopes:    make([]string, 0, capSize),
			InstanceClasses: make([]string, 0, capSize),
			SandboxLevels:   make([]string, 0, capSize),
			Metrics:         make([]string, 0, capSize),
			Values:          make([]float64, 0, capSize),
			PeriodStart:     ts(start),
			PeriodEnd:       ts(end),
		}
		for off := 0; off < len(rows); off += rollupBatchSize {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := rows[off:min(off+rollupBatchSize, len(rows))]
			params.Ids = params.Ids[:0]
			params.TenantIds = params.TenantIds[:0]
			params.ProjectIds = params.ProjectIds[:0]
			params.UserIds = params.UserIds[:0]
			params.InstanceIds = params.InstanceIds[:0]
			params.TargetIds = params.TargetIds[:0]
			params.TargetScopes = params.TargetScopes[:0]
			params.InstanceClasses = params.InstanceClasses[:0]
			params.SandboxLevels = params.SandboxLevels[:0]
			params.Metrics = params.Metrics[:0]
			params.Values = params.Values[:0]
			for _, r := range chunk {
				scope := "tenant"
				if _, ok := poolSet[r.TargetID]; ok {
					scope = "platform"
				}
				params.Ids = append(params.Ids, ids.New(ids.UsageRecord))
				params.TenantIds = append(params.TenantIds, r.TenantID)
				params.ProjectIds = append(params.ProjectIds, r.ProjectID)
				params.UserIds = append(params.UserIds, r.UserID)
				params.InstanceIds = append(params.InstanceIds, r.InstanceID)
				params.TargetIds = append(params.TargetIds, r.TargetID)
				params.TargetScopes = append(params.TargetScopes, scope)
				params.InstanceClasses = append(params.InstanceClasses, r.InstanceClass)
				params.SandboxLevels = append(params.SandboxLevels, r.SandboxLevel)
				params.Metrics = append(params.Metrics, r.Metric)
				params.Values = append(params.Values, r.Value)
			}
			if err := q.UpsertUsageRecords(ctx, params); err != nil {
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

const (
	pruneBatchLimit = 5000
	maxPruneBatches = 20
)

func pruneBatched(ctx context.Context, s Store, scope store.Scope, step func(q *sqlc.Queries) (int64, error)) (int64, error) {
	var total int64
	for range maxPruneBatches {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		var n int64
		if err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			n, err = step(q)
			return err
		}); err != nil {
			return total, err
		}
		total += n
		if n < pruneBatchLimit {
			break
		}
	}
	return total, nil
}

func PruneUsage(ctx context.Context, s Store, now time.Time) (int64, error) {
	a, err := pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneUsageEvents(ctx, ts(now.Add(-UsageEventRetention)))
	})
	if err != nil {
		return a, fmt.Errorf("prune usage: %w", err)
	}
	b, err := pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneUsageRecords(ctx, ts(now.Add(-UsageRecordRetention)))
	})
	if err != nil {
		return a + b, fmt.Errorf("prune usage: %w", err)
	}
	return a + b, nil
}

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

const MaxUsageDays = 90

func (s *UsageService) Daily(ctx context.Context, days int, tz, projectID string, now time.Time) ([]DailyUsage, error) {
	sc, p, err := tenantAuth(ctx, authz.UsageRead)
	if err != nil {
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
	loc, err := tzcache.Load(tz)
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
	if projectID != "" {
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
			return projectVisible(ctx, q, sc.TenantID, projectID, p)
		}); err != nil {
			return nil, fmt.Errorf("daily usage in %s: %w", sc.TenantID, err)
		}
	}
	since := ts(first.UTC())
	proj := optText(projectID)
	batchScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var (
		rows      []sqlc.DailyUsageRow
		durations []sqlc.DailyWakeDurationRow
	)
	err = withScopeReadBatch(ctx, s.store, batchScope,
		func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.DailyUsage(ctx, sqlc.DailyUsageParams{
				Tz: loc.String(), TenantID: sc.TenantID, Since: since, ProjectID: proj,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			durations, qerr = q.DailyWakeDuration(ctx, sqlc.DailyWakeDurationParams{
				Tz: loc.String(), TenantID: sc.TenantID, Since: since, ProjectID: proj,
			})
			return qerr
		},
	)
	if err != nil {
		return nil, fmt.Errorf("daily usage in %s: %w", sc.TenantID, err)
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
	for _, d := range durations {
		if i, ok := index[d.Day.Time.Format(time.DateOnly)]; ok {
			out[i].WakeDurationMS = d.DurationMs
			out[i].WakeDurationCount = d.SampleCount
			out[i].WakeFailedCount = d.FailedCount
		}
	}
	return out, nil
}
