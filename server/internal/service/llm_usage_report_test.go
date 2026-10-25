package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type llmReportStore struct {
	Store
	models []string
}

// WithScope runs the report against fixture rows without opening a transaction.
func (s llmReportStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(llmReportDB{models: s.models}))
}

type llmReportDB struct {
	sqlc.DBTX
	models []string
}

// Query preserves fixture order to exercise model aggregation across SQL rows.
func (db llmReportDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &llmReportRows{models: db.models}, nil
}

type llmReportRows struct {
	pgx.Rows
	models []string
	next   int
}

// Next exposes one SQL aggregate row per served-model fixture entry.
func (r *llmReportRows) Next() bool {
	if r.next >= len(r.models) {
		return false
	}
	r.next++
	return true
}

// Scan supplies one unpriced request using the generated report column order.
func (r *llmReportRows) Scan(dest ...any) error {
	for i, dst := range dest {
		switch out := dst.(type) {
		case *string:
			switch i {
			case 0, 1:
				*out = "requested-model"
			case 2:
				*out = r.models[r.next-1]
			case 15:
				*out = "0"
			default:
				*out = ""
			}
		case *bool:
			*out = false
		case *int64:
			*out = 0
			if i == 5 {
				*out = 1
			}
		default:
			return fmt.Errorf("unexpected report destination %T", dst)
		}
	}
	return nil
}

// Close is a no-op because the fixture holds no database resources.
func (*llmReportRows) Close() {}

// Err keeps row iteration successful so tests isolate report aggregation.
func (*llmReportRows) Err() error { return nil }

func TestLLMUsageReportServedModel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models []string
		want   string
	}{
		{name: "same model", models: []string{"A", "A"}, want: "A"},
		{name: "two different models", models: []string{"A", "B"}},
		{name: "three different models", models: []string{"A", "B", "C"}},
		{name: "unknown followed by known", models: []string{"", "A"}},
		{name: "unknown between matching models", models: []string{"A", "", "A"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewLLMUsageService(llmReportStore{models: tc.models}, nil)
			report, err := s.Report(gatewayCtx(authz.TenantAdmin), LLMUsageReportInput{
				GroupBy: LLMGroupModel, TZ: "UTC",
			}, time.Date(2026, time.October, 25, 12, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Items) != 1 {
				t.Fatalf("got %d rows, want one model group", len(report.Items))
			}
			row := report.Items[0]
			if row.ServedModel != tc.want || row.RequestedModel != "requested-model" {
				t.Errorf("requested = %q, served = %q; want requested-model, %q", row.RequestedModel, row.ServedModel, tc.want)
			}
			wantCount := int64(len(tc.models))
			if row.Metrics.RequestCount != wantCount || report.Totals.RequestCount != wantCount {
				t.Errorf("row count = %d, total count = %d; want %d", row.Metrics.RequestCount, report.Totals.RequestCount, wantCount)
			}
		})
	}
}
