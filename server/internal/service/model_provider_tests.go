package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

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

func (s *ModelProviderService) SweepModelProviderTests(ctx context.Context, now time.Time) error {
	if s.tester == nil {
		return nil
	}
	var due []sqlc.ListDueModelProviderTestsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		due, err = q.ListDueModelProviderTests(ctx, sqlc.ListDueModelProviderTestsParams{
			DueBefore: pgtype.Timestamptz{Time: now.Add(-s.autoTestInterval()).UTC(), Valid: true}, PageLimit: modelProviderTestBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list due model provider tests: %w", err)
	}
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res, err := s.tester.TestModelProvider(ctx, d.TenantID, d.ID)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case errors.Is(err, gateway.ErrModelProviderNotFound):
			continue
		case err != nil:
			// Gateway 不可达不代表供应商不可用：不写结果，下一个周期再试。
			s.log().WarnContext(ctx, "model provider auto test: gateway unavailable", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			return nil
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: d.TenantID}, func(q *sqlc.Queries) error {
			return recordTest(ctx, q, d.TenantID, d.ID, res, true)
		}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log().WarnContext(ctx, "model provider auto test: record result", "tenant_id", d.TenantID, "provider_id", d.ID, "error", err)
			continue
		}
		s.log().InfoContext(ctx, "model provider auto test", "tenant_id", d.TenantID, "provider_id", d.ID,
			"ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
	}
	return nil
}

func (s *ModelProviderService) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}
