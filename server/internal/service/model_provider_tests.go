package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const DefaultModelProviderTestInterval = 6 * time.Hour

const modelProviderTestBatch = 50

type ModelProviderSettings struct {
	AutoTest         bool
	AutoTestInterval time.Duration
}

func (s *ModelProviderService) WithAutoTest(interval time.Duration, logger *slog.Logger) *ModelProviderService {
	s.testInterval, s.logger = interval, logger
	return s
}

func (s *ModelProviderService) autoTestInterval() time.Duration {
	if s.testInterval <= 0 {
		return DefaultModelProviderTestInterval
	}
	return s.testInterval
}

func (s *ModelProviderService) GetSettings(ctx context.Context) (ModelProviderSettings, error) {
	out := ModelProviderSettings{AutoTestInterval: s.autoTestInterval()}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		t, err := q.GetTenant(ctx, tenantID)
		out.AutoTest = t.ModelProviderAutoTest
		return err
	})
	return out, err
}

func (s *ModelProviderService) UpdateSettings(ctx context.Context, autoTest bool) (ModelProviderSettings, error) {
	out := ModelProviderSettings{AutoTest: autoTest, AutoTestInterval: s.autoTestInterval()}
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if err := q.SetTenantModelProviderAutoTest(ctx, sqlc.SetTenantModelProviderAutoTestParams{ID: tenantID, ModelProviderAutoTest: autoTest}); err != nil {
			return err
		}
		if !autoTest {
			if err := q.ClearModelProviderTests(ctx, tenantID); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelProviderSettings", ResourceType: "tenant", ResourceID: tenantID,
			Params: map[string]any{"auto_test": autoTest, "previous": t.ModelProviderAutoTest},
		})
	})
	return out, err
}

func recordTest(ctx context.Context, q *sqlc.Queries, tenantID, id string, res gateway.ConnectionTestResult, automatic bool) error {
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil || !t.ModelProviderAutoTest {
		return err
	}
	at := res.CheckedAt
	if at.IsZero() {
		at = time.Now()
	}
	errorClass := ""
	if !res.OK {
		errorClass = res.ErrorClass
	}
	_, err = q.RecordModelProviderTest(ctx, sqlc.RecordModelProviderTestParams{
		TenantID: tenantID, ID: id, Ok: pgtype.Bool{Bool: res.OK, Valid: true}, ErrorClass: errorClass,
		LatencyMs: res.LatencyMS, Automatic: automatic, TestedAt: pgtype.Timestamptz{Time: at.UTC(), Valid: true},
	})
	return err
}

const modelProviderTestConcurrency = 8

func (s *ModelProviderService) SweepModelProviderTests(ctx context.Context, now time.Time) error {
	if s.tester == nil {
		return nil
	}
	params := sqlc.ListDueModelProviderTestsParams{
		DueBefore: pgtype.Timestamptz{Time: now.Add(-s.autoTestInterval()).UTC(), Valid: true},
		PageLimit: modelProviderTestBatch,
	}
	var due []sqlc.ListDueModelProviderTestsRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListDueModelProviderTests(ctx, params)
		if err != nil {
			return err
		}
		due = rows
		return nil
	}); err != nil {
		return fmt.Errorf("list due model provider tests: %w", err)
	}
	if len(due) == 0 {
		return nil
	}
	sweepCtx, cancelSweep := context.WithCancel(ctx)
	defer cancelSweep()
	runOne := func(d sqlc.ListDueModelProviderTestsRow) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if sweepCtx.Err() != nil {
			return nil
		}
		res, err := s.tester.TestModelProvider(sweepCtx, d.TenantID, d.ID)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case errors.Is(err, gateway.ErrModelProviderNotFound):
			return nil
		case err != nil:
			if sweepCtx.Err() == nil {
				s.log().WarnContext(ctx, "model provider auto test: gateway unavailable", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
				cancelSweep()
			}
			return nil
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: d.TenantID}, func(q *sqlc.Queries) error {
			return recordTest(ctx, q, d.TenantID, d.ID, res, true)
		}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log().WarnContext(ctx, "model provider auto test: record result", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			return nil
		}
		s.log().InfoContext(ctx, "model provider auto test", "tenant_id", d.TenantID, "provider_id", d.ID,
			"ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
		return nil
	}
	if len(due) == 1 {
		return runOne(due[0])
	}
	var eg errgroup.Group
	eg.SetLimit(modelProviderTestConcurrency)
	for _, d := range due {
		row := d
		eg.Go(func() error {
			return runOne(row)
		})
	}
	if err := eg.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *ModelProviderService) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}
