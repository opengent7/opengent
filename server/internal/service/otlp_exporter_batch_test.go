package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

var errOTLPBatchQueued = errors.New("test: sqlc query queued into otlp exporter read batch")

type otlpCapturedQuery struct {
	sql  string
	args []any
}

type otlpCaptureDBTX struct {
	queries []otlpCapturedQuery
}

func (c *otlpCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, otlpCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errOTLPBatchQueued
}

func (c *otlpCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, otlpCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errOTLPBatchQueued
}

func (c *otlpCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, otlpCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return otlpCaptureRow{}
}

type otlpCaptureRow struct{}

func (otlpCaptureRow) Scan(_ ...any) error { return errOTLPBatchQueued }

type otlpErrorRow struct{ err error }

func (r otlpErrorRow) Scan(_ ...any) error { return r.err }

type otlpBytesRow struct {
	raw []byte
	err error
}

func (r otlpBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	p, ok := dest[0].(*[]byte)
	if !ok {
		return fmt.Errorf("bytes row: unexpected dest type %T", dest[0])
	}
	if r.raw == nil {
		*p = nil
	} else {
		*p = append([]byte(nil), r.raw...)
	}
	return nil
}

type otlpReplayDBTX struct {
	db       *otlpBatchFakeDB
	captured []otlpCapturedQuery
	used     int
}

func (r *otlpReplayDBTX) nextCaptured() (otlpCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return otlpCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *otlpReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *otlpReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *otlpReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return otlpErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type otlpCountingDBTX struct {
	db     *otlpBatchFakeDB
	onCall func()
}

func (c *otlpCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *otlpCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *otlpCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type otlpSingleExporterRows struct {
	rows    []sqlc.TenantOtlpExporter
	idx     int
	rowsErr error
	scanErr error
}

func (*otlpSingleExporterRows) Close()                                       {}
func (r *otlpSingleExporterRows) Err() error                                 { return r.rowsErr }
func (*otlpSingleExporterRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*otlpSingleExporterRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*otlpSingleExporterRows) RawValues() [][]byte                          { return nil }
func (*otlpSingleExporterRows) Conn() *pgx.Conn                              { return nil }
func (*otlpSingleExporterRows) TypeMap() *pgtype.Map                         { return nil }
func (*otlpSingleExporterRows) Values() ([]any, error)                       { return nil, nil }
func (r *otlpSingleExporterRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *otlpSingleExporterRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 14 {
		return fmt.Errorf("single exporter row: got %d scan dests, want 14", len(dest))
	}
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Name
	*dest[3].(*string) = row.Endpoint
	*dest[4].(*string) = row.Protocol
	*dest[5].(*bool) = row.Enabled
	*dest[6].(*[]byte) = append([]byte(nil), row.HeadersEnc...)
	*dest[7].(*[]byte) = append([]byte(nil), row.HeadersMeta...)
	*dest[8].(*bool) = row.ExportTraces
	*dest[9].(*bool) = row.ExportMetrics
	*dest[10].(*bool) = row.IncludeBodies
	*dest[11].(*string) = row.CreatedBy
	*dest[12].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type otlpBatchExporterRows struct {
	rows    []sqlc.ListEnabledTenantOTLPExportersByTenantsRow
	idx     int
	rowsErr error
	scanErr error
}

func (*otlpBatchExporterRows) Close()                                       {}
func (r *otlpBatchExporterRows) Err() error                                 { return r.rowsErr }
func (*otlpBatchExporterRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*otlpBatchExporterRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*otlpBatchExporterRows) RawValues() [][]byte                          { return nil }
func (*otlpBatchExporterRows) Conn() *pgx.Conn                              { return nil }
func (*otlpBatchExporterRows) TypeMap() *pgtype.Map                         { return nil }
func (*otlpBatchExporterRows) Values() ([]any, error)                       { return nil, nil }
func (r *otlpBatchExporterRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *otlpBatchExporterRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 8 {
		return fmt.Errorf("batch exporter row: got %d scan dests, want 8", len(dest))
	}
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Endpoint
	*dest[3].(*[]byte) = append([]byte(nil), row.HeadersEnc...)
	*dest[4].(*bool) = row.ExportTraces
	*dest[5].(*bool) = row.ExportMetrics
	*dest[6].(*bool) = row.IncludeBodies
	if row.TenantSecurityPolicy == nil {
		*dest[7].(*[]byte) = nil
	} else {
		*dest[7].(*[]byte) = append([]byte(nil), row.TenantSecurityPolicy...)
	}
	return nil
}

type otlpBatchFakeDB struct {
	mu sync.Mutex

	exporters               []sqlc.TenantOtlpExporter
	tenantPolicies          map[string][]byte
	platformSettings        []byte
	platformSettingsMissing bool

	listBatchErr  error
	listSingleErr error
	settingsErr   error
	policyErr     error
	rowsErr       error
	scanErr       error
	skipHistory   bool

	queries    atomic.Int64
	queryNames []string
	batchArgs  [][]string
}

func otlpExtractQueryName(sql string) string {
	const prefix = "-- name: "
	idx := strings.Index(sql, prefix)
	if idx < 0 {
		return "unknown"
	}
	rest := sql[idx+len(prefix):]
	if sp := strings.IndexAny(rest, " \n\r\t"); sp > 0 {
		return rest[:sp]
	}
	return rest
}

func (db *otlpBatchFakeDB) recordQuery(sql string, args []any) {
	db.queries.Add(1)
	if db.skipHistory {
		return
	}
	name := otlpExtractQueryName(sql)
	db.mu.Lock()
	db.queryNames = append(db.queryNames, name)
	if name == "ListEnabledTenantOTLPExportersByTenants" && len(args) > 0 {
		if tids, ok := args[0].([]string); ok {
			db.batchArgs = append(db.batchArgs, append([]string(nil), tids...))
		}
	}
	db.mu.Unlock()
}

func (db *otlpBatchFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in OTLP loader")
}

func (db *otlpBatchFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.recordQuery(query, args)

	switch {
	case strings.Contains(query, "-- name: ListEnabledTenantOTLPExportersByTenants :many"):
		if db.listBatchErr != nil {
			return nil, db.listBatchErr
		}
		reqIDs, _ := args[0].([]string)
		wanted := make(map[string]struct{}, len(reqIDs))
		for _, tid := range reqIDs {
			wanted[tid] = struct{}{}
		}
		var matched []sqlc.ListEnabledTenantOTLPExportersByTenantsRow
		for _, r := range db.exporters {
			if !r.Enabled {
				continue
			}
			if _, ok := wanted[r.TenantID]; !ok {
				continue
			}
			var secPol []byte
			if pol, exists := db.tenantPolicies[r.TenantID]; exists {
				secPol = pol
			}
			matched = append(matched, sqlc.ListEnabledTenantOTLPExportersByTenantsRow{
				ID:                   r.ID,
				TenantID:             r.TenantID,
				Endpoint:             r.Endpoint,
				HeadersEnc:           r.HeadersEnc,
				ExportTraces:         r.ExportTraces,
				ExportMetrics:        r.ExportMetrics,
				IncludeBodies:        r.IncludeBodies,
				TenantSecurityPolicy: secPol,
			})
		}
		slices.SortFunc(matched, func(a, b sqlc.ListEnabledTenantOTLPExportersByTenantsRow) int {
			if c := strings.Compare(a.TenantID, b.TenantID); c != 0 {
				return c
			}
			return strings.Compare(a.ID, b.ID)
		})
		return &otlpBatchExporterRows{rows: matched, rowsErr: db.rowsErr, scanErr: db.scanErr}, nil

	case strings.Contains(query, "-- name: ListEnabledTenantOTLPExporters :many"):
		if db.listSingleErr != nil {
			return nil, db.listSingleErr
		}
		tid, _ := args[0].(string)
		var matched []sqlc.TenantOtlpExporter
		for _, r := range db.exporters {
			if r.TenantID == tid && r.Enabled {
				matched = append(matched, r)
			}
		}
		slices.SortFunc(matched, func(a, b sqlc.TenantOtlpExporter) int {
			return strings.Compare(a.ID, b.ID)
		})
		return &otlpSingleExporterRows{rows: matched, rowsErr: db.rowsErr, scanErr: db.scanErr}, nil

	default:
		return nil, fmt.Errorf("unexpected Query in OTLP loader: %s", otlpExtractQueryName(query))
	}
}

func (db *otlpBatchFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return otlpErrorRow{err: err}
	}
	db.recordQuery(query, args)

	switch {
	case strings.Contains(query, "-- name: GetModelGatewaySettings :one"):
		if db.settingsErr != nil {
			return otlpErrorRow{err: db.settingsErr}
		}
		if db.platformSettingsMissing {
			return otlpErrorRow{err: pgx.ErrNoRows}
		}
		return otlpBytesRow{raw: db.platformSettings}

	case strings.Contains(query, "-- name: GetTenantSecurityPolicy :one"):
		if db.policyErr != nil {
			return otlpErrorRow{err: db.policyErr}
		}
		tid, _ := args[0].(string)
		pol, ok := db.tenantPolicies[tid]
		if !ok {
			return otlpErrorRow{err: pgx.ErrNoRows}
		}
		return otlpBytesRow{raw: pol}

	default:
		return otlpErrorRow{err: fmt.Errorf("unexpected QueryRow in OTLP loader: %s", otlpExtractQueryName(query))}
	}
}

type otlpBatchBaseStore struct {
	db          *otlpBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *otlpBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *otlpBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *otlpBatchBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *otlpBatchBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&otlpCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *otlpBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type otlpFallbackStore struct {
	otlpBatchBaseStore
}

type otlpReadBatchStore struct {
	otlpBatchBaseStore
}

func (s *otlpReadBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &otlpCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errOTLPBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, totalQueued)
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &otlpReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type otlpStoreMode struct {
	name string
	make func(db *otlpBatchFakeDB) (Store, *otlpBatchBaseStore)
}

func otlpStoreModes() []otlpStoreMode {
	return []otlpStoreMode{
		{
			name: "WithScopeReadBatch",
			make: func(db *otlpBatchFakeDB) (Store, *otlpBatchBaseStore) {
				st := &otlpReadBatchStore{otlpBatchBaseStore: otlpBatchBaseStore{db: db}}
				return st, &st.otlpBatchBaseStore
			},
		},
		{
			name: "FallbackWithScope",
			make: func(db *otlpBatchFakeDB) (Store, *otlpBatchBaseStore) {
				st := &otlpFallbackStore{otlpBatchBaseStore: otlpBatchBaseStore{db: db}}
				return st, &st.otlpBatchBaseStore
			},
		},
	}
}

func otlpTestBoxTB(tb testing.TB) *secret.Box {
	tb.Helper()
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		tb.Fatalf("secret.New: %v", err)
	}
	return box
}

func sealOTLPHeadersTB(tb testing.TB, box *secret.Box, tenantID, exporterID string, headers map[string]string) []byte {
	tb.Helper()
	raw, err := json.Marshal(headers)
	if err != nil {
		tb.Fatalf("marshal headers: %v", err)
	}
	defer clear(raw)
	enc, err := box.Seal(raw, otlpExporterHeadersPurpose(tenantID, exporterID))
	if err != nil {
		tb.Fatalf("seal headers: %v", err)
	}
	return enc
}

// assertOTLPTargetsEqualRedacted compares slices of telemetry.Target without
// ever formatting decrypted header values/tokens into failure output.
func assertOTLPTargetsEqualRedacted(t *testing.T, label string, got, want []telemetry.Target) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: target count = %d, want %d", label, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID != w.ID ||
			g.Endpoint != w.Endpoint ||
			g.ServiceName != w.ServiceName ||
			g.ExportTraces != w.ExportTraces ||
			g.ExportMetrics != w.ExportMetrics ||
			g.IncludeBodies != w.IncludeBodies {
			t.Fatalf("%s[%d]: metadata mismatch: got={ID:%q Endpoint:%q Service:%q Traces:%v Metrics:%v Bodies:%v} want={ID:%q Endpoint:%q Service:%q Traces:%v Metrics:%v Bodies:%v}",
				label, i,
				g.ID, g.Endpoint, g.ServiceName, g.ExportTraces, g.ExportMetrics, g.IncludeBodies,
				w.ID, w.Endpoint, w.ServiceName, w.ExportTraces, w.ExportMetrics, w.IncludeBodies,
			)
		}
		if len(g.Headers) != len(w.Headers) {
			t.Fatalf("%s[%d] (%s): header count = %d, want %d", label, i, w.ID, len(g.Headers), len(w.Headers))
		}
		for k, wv := range w.Headers {
			gv, ok := g.Headers[k]
			if !ok {
				t.Fatalf("%s[%d] (%s): missing header key %q", label, i, w.ID, k)
			}
			if gv != wv {
				t.Fatalf("%s[%d] (%s): header %q value mismatch [REDACTED]", label, i, w.ID, k)
			}
		}
	}
}

func assertOTLPTargetMapEqualRedacted(t *testing.T, label string, got, want map[string][]telemetry.Target) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: tenant map len = %d, want %d", label, len(got), len(want))
	}
	for tid, wTargets := range want {
		gTargets, ok := got[tid]
		if !ok {
			t.Fatalf("%s: missing tenant key %q in result map", label, tid)
		}
		assertOTLPTargetsEqualRedacted(t, fmt.Sprintf("%s[%s]", label, tid), gTargets, wTargets)
	}
}

func TestLoadTenantsOTLPTargetsBatch20TenantsAndParity(t *testing.T) {
	t.Parallel()
	box := otlpTestBoxTB(t)

	tenantIDs := make([]string, 20)
	for i := range 20 {
		tenantIDs[i] = fmt.Sprintf("tnt_%02d", i+1)
	}

	buildFixture := func() (*otlpBatchFakeDB, map[string][]telemetry.Target) {
		db := &otlpBatchFakeDB{
			platformSettings: []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicies:   map[string][]byte{},
		}
		want := make(map[string][]telemetry.Target, len(tenantIDs))
		for _, tid := range tenantIDs {
			want[tid] = nil
		}

		// Tenants 01..12: enabled exporters (multiple per tenant inserted out-of-order to verify ORDER BY e.tenant_id, e.id).
		// Mix of tenant body-capture policy enabled/disabled/missing/corrupt.
		for i := range 12 {
			tid := tenantIDs[i]
			tenantAllowsBodies := false
			switch {
			case i < 6:
				db.tenantPolicies[tid] = []byte(`{"model_gateway_body_capture":true}`)
				tenantAllowsBodies = true
			case i < 9:
				db.tenantPolicies[tid] = []byte(`{"model_gateway_body_capture":false}`)
			case i == 9:
				// Missing tenant row (LEFT JOIN NULL security_policy).
			case i == 10:
				db.tenantPolicies[tid] = []byte(`{corrupt-json`)
			default:
				db.tenantPolicies[tid] = []byte(`{}`)
			}

			expB := fmt.Sprintf("exp_%02d_b", i+1)
			expA := fmt.Sprintf("exp_%02d_a", i+1)
			expDisabled := fmt.Sprintf("exp_%02d_disabled", i+1)
			hdrA := map[string]string{"Authorization": fmt.Sprintf("Bearer tok-a-%02d", i+1), "X-Tenant": tid}
			hdrB := map[string]string{"X-Api-Key": fmt.Sprintf("key-b-%02d", i+1)}

			// Insert B before A so fake DB sorting exercises ORDER BY e.tenant_id, e.id.
			db.exporters = append(db.exporters,
				sqlc.TenantOtlpExporter{
					ID:            expB,
					TenantID:      tid,
					Endpoint:      fmt.Sprintf("https://otlp-b.%s.example.com", tid),
					Enabled:       true,
					HeadersEnc:    sealOTLPHeadersTB(t, box, tid, expB, hdrB),
					ExportTraces:  true,
					ExportMetrics: false,
					IncludeBodies: false,
				},
				sqlc.TenantOtlpExporter{
					ID:            expA,
					TenantID:      tid,
					Endpoint:      fmt.Sprintf("https://otlp-a.%s.example.com", tid),
					Enabled:       true,
					HeadersEnc:    sealOTLPHeadersTB(t, box, tid, expA, hdrA),
					ExportTraces:  true,
					ExportMetrics: true,
					IncludeBodies: true,
				},
				sqlc.TenantOtlpExporter{
					ID:            expDisabled,
					TenantID:      tid,
					Endpoint:      fmt.Sprintf("https://disabled.%s.example.com", tid),
					Enabled:       false,
					ExportTraces:  true,
					ExportMetrics: true,
					IncludeBodies: true,
				},
			)
			want[tid] = []telemetry.Target{
				{
					ID:            expA,
					Endpoint:      fmt.Sprintf("https://otlp-a.%s.example.com", tid),
					ServiceName:   "opengent-gateway",
					Headers:       hdrA,
					ExportTraces:  true,
					ExportMetrics: true,
					IncludeBodies: tenantAllowsBodies,
				},
				{
					ID:            expB,
					Endpoint:      fmt.Sprintf("https://otlp-b.%s.example.com", tid),
					ServiceName:   "opengent-gateway",
					Headers:       hdrB,
					ExportTraces:  true,
					ExportMetrics: false,
					IncludeBodies: false,
				},
			}
		}

		// Tenant 13: 1 valid exporter + 1 wrong-AAD exporter (different tenant/exporter ID) + 1 corrupt ciphertext.
		tid13 := tenantIDs[12]
		db.tenantPolicies[tid13] = []byte(`{"model_gateway_body_capture":true}`)
		hdr13Good := map[string]string{"X-Good": "ok-13"}
		db.exporters = append(db.exporters,
			sqlc.TenantOtlpExporter{
				ID:            "exp_13_bad_aad",
				TenantID:      tid13,
				Endpoint:      "https://bad-aad.example.com",
				Enabled:       true,
				HeadersEnc:    sealOTLPHeadersTB(t, box, tenantIDs[0], "exp_13_bad_aad", map[string]string{"Authorization": "wrong-tenant-aad"}),
				ExportTraces:  true,
				ExportMetrics: true,
			},
			sqlc.TenantOtlpExporter{
				ID:            "exp_13_bad_cipher",
				TenantID:      tid13,
				Endpoint:      "https://bad-cipher.example.com",
				Enabled:       true,
				HeadersEnc:    []byte("not-a-valid-sealed-ciphertext"),
				ExportTraces:  true,
				ExportMetrics: true,
			},
			sqlc.TenantOtlpExporter{
				ID:            "exp_13_good",
				TenantID:      tid13,
				Endpoint:      "https://good-13.example.com",
				Enabled:       true,
				HeadersEnc:    sealOTLPHeadersTB(t, box, tid13, "exp_13_good", hdr13Good),
				ExportTraces:  true,
				ExportMetrics: true,
				IncludeBodies: true,
			},
		)
		want[tid13] = []telemetry.Target{{
			ID:            "exp_13_good",
			Endpoint:      "https://good-13.example.com",
			ServiceName:   "opengent-gateway",
			Headers:       hdr13Good,
			ExportTraces:  true,
			ExportMetrics: true,
			IncludeBodies: true,
		}}

		// Tenant 14: single exporter with no headers (nil HeadersEnc).
		tid14 := tenantIDs[13]
		db.tenantPolicies[tid14] = []byte(`{"model_gateway_body_capture":true}`)
		db.exporters = append(db.exporters, sqlc.TenantOtlpExporter{
			ID:            "exp_14_nohdr",
			TenantID:      tid14,
			Endpoint:      "https://nohdr-14.example.com",
			Enabled:       true,
			ExportTraces:  false,
			ExportMetrics: true,
			IncludeBodies: true,
		})
		want[tid14] = []telemetry.Target{{
			ID:            "exp_14_nohdr",
			Endpoint:      "https://nohdr-14.example.com",
			ServiceName:   "opengent-gateway",
			Headers:       nil,
			ExportTraces:  false,
			ExportMetrics: true,
			IncludeBodies: true,
		}}

		// Tenant 15: only disabled exporter -> zero targets, key still present in result map.
		tid15 := tenantIDs[14]
		db.exporters = append(db.exporters, sqlc.TenantOtlpExporter{
			ID:       "exp_15_disabled",
			TenantID: tid15,
			Endpoint: "https://disabled-15.example.com",
			Enabled:  false,
		})

		// Tenants 16..20: zero exporters -> explicitly present in result map with nil slice.
		// Also add an unrequested tenant exporter to ensure filtering works.
		db.exporters = append(db.exporters, sqlc.TenantOtlpExporter{
			ID:           "exp_unrequested",
			TenantID:     "tnt_99_other",
			Endpoint:     "https://other.example.com",
			Enabled:      true,
			ExportTraces: true,
		})

		return db, want
	}

	// Include duplicates and empty/whitespace entries to verify normalization.
	inputIDs := make([]string, 0, len(tenantIDs)+4)
	inputIDs = append(inputIDs, "", "   ")
	inputIDs = append(inputIDs, tenantIDs...)
	inputIDs = append(inputIDs, tenantIDs[0], tenantIDs[19], "")

	var results []map[string][]telemetry.Target
	for _, mode := range otlpStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, want := buildFixture()
			st, base := mode.make(db)
			svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

			got, err := svc.LoadTenantsOTLPTargets(t.Context(), inputIDs)
			if err != nil {
				t.Fatalf("LoadTenantsOTLPTargets: %v", err)
			}
			assertOTLPTargetMapEqualRedacted(t, mode.name, got, want)

			if db.queries.Load() != 2 {
				t.Fatalf("queries = %d, want 2", db.queries.Load())
			}
			wantQueries := []string{"ListEnabledTenantOTLPExportersByTenants", "GetModelGatewaySettings"}
			if !slices.Equal(db.queryNames, wantQueries) {
				t.Fatalf("query names = %v, want %v", db.queryNames, wantQueries)
			}
			if len(db.batchArgs) != 1 || !slices.Equal(db.batchArgs[0], tenantIDs) {
				t.Fatalf("deduped tenantIDs arg = %v, want %v", db.batchArgs, tenantIDs)
			}

			wantScope := store.Scope{Platform: true, ReadOnly: true}
			if mode.name == "WithScopeReadBatch" {
				if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("calls: batch=%d withScope=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
				}
				if base.rtts.Load() != 1 {
					t.Fatalf("rtts = %d, want 1", base.rtts.Load())
				}
				if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
					t.Fatalf("batch scopes = %+v, want [%+v]", base.batchScopes, wantScope)
				}
			} else {
				if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
					t.Fatalf("calls: withScope=%d batch=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
				}
				if base.rtts.Load() != 4 {
					t.Fatalf("rtts = %d, want 4", base.rtts.Load())
				}
				if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
					t.Fatalf("withScope scopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
				}
			}

			// Verify parity against single-tenant LoadTenantOTLPTargets for every tenant.
			for _, tid := range tenantIDs {
				singleGot, serr := svc.LoadTenantOTLPTargets(t.Context(), tid)
				if serr != nil {
					t.Fatalf("LoadTenantOTLPTargets(%s): %v", tid, serr)
				}
				assertOTLPTargetsEqualRedacted(t, "single-vs-batch/"+tid, singleGot, got[tid])
			}

			results = append(results, got)
		})
	}
	if len(results) == 2 {
		assertOTLPTargetMapEqualRedacted(t, "batch-vs-fallback", results[0], results[1])
	}
}

func TestLoadTenantsOTLPTargetsEmptyInputZeroDBCalls(t *testing.T) {
	t.Parallel()
	box := otlpTestBoxTB(t)

	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{name: "nil", ids: nil},
		{name: "empty", ids: []string{}},
		{name: "blank_only", ids: []string{"", "   ", "\t"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, mode := range otlpStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &otlpBatchFakeDB{}
					st, base := mode.make(db)
					svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

					got, err := svc.LoadTenantsOTLPTargets(t.Context(), tc.ids)
					if err != nil {
						t.Fatalf("LoadTenantsOTLPTargets: %v", err)
					}
					if got == nil {
						t.Fatalf("expected non-nil empty map, got nil")
					}
					if len(got) != 0 {
						t.Fatalf("expected empty map, got len=%d", len(got))
					}
					if db.queries.Load() != 0 {
						t.Fatalf("queries = %d, want 0", db.queries.Load())
					}
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || base.rtts.Load() != 0 {
						t.Fatalf("expected 0 store calls and 0 RTTs, got batch=%d withScope=%d rtts=%d",
							base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load())
					}
				})
			}
		})
	}
}

func TestLoadTenantsOTLPTargetsD129TruthTable(t *testing.T) {
	t.Parallel()
	box := otlpTestBoxTB(t)
	const tenantID = "tnt_d129"
	const exporterID = "exp_d129"

	cases := []struct {
		name            string
		platSettings    []byte
		platMissing     bool
		tenantPolicy    []byte
		tenantMissing   bool
		exporterInclude bool
		wantBodies      bool
	}{
		{
			name:            "platform_missing_err_no_rows",
			platMissing:     true,
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "platform_corrupt_json",
			platSettings:    []byte(`{invalid`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "platform_otlp_body_export_off",
			platSettings:    []byte(`{"allow_otlp_body_export":false,"allow_body_capture":true}`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "platform_body_capture_off",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":false}`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "tenant_policy_missing_null",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantMissing:   true,
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "tenant_policy_corrupt_json",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicy:    []byte(`{corrupt`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "tenant_body_capture_false",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":false}`),
			exporterInclude: true,
			wantBodies:      false,
		},
		{
			name:            "exporter_include_bodies_false",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: false,
			wantBodies:      false,
		},
		{
			name:            "all_gates_enabled",
			platSettings:    []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicy:    []byte(`{"model_gateway_body_capture":true}`),
			exporterInclude: true,
			wantBodies:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var batchResults []bool
			var singleResults []bool

			for _, mode := range otlpStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &otlpBatchFakeDB{
						platformSettings:        tc.platSettings,
						platformSettingsMissing: tc.platMissing,
						tenantPolicies:          map[string][]byte{},
						exporters: []sqlc.TenantOtlpExporter{{
							ID:            exporterID,
							TenantID:      tenantID,
							Endpoint:      "https://otlp.example.com",
							Enabled:       true,
							ExportTraces:  true,
							ExportMetrics: true,
							IncludeBodies: tc.exporterInclude,
						}},
					}
					if !tc.tenantMissing {
						db.tenantPolicies[tenantID] = tc.tenantPolicy
					}
					st, _ := mode.make(db)
					svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

					batchMap, err := svc.LoadTenantsOTLPTargets(t.Context(), []string{tenantID})
					if err != nil {
						t.Fatalf("LoadTenantsOTLPTargets: %v", err)
					}
					batchTargets := batchMap[tenantID]
					if len(batchTargets) != 1 {
						t.Fatalf("batch targets len = %d, want 1 (exporter must be preserved)", len(batchTargets))
					}
					if batchTargets[0].IncludeBodies != tc.wantBodies {
						t.Fatalf("batch IncludeBodies = %v, want %v", batchTargets[0].IncludeBodies, tc.wantBodies)
					}
					batchResults = append(batchResults, batchTargets[0].IncludeBodies)

					singleTargets, err := svc.LoadTenantOTLPTargets(t.Context(), tenantID)
					if err != nil {
						t.Fatalf("LoadTenantOTLPTargets: %v", err)
					}
					if len(singleTargets) != 1 {
						t.Fatalf("single targets len = %d, want 1 (exporter must be preserved)", len(singleTargets))
					}
					if singleTargets[0].IncludeBodies != tc.wantBodies {
						t.Fatalf("single IncludeBodies = %v, want %v", singleTargets[0].IncludeBodies, tc.wantBodies)
					}
					singleResults = append(singleResults, singleTargets[0].IncludeBodies)
				})
			}

			if len(batchResults) == 2 && batchResults[0] != batchResults[1] {
				t.Fatalf("batch mode mismatch: %v vs %v", batchResults[0], batchResults[1])
			}
			if len(singleResults) == 2 && singleResults[0] != singleResults[1] {
				t.Fatalf("single mode mismatch: %v vs %v", singleResults[0], singleResults[1])
			}
		})
	}
}

func TestLoadTenantsOTLPTargetsFailClosedErrors(t *testing.T) {
	t.Parallel()
	box := otlpTestBoxTB(t)

	listErr := errors.New("otlp batch query failed")
	settingsErr := errors.New("platform settings query failed")
	rowsErr := errors.New("otlp rows stream failed")
	scanErr := errors.New("otlp row scan failed")

	errCases := []struct {
		name    string
		makeDB  func() *otlpBatchFakeDB
		wantErr error
	}{
		{
			name:    "list_query_error",
			makeDB:  func() *otlpBatchFakeDB { return &otlpBatchFakeDB{listBatchErr: listErr} },
			wantErr: listErr,
		},
		{
			name:    "settings_query_error",
			makeDB:  func() *otlpBatchFakeDB { return &otlpBatchFakeDB{settingsErr: settingsErr} },
			wantErr: settingsErr,
		},
		{
			name: "rows_err",
			makeDB: func() *otlpBatchFakeDB {
				return &otlpBatchFakeDB{
					exporters: []sqlc.TenantOtlpExporter{{ID: "exp_1", TenantID: "tnt_1", Enabled: true}},
					rowsErr:   rowsErr,
				}
			},
			wantErr: rowsErr,
		},
		{
			name: "scan_err",
			makeDB: func() *otlpBatchFakeDB {
				return &otlpBatchFakeDB{
					exporters: []sqlc.TenantOtlpExporter{{ID: "exp_1", TenantID: "tnt_1", Enabled: true}},
					scanErr:   scanErr,
				}
			},
			wantErr: scanErr,
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range otlpStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, _ := mode.make(db)
					svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

					got, err := svc.LoadTenantsOTLPTargets(t.Context(), []string{"tnt_1"})
					if err == nil {
						t.Fatalf("expected error, got map len=%d", len(got))
					}
					if got != nil {
						t.Fatalf("expected nil map on error, got len=%d", len(got))
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errOTLPBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error string mismatch: %q vs %q", errMsgs[0], errMsgs[1])
			}
		})
	}
}

func TestLoadTenantOTLPTargetsSingleTenantDualMode(t *testing.T) {
	t.Parallel()
	box := otlpTestBoxTB(t)
	const tenantID = "tnt_single"

	t.Run("happy_path_scope_and_rtts", func(t *testing.T) {
		t.Parallel()
		hdr1 := map[string]string{"Authorization": "Bearer single-1"}
		hdr2 := map[string]string{"X-Header": "single-2"}
		want := []telemetry.Target{
			{
				ID:            "exp_a",
				Endpoint:      "https://a.example.com",
				ServiceName:   "opengent-gateway",
				Headers:       hdr1,
				ExportTraces:  true,
				ExportMetrics: true,
				IncludeBodies: true,
			},
			{
				ID:            "exp_c",
				Endpoint:      "https://c.example.com",
				ServiceName:   "opengent-gateway",
				Headers:       hdr2,
				ExportTraces:  true,
				ExportMetrics: false,
				IncludeBodies: false,
			},
		}

		var results [][]telemetry.Target
		for _, mode := range otlpStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpBatchFakeDB{
					platformSettings: []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
					tenantPolicies:   map[string][]byte{tenantID: []byte(`{"model_gateway_body_capture":true}`)},
					exporters: []sqlc.TenantOtlpExporter{
						{
							ID:            "exp_c",
							TenantID:      tenantID,
							Endpoint:      "https://c.example.com",
							Enabled:       true,
							HeadersEnc:    sealOTLPHeadersTB(t, box, tenantID, "exp_c", hdr2),
							ExportTraces:  true,
							ExportMetrics: false,
							IncludeBodies: false,
						},
						{
							ID:           "exp_b_bad",
							TenantID:     tenantID,
							Endpoint:     "https://bad.example.com",
							Enabled:      true,
							HeadersEnc:   []byte("corrupt-ciphertext"),
							ExportTraces: true,
						},
						{
							ID:            "exp_a",
							TenantID:      tenantID,
							Endpoint:      "https://a.example.com",
							Enabled:       true,
							HeadersEnc:    sealOTLPHeadersTB(t, box, tenantID, "exp_a", hdr1),
							ExportTraces:  true,
							ExportMetrics: true,
							IncludeBodies: true,
						},
					},
				}
				st, base := mode.make(db)
				svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

				got, err := svc.LoadTenantOTLPTargets(t.Context(), tenantID)
				if err != nil {
					t.Fatalf("LoadTenantOTLPTargets: %v", err)
				}
				assertOTLPTargetsEqualRedacted(t, mode.name, got, want)

				wantScope := store.Scope{TenantID: tenantID, ReadOnly: true}
				if mode.name == "WithScopeReadBatch" {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("calls: batch=%d withScope=%d, want 1/0", base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if base.rtts.Load() != 1 {
						t.Fatalf("rtts = %d, want 1", base.rtts.Load())
					}
					if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
						t.Fatalf("batch scopes = %+v, want [%+v] (must stay tenant-only, never Platform)", base.batchScopes, wantScope)
					}
				} else {
					if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
						t.Fatalf("calls: withScope=%d batch=%d, want 1/0", base.withScopeCalls.Load(), base.batchCalls.Load())
					}
					if base.rtts.Load() != 5 {
						t.Fatalf("rtts = %d, want 5", base.rtts.Load())
					}
					if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
						t.Fatalf("withScope scopes = %+v, want [%+v] (must stay tenant-only, never Platform)", base.withScopeScopes, wantScope)
					}
				}
				results = append(results, got)
			})
		}
		if len(results) == 2 {
			assertOTLPTargetsEqualRedacted(t, "single-batch-vs-fallback", results[0], results[1])
		}
	})

	t.Run("zero_exporters_returns_nil_without_decrypt", func(t *testing.T) {
		t.Parallel()
		for _, mode := range otlpStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &otlpBatchFakeDB{
					platformSettingsMissing: true,
					tenantPolicies:          map[string][]byte{},
				}
				st, _ := mode.make(db)
				// nil box ensures decrypt is never touched when there are 0 rows.
				svc := NewOTLPExporterService(st, nil, nil, slog.New(slog.DiscardHandler))

				got, err := svc.LoadTenantOTLPTargets(t.Context(), tenantID)
				if err != nil {
					t.Fatalf("LoadTenantOTLPTargets: %v", err)
				}
				if got != nil {
					t.Fatalf("expected nil slice for 0 exporters, got len=%d", len(got))
				}
			})
		}
	})

	t.Run("real_sql_errors_fail_closed", func(t *testing.T) {
		t.Parallel()
		listErr := errors.New("single list failed")
		settingsErr := errors.New("single settings failed")
		policyErr := errors.New("single policy failed")

		for _, tc := range []struct {
			name    string
			db      func() *otlpBatchFakeDB
			wantErr error
		}{
			{
				name:    "list_err",
				db:      func() *otlpBatchFakeDB { return &otlpBatchFakeDB{listSingleErr: listErr} },
				wantErr: listErr,
			},
			{
				name:    "settings_err",
				db:      func() *otlpBatchFakeDB { return &otlpBatchFakeDB{settingsErr: settingsErr} },
				wantErr: settingsErr,
			},
			{
				name:    "policy_err",
				db:      func() *otlpBatchFakeDB { return &otlpBatchFakeDB{policyErr: policyErr} },
				wantErr: policyErr,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var errMsgs []string
				for _, mode := range otlpStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := tc.db()
						st, _ := mode.make(db)
						svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

						got, err := svc.LoadTenantOTLPTargets(t.Context(), tenantID)
						if err == nil {
							t.Fatalf("expected error, got %d targets", len(got))
						}
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
						}
						if errors.Is(err, errOTLPBatchQueued) {
							t.Fatalf("internal batch-queued sentinel leaked: %v", err)
						}
						errMsgs = append(errMsgs, err.Error())
					})
				}
				if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
					t.Fatalf("single error mismatch: %q vs %q", errMsgs[0], errMsgs[1])
				}
			})
		}
	})
}

// legacyLoadTenantOTLPTargets reproduces the exact pre-change write-mode WithScope
// implementation (3 RTTs for empty tenants, 5 RTTs for tenants with exporters)
// so benchmark comparisons keep strictly symmetric pre/post-processing.
func legacyLoadTenantOTLPTargets(ctx context.Context, svc *OTLPExporterService, tenantID string) ([]telemetry.Target, error) {
	var out []telemetry.Target
	err := svc.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rows, err := q.ListEnabledTenantOTLPExporters(ctx, tenantID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		plat, perr := modelGatewaySettings(ctx, q)
		pol, serr := loadSecurityPolicy(ctx, q, tenantID)
		allowBodies := perr == nil && serr == nil && plat.AllowOTLPBodyExport && plat.AllowBodyCapture && pol.ModelGatewayBodyCapture

		out = make([]telemetry.Target, 0, len(rows))
		for _, r := range rows {
			headers, ok := svc.decryptOTLPHeaders(ctx, tenantID, r.ID, r.HeadersEnc)
			if !ok {
				continue
			}
			out = append(out, telemetry.Target{
				ID:            r.ID,
				Endpoint:      r.Endpoint,
				ServiceName:   "opengent-gateway",
				Headers:       headers,
				ExportTraces:  r.ExportTraces,
				ExportMetrics: r.ExportMetrics,
				IncludeBodies: r.IncludeBodies && allowBodies,
			})
		}
		return nil
	})
	return out, err
}

func BenchmarkLoadOTLPTargets(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	box := otlpTestBoxTB(b)
	ctx := context.Background()

	tenantIDs := make([]string, 20)
	for i := range 20 {
		tenantIDs[i] = fmt.Sprintf("tnt_bench_%02d", i+1)
	}

	makeBenchDB := func() *otlpBatchFakeDB {
		db := &otlpBatchFakeDB{
			platformSettings: []byte(`{"allow_otlp_body_export":true,"allow_body_capture":true}`),
			tenantPolicies:   make(map[string][]byte, 20),
			skipHistory:      true,
		}
		// 16 tenants with 2 enabled exporters (legacy 5 RTTs each = 80 RTTs) + 4 tenants with 0 exporters (legacy 3 RTTs each = 12 RTTs) => 92 RTTs total.
		for i := range 16 {
			tid := tenantIDs[i]
			db.tenantPolicies[tid] = []byte(`{"model_gateway_body_capture":true}`)
			for j := range 2 {
				expID := fmt.Sprintf("exp_%02d_%d", i+1, j+1)
				hdr := map[string]string{"Authorization": fmt.Sprintf("Bearer bench-%02d-%d", i+1, j+1)}
				db.exporters = append(db.exporters, sqlc.TenantOtlpExporter{
					ID:            expID,
					TenantID:      tid,
					Endpoint:      fmt.Sprintf("https://otlp-%d.%s.example.com", j+1, tid),
					Enabled:       true,
					HeadersEnc:    sealOTLPHeadersTB(b, box, tid, expID, hdr),
					ExportTraces:  true,
					ExportMetrics: true,
					IncludeBodies: j == 0,
				})
			}
		}
		return db
	}

	b.Run("20Tenants/5msRTT", func(b *testing.B) {
		b.Run("Before_PerTenantWithScope_3Tto5TRTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &otlpFallbackStore{
				otlpBatchBaseStore: otlpBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

			b.ResetTimer()
			for range b.N {
				out := make(map[string][]telemetry.Target, len(tenantIDs))
				for _, tid := range tenantIDs {
					targets, err := legacyLoadTenantOTLPTargets(ctx, svc, tid)
					if err != nil {
						b.Fatalf("legacyLoadTenantOTLPTargets: %v", err)
					}
					out[tid] = targets
				}
				if len(out) != len(tenantIDs) {
					b.Fatalf("len(out) = %d, want %d", len(out), len(tenantIDs))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_BatchWithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeBenchDB()
			st := &otlpReadBatchStore{
				otlpBatchBaseStore: otlpBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

			b.ResetTimer()
			for range b.N {
				out, err := svc.LoadTenantsOTLPTargets(ctx, tenantIDs)
				if err != nil {
					b.Fatalf("LoadTenantsOTLPTargets: %v", err)
				}
				if len(out) != len(tenantIDs) {
					b.Fatalf("len(out) = %d, want %d", len(out), len(tenantIDs))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})

	b.Run("1Tenant/5msRTT", func(b *testing.B) {
		tid := tenantIDs[0]

		b.Run("Before_WithScope_5RTTs", func(b *testing.B) {
			db := makeBenchDB()
			st := &otlpFallbackStore{
				otlpBatchBaseStore: otlpBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

			b.ResetTimer()
			for range b.N {
				targets, err := legacyLoadTenantOTLPTargets(ctx, svc, tid)
				if err != nil {
					b.Fatalf("legacyLoadTenantOTLPTargets: %v", err)
				}
				if len(targets) != 2 {
					b.Fatalf("len(targets) = %d, want 2", len(targets))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := makeBenchDB()
			st := &otlpReadBatchStore{
				otlpBatchBaseStore: otlpBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
			}
			svc := NewOTLPExporterService(st, nil, box, slog.New(slog.DiscardHandler))

			b.ResetTimer()
			for range b.N {
				targets, err := svc.LoadTenantOTLPTargets(ctx, tid)
				if err != nil {
					b.Fatalf("LoadTenantOTLPTargets: %v", err)
				}
				if len(targets) != 2 {
					b.Fatalf("len(targets) = %d, want 2", len(targets))
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}
