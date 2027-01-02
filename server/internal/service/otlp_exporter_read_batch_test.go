package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type otlpReadErrorRow struct{ err error }

func (r otlpReadErrorRow) Scan(_ ...any) error { return r.err }

func scanOTLPExporterFullRow(row sqlc.TenantOtlpExporter, dest []any) error {
	if len(dest) != 14 {
		return fmt.Errorf("otlp exporter row: got %d scan dests, want 14", len(dest))
	}
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.Endpoint
	*dest[4].(*string) = row.Protocol
	*dest[5].(*bool) = row.Enabled
	if row.HeadersEnc != nil {
		*dest[6].(*[]byte) = append([]byte(nil), row.HeadersEnc...)
	} else {
		*dest[6].(*[]byte) = nil
	}
	if row.HeadersMeta != nil {
		*dest[7].(*[]byte) = append([]byte(nil), row.HeadersMeta...)
	} else {
		*dest[7].(*[]byte) = nil
	}
	*dest[8].(*bool) = row.ExportTraces
	*dest[9].(*bool) = row.ExportMetrics
	*dest[10].(*bool) = row.IncludeBodies
	*dest[11].(*string) = row.CreatedBy
	*dest[12].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type otlpExporterGetRow struct {
	row     sqlc.TenantOtlpExporter
	scanErr error
}

func (r otlpExporterGetRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanOTLPExporterFullRow(r.row, dest)
}

func scanOTLPExporterListRow(row sqlc.ListTenantOTLPExportersRow, dest []any) error {
	if len(dest) != 13 {
		return fmt.Errorf("otlp exporter list row: got %d scan dests, want 13", len(dest))
	}
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.Endpoint
	*dest[4].(*string) = row.Protocol
	*dest[5].(*bool) = row.Enabled
	if row.HeadersMeta != nil {
		*dest[6].(*[]byte) = append([]byte(nil), row.HeadersMeta...)
	} else {
		*dest[6].(*[]byte) = nil
	}
	*dest[7].(*bool) = row.ExportTraces
	*dest[8].(*bool) = row.ExportMetrics
	*dest[9].(*bool) = row.IncludeBodies
	*dest[10].(*string) = row.CreatedBy
	*dest[11].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[12].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type otlpExporterListRows struct {
	rows    []sqlc.ListTenantOTLPExportersRow
	idx     int
	rowsErr error
	scanErr error
}

func (*otlpExporterListRows) Close()                                       {}
func (r *otlpExporterListRows) Err() error                                 { return r.rowsErr }
func (*otlpExporterListRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*otlpExporterListRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*otlpExporterListRows) RawValues() [][]byte                          { return nil }
func (*otlpExporterListRows) Conn() *pgx.Conn                              { return nil }
func (*otlpExporterListRows) TypeMap() *pgtype.Map                         { return nil }
func (*otlpExporterListRows) Values() ([]any, error)                       { return nil, nil }
func (r *otlpExporterListRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *otlpExporterListRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanOTLPExporterListRow(r.rows[r.idx-1], dest)
}

type otlpReadFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	exporters []sqlc.TenantOtlpExporter

	listErr error
	getErr  error
	rowsErr error
	scanErr error

	queries     atomic.Int64
	listTenants []string
	getParams   []sqlc.GetTenantOTLPExporterParams
}

func (db *otlpReadFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in otlp read test")
}

func (db *otlpReadFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: ListTenantOTLPExporters :many") {
		if len(args) != 1 {
			return nil, fmt.Errorf("ListTenantOTLPExporters: got %d args, want 1", len(args))
		}
		tenantID := args[0].(string)
		if !db.skipHistory {
			db.mu.Lock()
			db.listTenants = append(db.listTenants, tenantID)
			db.mu.Unlock()
		}
		if db.listErr != nil {
			return nil, db.listErr
		}
		filtered := make([]sqlc.ListTenantOTLPExportersRow, 0, len(db.exporters))
		for _, ex := range db.exporters {
			if ex.TenantID == tenantID {
				filtered = append(filtered, sqlc.ListTenantOTLPExportersRow{
					ID:            ex.ID,
					TenantID:      ex.TenantID,
					Name:          ex.Name,
					Endpoint:      ex.Endpoint,
					Protocol:      ex.Protocol,
					Enabled:       ex.Enabled,
					HeadersMeta:   ex.HeadersMeta,
					ExportTraces:  ex.ExportTraces,
					ExportMetrics: ex.ExportMetrics,
					IncludeBodies: ex.IncludeBodies,
					CreatedBy:     ex.CreatedBy,
					CreatedAt:     ex.CreatedAt,
					UpdatedAt:     ex.UpdatedAt,
				})
			}
		}
		return &otlpExporterListRows{
			rows:    filtered,
			rowsErr: db.rowsErr,
			scanErr: db.scanErr,
		}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", query)
}

func (db *otlpReadFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return otlpReadErrorRow{err: err}
	}
	db.queries.Add(1)
	if strings.Contains(query, "-- name: GetTenantOTLPExporter :one") {
		if len(args) != 2 {
			return otlpReadErrorRow{err: fmt.Errorf("GetTenantOTLPExporter: got %d args, want 2", len(args))}
		}
		params := sqlc.GetTenantOTLPExporterParams{
			TenantID: args[0].(string),
			ID:       args[1].(string),
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.getParams = append(db.getParams, params)
			db.mu.Unlock()
		}
		if db.getErr != nil {
			return otlpReadErrorRow{err: db.getErr}
		}
		for _, ex := range db.exporters {
			if ex.TenantID == params.TenantID && ex.ID == params.ID {
				return otlpExporterGetRow{row: ex, scanErr: db.scanErr}
			}
		}
		return otlpReadErrorRow{err: pgx.ErrNoRows}
	}
	return otlpReadErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
}

type otlpAdminReadBaseStore struct {
	db          *otlpReadFakeDB
	skipHistory bool
	rttDelay    time.Duration

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	readOnlyTxs    atomic.Int64
	readWriteTxs   atomic.Int64
	rtts           atomic.Int64
}

func (s *otlpAdminReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *otlpAdminReadBaseStore) recordTxMode(scope store.Scope) {
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
		return
	}
	s.readWriteTxs.Add(1)
}

func (s *otlpAdminReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *otlpAdminReadBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *otlpAdminReadBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *otlpAdminReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	s.recordTxMode(scope)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type otlpAdminReadFallbackStore struct {
	otlpAdminReadBaseStore
}

type otlpAdminReadBatchStore struct {
	otlpAdminReadBaseStore
}

func (s *otlpAdminReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		s.batchCalls.Add(1)
		s.recordTxMode(scope)
		if !s.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCounts = append(s.batchStepCounts, len(captured))
			s.mu.Unlock()
		}
		s.addRTT(1)
		return nil
	}, steps...)
}

type otlpReadStoreMode struct {
	name      string
	usesBatch bool
	wantRTTs  int64
	make      func(db *otlpReadFakeDB) (Store, *otlpAdminReadBaseStore)
}

func otlpReadStoreModes() []otlpReadStoreMode {
	return []otlpReadStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			wantRTTs:  1,
			make: func(db *otlpReadFakeDB) (Store, *otlpAdminReadBaseStore) {
				st := &otlpAdminReadBatchStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db}}
				return st, &st.otlpAdminReadBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			wantRTTs:  3,
			make: func(db *otlpReadFakeDB) (Store, *otlpAdminReadBaseStore) {
				st := &otlpAdminReadFallbackStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db}}
				return st, &st.otlpAdminReadBaseStore
			},
		},
	}
}

func otlpReadCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID:   tenantID,
		Slug:       "acme",
		Status:     "active",
		Role:       role,
		SuperAdmin: superAdmin,
	})
}

func assertOTLPReadScope(t *testing.T, base *otlpAdminReadBaseStore, mode otlpReadStoreMode, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{TenantID: wantTenantID, UserID: wantUserID, ReadOnly: true}
	if base.readOnlyTxs.Load() != 1 || base.readWriteTxs.Load() != 0 {
		t.Fatalf("tx mode: ro=%d rw=%d, want 1/0", base.readOnlyTxs.Load(), base.readWriteTxs.Load())
	}
	if mode.usesBatch {
		if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
			t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
		}
		if len(base.batchScopes) != 1 {
			t.Fatalf("len(batchScopes)=%d, want 1", len(base.batchScopes))
		}
		if got := base.batchScopes[0]; got != wantScope {
			t.Fatalf("batch scope = %+v, want %+v", got, wantScope)
		}
		if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 1 {
			t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
		}
		return
	}
	if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
		t.Fatalf("withScopeCalls=%d batchCalls=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
	}
	if len(base.withScopeScopes) != 1 {
		t.Fatalf("len(withScopeScopes)=%d, want 1", len(base.withScopeScopes))
	}
	if got := base.withScopeScopes[0]; got != wantScope {
		t.Fatalf("withScope scope = %+v, want %+v", got, wantScope)
	}
}

func mustOTLPHeaderNamesJSON(tb testing.TB, names []string) []byte {
	tb.Helper()
	raw, err := json.Marshal(names)
	if err != nil {
		tb.Fatalf("marshal header names: %v", err)
	}
	return raw
}

func sampleOTLPExporters(tb testing.TB, tenantID string) []sqlc.TenantOtlpExporter {
	tb.Helper()
	loc := time.FixedZone("UTC+8", 8*3600)
	t1 := time.Date(2026, 12, 26, 18, 0, 0, 0, loc)
	t2 := time.Date(2026, 12, 26, 19, 30, 0, 0, loc)
	return []sqlc.TenantOtlpExporter{
		{
			ID:            "exp_primary_1",
			TenantID:      tenantID,
			Name:          "Primary Collector",
			Endpoint:      "https://otlp.example.com",
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       true,
			HeadersEnc:    []byte("opaque-ciphertext-never-exposed"),
			HeadersMeta:   mustOTLPHeaderNamesJSON(tb, []string{"Authorization", "X-Tenant-Env"}),
			ExportTraces:  true,
			ExportMetrics: true,
			IncludeBodies: true,
			CreatedBy:     "usr_creator_1",
			CreatedAt:     pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt:     pgtype.Timestamptz{Time: t2, Valid: true},
		},
		{
			ID:            "exp_metrics_2",
			TenantID:      tenantID,
			Name:          "Metrics Only",
			Endpoint:      "https://metrics.example.com",
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       false,
			HeadersEnc:    nil,
			HeadersMeta:   nil,
			ExportTraces:  false,
			ExportMetrics: true,
			IncludeBodies: false,
			CreatedBy:     "usr_creator_2",
			CreatedAt:     pgtype.Timestamptz{Time: t1.Add(-time.Hour), Valid: true},
			UpdatedAt:     pgtype.Timestamptz{Time: t1.Add(-30 * time.Minute), Valid: true},
		},
		{
			ID:            "exp_other_tenant",
			TenantID:      "tnt_other",
			Name:          "Other Tenant Exporter",
			Endpoint:      "https://other.example.com",
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       true,
			HeadersEnc:    []byte("other-tenant-secret"),
			HeadersMeta:   mustOTLPHeaderNamesJSON(tb, []string{"X-Other"}),
			ExportTraces:  true,
			ExportMetrics: false,
			IncludeBodies: false,
			CreatedBy:     "usr_other",
			CreatedAt:     pgtype.Timestamptz{Time: t1, Valid: true},
			UpdatedAt:     pgtype.Timestamptz{Time: t1, Valid: true},
		},
	}
}

func TestOTLPExporterServiceList_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_otlp_list"
		userID   = "usr_otlp_admin"
	)
	exporters := sampleOTLPExporters(t, tenantID)
	want := []TenantOTLPExporterView{
		{
			ID:            "exp_primary_1",
			Name:          "Primary Collector",
			Endpoint:      "https://otlp.example.com",
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       true,
			HeaderNames:   []string{"Authorization", "X-Tenant-Env"},
			ExportTraces:  true,
			ExportMetrics: true,
			IncludeBodies: true,
			CreatedBy:     "usr_creator_1",
			CreatedAt:     exporters[0].CreatedAt.Time.UTC(),
			UpdatedAt:     exporters[0].UpdatedAt.Time.UTC(),
		},
		{
			ID:            "exp_metrics_2",
			Name:          "Metrics Only",
			Endpoint:      "https://metrics.example.com",
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       false,
			HeaderNames:   []string{},
			ExportTraces:  false,
			ExportMetrics: true,
			IncludeBodies: false,
			CreatedBy:     "usr_creator_2",
			CreatedAt:     exporters[1].CreatedAt.Time.UTC(),
			UpdatedAt:     exporters[1].UpdatedAt.Time.UTC(),
		},
	}

	t.Run("populated", func(t *testing.T) {
		t.Parallel()
		var results [][]TenantOTLPExporterView
		for _, mode := range otlpReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpReadFakeDB{exporters: exporters}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, nil, nil)

				got, err := svc.List(otlpReadCtx(tenantID, userID, authz.TenantAdmin, false))
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				assertOTLPReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if !reflect.DeepEqual(db.listTenants, []string{tenantID}) {
					t.Fatalf("listTenants = %v, want [%s]", db.listTenants, tenantID)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("exporters = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("empty_non_nil_slice", func(t *testing.T) {
		t.Parallel()
		var results [][]TenantOTLPExporterView
		for _, mode := range otlpReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpReadFakeDB{exporters: nil}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, nil, nil)

				got, err := svc.List(otlpReadCtx(tenantID, userID, authz.TenantAdmin, false))
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				assertOTLPReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				if got == nil || len(got) != 0 {
					t.Fatalf("got = %#v, want non-nil empty slice", got)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback empty output mismatch: batch=%#v fallback=%#v", results[0], results[1])
		}
	})

	t.Run("super_admin_allowed", func(t *testing.T) {
		t.Parallel()
		const superUserID = "usr_super_admin"
		for _, mode := range otlpReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpReadFakeDB{exporters: exporters}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, nil, nil)

				got, err := svc.List(otlpReadCtx(tenantID, superUserID, "", true))
				if err != nil {
					t.Fatalf("List (super admin): %v", err)
				}
				assertOTLPReadScope(t, base, mode, tenantID, superUserID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("exporters = %+v, want %+v", got, want)
				}
			})
		}
	})
}

func TestOTLPExporterServiceGet_ReadBatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_otlp_get"
		userID   = "usr_otlp_admin"
	)
	exporters := sampleOTLPExporters(t, tenantID)
	want := TenantOTLPExporterView{
		ID:            "exp_primary_1",
		Name:          "Primary Collector",
		Endpoint:      "https://otlp.example.com",
		Protocol:      domain.OTLPProtocolHTTPJSON,
		Enabled:       true,
		HeaderNames:   []string{"Authorization", "X-Tenant-Env"},
		ExportTraces:  true,
		ExportMetrics: true,
		IncludeBodies: true,
		CreatedBy:     "usr_creator_1",
		CreatedAt:     exporters[0].CreatedAt.Time.UTC(),
		UpdatedAt:     exporters[0].UpdatedAt.Time.UTC(),
	}

	t.Run("hit", func(t *testing.T) {
		t.Parallel()
		var results []TenantOTLPExporterView
		for _, mode := range otlpReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpReadFakeDB{exporters: exporters}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, nil, nil)

				got, err := svc.Get(otlpReadCtx(tenantID, userID, authz.TenantAdmin, false), "exp_primary_1")
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				assertOTLPReadScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if db.queries.Load() != 1 {
					t.Fatalf("queries = %d, want 1", db.queries.Load())
				}
				wantParams := []sqlc.GetTenantOTLPExporterParams{{TenantID: tenantID, ID: "exp_primary_1"}}
				if !reflect.DeepEqual(db.getParams, wantParams) {
					t.Fatalf("getParams = %+v, want %+v", db.getParams, wantParams)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("exporter = %+v, want %+v", got, want)
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
			t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
		}
	})

	t.Run("super_admin_allowed", func(t *testing.T) {
		t.Parallel()
		const superUserID = "usr_super_admin"
		for _, mode := range otlpReadStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpReadFakeDB{exporters: exporters}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, nil, nil)

				got, err := svc.Get(otlpReadCtx(tenantID, superUserID, "", true), "exp_primary_1")
				if err != nil {
					t.Fatalf("Get (super admin): %v", err)
				}
				assertOTLPReadScope(t, base, mode, tenantID, superUserID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("exporter = %+v, want %+v", got, want)
				}
			})
		}
	})

	for _, tc := range []struct {
		name       string
		exporterID string
	}{
		{name: "not_found_missing_id", exporterID: "exp_missing"},
		{name: "not_found_other_tenant", exporterID: "exp_other_tenant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range otlpReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &otlpReadFakeDB{exporters: exporters}
					st, base := mode.make(db)
					svc := NewOTLPExporterService(st, nil, nil, nil)

					got, err := svc.Get(otlpReadCtx(tenantID, userID, authz.TenantAdmin, false), tc.exporterID)
					if err == nil {
						t.Fatalf("expected NotFound error, got exporter=%+v", got)
					}
					if !reflect.DeepEqual(got, TenantOTLPExporterView{}) {
						t.Fatalf("expected zero TenantOTLPExporterView on NotFound, got %+v", got)
					}
					if errs.From(err).Code != errs.CodeNotFound {
						t.Fatalf("error code = %q, want %q (err=%v)", errs.From(err).Code, errs.CodeNotFound, err)
					}
					if errors.Is(err, storetest.ErrBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), "get tenant otlp exporter: ") {
						t.Fatalf("error %q missing prefix %q", err.Error(), "get tenant otlp exporter: ")
					}
					assertOTLPReadScope(t, base, mode, tenantID, userID)
					if db.queries.Load() != 1 {
						t.Fatalf("queries = %d, want 1", db.queries.Load())
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback NotFound error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestOTLPExporterServiceReadBatch_AuthzBeforeDB(t *testing.T) {
	t.Parallel()

	authCases := []struct {
		name     string
		ctx      context.Context
		wantCode errs.Code
	}{
		{
			name: "missing_tenant_scope",
			ctx:  context.Background(),
		},
		{
			name:     "member_forbidden",
			ctx:      otlpReadCtx("tnt_authz", "usr_member", authz.Member, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "auditor_forbidden",
			ctx:      otlpReadCtx("tnt_authz", "usr_auditor", authz.Auditor, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "outsider_not_found",
			ctx:      otlpReadCtx("tnt_authz", "usr_outsider", "", false),
			wantCode: errs.CodeNotFound,
		},
	}

	methods := []struct {
		name string
		call func(svc *OTLPExporterService, ctx context.Context) error
	}{
		{
			name: "List",
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.List(ctx)
				if err == nil && got != nil {
					return nil
				}
				if got != nil {
					return fmt.Errorf("expected nil slice on authz failure, got %+v", got)
				}
				return err
			},
		},
		{
			name: "Get",
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.Get(ctx, "exp_primary_1")
				if err == nil {
					return nil
				}
				if !reflect.DeepEqual(got, TenantOTLPExporterView{}) {
					return fmt.Errorf("expected zero TenantOTLPExporterView on authz failure, got %+v", got)
				}
				return err
			},
		},
	}

	exporters := sampleOTLPExporters(t, "tnt_authz")

	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range authCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var errMsgs []string
					for _, mode := range otlpReadStoreModes() {
						t.Run(mode.name, func(t *testing.T) {
							db := &otlpReadFakeDB{exporters: exporters}
							st, base := mode.make(db)
							svc := NewOTLPExporterService(st, nil, nil, nil)

							err := method.call(svc, tc.ctx)
							if err == nil {
								t.Fatalf("expected authz error")
							}
							if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
								t.Fatalf("error code = %q, want %q (err=%v)", errs.From(err).Code, tc.wantCode, err)
							}
							if db.queries.Load() != 0 {
								t.Fatalf("expected 0 DB queries on authz failure, got %d", db.queries.Load())
							}
							if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
								t.Fatalf("expected 0 store calls/RTTs on authz failure, got batch=%d withScope=%d rtts=%d",
									base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
							}
							errMsgs = append(errMsgs, err.Error())
						})
					}
					if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
						t.Fatalf("batch vs fallback authz error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
					}
				})
			}
		})
	}
}

func TestOTLPExporterServiceReadBatch_ErrorPropagationAndContextCanceled(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_otlp_err"
		userID   = "usr_otlp_admin"
	)
	exporters := sampleOTLPExporters(t, tenantID)

	listErr := errors.New("list tenant otlp exporters db timeout")
	getErr := errors.New("get tenant otlp exporter db timeout")
	scanErr := errors.New("otlp row scan failed")
	rowsErr := errors.New("otlp rows stream interrupted")

	errCases := []struct {
		name       string
		wantPrefix string
		wantErr    error
		db         func() *otlpReadFakeDB
		call       func(svc *OTLPExporterService, ctx context.Context) error
	}{
		{
			name:       "List_query_error",
			wantPrefix: "list tenant otlp exporters: ",
			wantErr:    listErr,
			db:         func() *otlpReadFakeDB { return &otlpReadFakeDB{listErr: listErr} },
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.List(ctx)
				if got != nil {
					t.Errorf("expected nil exporters on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "List_scan_error",
			wantPrefix: "list tenant otlp exporters: ",
			wantErr:    scanErr,
			db:         func() *otlpReadFakeDB { return &otlpReadFakeDB{exporters: exporters, scanErr: scanErr} },
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.List(ctx)
				if got != nil {
					t.Errorf("expected nil exporters on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "List_rows_err",
			wantPrefix: "list tenant otlp exporters: ",
			wantErr:    rowsErr,
			db:         func() *otlpReadFakeDB { return &otlpReadFakeDB{exporters: exporters, rowsErr: rowsErr} },
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.List(ctx)
				if got != nil {
					t.Errorf("expected nil exporters on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "Get_query_error",
			wantPrefix: "get tenant otlp exporter: ",
			wantErr:    getErr,
			db:         func() *otlpReadFakeDB { return &otlpReadFakeDB{getErr: getErr} },
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.Get(ctx, "exp_primary_1")
				if !reflect.DeepEqual(got, TenantOTLPExporterView{}) {
					t.Errorf("expected zero exporter on error, got %+v", got)
				}
				return err
			},
		},
		{
			name:       "Get_scan_error",
			wantPrefix: "get tenant otlp exporter: ",
			wantErr:    scanErr,
			db:         func() *otlpReadFakeDB { return &otlpReadFakeDB{exporters: exporters, scanErr: scanErr} },
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				got, err := svc.Get(ctx, "exp_primary_1")
				if !reflect.DeepEqual(got, TenantOTLPExporterView{}) {
					t.Errorf("expected zero exporter on error, got %+v", got)
				}
				return err
			},
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range otlpReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewOTLPExporterService(st, nil, nil, nil)

					err := tc.call(svc, otlpReadCtx(tenantID, userID, authz.TenantAdmin, false))
					if err == nil {
						t.Fatalf("expected error")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errs.From(err).Code == errs.CodeNotFound {
						t.Fatalf("non-ErrNoRows error unexpectedly mapped to NotFound: %v", err)
					}
					if errors.Is(err, storetest.ErrBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), tc.wantPrefix) {
						t.Fatalf("error %q missing prefix %q", err.Error(), tc.wantPrefix)
					}
					assertOTLPReadScope(t, base, mode, tenantID, userID)
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error string mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}

	cancelMethods := []struct {
		name string
		call func(svc *OTLPExporterService, ctx context.Context) error
	}{
		{
			name: "List",
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				_, err := svc.List(ctx)
				return err
			},
		},
		{
			name: "Get",
			call: func(svc *OTLPExporterService, ctx context.Context) error {
				_, err := svc.Get(ctx, "exp_primary_1")
				return err
			},
		},
	}

	for _, method := range cancelMethods {
		t.Run("context_canceled/"+method.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range otlpReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &otlpReadFakeDB{exporters: exporters}
					st, base := mode.make(db)
					svc := NewOTLPExporterService(st, nil, nil, nil)

					ctx, cancel := context.WithCancel(otlpReadCtx(tenantID, userID, authz.TenantAdmin, false))
					cancel()

					err := method.call(svc, ctx)
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected context.Canceled, got %v", err)
					}
					if db.queries.Load() != 0 {
						t.Fatalf("expected 0 DB queries on canceled context, got %d", db.queries.Load())
					}
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("expected 0 store calls on canceled context, got batch=%d withScope=%d",
							base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback canceled error mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func runLegacyOTLPList(ctx context.Context, svc *OTLPExporterService) ([]TenantOTLPExporterView, error) {
	sc, _, err := svc.requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []TenantOTLPExporterView
	err = svc.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := q.ListTenantOTLPExporters(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		out = make([]TenantOTLPExporterView, 0, len(rows))
		for _, r := range rows {
			out = append(out, otlpExporterListView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tenant otlp exporters: %w", err)
	}
	return out, nil
}

func runLegacyOTLPGet(ctx context.Context, svc *OTLPExporterService, id string) (TenantOTLPExporterView, error) {
	sc, _, err := svc.requireAdmin(ctx)
	if err != nil {
		return TenantOTLPExporterView{}, err
	}
	var out TenantOTLPExporterView
	err = svc.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		r, err := q.GetTenantOTLPExporter(ctx, sqlc.GetTenantOTLPExporterParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "otlp exporter")
		}
		out = otlpExporterView(r)
		return nil
	})
	if err != nil {
		return TenantOTLPExporterView{}, fmt.Errorf("get tenant otlp exporter: %w", err)
	}
	return out, nil
}

func BenchmarkOTLPExporterServiceReadBatch(b *testing.B) {
	const (
		tenantID = "tnt_otlp_bench"
		userID   = "usr_otlp_admin"
	)
	exporters := sampleOTLPExporters(b, tenantID)
	ctx := otlpReadCtx(tenantID, userID, authz.TenantAdmin, false)

	for _, rttDelay := range []time.Duration{0, time.Millisecond} {
		suffix := "0ms"
		if rttDelay > 0 {
			suffix = "1ms"
		}

		b.Run("List/before-RW-WithScope-3rtt-"+suffix, func(b *testing.B) {
			db := &otlpReadFakeDB{exporters: exporters, skipHistory: true}
			st := &otlpAdminReadFallbackStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewOTLPExporterService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyOTLPList(ctx, svc); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
			b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("List/after-RO-WithScopeReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db := &otlpReadFakeDB{exporters: exporters, skipHistory: true}
			st := &otlpAdminReadBatchStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewOTLPExporterService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.List(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
			b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("Get/before-RW-WithScope-3rtt-"+suffix, func(b *testing.B) {
			db := &otlpReadFakeDB{exporters: exporters, skipHistory: true}
			st := &otlpAdminReadFallbackStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewOTLPExporterService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := runLegacyOTLPGet(ctx, svc, "exp_primary_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
			b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("Get/after-RO-WithScopeReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db := &otlpReadFakeDB{exporters: exporters, skipHistory: true}
			st := &otlpAdminReadBatchStore{otlpAdminReadBaseStore: otlpAdminReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewOTLPExporterService(st, nil, nil, nil)
			b.ResetTimer()
			for b.Loop() {
				if _, err := svc.Get(ctx, "exp_primary_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.readWriteTxs.Load())/float64(b.N), "rw_tx/op")
			b.ReportMetric(float64(st.readOnlyTxs.Load())/float64(b.N), "ro_tx/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	}
}
