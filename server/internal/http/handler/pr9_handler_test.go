package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fakeSnapshotInstanceService struct {
	InstanceService
	listSnapCalls int
	getSnapCalls  int
	gateCalls     int
	snapGate      service.EnvironmentGate
	recheckGate   service.EnvironmentGate
	recheckErr    error
	emptyList     bool
}

func (f *fakeSnapshotInstanceService) EnvironmentGate(context.Context) (service.EnvironmentGate, error) {
	f.gateCalls++
	if f.recheckErr != nil {
		return service.EnvironmentGate{}, f.recheckErr
	}
	return f.recheckGate, nil
}

func (f *fakeSnapshotInstanceService) ListSnapshot(context.Context, service.InstanceFilter, int, string) (*service.InstanceListSnapshot, error) {
	f.listSnapCalls++
	items := []service.InstanceView{{ID: "ins_1", State: "running"}}
	if f.emptyList {
		items = nil
	}
	return &service.InstanceListSnapshot{
		Page:  &service.InstancePage{Items: items},
		Gate:  f.snapGate,
		Times: map[string]service.InstanceTimes{},
	}, nil
}

func (f *fakeSnapshotInstanceService) GetSnapshot(_ context.Context, id string) (*service.InstanceGetSnapshot, error) {
	f.getSnapCalls++
	return &service.InstanceGetSnapshot{
		Instance: service.InstanceView{ID: id, State: "running"},
		Gate:     f.snapGate,
		Times:    map[string]service.InstanceTimes{},
	}, nil
}

func TestListAndGetInstanceUseSingleSnapshotFastPath(t *testing.T) {
	svc := &fakeSnapshotInstanceService{}
	api := &API{Instances: svc}
	ctx := context.Background()

	listResp, err := api.ListInstances(ctx, gen.ListInstancesRequestObject{})
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	listed := listResp.(gen.ListInstances200JSONResponse)
	if len(listed.Items) != 1 || listed.Items[0].Id != "ins_1" {
		t.Fatalf("unexpected items: %+v", listed.Items)
	}

	getResp, err := api.GetInstance(ctx, gen.GetInstanceRequestObject{Instance: "ins_1"})
	if err != nil {
		t.Fatalf("GetInstance: %v", err)
	}
	got := getResp.(gen.GetInstance200JSONResponse)
	if got.Id != "ins_1" {
		t.Fatalf("unexpected id: %s", got.Id)
	}

	if svc.listSnapCalls != 1 || svc.getSnapCalls != 1 || svc.gateCalls != 0 {
		t.Fatalf("expected 1 ListSnapshot, 1 GetSnapshot, 0 recheck EnvironmentGate calls when pending; got list=%d get=%d gate=%d",
			svc.listSnapCalls, svc.getSnapCalls, svc.gateCalls)
	}

	emptySvc := &fakeSnapshotInstanceService{emptyList: true}
	emptyAPI := &API{Instances: emptySvc}
	if _, err := emptyAPI.ListInstances(ctx, gen.ListInstancesRequestObject{}); err != nil {
		t.Fatalf("empty ListInstances: %v", err)
	}
	if emptySvc.gateCalls != 0 {
		t.Fatalf("empty ListInstances must not call EnvironmentGate, got %d", emptySvc.gateCalls)
	}
}

type handlerExportAuditRec struct {
	result string
	phase  string
}

type handlerExportDB struct {
	totalAudits int
	now         pgtype.Timestamptz
	mu          sync.Mutex
	audits      []handlerExportAuditRec
}

func (d *handlerExportDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		rec := handlerExportAuditRec{}
		if len(args) >= 12 {
			if r, ok := args[11].(string); ok {
				rec.result = r
			}
		}
		if len(args) >= 11 {
			if raw, ok := args[10].([]byte); ok {
				var p map[string]any
				if json.Unmarshal(raw, &p) == nil {
					if ph, ok := p["phase"].(string); ok {
						rec.phase = ph
					}
				}
			}
		}
		d.mu.Lock()
		d.audits = append(d.audits, rec)
		d.mu.Unlock()
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (d *handlerExportDB) auditSnapshot() []handlerExportAuditRec {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.audits)
}

func (d *handlerExportDB) resetAudits() {
	d.mu.Lock()
	d.audits = nil
	d.mu.Unlock()
}

type handlerEmptyRows struct {
	pgx.Rows
}

func (handlerEmptyRows) Close()                                       {}
func (handlerEmptyRows) Err() error                                   { return nil }
func (handlerEmptyRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (handlerEmptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (handlerEmptyRows) Next() bool                                   { return false }
func (handlerEmptyRows) Scan(...any) error                            { return nil }
func (handlerEmptyRows) Values() ([]any, error)                       { return nil, nil }
func (handlerEmptyRows) RawValues() [][]byte                          { return nil }
func (handlerEmptyRows) Conn() *pgx.Conn                              { return nil }

type handlerStructRows[T any] struct {
	handlerEmptyRows
	items []T
	idx   int
}

func (r *handlerStructRows[T]) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *handlerStructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx])
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type handlerStructRow[T any] struct {
	item T
}

func (r handlerStructRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.item)
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

func (d *handlerExportDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListAuditLogsPage "):
		beforeID := args[9].(pgtype.Text)
		limit := int(args[10].(int32))
		start := 0
		if beforeID.Valid {
			_, _ = fmt.Sscanf(beforeID.String, "aud_%07d", &start)
			start++
		}
		if start >= d.totalAudits {
			return handlerEmptyRows{}, nil
		}
		end := min(start+limit, d.totalAudits)
		out := make([]sqlc.AuditLog, 0, end-start)
		for i := start; i < end; i++ {
			out = append(out, sqlc.AuditLog{
				ID: fmt.Sprintf("aud_%07d", i), TenantID: pgtype.Text{String: "ten_1", Valid: true},
				ActorType: "user", ActorID: "usr_1", Action: "updateInstance", ResourceType: "instance", ResourceID: "ins_1",
				ParamsDigest: []byte(`{"payload":"0123456789abcdef0123456789abcdef"}`), Result: "success", CreatedAt: d.now,
			})
		}
		return &handlerStructRows[sqlc.AuditLog]{items: out, idx: -1}, nil
	default:
		return handlerEmptyRows{}, nil
	}
}

func (d *handlerExportDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "-- name: GetTenant ") {
		return handlerStructRow[sqlc.Tenant]{item: sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"}}
	}
	return handlerStructRow[sqlc.Tenant]{}
}

type handlerExportStore struct{ db sqlc.DBTX }

func (s *handlerExportStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *handlerExportStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerExportStore) WithTenant(_ context.Context, _, _ string, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerExportStore) WithPlatformScope(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerExportStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *handlerExportStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type failingFinalWriteResponseWriter struct {
	header      http.Header
	status      int
	buf         bytes.Buffer
	failOnEOCD  bool
	failOnFlush bool
	writeErr    error
	flushErr    error
}

func newFailingFinalWriteResponseWriter(failOnEOCD, failOnFlush bool) *failingFinalWriteResponseWriter {
	return &failingFinalWriteResponseWriter{
		header:      make(http.Header),
		failOnEOCD:  failOnEOCD,
		failOnFlush: failOnFlush,
		writeErr:    errors.New("simulated client broken pipe on central directory"),
		flushErr:    errors.New("simulated client broken pipe on final flush"),
	}
}

func (w *failingFinalWriteResponseWriter) Header() http.Header { return w.header }

func (w *failingFinalWriteResponseWriter) WriteHeader(code int) { w.status = code }

func (w *failingFinalWriteResponseWriter) Write(p []byte) (int, error) {
	if w.failOnEOCD && bytes.Contains(p, []byte("PK\x05\x06")) {
		return 0, w.writeErr
	}
	return w.buf.Write(p)
}

func (w *failingFinalWriteResponseWriter) FlushError() error {
	if w.failOnFlush {
		return w.flushErr
	}
	return nil
}

func TestExportTenantDataStreamingAndFinalWriteFailureAudit(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &handlerExportDB{totalAudits: 5000, now: pgtype.Timestamptz{Time: now, Valid: true}}
	svc := service.NewTenantExportService(&handlerExportStore{db: db}, audit.NewRecorder(clocktest.New(now)), clocktest.New(now))
	api := &API{TenantExport: svc}

	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "ten_1", Slug: "acme", Status: "active", Role: "tenant_admin"})

	badFrom := now
	badTo := now.Add(-time.Hour)
	if _, err := api.ExportTenantData(ctx, gen.ExportTenantDataRequestObject{
		Params: gen.ExportTenantDataParams{From: &badFrom, To: &badTo},
	}); err == nil {
		t.Fatal("expected pre-flight error for invalid date range")
	}

	resp, err := api.ExportTenantData(ctx, gen.ExportTenantDataRequestObject{})
	if err != nil {
		t.Fatalf("ExportTenantData: %v", err)
	}
	rec := httptest.NewRecorder()
	if err := resp.VisitExportTenantDataResponse(rec); err != nil {
		t.Fatalf("VisitExportTenantDataResponse: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("streaming export must omit Content-Length, got %q", got)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), `opengent-acme-20261225-120000.zip`) {
		t.Fatalf("unexpected Content-Disposition: %q", rec.Header().Get("Content-Disposition"))
	}
	if _, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len())); err != nil {
		t.Fatalf("invalid streamed zip: %v", err)
	}
	wantSuccess := []handlerExportAuditRec{
		{result: audit.ResultSuccess, phase: "started"},
		{result: audit.ResultSuccess, phase: "completed"},
	}
	if got := db.auditSnapshot(); !slices.Equal(got, wantSuccess) {
		t.Fatalf("audits = %+v, want %+v", got, wantSuccess)
	}

	db.resetAudits()
	db.totalAudits = 200
	respEOCD, err := api.ExportTenantData(ctx, gen.ExportTenantDataRequestObject{})
	if err != nil {
		t.Fatalf("ExportTenantData (eocd fail): %v", err)
	}
	eocdWriter := newFailingFinalWriteResponseWriter(true, false)
	if err := respEOCD.VisitExportTenantDataResponse(eocdWriter); !errors.Is(err, eocdWriter.writeErr) {
		t.Fatalf("expected EOCD write error %v, got %v", eocdWriter.writeErr, err)
	}
	wantFailed := []handlerExportAuditRec{
		{result: audit.ResultSuccess, phase: "started"},
		{result: audit.ResultFailure, phase: "failed"},
	}
	if got := db.auditSnapshot(); !slices.Equal(got, wantFailed) {
		t.Fatalf("EOCD failure audits = %+v, want %+v", got, wantFailed)
	}
	if bytes.Contains(eocdWriter.buf.Bytes(), []byte(`"error"`)) {
		t.Fatal("must not append JSON error payload to partial ZIP response")
	}

	db.resetAudits()
	respFlush, err := api.ExportTenantData(ctx, gen.ExportTenantDataRequestObject{})
	if err != nil {
		t.Fatalf("ExportTenantData (flush fail): %v", err)
	}
	flushWriter := newFailingFinalWriteResponseWriter(false, true)
	if err := respFlush.VisitExportTenantDataResponse(flushWriter); !errors.Is(err, flushWriter.flushErr) {
		t.Fatalf("expected final flush error %v, got %v", flushWriter.flushErr, err)
	}
	if got := db.auditSnapshot(); !slices.Equal(got, wantFailed) {
		t.Fatalf("final flush failure audits = %+v, want %+v", got, wantFailed)
	}
}
