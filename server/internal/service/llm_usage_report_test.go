package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type llmReportStore struct {
	Store
	models       []string
	subscription []bool
}

func (s llmReportStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(llmReportDB{models: s.models, subscription: s.subscription}))
}

type llmReportDB struct {
	sqlc.DBTX
	models       []string
	subscription []bool
}

func (db llmReportDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &llmReportRows{models: db.models, subscription: db.subscription}, nil
}

func (db llmReportDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

type llmReportRows struct {
	pgx.Rows
	models       []string
	subscription []bool
	next         int
}

func (r *llmReportRows) Next() bool {
	if r.next >= len(r.models) {
		return false
	}
	r.next++
	return true
}

func (r *llmReportRows) Scan(dest ...any) error {
	idx := r.next - 1
	isSub := idx < len(r.subscription) && r.subscription[idx]
	for i, dst := range dest {
		switch out := dst.(type) {
		case *string:
			switch i {
			case 0, 1:
				*out = "requested-model"
			case 2:
				*out = r.models[idx]
			case 19:
				*out = "0"
			default:
				*out = ""
			}
		case *bool:
			*out = i == 5 && isSub
		case *int64:
			*out = 0
			if i == 6 {
				*out = 1
			}
		default:
			return fmt.Errorf("unexpected report destination %T", dst)
		}
	}
	return nil
}

func (*llmReportRows) Close() {}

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

func TestLLMUsageReportSubscriptionCount(t *testing.T) {
	s := NewLLMUsageService(llmReportStore{
		models:       []string{"gpt-5.4", "gpt-5.4"},
		subscription: []bool{true, false},
	}, nil)
	report, err := s.Report(gatewayCtx(authz.TenantAdmin), LLMUsageReportInput{
		GroupBy: LLMGroupModel, TZ: "UTC",
	}, time.Date(2026, time.December, 13, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 {
		t.Fatalf("got %d rows, want 1", len(report.Items))
	}
	row := report.Items[0]
	if row.Metrics.RequestCount != 2 || report.Totals.RequestCount != 2 {
		t.Fatalf("request counts = %d / %d, want 2", row.Metrics.RequestCount, report.Totals.RequestCount)
	}
	if row.Cost == nil || report.TotalCost == nil {
		t.Fatalf("expected non-nil cost breakdown, got row=%v total=%v", row.Cost, report.TotalCost)
	}
	if row.Cost.SubscriptionRequestCount != 1 || report.TotalCost.SubscriptionRequestCount != 1 {
		t.Fatalf("subscription counts = %d / %d, want 1", row.Cost.SubscriptionRequestCount, report.TotalCost.SubscriptionRequestCount)
	}
	if row.Cost.UnpricedRequestCount != 1 || report.TotalCost.UnpricedRequestCount != 1 {
		t.Fatalf("unpriced counts = %d / %d, want 1 (subscription requests must not be double-counted as unpriced)", row.Cost.UnpricedRequestCount, report.TotalCost.UnpricedRequestCount)
	}
}

func TestLLMUsageExportCSVIncludesSubscriptionAndWebSearch(t *testing.T) {
	s := NewLLMUsageService(llmReportStore{
		models:       []string{"gpt-5.4", "gpt-5.4"},
		subscription: []bool{true, false},
	}, nil)
	now := time.Date(2026, time.December, 13, 12, 0, 0, 0, time.UTC)

	data, _, err := s.ExportCSV(gatewayCtx(authz.TenantAdmin), LLMUsageReportInput{
		GroupBy: LLMGroupModel, TZ: "UTC",
	}, now)
	if err != nil {
		t.Fatalf("ExportCSV(admin): %v", err)
	}
	records, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 csv rows (header+data), got %d", len(records))
	}
	header, row := records[0], records[1]
	wsIdx := slices.Index(header, "web_search_requests")
	subIdx := slices.Index(header, "subscription_request_count")
	if wsIdx < 0 {
		t.Fatalf("missing web_search_requests column in %v", header)
	}
	if subIdx < 0 {
		t.Fatalf("missing subscription_request_count column in %v", header)
	}
	if row[subIdx] != "1" {
		t.Fatalf("subscription_request_count = %q, want 1", row[subIdx])
	}
	if row[wsIdx] != "0" {
		t.Fatalf("web_search_requests = %q, want 0", row[wsIdx])
	}
}
