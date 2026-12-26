package http

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type routerPR9Auth struct{}

func (routerPR9Auth) Authenticate(context.Context, string) (auth.Identity, error) {
	return auth.Identity{UserID: "usr_1"}, nil
}

type routerPR9TenantResolver struct{}

func (routerPR9TenantResolver) Resolve(context.Context, auth.Identity, string) (tenant.Scope, error) {
	return tenant.Scope{TenantID: "ten_1", Slug: "acme", Status: "active", Role: "tenant_admin"}, nil
}

type routerPR9EmptyRows struct {
	pgx.Rows
}

func (routerPR9EmptyRows) Close()                                       {}
func (routerPR9EmptyRows) Err() error                                   { return nil }
func (routerPR9EmptyRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (routerPR9EmptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (routerPR9EmptyRows) Next() bool                                   { return false }
func (routerPR9EmptyRows) Scan(...any) error                            { return nil }
func (routerPR9EmptyRows) Values() ([]any, error)                       { return nil, nil }
func (routerPR9EmptyRows) RawValues() [][]byte                          { return nil }
func (routerPR9EmptyRows) Conn() *pgx.Conn                              { return nil }

type routerPR9StructRows[T any] struct {
	routerPR9EmptyRows
	items []T
	idx   int
}

func (r *routerPR9StructRows[T]) Next() bool {
	r.idx++
	return r.idx < len(r.items)
}

func (r *routerPR9StructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx])
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type routerPR9StructRow[T any] struct {
	item T
}

func (r routerPR9StructRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.item)
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type routerPR9AuditRec struct {
	result string
	phase  string
}

type routerPR9ExportDB struct {
	now            pgtype.Timestamptz
	auditPageCall  atomic.Int64
	failSecondPage bool
	mu             sync.Mutex
	audits         []routerPR9AuditRec
}

func (d *routerPR9ExportDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		rec := routerPR9AuditRec{}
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

func (d *routerPR9ExportDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: ListAuditLogsPage "):
		page := d.auditPageCall.Add(1)
		if d.failSecondPage && page >= 2 {
			return nil, errors.New("simulated second-page database failure")
		}
		if !d.failSecondPage && page >= 2 {
			return routerPR9EmptyRows{}, nil
		}
		count := 1000
		if !d.failSecondPage {
			count = 200
		}
		rows := make([]sqlc.AuditLog, count)
		var rng uint64 = 0x9e3779b97f4a7c15
		for i := range rows {
			var b [128]byte
			for j := range b {
				rng ^= rng << 13
				rng ^= rng >> 7
				rng ^= rng << 17
				b[j] = "0123456789abcdef"[rng&15]
			}
			rows[i] = sqlc.AuditLog{
				ID: fmt.Sprintf("aud_%07d", i), TenantID: pgtype.Text{String: "ten_1", Valid: true},
				ActorType: "user", ActorID: "usr_1", Action: "updateInstance", ResourceType: "instance",
				ResourceID: "ins_1", ParamsDigest: append([]byte(`{"p":"`), append(b[:], []byte(`"}`)...)...),
				Result: "success", CreatedAt: d.now,
			}
		}
		return &routerPR9StructRows[sqlc.AuditLog]{items: rows, idx: -1}, nil
	default:
		return routerPR9EmptyRows{}, nil
	}
}

func (d *routerPR9ExportDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if strings.Contains(query, "-- name: GetTenant ") {
		return routerPR9StructRow[sqlc.Tenant]{item: sqlc.Tenant{ID: "ten_1", Slug: "acme", Name: "Acme"}}
	}
	return routerPR9StructRow[sqlc.Tenant]{}
}

type routerPR9Store struct{ db sqlc.DBTX }

func (s *routerPR9Store) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *routerPR9Store) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *routerPR9Store) WithTenant(_ context.Context, _, _ string, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *routerPR9Store) WithPlatformScope(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *routerPR9Store) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *routerPR9Store) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestExportTenantDataMidStreamDBErrorAbortsWithoutTrailingJSON(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &routerPR9ExportDB{now: pgtype.Timestamptz{Time: now, Valid: true}, failSecondPage: true}
	api := &handler.API{
		TenantExport: service.NewTenantExportService(&routerPR9Store{db: db}, audit.NewRecorder(clocktest.New(now)), clocktest.New(now)),
	}
	h, err := NewHandler(slog.New(slog.DiscardHandler), api, Options{
		Authenticator: routerPR9Auth{},
		Tenants:       routerPR9TenantResolver{},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+BaseURL+"/tenants/acme/export", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	body, readErr := io.ReadAll(resp.Body)
	if readErr == nil {
		t.Fatalf("expected HTTP/1.1 stream truncation error on mid-stream DB failure, got nil error with %d bytes", len(body))
	}
	if !bytes.HasPrefix(body, []byte("PK\x03\x04")) {
		t.Fatalf("expected partial ZIP stream to start with PK local header, got %q", body[:min(len(body), 32)])
	}
	for _, forbidden := range []string{`"error"`, `"INTERNAL"`, `"request failed"`} {
		if bytes.Contains(body, []byte(forbidden)) {
			t.Fatalf("streaming ZIP response must not append JSON error payload (%s) after headers written", forbidden)
		}
	}
	if _, zerr := zip.NewReader(bytes.NewReader(body), int64(len(body))); zerr == nil {
		t.Fatal("truncated ZIP stream must not parse as a valid archive")
	}

	db.mu.Lock()
	gotAudits := slices.Clone(db.audits)
	db.mu.Unlock()
	wantAudits := []routerPR9AuditRec{
		{result: audit.ResultSuccess, phase: "started"},
		{result: audit.ResultFailure, phase: "failed"},
	}
	if !slices.Equal(gotAudits, wantAudits) {
		t.Fatalf("audits = %+v, want %+v", gotAudits, wantAudits)
	}
}

type routerPR9FailEOCDResponseWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (w *routerPR9FailEOCDResponseWriter) Header() http.Header { return w.header }

func (w *routerPR9FailEOCDResponseWriter) WriteHeader(code int) { w.status = code }

func (w *routerPR9FailEOCDResponseWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("PK\x05\x06")) {
		return 0, errors.New("broken pipe on final EOCD write")
	}
	return w.buf.Write(p)
}

func TestExportTenantDataRouterFinalEOCDWriteFailureAbortsWithoutJSON(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	db := &routerPR9ExportDB{now: pgtype.Timestamptz{Time: now, Valid: true}, failSecondPage: false}
	api := &handler.API{
		TenantExport: service.NewTenantExportService(&routerPR9Store{db: db}, audit.NewRecorder(clocktest.New(now)), clocktest.New(now)),
	}
	h, err := NewHandler(slog.New(slog.DiscardHandler), api, Options{
		Authenticator: routerPR9Auth{},
		Tenants:       routerPR9TenantResolver{},
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	for _, withServer := range []bool{true, false} {
		name := "direct_servehttp"
		if withServer {
			name = "http_server_context"
		}
		t.Run(name, func(t *testing.T) {
			db.mu.Lock()
			db.audits = nil
			db.mu.Unlock()
			ctx := t.Context()
			if withServer {
				ctx = context.WithValue(ctx, http.ServerContextKey, &http.Server{ReadHeaderTimeout: time.Second})
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, BaseURL+"/tenants/acme/export", nil)
			req.Header.Set("Authorization", "Bearer test-token")
			rw := &routerPR9FailEOCDResponseWriter{header: make(http.Header)}

			var panicked any
			func() {
				defer func() { panicked = recover() }()
				h.ServeHTTP(rw, req)
			}()
			if withServer {
				if panicked != http.ErrAbortHandler {
					t.Fatalf("expected panic(http.ErrAbortHandler) under net/http.Server, got %v", panicked)
				}
			} else if panicked != nil {
				t.Fatalf("unexpected panic without net/http.Server context: %v", panicked)
			}
			if rw.status != http.StatusOK {
				t.Fatalf("status = %d, want 200", rw.status)
			}
			if !bytes.HasPrefix(rw.buf.Bytes(), []byte("PK\x03\x04")) {
				t.Fatalf("expected partial ZIP bytes before EOCD failure, got %d bytes", rw.buf.Len())
			}
			for _, forbidden := range []string{`"error"`, `"INTERNAL"`, `"request failed"`} {
				if bytes.Contains(rw.buf.Bytes(), []byte(forbidden)) {
					t.Fatalf("must not append JSON (%s) after EOCD failure", forbidden)
				}
			}
			db.mu.Lock()
			gotAudits := slices.Clone(db.audits)
			db.mu.Unlock()
			wantAudits := []routerPR9AuditRec{
				{result: audit.ResultSuccess, phase: "started"},
				{result: audit.ResultFailure, phase: "failed"},
			}
			if !slices.Equal(gotAudits, wantAudits) {
				t.Fatalf("audits = %+v, want %+v", gotAudits, wantAudits)
			}
		})
	}
}
