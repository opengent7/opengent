package handler

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type csvExportHandlerDB struct {
	auditErr   error
	queryErr   error
	auditCount int
	usageRows  []sqlc.UsageReportPageRow
	llmRows    []sqlc.LLMUsageReportExportPageRow
}

func (d *csvExportHandlerDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		if d.auditErr != nil {
			return pgconn.CommandTag{}, d.auditErr
		}
		d.auditCount++
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *csvExportHandlerDB) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return handlerStructRow[sqlc.Tenant]{}
}

func (d *csvExportHandlerDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if d.queryErr != nil {
		return nil, d.queryErr
	}
	switch {
	case strings.Contains(query, "-- name: UsageReportPage :many"):
		return &handlerStructRows[sqlc.UsageReportPageRow]{items: d.usageRows, idx: -1}, nil
	case strings.Contains(query, "-- name: LLMUsageReportExportPage :many"):
		return &handlerStructRows[sqlc.LLMUsageReportExportPageRow]{items: d.llmRows, idx: -1}, nil
	default:
		return handlerEmptyRows{}, nil
	}
}

func TestExportUsageAndLLMUsageStreamingHeadersAndFailClosed(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Slug: "acme", Status: "active", Role: "tenant_admin"})

	t.Run("usage_csv_stream_success", func(t *testing.T) {
		db := &csvExportHandlerDB{
			usageRows: []sqlc.UsageReportPageRow{
				{
					HasItem:                     true,
					Key:                         "=cmd|calc",
					InstanceRunningSeconds:      120.5,
					VcpuSeconds:                 241,
					TotalInstanceRunningSeconds: 120.5,
					TotalGroups:                 1,
				},
			},
		}
		svc := service.NewUsageService(&handlerExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clk))
		api := &API{Usage: svc, Clock: clk}

		resp, err := api.ExportUsageReport(ctx, gen.ExportUsageReportRequestObject{
			Params: gen.ExportUsageReportParams{GroupBy: gen.ExportUsageReportParamsGroupByInstanceClass},
		})
		if err != nil {
			t.Fatalf("ExportUsageReport: %v", err)
		}
		if db.auditCount != 1 {
			t.Fatalf("auditCount before Visit = %d, want 1 (fail-closed audit before headers)", db.auditCount)
		}
		rec := httptest.NewRecorder()
		if err := resp.VisitExportUsageReportResponse(rec); err != nil {
			t.Fatalf("VisitExportUsageReportResponse: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/csv" {
			t.Fatalf("Content-Type = %q, want text/csv", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := rec.Header().Get("Content-Length"); got != "" {
			t.Fatalf("streaming response must omit Content-Length, got %q", got)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, `attachment; filename="usage-instance_class-`) {
			t.Fatalf("Content-Disposition = %q", got)
		}
		recs, err := csv.NewReader(bytes.NewReader(rec.Body.Bytes())).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(recs) != 2 || recs[1][0] != "'=cmd|calc" || recs[1][1] != "'=cmd|calc" {
			t.Fatalf("unexpected csv records: %v", recs)
		}
	})

	t.Run("usage_csv_audit_failure_before_headers", func(t *testing.T) {
		db := &csvExportHandlerDB{
			auditErr: errors.New("audit unavailable"),
			usageRows: []sqlc.UsageReportPageRow{
				{HasItem: true, Key: "small", InstanceRunningSeconds: 10, TotalInstanceRunningSeconds: 10, TotalGroups: 1},
			},
		}
		svc := service.NewUsageService(&handlerExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clk))
		api := &API{Usage: svc, Clock: clk}

		resp, err := api.ExportUsageReport(ctx, gen.ExportUsageReportRequestObject{
			Params: gen.ExportUsageReportParams{GroupBy: gen.ExportUsageReportParamsGroupByInstanceClass},
		})
		if !errors.Is(err, db.auditErr) || resp != nil {
			t.Fatalf("got (%v, %v), want (nil, auditErr)", resp, err)
		}
	})

	t.Run("llm_usage_csv_stream_success", func(t *testing.T) {
		db := &csvExportHandlerDB{
			llmRows: []sqlc.LLMUsageReportExportPageRow{
				{
					HasItem:        true,
					Key:            "+model",
					RequestedModel: "+model",
					ServedModel:    "gpt-5-2026",
					RequestCount:   4,
					InputTokens:    1000,
					EstimatedCosts: []byte(`{"USD":"1.5"}`),
					TotalGroups:    1,
					Currencies:     []string{"USD"},
				},
			},
		}
		svc := service.NewLLMUsageService(&handlerExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clk))
		api := &API{LLMUsage: svc, Clock: clk}

		resp, err := api.ExportLlmUsageReport(ctx, gen.ExportLlmUsageReportRequestObject{
			Params: gen.ExportLlmUsageReportParams{GroupBy: gen.ExportLlmUsageReportParamsGroupByModel},
		})
		if err != nil {
			t.Fatalf("ExportLlmUsageReport: %v", err)
		}
		if db.auditCount != 1 {
			t.Fatalf("auditCount before Visit = %d, want 1", db.auditCount)
		}
		rec := httptest.NewRecorder()
		if err := resp.VisitExportLlmUsageReportResponse(rec); err != nil {
			t.Fatalf("VisitExportLlmUsageReportResponse: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/csv" {
			t.Fatalf("Content-Type = %q, want text/csv", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, `attachment; filename="llm-usage-model-`) {
			t.Fatalf("Content-Disposition = %q", got)
		}
		recs, err := csv.NewReader(bytes.NewReader(rec.Body.Bytes())).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(recs) != 2 || recs[1][0] != "'+model" {
			t.Fatalf("unexpected llm csv records: %v", recs)
		}
	})

	t.Run("llm_usage_csv_query_and_audit_fail_closed", func(t *testing.T) {
		db := &csvExportHandlerDB{queryErr: errors.New("db down")}
		svc := service.NewLLMUsageService(&handlerExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clk))
		api := &API{LLMUsage: svc, Clock: clk}

		resp, err := api.ExportLlmUsageReport(ctx, gen.ExportLlmUsageReportRequestObject{
			Params: gen.ExportLlmUsageReportParams{GroupBy: gen.ExportLlmUsageReportParamsGroupByModel},
		})
		if !errors.Is(err, db.queryErr) || resp != nil || db.auditCount != 0 {
			t.Fatalf("got (%v, %v, audit=%d), want (nil, queryErr, 0)", resp, err, db.auditCount)
		}

		badTZ := "No/Such_Zone"
		_, err = api.ExportUsageReport(ctx, gen.ExportUsageReportRequestObject{
			Params: gen.ExportUsageReportParams{GroupBy: gen.ExportUsageReportParamsGroupByProject, Tz: &badTZ},
		})
		if err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("invalid tz err = %v, want CodeInvalidArgument", err)
		}
	})
}
