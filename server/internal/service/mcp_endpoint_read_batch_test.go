package service

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errMCPEndpointBatchQueued = errors.New("test: sqlc query queued into mcp endpoint read batch")

type mcpEndpointCapturedQuery struct {
	sql  string
	args []any
}

type mcpEndpointCaptureDBTX struct {
	queries []mcpEndpointCapturedQuery
}

func (c *mcpEndpointCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, mcpEndpointCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errMCPEndpointBatchQueued
}

func (c *mcpEndpointCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, mcpEndpointCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errMCPEndpointBatchQueued
}

func (c *mcpEndpointCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, mcpEndpointCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return mcpEndpointCaptureRow{}
}

type mcpEndpointCaptureRow struct{}

func (mcpEndpointCaptureRow) Scan(_ ...any) error { return errMCPEndpointBatchQueued }

type mcpEndpointErrorRow struct{ err error }

func (r mcpEndpointErrorRow) Scan(_ ...any) error { return r.err }

type mcpEndpointBytesRow struct {
	val     []byte
	scanErr error
}

func (r mcpEndpointBytesRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 1 {
		return fmt.Errorf("bytes row: got %d scan dests, want 1", len(dest))
	}
	if r.val != nil {
		*dest[0].(*[]byte) = append([]byte(nil), r.val...)
	} else {
		*dest[0].(*[]byte) = nil
	}
	return nil
}

type mcpEndpointStringSliceRow struct {
	val     []string
	scanErr error
}

func (r mcpEndpointStringSliceRow) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 1 {
		return fmt.Errorf("string slice row: got %d scan dests, want 1", len(dest))
	}
	if r.val != nil {
		*dest[0].(*[]string) = slices.Clone(r.val)
	} else {
		*dest[0].(*[]string) = nil
	}
	return nil
}

type mcpEndpointReplayDBTX struct {
	db       *mcpEndpointFakeDB
	captured []mcpEndpointCapturedQuery
	used     int
}

func (r *mcpEndpointReplayDBTX) nextCaptured(sql string, args []any) (mcpEndpointCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return mcpEndpointCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return mcpEndpointCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return mcpEndpointCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *mcpEndpointReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *mcpEndpointReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *mcpEndpointReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return mcpEndpointErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type mcpEndpointCountingDBTX struct {
	db     *mcpEndpointFakeDB
	onCall func()
}

func (c *mcpEndpointCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *mcpEndpointCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *mcpEndpointCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type mcpEndpointFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	policies       map[string][]byte
	policyErr      error
	runtimeFeats   map[string][]string
	runtimeErr     error
	runtimeErrByID map[string]error

	queries        atomic.Int64
	policyCalls    atomic.Int64
	runtimeCalls   atomic.Int64
	policyTenants  []string
	runtimeIDCalls []string
}

func (db *mcpEndpointFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in mcp endpoint read test")
}

func (db *mcpEndpointFakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	return nil, errors.New("unexpected Query in mcp endpoint read test")
}

func (db *mcpEndpointFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return mcpEndpointErrorRow{err: err}
	}
	db.queries.Add(1)
	switch {
	case strings.Contains(query, "-- name: GetTenantSecurityPolicy :one"):
		db.policyCalls.Add(1)
		if len(args) != 1 {
			return mcpEndpointErrorRow{err: fmt.Errorf("GetTenantSecurityPolicy: got %d args, want 1", len(args))}
		}
		tenantID, ok := args[0].(string)
		if !ok {
			return mcpEndpointErrorRow{err: fmt.Errorf("GetTenantSecurityPolicy: arg 0 is %T, want string", args[0])}
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.policyTenants = append(db.policyTenants, tenantID)
			db.mu.Unlock()
		}
		if db.policyErr != nil {
			return mcpEndpointErrorRow{err: db.policyErr}
		}
		raw, exists := db.policies[tenantID]
		if !exists {
			return mcpEndpointErrorRow{err: pgx.ErrNoRows}
		}
		return mcpEndpointBytesRow{val: raw}

	case strings.Contains(query, "-- name: GetRuntimeVersionFeatures :one"):
		db.runtimeCalls.Add(1)
		if len(args) != 1 {
			return mcpEndpointErrorRow{err: fmt.Errorf("GetRuntimeVersionFeatures: got %d args, want 1", len(args))}
		}
		rtID, ok := args[0].(string)
		if !ok {
			return mcpEndpointErrorRow{err: fmt.Errorf("GetRuntimeVersionFeatures: arg 0 is %T, want string", args[0])}
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.runtimeIDCalls = append(db.runtimeIDCalls, rtID)
			db.mu.Unlock()
		}
		if err, exists := db.runtimeErrByID[rtID]; exists && err != nil {
			return mcpEndpointErrorRow{err: err}
		}
		if db.runtimeErr != nil {
			return mcpEndpointErrorRow{err: db.runtimeErr}
		}
		feats, exists := db.runtimeFeats[rtID]
		if !exists {
			return mcpEndpointErrorRow{err: pgx.ErrNoRows}
		}
		return mcpEndpointStringSliceRow{val: feats}

	default:
		return mcpEndpointErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type mcpEndpointBaseStore struct {
	db          *mcpEndpointFakeDB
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

func (s *mcpEndpointBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *mcpEndpointBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *mcpEndpointBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *mcpEndpointBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&mcpEndpointCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *mcpEndpointBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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

type mcpEndpointFallbackStore struct {
	mcpEndpointBaseStore
}

type mcpEndpointBatchStore struct {
	mcpEndpointBaseStore
}

func (s *mcpEndpointBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &mcpEndpointCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errMCPEndpointBatchQueued) {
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
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}
	s.addRTT(1)

	repDB := &mcpEndpointReplayDBTX{db: s.db, captured: capDB.queries}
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
	return nil
}

type mcpEndpointReadStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *mcpEndpointFakeDB) (Store, *mcpEndpointBaseStore)
}

func mcpEndpointReadStoreModes() []mcpEndpointReadStoreMode {
	return []mcpEndpointReadStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *mcpEndpointFakeDB) (Store, *mcpEndpointBaseStore) {
				st := &mcpEndpointBatchStore{mcpEndpointBaseStore: mcpEndpointBaseStore{db: db}}
				return st, &st.mcpEndpointBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *mcpEndpointFakeDB) (Store, *mcpEndpointBaseStore) {
				st := &mcpEndpointFallbackStore{mcpEndpointBaseStore: mcpEndpointBaseStore{db: db}}
				return st, &st.mcpEndpointBaseStore
			},
		},
	}
}

func newTestMCPAssertionSigner(tb testing.TB) *auth.AssertionSigner {
	tb.Helper()
	signer, err := auth.NewAssertionSigner(
		make([]byte, ed25519.SeedSize),
		"https://opengent.example",
		clocktest.New(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)),
	)
	if err != nil {
		tb.Fatalf("NewAssertionSigner: %v", err)
	}
	return signer
}

func assertMCPEndpointReadBatchScope(t *testing.T, base *mcpEndpointBaseStore, mode mcpEndpointReadStoreMode, wantTenantID string, expectCommitRTT bool) {
	t.Helper()
	wantScope := store.Scope{TenantID: wantTenantID, ReadOnly: true}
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
		if got := base.rtts.Load(); got != 1 {
			t.Fatalf("batch rtts = %d, want 1", got)
		}
		return
	}
	if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
		t.Fatalf("batchCalls=%d withScopeCalls=%d, want 0/1", base.batchCalls.Load(), base.withScopeCalls.Load())
	}
	if len(base.withScopeScopes) != 1 {
		t.Fatalf("len(withScopeScopes)=%d, want 1", len(base.withScopeScopes))
	}
	if got := base.withScopeScopes[0]; got != wantScope {
		t.Fatalf("withScope scope = %+v, want %+v", got, wantScope)
	}
	wantRTTs := int64(2)
	if expectCommitRTT {
		wantRTTs = 3
	}
	if got := base.rtts.Load(); got != wantRTTs {
		t.Fatalf("fallback rtts = %d, want %d", got, wantRTTs)
	}
}

func assertMCPEndpointSequentialScope(t *testing.T, base *mcpEndpointBaseStore, wantTenantID string) {
	t.Helper()
	wantScope := store.Scope{TenantID: wantTenantID, ReadOnly: true}
	if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 {
		t.Fatalf("sequential path must use WithScope only: batchCalls=%d withScopeCalls=%d, want 0/1",
			base.batchCalls.Load(), base.withScopeCalls.Load())
	}
	if len(base.withScopeScopes) != 1 {
		t.Fatalf("len(withScopeScopes)=%d, want 1", len(base.withScopeScopes))
	}
	if got := base.withScopeScopes[0]; got != wantScope {
		t.Fatalf("withScope scope = %+v, want %+v", got, wantScope)
	}
}

func TestMCPEndpointTenantAllowsMCP(t *testing.T) {
	t.Parallel()

	const tenantID = "tnt_mcp_policy"
	dbErr := errors.New("connection reset by peer")

	type modeResult struct {
		allowed bool
		errMsg  string
	}

	cases := []struct {
		name            string
		db              func() *mcpEndpointFakeDB
		canceled        bool
		wantAllowed     bool
		wantErr         error
		wantErrContains string
		expectCommitRTT bool
	}{
		{
			name: "allow_true",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
				}
			},
			wantAllowed:     true,
			expectCommitRTT: true,
		},
		{
			name: "allow_false",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":false}`)},
				}
			},
			wantAllowed:     false,
			expectCommitRTT: true,
		},
		{
			name: "empty_policy_defaults_false",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: nil},
				}
			},
			wantAllowed:     false,
			expectCommitRTT: true,
		},
		{
			name: "no_rows_returns_false_nil",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{},
				}
			},
			wantAllowed:     false,
			expectCommitRTT: true,
		},
		{
			name: "corrupt_json_returns_parse_error",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":`)},
				}
			},
			wantErrContains: "parse security policy:",
			expectCommitRTT: true,
		},
		{
			name: "db_error_wrapped",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policyErr: dbErr,
				}
			},
			wantErr:         dbErr,
			expectCommitRTT: false,
		},
		{
			name: "context_canceled",
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
				}
			},
			canceled: true,
			wantErr:  context.Canceled,
		},
	}

	wantPrefix := "mcp endpoint policy of " + tenantID + ": "

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []modeResult
			for _, mode := range mcpEndpointReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewMCPEndpointService(st, nil, nil)

					ctx := context.Background()
					if tc.canceled {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}

					got, err := svc.TenantAllowsMCP(ctx, tenantID)
					if tc.wantErr != nil || tc.wantErrContains != "" {
						if err == nil {
							t.Fatalf("expected error, got nil (allowed=%v)", got)
						}
						if got {
							t.Fatalf("expected allowed=false on error, got true")
						}
						if errors.Is(err, errMCPEndpointBatchQueued) {
							t.Fatalf("internal batch-queued sentinel leaked: %v", err)
						}
						if !strings.HasPrefix(err.Error(), wantPrefix) {
							t.Fatalf("error %q missing prefix %q", err.Error(), wantPrefix)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
						}
						if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
							t.Fatalf("error %q missing substring %q", err.Error(), tc.wantErrContains)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected error: %v", err)
						}
						if got != tc.wantAllowed {
							t.Fatalf("TenantAllowsMCP = %v, want %v", got, tc.wantAllowed)
						}
					}

					if tc.canceled {
						if db.queries.Load() != 0 {
							t.Fatalf("expected 0 DB queries on canceled ctx, got %d", db.queries.Load())
						}
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 0 store calls on canceled ctx, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					} else {
						assertMCPEndpointReadBatchScope(t, base, mode, tenantID, tc.expectCommitRTT)
						if db.policyCalls.Load() != 1 || db.runtimeCalls.Load() != 0 || db.queries.Load() != 1 {
							t.Fatalf("queries: total=%d policy=%d runtime=%d, want 1/1/0",
								db.queries.Load(), db.policyCalls.Load(), db.runtimeCalls.Load())
						}
						if !slices.Equal(db.policyTenants, []string{tenantID}) {
							t.Fatalf("policyTenants = %v, want [%s]", db.policyTenants, tenantID)
						}
					}

					errMsg := ""
					if err != nil {
						errMsg = err.Error()
					}
					results = append(results, modeResult{allowed: got, errMsg: errMsg})
				})
			}
			if len(results) == 2 && results[0] != results[1] {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestMCPEndpointEnvSignerNil(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		inst sqlc.AgentInstance
	}{
		{
			name: "empty_runtime_version",
			inst: sqlc.AgentInstance{ID: "ins_no_signer_1", TenantID: "tnt_1"},
		},
		{
			name: "with_runtime_version",
			inst: sqlc.AgentInstance{
				ID:                      "ins_no_signer_2",
				TenantID:                "tnt_1",
				RuntimeVersionID:        "rtv_1",
				SandboxRuntimeVersionID: pgtype.Text{String: "rtv_sbx", Valid: true},
			},
		},
	}

	type modeResult struct {
		env    map[string]string
		errMsg string
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []modeResult
			for _, mode := range mcpEndpointReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &mcpEndpointFakeDB{
						policyErr:  errors.New("should not query policy"),
						runtimeErr: errors.New("should not query runtime"),
					}
					st, base := mode.make(db)
					svc := NewMCPEndpointService(st, nil, nil)

					got, err := svc.Env(context.Background(), tc.inst)
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					if got != nil {
						t.Fatalf("expected nil env when signer is nil, got %v", got)
					}
					if db.queries.Load() != 0 {
						t.Fatalf("expected 0 DB queries when signer is nil, got %d", db.queries.Load())
					}
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("expected 0 store calls when signer is nil, got batch=%d withScope=%d",
							base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					results = append(results, modeResult{env: got})
				})
			}
			if len(results) == 2 && (!maps.Equal(results[0].env, results[1].env) || results[0].errMsg != results[1].errMsg) {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestMCPEndpointEnvEmptyRuntimeVersionID(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mcp_empty_rt"
		instID   = "ins_mcp_empty_rt"
	)
	signer := newTestMCPAssertionSigner(t)
	dbErr := errors.New("policy db unavailable")

	type modeResult struct {
		env    map[string]string
		errMsg string
	}

	cases := []struct {
		name            string
		inst            sqlc.AgentInstance
		db              func() *mcpEndpointFakeDB
		canceled        bool
		wantErr         error
		wantErrContains string
		expectCommitRTT bool
	}{
		{
			name: "policy_no_rows",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			expectCommitRTT: true,
		},
		{
			name: "policy_db_error",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policyErr:  dbErr,
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			wantErr:         dbErr,
			expectCommitRTT: false,
		},
		{
			name: "policy_corrupt_json",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{corrupt`)},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			wantErrContains: "parse security policy:",
			expectCommitRTT: true,
		},
		{
			name: "policy_disabled",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":false}`)},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			expectCommitRTT: true,
		},
		{
			name: "policy_allowed_returns_nil_without_runtime_query",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			expectCommitRTT: true,
		},
		{
			name: "policy_empty_json",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: {}},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			expectCommitRTT: true,
		},
		{
			name: "sandbox_runtime_valid_empty_string_uses_batch",
			inst: sqlc.AgentInstance{
				ID:                      instID,
				TenantID:                tenantID,
				RuntimeVersionID:        "",
				SandboxRuntimeVersionID: pgtype.Text{String: "", Valid: true},
			},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeErr: errors.New("runtime must not be queried"),
				}
			},
			expectCommitRTT: true,
		},
		{
			name: "context_canceled",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
				}
			},
			canceled: true,
			wantErr:  context.Canceled,
		},
	}

	wantPrefix := "mcp endpoint env of " + instID + ": "

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []modeResult
			for _, mode := range mcpEndpointReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewMCPEndpointService(st, signer, nil)

					ctx := context.Background()
					if tc.canceled {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}

					got, err := svc.Env(ctx, tc.inst)
					if got != nil {
						t.Fatalf("expected nil env when runtimeVersionID is empty, got %v", got)
					}
					if tc.wantErr != nil || tc.wantErrContains != "" {
						if err == nil {
							t.Fatalf("expected error, got nil")
						}
						if errors.Is(err, errMCPEndpointBatchQueued) {
							t.Fatalf("internal batch-queued sentinel leaked: %v", err)
						}
						if !strings.HasPrefix(err.Error(), wantPrefix) {
							t.Fatalf("error %q missing prefix %q", err.Error(), wantPrefix)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
						}
						if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
							t.Fatalf("error %q missing substring %q", err.Error(), tc.wantErrContains)
						}
					} else if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}

					if tc.canceled {
						if db.queries.Load() != 0 {
							t.Fatalf("expected 0 DB queries on canceled ctx, got %d", db.queries.Load())
						}
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 0 store calls on canceled ctx, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					} else {
						assertMCPEndpointReadBatchScope(t, base, mode, tenantID, tc.expectCommitRTT)
						if db.policyCalls.Load() != 1 || db.runtimeCalls.Load() != 0 || db.queries.Load() != 1 {
							t.Fatalf("queries: total=%d policy=%d runtime=%d, want 1/1/0",
								db.queries.Load(), db.policyCalls.Load(), db.runtimeCalls.Load())
						}
						if !slices.Equal(db.policyTenants, []string{tenantID}) {
							t.Fatalf("policyTenants = %v, want [%s]", db.policyTenants, tenantID)
						}
					}

					errMsg := ""
					if err != nil {
						errMsg = err.Error()
					}
					results = append(results, modeResult{env: got, errMsg: errMsg})
				})
			}
			if len(results) == 2 && (!maps.Equal(results[0].env, results[1].env) || results[0].errMsg != results[1].errMsg) {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func TestMCPEndpointEnvWithRuntimeVersionID(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_mcp_with_rt"
		instID   = "ins_mcp_with_rt"
	)
	signer := newTestMCPAssertionSigner(t)
	policyErr := errors.New("tenant policy read failed")
	rtErr := errors.New("runtime version read failed")
	bothFeatures := []string{domain.RuntimeFeatureMCPAssertion, domain.RuntimeFeatureTrustedIssuer}

	type modeResult struct {
		env    map[string]string
		errMsg string
	}

	cases := []struct {
		name            string
		inst            sqlc.AgentInstance
		db              func() *mcpEndpointFakeDB
		canceled        bool
		wantEnv         map[string]string
		wantErr         error
		wantNotErr      error
		wantErrContains string
		wantRuntimeIDs  []string
	}{
		{
			name: "policy_disabled_never_queries_runtime",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_1"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":false}`)},
					runtimeErr: rtErr,
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: nil,
		},
		{
			name: "policy_no_rows_never_queries_runtime",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_1"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{},
					runtimeErr: rtErr,
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: nil,
		},
		{
			name: "policy_db_error_never_queries_runtime",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_1"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policyErr:  policyErr,
					runtimeErr: rtErr,
				}
			},
			wantErr:        policyErr,
			wantNotErr:     rtErr,
			wantRuntimeIDs: nil,
		},
		{
			name: "policy_corrupt_json_never_queries_runtime",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_1"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`not-json`)},
					runtimeErr: rtErr,
				}
			},
			wantErrContains: "parse security policy:",
			wantNotErr:      rtErr,
			wantRuntimeIDs:  nil,
		},
		{
			name: "policy_allowed_runtime_no_rows",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_missing"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{},
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: []string{"rtv_missing"},
		},
		{
			name: "policy_allowed_runtime_db_error",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_err"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeErr: rtErr,
				}
			},
			wantErr:        rtErr,
			wantRuntimeIDs: []string{"rtv_err"},
		},
		{
			name: "policy_allowed_missing_mcp_assertion_feature",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_partial_1"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{"rtv_partial_1": {domain.RuntimeFeatureTrustedIssuer}},
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: []string{"rtv_partial_1"},
		},
		{
			name: "policy_allowed_missing_trusted_issuer_feature",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_partial_2"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{"rtv_partial_2": {domain.RuntimeFeatureMCPAssertion}},
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: []string{"rtv_partial_2"},
		},
		{
			name: "policy_allowed_empty_features",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_empty"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{"rtv_empty": nil},
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: []string{"rtv_empty"},
		},
		{
			name: "policy_allowed_both_features_returns_mcp_env",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_ok"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{"rtv_ok": bothFeatures},
				}
			},
			wantEnv:        map[string]string{envMCPEndpoint: "1"},
			wantRuntimeIDs: []string{"rtv_ok"},
		},
		{
			name: "sandbox_runtime_precedence_enables_mcp_env",
			inst: sqlc.AgentInstance{
				ID:                      instID,
				TenantID:                tenantID,
				RuntimeVersionID:        "rtv_legacy_err",
				SandboxRuntimeVersionID: pgtype.Text{String: "rtv_sandbox_ok", Valid: true},
			},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:       map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats:   map[string][]string{"rtv_sandbox_ok": bothFeatures},
					runtimeErrByID: map[string]error{"rtv_legacy_err": errors.New("must not query instance runtime")},
				}
			},
			wantEnv:        map[string]string{envMCPEndpoint: "1"},
			wantRuntimeIDs: []string{"rtv_sandbox_ok"},
		},
		{
			name: "sandbox_runtime_precedence_overrides_capable_instance_runtime",
			inst: sqlc.AgentInstance{
				ID:                      instID,
				TenantID:                tenantID,
				RuntimeVersionID:        "rtv_legacy_ok",
				SandboxRuntimeVersionID: pgtype.Text{String: "rtv_sandbox_partial", Valid: true},
			},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{
						"rtv_legacy_ok":       bothFeatures,
						"rtv_sandbox_partial": {domain.RuntimeFeatureMCPAssertion},
					},
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: []string{"rtv_sandbox_partial"},
		},
		{
			name: "sandbox_runtime_only_policy_disabled_short_circuits",
			inst: sqlc.AgentInstance{
				ID:                      instID,
				TenantID:                tenantID,
				RuntimeVersionID:        "",
				SandboxRuntimeVersionID: pgtype.Text{String: "rtv_sandbox_only", Valid: true},
			},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:   map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":false}`)},
					runtimeErr: rtErr,
				}
			},
			wantEnv:        nil,
			wantRuntimeIDs: nil,
		},
		{
			name: "context_canceled",
			inst: sqlc.AgentInstance{ID: instID, TenantID: tenantID, RuntimeVersionID: "rtv_ok"},
			db: func() *mcpEndpointFakeDB {
				return &mcpEndpointFakeDB{
					policies:     map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
					runtimeFeats: map[string][]string{"rtv_ok": bothFeatures},
				}
			},
			canceled: true,
			wantErr:  context.Canceled,
		},
	}

	wantPrefix := "mcp endpoint env of " + instID + ": "

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var results []modeResult
			for _, mode := range mcpEndpointReadStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewMCPEndpointService(st, signer, nil)

					ctx := context.Background()
					if tc.canceled {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}

					got, err := svc.Env(ctx, tc.inst)
					if tc.wantErr != nil || tc.wantErrContains != "" {
						if err == nil {
							t.Fatalf("expected error, got nil (env=%v)", got)
						}
						if got != nil {
							t.Fatalf("expected nil env on error, got %v", got)
						}
						if errors.Is(err, errMCPEndpointBatchQueued) {
							t.Fatalf("internal batch-queued sentinel leaked: %v", err)
						}
						if !strings.HasPrefix(err.Error(), wantPrefix) {
							t.Fatalf("error %q missing prefix %q", err.Error(), wantPrefix)
						}
						if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
							t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
						}
						if tc.wantNotErr != nil && errors.Is(err, tc.wantNotErr) {
							t.Fatalf("unexpected error match %v in %v", tc.wantNotErr, err)
						}
						if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
							t.Fatalf("error %q missing substring %q", err.Error(), tc.wantErrContains)
						}
					} else {
						if err != nil {
							t.Fatalf("unexpected error: %v", err)
						}
						if !maps.Equal(got, tc.wantEnv) {
							t.Fatalf("Env = %v, want %v", got, tc.wantEnv)
						}
						if tc.wantEnv == nil && got != nil {
							t.Fatalf("expected nil map, got empty non-nil map %v", got)
						}
					}

					if tc.canceled {
						if db.queries.Load() != 0 {
							t.Fatalf("expected 0 DB queries on canceled ctx, got %d", db.queries.Load())
						}
						if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected 0 store calls on canceled ctx, got batch=%d withScope=%d",
								base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					} else {
						assertMCPEndpointSequentialScope(t, base, tenantID)
						wantRuntimeCount := int64(len(tc.wantRuntimeIDs))
						if db.policyCalls.Load() != 1 || db.runtimeCalls.Load() != wantRuntimeCount || db.queries.Load() != 1+wantRuntimeCount {
							t.Fatalf("queries: total=%d policy=%d runtime=%d, want %d/1/%d",
								db.queries.Load(), db.policyCalls.Load(), db.runtimeCalls.Load(), 1+wantRuntimeCount, wantRuntimeCount)
						}
						if !slices.Equal(db.policyTenants, []string{tenantID}) {
							t.Fatalf("policyTenants = %v, want [%s]", db.policyTenants, tenantID)
						}
						if !slices.Equal(db.runtimeIDCalls, tc.wantRuntimeIDs) {
							t.Fatalf("runtimeIDCalls = %v, want %v", db.runtimeIDCalls, tc.wantRuntimeIDs)
						}
					}

					errMsg := ""
					if err != nil {
						errMsg = err.Error()
					}
					results = append(results, modeResult{env: got, errMsg: errMsg})
				})
			}
			if len(results) == 2 && (!maps.Equal(results[0].env, results[1].env) || results[0].errMsg != results[1].errMsg) {
				t.Fatalf("batch vs fallback mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func benchmarkMCPEndpointReadModes(b *testing.B, dbFixture func() *mcpEndpointFakeDB, signer *auth.AssertionSigner, invoke func(svc *MCPEndpointService) error) {
	b.Helper()
	const rttDelay = 5 * time.Millisecond

	b.Run("5msRTT", func(b *testing.B) {
		b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &mcpEndpointFallbackStore{
				mcpEndpointBaseStore: mcpEndpointBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewMCPEndpointService(st, signer, nil)

			b.ResetTimer()
			for range b.N {
				if err := invoke(svc); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})

		b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
			db := dbFixture()
			db.skipHistory = true
			st := &mcpEndpointBatchStore{
				mcpEndpointBaseStore: mcpEndpointBaseStore{
					db:          db,
					rttDelay:    rttDelay,
					skipHistory: true,
				},
			}
			svc := NewMCPEndpointService(st, signer, nil)

			b.ResetTimer()
			for range b.N {
				if err := invoke(svc); err != nil {
					b.Fatalf("benchmark invocation failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		})
	})
}

func BenchmarkMCPEndpointTenantAllowsMCP(b *testing.B) {
	const tenantID = "tnt_mcp_bench"
	ctx := context.Background()

	benchmarkMCPEndpointReadModes(b,
		func() *mcpEndpointFakeDB {
			return &mcpEndpointFakeDB{
				policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
			}
		},
		nil,
		func(svc *MCPEndpointService) error {
			allowed, err := svc.TenantAllowsMCP(ctx, tenantID)
			if err != nil {
				return err
			}
			if !allowed {
				return errors.New("expected TenantAllowsMCP=true")
			}
			return nil
		},
	)
}

func BenchmarkMCPEndpointEnvEmptyRuntime(b *testing.B) {
	const (
		tenantID = "tnt_mcp_bench"
		instID   = "ins_mcp_bench"
	)
	ctx := context.Background()
	signer := newTestMCPAssertionSigner(b)
	inst := sqlc.AgentInstance{ID: instID, TenantID: tenantID}

	benchmarkMCPEndpointReadModes(b,
		func() *mcpEndpointFakeDB {
			return &mcpEndpointFakeDB{
				policies: map[string][]byte{tenantID: []byte(`{"allow_mcp_endpoint":true}`)},
			}
		},
		signer,
		func(svc *MCPEndpointService) error {
			env, err := svc.Env(ctx, inst)
			if err != nil {
				return err
			}
			if env != nil {
				return fmt.Errorf("expected nil env, got %v", env)
			}
			return nil
		},
	)
}
