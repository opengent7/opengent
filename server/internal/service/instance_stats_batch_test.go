package service

import (
	"context"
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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errInstanceStatsBatchQueued = errors.New("test: sqlc query queued into instance stats read batch")

type instanceStatsCapturedQuery struct {
	sql  string
	args []any
}

type instanceStatsCaptureDBTX struct {
	queries []instanceStatsCapturedQuery
}

func (c *instanceStatsCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, instanceStatsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errInstanceStatsBatchQueued
}

func (c *instanceStatsCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, instanceStatsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errInstanceStatsBatchQueued
}

func (c *instanceStatsCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, instanceStatsCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return instanceStatsCaptureRow{}
}

type instanceStatsCaptureRow struct{}

func (instanceStatsCaptureRow) Scan(_ ...any) error { return errInstanceStatsBatchQueued }

type instanceStatsErrorRow struct{ err error }

func (r instanceStatsErrorRow) Scan(_ ...any) error { return r.err }

type instanceStatsReplayDBTX struct {
	db       *instanceStatsFakeDB
	captured []instanceStatsCapturedQuery
	used     int
}

func (r *instanceStatsReplayDBTX) nextCaptured() (instanceStatsCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return instanceStatsCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *instanceStatsReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *instanceStatsReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *instanceStatsReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return instanceStatsErrorRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type instanceStatsCountingDBTX struct {
	db     *instanceStatsFakeDB
	onCall func()
}

func (c *instanceStatsCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *instanceStatsCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *instanceStatsCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type instanceStatsRows struct {
	rows    []sqlc.CountInstancesByStateRow
	idx     int
	rowsErr error
	scanErr error
}

func (*instanceStatsRows) Close()                                       {}
func (r *instanceStatsRows) Err() error                                 { return r.rowsErr }
func (*instanceStatsRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*instanceStatsRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*instanceStatsRows) RawValues() [][]byte                          { return nil }
func (*instanceStatsRows) Conn() *pgx.Conn                              { return nil }
func (*instanceStatsRows) TypeMap() *pgtype.Map                         { return nil }
func (*instanceStatsRows) Values() ([]any, error)                       { return nil, nil }
func (r *instanceStatsRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *instanceStatsRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	if len(dest) != 2 {
		return fmt.Errorf("instance stats row: got %d scan dests, want 2", len(dest))
	}
	row := r.rows[r.idx-1]
	*dest[0].(*string) = row.State
	*dest[1].(*int32) = row.Count
	return nil
}

type instanceStatsFakeDB struct {
	mu sync.Mutex

	rows        []sqlc.CountInstancesByStateRow
	queryErr    error
	rowsErr     error
	scanErr     error
	skipHistory bool

	queries    atomic.Int64
	sqls       []string
	tenantArgs []string
}

func (db *instanceStatsFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.CommandTag{}, errors.New("unexpected Exec in InstanceService.Stats")
}

func (db *instanceStatsFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqls = append(db.sqls, query)
		if len(args) > 0 {
			db.tenantArgs = append(db.tenantArgs, fmt.Sprint(args[0]))
		}
		db.mu.Unlock()
	}
	if strings.Contains(query, "-- name: CountInstancesByState :many") {
		if db.queryErr != nil {
			return nil, db.queryErr
		}
		return &instanceStatsRows{
			rows:    db.rows,
			rowsErr: db.rowsErr,
			scanErr: db.scanErr,
		}, nil
	}
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (db *instanceStatsFakeDB) QueryRow(context.Context, string, ...any) pgx.Row {
	db.queries.Add(1)
	return instanceStatsErrorRow{err: errors.New("unexpected QueryRow in InstanceService.Stats")}
}

type instanceStatsBaseStore struct {
	db          *instanceStatsFakeDB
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

func (s *instanceStatsBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *instanceStatsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *instanceStatsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *instanceStatsBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&instanceStatsCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		return err
	}
	s.addRTT(1)
	return nil
}

func (s *instanceStatsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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

type instanceStatsFallbackStore struct {
	instanceStatsBaseStore
}

type instanceStatsBatchStore struct {
	instanceStatsBaseStore
}

func (s *instanceStatsBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &instanceStatsCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errInstanceStatsBatchQueued) {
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

	repDB := &instanceStatsReplayDBTX{db: s.db, captured: capDB.queries}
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

type instanceStatsStoreMode struct {
	name      string
	usesBatch bool
	wantRTTs  int64
	make      func(db *instanceStatsFakeDB) (Store, *instanceStatsBaseStore)
}

func instanceStatsStoreModes() []instanceStatsStoreMode {
	return []instanceStatsStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			wantRTTs:  1,
			make: func(db *instanceStatsFakeDB) (Store, *instanceStatsBaseStore) {
				st := &instanceStatsBatchStore{instanceStatsBaseStore: instanceStatsBaseStore{db: db}}
				return st, &st.instanceStatsBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			wantRTTs:  3,
			make: func(db *instanceStatsFakeDB) (Store, *instanceStatsBaseStore) {
				st := &instanceStatsFallbackStore{instanceStatsBaseStore: instanceStatsBaseStore{db: db}}
				return st, &st.instanceStatsBaseStore
			},
		},
	}
}

func instanceStatsCtx(tenantID, userID, role string, superAdmin bool) context.Context {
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

func assertInstanceStatsScope(t *testing.T, base *instanceStatsBaseStore, mode instanceStatsStoreMode, wantTenantID, wantUserID string) {
	t.Helper()
	wantScope := store.Scope{TenantID: wantTenantID, UserID: wantUserID, ReadOnly: true}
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

func TestInstanceServiceStats_BatchAndFallbackParity(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_stats_parity"
		userID   = "usr_stats_admin"
	)
	rows := []sqlc.CountInstancesByStateRow{
		{State: "running", Count: 5},
		{State: "stopped", Count: 3},
		{State: "starting", Count: 2},
		{State: "error", Count: 1},
	}
	want := &InstanceStats{
		Total: 11,
		ByState: map[string]int{
			"running":  5,
			"stopped":  3,
			"starting": 2,
			"error":    1,
		},
	}

	var results []*InstanceStats
	for _, mode := range instanceStatsStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &instanceStatsFakeDB{rows: rows}
			st, base := mode.make(db)
			svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

			got, err := svc.Stats(instanceStatsCtx(tenantID, userID, authz.TenantAdmin, false))
			if err != nil {
				t.Fatalf("InstanceService.Stats: %v", err)
			}
			assertInstanceStatsScope(t, base, mode, tenantID, userID)
			if base.rtts.Load() != mode.wantRTTs {
				t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
			}
			if db.queries.Load() != 1 {
				t.Fatalf("queries = %d, want 1", db.queries.Load())
			}
			if !reflect.DeepEqual(db.tenantArgs, []string{tenantID}) {
				t.Fatalf("tenantArgs = %v, want [%s]", db.tenantArgs, tenantID)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stats = %+v, want %+v", got, want)
			}
			results = append(results, got)
		})
	}
	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("batch vs fallback output parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
	}
}

func TestInstanceServiceStats_AuthzBeforeDB(t *testing.T) {
	t.Parallel()

	cases := []struct {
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
			ctx:      instanceStatsCtx("tnt_authz", "usr_member", authz.Member, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "auditor_forbidden",
			ctx:      instanceStatsCtx("tnt_authz", "usr_auditor", authz.Auditor, false),
			wantCode: errs.CodePermissionDenied,
		},
		{
			name:     "outsider_not_found",
			ctx:      instanceStatsCtx("tnt_authz", "usr_outsider", "", false),
			wantCode: errs.CodeNotFound,
		},
	}

	for _, mode := range instanceStatsStoreModes() {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				db := &instanceStatsFakeDB{
					rows: []sqlc.CountInstancesByStateRow{{State: "running", Count: 4}},
				}
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

				got, err := svc.Stats(tc.ctx)
				if err == nil {
					t.Fatalf("expected error, got stats=%+v", got)
				}
				if got != nil {
					t.Fatalf("expected nil *InstanceStats on authz failure, got %+v", got)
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
			})
		}
	}
}

func TestInstanceServiceStats_EmptyResultAndErrors(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "tnt_stats_edge"
		userID   = "usr_stats_edge"
	)

	t.Run("empty_result_non_nil_map", func(t *testing.T) {
		t.Parallel()
		for _, mode := range instanceStatsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &instanceStatsFakeDB{rows: nil}
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

				got, err := svc.Stats(instanceStatsCtx(tenantID, userID, authz.TenantAdmin, false))
				if err != nil {
					t.Fatalf("InstanceService.Stats: %v", err)
				}
				assertInstanceStatsScope(t, base, mode, tenantID, userID)
				if base.rtts.Load() != mode.wantRTTs {
					t.Fatalf("rtts = %d, want %d", base.rtts.Load(), mode.wantRTTs)
				}
				if got == nil || got.ByState == nil {
					t.Fatalf("expected non-nil *InstanceStats and ByState map, got %+v", got)
				}
				if got.Total != 0 || len(got.ByState) != 0 {
					t.Fatalf("expected empty stats, got %+v", got)
				}
			})
		}
	})

	queryErr := errors.New("count instances query timeout")
	scanErr := errors.New("count instances scan failed")
	rowsErr := errors.New("count instances stream interrupted")

	errCases := []struct {
		name    string
		db      func() *instanceStatsFakeDB
		wantErr error
	}{
		{
			name:    "query_error",
			db:      func() *instanceStatsFakeDB { return &instanceStatsFakeDB{queryErr: queryErr} },
			wantErr: queryErr,
		},
		{
			name: "scan_error",
			db: func() *instanceStatsFakeDB {
				return &instanceStatsFakeDB{
					rows:    []sqlc.CountInstancesByStateRow{{State: "running", Count: 1}},
					scanErr: scanErr,
				}
			},
			wantErr: scanErr,
		},
		{
			name: "rows_err",
			db: func() *instanceStatsFakeDB {
				return &instanceStatsFakeDB{
					rows:    []sqlc.CountInstancesByStateRow{{State: "running", Count: 1}},
					rowsErr: rowsErr,
				}
			},
			wantErr: rowsErr,
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var errMsgs []string
			for _, mode := range instanceStatsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.db()
					st, base := mode.make(db)
					svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

					got, err := svc.Stats(instanceStatsCtx(tenantID, userID, authz.TenantAdmin, false))
					if err == nil {
						t.Fatalf("expected error, got stats=%+v", got)
					}
					if got != nil {
						t.Fatalf("expected nil *InstanceStats on error, got %+v", got)
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errInstanceStatsBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if wantPrefix := "count instances in " + tenantID + ": "; !strings.HasPrefix(err.Error(), wantPrefix) {
						t.Fatalf("error %q missing prefix %q", err.Error(), wantPrefix)
					}
					assertInstanceStatsScope(t, base, mode, tenantID, userID)
					errMsgs = append(errMsgs, err.Error())
				})
			}
			if len(errMsgs) == 2 && errMsgs[0] != errMsgs[1] {
				t.Fatalf("batch vs fallback error string mismatch: batch=%q fallback=%q", errMsgs[0], errMsgs[1])
			}
		})
	}

	t.Run("context_canceled", func(t *testing.T) {
		t.Parallel()
		for _, mode := range instanceStatsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				db := &instanceStatsFakeDB{
					rows: []sqlc.CountInstancesByStateRow{{State: "running", Count: 2}},
				}
				st, base := mode.make(db)
				svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

				ctx, cancel := context.WithCancel(instanceStatsCtx(tenantID, userID, authz.TenantAdmin, false))
				cancel()

				got, err := svc.Stats(ctx)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if got != nil {
					t.Fatalf("expected nil *InstanceStats on canceled context, got %+v", got)
				}
				if db.queries.Load() != 0 {
					t.Fatalf("expected 0 DB queries on canceled context, got %d", db.queries.Load())
				}
				if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
					t.Fatalf("expected 0 store calls on canceled context, got batch=%d withScope=%d",
						base.batchCalls.Load(), base.withScopeCalls.Load())
				}
			})
		}
	})
}

func BenchmarkInstanceServiceStats(b *testing.B) {
	const (
		tenantID = "tnt_stats_bench"
		userID   = "usr_stats_bench"
	)
	rows := []sqlc.CountInstancesByStateRow{
		{State: "running", Count: 18},
		{State: "stopped", Count: 7},
		{State: "hibernating", Count: 4},
		{State: "starting", Count: 2},
		{State: "error", Count: 1},
	}
	ctx := instanceStatsCtx(tenantID, userID, authz.TenantAdmin, false)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScope_3RTTs", func(b *testing.B) {
				db := &instanceStatsFakeDB{
					rows:        rows,
					skipHistory: true,
				}
				st := &instanceStatsFallbackStore{
					instanceStatsBaseStore: instanceStatsBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Stats(ctx); err != nil {
						b.Fatalf("InstanceService.Stats: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := &instanceStatsFakeDB{
					rows:        rows,
					skipHistory: true,
				}
				st := &instanceStatsBatchStore{
					instanceStatsBaseStore: instanceStatsBaseStore{
						db:          db,
						rttDelay:    rtt.delay,
						skipHistory: true,
					},
				}
				svc := NewInstanceService(st, nil, nil, nil, ConnectOptions{})

				b.ResetTimer()
				for range b.N {
					if _, err := svc.Stats(ctx); err != nil {
						b.Fatalf("InstanceService.Stats: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(st.withScopeCalls.Load()+st.batchCalls.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
