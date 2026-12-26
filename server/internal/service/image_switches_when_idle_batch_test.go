package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errWhenIdleBatchQueued = errors.New("test: sqlc query queued into when-idle image sweeper read batch")

type whenIdleCapturedQuery struct {
	sql  string
	args []any
}

type whenIdleCaptureDBTX struct {
	queries []whenIdleCapturedQuery
}

func (c *whenIdleCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, whenIdleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errWhenIdleBatchQueued
}

func (c *whenIdleCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, whenIdleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errWhenIdleBatchQueued
}

func (c *whenIdleCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, whenIdleCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return whenIdleCaptureRow{}
}

type whenIdleCaptureRow struct{}

func (whenIdleCaptureRow) Scan(_ ...any) error { return errWhenIdleBatchQueued }

type whenIdleRow struct {
	val any
	err error
}

func (r whenIdleRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type whenIdleAgentInstanceRows struct {
	rows    []sqlc.AgentInstance
	idx     int
	scanErr error
	rowsErr error
}

func (*whenIdleAgentInstanceRows) Close()                                       {}
func (r *whenIdleAgentInstanceRows) Err() error                                 { return r.rowsErr }
func (*whenIdleAgentInstanceRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*whenIdleAgentInstanceRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*whenIdleAgentInstanceRows) RawValues() [][]byte                          { return nil }
func (*whenIdleAgentInstanceRows) Conn() *pgx.Conn                              { return nil }
func (*whenIdleAgentInstanceRows) TypeMap() *pgtype.Map                         { return nil }
func (*whenIdleAgentInstanceRows) Values() ([]any, error)                       { return nil, nil }

func (r *whenIdleAgentInstanceRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *whenIdleAgentInstanceRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return scanStructFields(r.rows[r.idx-1], dest...)
}

type whenIdleReplayDBTX struct {
	db       *whenIdleFakeDB
	captured []whenIdleCapturedQuery
	used     int
}

func (r *whenIdleReplayDBTX) nextCaptured(sql string, args []any) (whenIdleCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return whenIdleCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	if q.sql != sql {
		return whenIdleCapturedQuery{}, fmt.Errorf("replay SQL mismatch: got %q, captured %q", sql, q.sql)
	}
	if !reflect.DeepEqual(q.args, args) {
		return whenIdleCapturedQuery{}, fmt.Errorf("replay args mismatch: got %#v, captured %#v", args, q.args)
	}
	return q, nil
}

func (r *whenIdleReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *whenIdleReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *whenIdleReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.nextCaptured(sql, args)
	if err != nil {
		return whenIdleRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type whenIdleCountingDBTX struct {
	db     *whenIdleFakeDB
	onCall func()
}

func (c *whenIdleCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *whenIdleCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *whenIdleCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type whenIdleListCall struct {
	TenantID string
	AfterID  string
	MaxRows  int32
}

type whenIdleFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	candidates        []sqlc.AgentInstance
	listErrOnPage     map[int]error
	listScanErrOnPage map[int]error
	listRowsErrOnPage map[int]error
	onListPage        func(page int, call whenIdleListCall)
	onLockInstance    func(tenantID, instanceID string) error

	listCalls []whenIdleListCall
	lockedIDs []string

	queries    atomic.Int64
	listCallsN atomic.Int64
	lockCallsN atomic.Int64
}

func (db *whenIdleFakeDB) Exec(ctx context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in RuntimeRolloutService.sweepWhenIdleImages: %s", query)
}

func (db *whenIdleFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	db.queries.Add(1)
	if !strings.Contains(query, "-- name: ListWhenIdleImageInstances :many") {
		return nil, fmt.Errorf("unexpected Query in RuntimeRolloutService.sweepWhenIdleImages: %s", query)
	}
	if len(args) != 3 {
		return nil, fmt.Errorf("ListWhenIdleImageInstances args len = %d, want 3", len(args))
	}
	call := whenIdleListCall{
		TenantID: args[0].(string),
		AfterID:  args[1].(string),
		MaxRows:  args[2].(int32),
	}
	page := int(db.listCallsN.Add(1))
	if !db.skipHistory {
		db.mu.Lock()
		db.listCalls = append(db.listCalls, call)
		db.mu.Unlock()
	}
	if db.onListPage != nil {
		db.onListPage(page, call)
	}
	if err := db.listErrOnPage[page]; err != nil {
		return nil, err
	}

	var matched []sqlc.AgentInstance
	if call.MaxRows > 0 {
		limit := int(call.MaxRows)
		for _, inst := range db.candidates {
			if inst.ID <= call.AfterID {
				continue
			}
			matched = append(matched, inst)
			if len(matched) >= limit {
				break
			}
		}
	}
	return &whenIdleAgentInstanceRows{
		rows:    matched,
		scanErr: db.listScanErrOnPage[page],
		rowsErr: db.listRowsErrOnPage[page],
	}, nil
}

func (db *whenIdleFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return whenIdleRow{err: err}
	}
	db.queries.Add(1)
	if !strings.Contains(query, "-- name: LockInstance :one") {
		return whenIdleRow{err: fmt.Errorf("unexpected QueryRow in RuntimeRolloutService.sweepWhenIdleImages: %s", query)}
	}
	if len(args) != 2 {
		return whenIdleRow{err: fmt.Errorf("LockInstance args len = %d, want 2", len(args))}
	}
	tenantID := args[0].(string)
	instID := args[1].(string)
	db.lockCallsN.Add(1)
	if !db.skipHistory {
		db.mu.Lock()
		db.lockedIDs = append(db.lockedIDs, tenantID+"/"+instID)
		db.mu.Unlock()
	}
	if db.onLockInstance != nil {
		if err := db.onLockInstance(tenantID, instID); err != nil {
			return whenIdleRow{err: err}
		}
	}
	// Returning pgx.ErrNoRows lets restartForImage exit cleanly without invoking downstream restart side effects.
	return whenIdleRow{err: pgx.ErrNoRows}
}

func (db *whenIdleFakeDB) lockedSnapshot() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	out := append([]string(nil), db.lockedIDs...)
	slices.Sort(out)
	return out
}

func (db *whenIdleFakeDB) listCallsSnapshot() []whenIdleListCall {
	db.mu.Lock()
	defer db.mu.Unlock()
	return append([]whenIdleListCall(nil), db.listCalls...)
}

type whenIdleBaseStore struct {
	db             *whenIdleFakeDB
	rttDelay       time.Duration
	skipHistory    bool
	onAfterCapture func(page int)

	mu                sync.Mutex
	withScopeScopes   []store.Scope
	withScopeTxScopes []store.Scope
	batchScopes       []store.Scope
	batchStepCounts   []int
	batchCapturedSQL  [][]string

	withScopeCalls          atomic.Int64
	withScopeTxCalls        atomic.Int64
	batchCalls              atomic.Int64
	readRTTs                atomic.Int64
	capturePasses           atomic.Int64
	captureReturnedSentinel atomic.Int64
	replayPasses            atomic.Int64
}

func (s *whenIdleBaseStore) addReadRTT(n int64) {
	s.readRTTs.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *whenIdleBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *whenIdleBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *whenIdleBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addReadRTT(1)
	err := fn(sqlc.New(&whenIdleCountingDBTX{
		db:     s.db,
		onCall: func() { s.addReadRTT(1) },
	}))
	if err != nil {
		return err
	}
	s.addReadRTT(1)
	return nil
}

func (s *whenIdleBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScopes = append(s.withScopeTxScopes, scope)
		s.mu.Unlock()
	}
	return fn(sqlc.New(s.db), nil)
}

type whenIdleFallbackStore struct {
	whenIdleBaseStore
}

type whenIdleBatchStore struct {
	whenIdleBaseStore
}

func (s *whenIdleBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &whenIdleCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		s.capturePasses.Add(1)
		err := step(capQ)
		if err != nil {
			if !errors.Is(err, errWhenIdleBatchQueued) {
				return err
			}
			if err == errWhenIdleBatchQueued {
				s.captureReturnedSentinel.Add(1)
			}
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
	page := int(s.batchCalls.Add(1))
	if s.onAfterCapture != nil {
		s.onAfterCapture(page)
	}
	if !s.skipHistory {
		capturedSQL := make([]string, len(capDB.queries))
		for i, q := range capDB.queries {
			capturedSQL[i] = q.sql
		}
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.batchCapturedSQL = append(s.batchCapturedSQL, capturedSQL)
		s.mu.Unlock()
	}
	s.addReadRTT(1)

	repDB := &whenIdleReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		s.replayPasses.Add(1)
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

type whenIdleStoreMode struct {
	name        string
	usesBatch   bool
	rttsPerPage int64
	make        func(db *whenIdleFakeDB) (Store, *whenIdleBaseStore)
}

func whenIdleStoreModes() []whenIdleStoreMode {
	return []whenIdleStoreMode{
		{
			name:        "WithScopeReadBatch",
			usesBatch:   true,
			rttsPerPage: 1,
			make: func(db *whenIdleFakeDB) (Store, *whenIdleBaseStore) {
				st := &whenIdleBatchStore{whenIdleBaseStore: whenIdleBaseStore{db: db}}
				return st, &st.whenIdleBaseStore
			},
		},
		{
			name:        "FallbackWithScope",
			usesBatch:   false,
			rttsPerPage: 3,
			make: func(db *whenIdleFakeDB) (Store, *whenIdleBaseStore) {
				st := &whenIdleFallbackStore{whenIdleBaseStore: whenIdleBaseStore{db: db}}
				return st, &st.whenIdleBaseStore
			},
		},
	}
}

func newWhenIdleTestRolloutService(st Store) *RuntimeRolloutService {
	return NewRuntimeRolloutService(st, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func makeWhenIdleCandidates(n int) []sqlc.AgentInstance {
	rows := make([]sqlc.AgentInstance, n)
	for i := range n {
		rows[i] = sqlc.AgentInstance{
			ID:       fmt.Sprintf("ins_%04d", i+1),
			TenantID: fmt.Sprintf("tnt_%02d", (i%4)+1),
			State:    "running",
		}
	}
	return rows
}

func expectedLockedIDs(candidates []sqlc.AgentInstance) []string {
	out := make([]string, len(candidates))
	for i, c := range candidates {
		out[i] = c.TenantID + "/" + c.ID
	}
	slices.Sort(out)
	return out
}

func assertWhenIdleReadPages(t *testing.T, base *whenIdleBaseStore, mode whenIdleStoreMode, wantPages int, checkRTTs bool) {
	t.Helper()
	wantScope := store.Scope{Platform: true, ReadOnly: true}
	if mode.usesBatch {
		if got := base.batchCalls.Load(); got != int64(wantPages) {
			t.Fatalf("batchCalls = %d, want %d", got, wantPages)
		}
		if got := base.withScopeCalls.Load(); got != 0 {
			t.Fatalf("withScopeCalls = %d, want 0", got)
		}
		if len(base.batchScopes) != wantPages {
			t.Fatalf("len(batchScopes) = %d, want %d", len(base.batchScopes), wantPages)
		}
		for i, sc := range base.batchScopes {
			if sc != wantScope {
				t.Fatalf("batchScopes[%d] = %+v, want %+v", i, sc, wantScope)
			}
		}
		if len(base.batchStepCounts) != wantPages {
			t.Fatalf("len(batchStepCounts) = %d, want %d", len(base.batchStepCounts), wantPages)
		}
		for i, n := range base.batchStepCounts {
			if n != 1 {
				t.Fatalf("batchStepCounts[%d] = %d, want 1", i, n)
			}
		}
		if len(base.batchCapturedSQL) != wantPages {
			t.Fatalf("len(batchCapturedSQL) = %d, want %d", len(base.batchCapturedSQL), wantPages)
		}
		for i, sqls := range base.batchCapturedSQL {
			if len(sqls) != 1 || !strings.Contains(sqls[0], "-- name: ListWhenIdleImageInstances :many") {
				t.Fatalf("batchCapturedSQL[%d] = %v, want single ListWhenIdleImageInstances query", i, sqls)
			}
		}
	} else {
		if got := base.batchCalls.Load(); got != 0 {
			t.Fatalf("batchCalls = %d, want 0", got)
		}
		if got := base.withScopeCalls.Load(); got != int64(wantPages) {
			t.Fatalf("withScopeCalls = %d, want %d", got, wantPages)
		}
		if len(base.withScopeScopes) != wantPages {
			t.Fatalf("len(withScopeScopes) = %d, want %d", len(base.withScopeScopes), wantPages)
		}
		for i, sc := range base.withScopeScopes {
			if sc != wantScope {
				t.Fatalf("withScopeScopes[%d] = %+v, want %+v", i, sc, wantScope)
			}
		}
	}
	if checkRTTs {
		wantRTTs := int64(wantPages) * mode.rttsPerPage
		if got := base.readRTTs.Load(); got != wantRTTs {
			t.Fatalf("readRTTs = %d, want %d (%d pages * %d RTTs/page)", got, wantRTTs, wantPages, mode.rttsPerPage)
		}
	}
}

func TestSweepWhenIdleImages_EmptyResult(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	type outcome struct {
		listCalls []whenIdleListCall
		lockedIDs []string
		txCalls   int64
	}
	results := make(map[string]outcome, 2)

	for _, mode := range whenIdleStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			db := &whenIdleFakeDB{}
			st, base := mode.make(db)
			svc := newWhenIdleTestRolloutService(st)

			if err := svc.sweepWhenIdleImages(context.Background(), now); err != nil {
				t.Fatalf("sweepWhenIdleImages: %v", err)
			}

			assertWhenIdleReadPages(t, base, mode, 1, true)
			if got := db.listCallsN.Load(); got != 1 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 1", got)
			}
			wantCalls := []whenIdleListCall{{TenantID: "", AfterID: "", MaxRows: runtimeRolloutBatch}}
			if got := db.listCallsSnapshot(); !reflect.DeepEqual(got, wantCalls) {
				t.Fatalf("listCalls = %+v, want %+v", got, wantCalls)
			}
			if got := base.withScopeTxCalls.Load(); got != 0 {
				t.Fatalf("withScopeTxCalls = %d, want 0", got)
			}
			if got := db.lockCallsN.Load(); got != 0 {
				t.Fatalf("LockInstance calls = %d, want 0", got)
			}

			results[mode.name] = outcome{
				listCalls: db.listCallsSnapshot(),
				lockedIDs: db.lockedSnapshot(),
				txCalls:   base.withScopeTxCalls.Load(),
			}
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
		t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
	}
}

func TestSweepWhenIdleImages_SinglePage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name  string
		count int
	}{
		{name: "SingleCandidate", count: 1},
		{name: "PartialPage_MultipleCandidates", count: 5},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			candidates := makeWhenIdleCandidates(tc.count)
			wantLocked := expectedLockedIDs(candidates)

			type outcome struct {
				listCalls []whenIdleListCall
				lockedIDs []string
				txCalls   int64
			}
			results := make(map[string]outcome, 2)

			for _, mode := range whenIdleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &whenIdleFakeDB{candidates: candidates}
					st, base := mode.make(db)
					svc := newWhenIdleTestRolloutService(st)

					if err := svc.sweepWhenIdleImages(context.Background(), now); err != nil {
						t.Fatalf("sweepWhenIdleImages: %v", err)
					}

					assertWhenIdleReadPages(t, base, mode, 1, true)
					wantCalls := []whenIdleListCall{{TenantID: "", AfterID: "", MaxRows: runtimeRolloutBatch}}
					if got := db.listCallsSnapshot(); !reflect.DeepEqual(got, wantCalls) {
						t.Fatalf("listCalls = %+v, want %+v", got, wantCalls)
					}
					if got := base.withScopeTxCalls.Load(); got != int64(tc.count) {
						t.Fatalf("withScopeTxCalls = %d, want %d", got, tc.count)
					}
					if got := db.lockedSnapshot(); !slices.Equal(got, wantLocked) {
						t.Fatalf("lockedIDs = %v, want %v", got, wantLocked)
					}

					results[mode.name] = outcome{
						listCalls: db.listCallsSnapshot(),
						lockedIDs: db.lockedSnapshot(),
						txCalls:   base.withScopeTxCalls.Load(),
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func TestSweepWhenIdleImages_MultiPagePagination(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		total          int
		wantPages      int
		wantAfterIDSeq []string
	}{
		{
			name:           "ExactFullPage_TrailingEmpty",
			total:          runtimeRolloutBatch,
			wantPages:      2,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
		{
			name:           "TwoFullPages_TrailingEmpty",
			total:          2 * runtimeRolloutBatch,
			wantPages:      3,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch), fmt.Sprintf("ins_%04d", 2*runtimeRolloutBatch)},
		},
		{
			name:           "TwoFullPages_TrailingPartial",
			total:          2*runtimeRolloutBatch + 7,
			wantPages:      3,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch), fmt.Sprintf("ins_%04d", 2*runtimeRolloutBatch)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			candidates := makeWhenIdleCandidates(tc.total)
			wantLocked := expectedLockedIDs(candidates)
			wantListCalls := make([]whenIdleListCall, len(tc.wantAfterIDSeq))
			for i, after := range tc.wantAfterIDSeq {
				wantListCalls[i] = whenIdleListCall{TenantID: "", AfterID: after, MaxRows: runtimeRolloutBatch}
			}

			type outcome struct {
				listCalls []whenIdleListCall
				lockedIDs []string
				txCalls   int64
			}
			results := make(map[string]outcome, 2)

			for _, mode := range whenIdleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := &whenIdleFakeDB{candidates: candidates}
					st, base := mode.make(db)
					svc := newWhenIdleTestRolloutService(st)

					if err := svc.sweepWhenIdleImages(context.Background(), now); err != nil {
						t.Fatalf("sweepWhenIdleImages: %v", err)
					}

					assertWhenIdleReadPages(t, base, mode, tc.wantPages, true)
					if got := db.listCallsN.Load(); got != int64(tc.wantPages) {
						t.Fatalf("ListWhenIdleImageInstances calls = %d, want %d", got, tc.wantPages)
					}
					if got := db.listCallsSnapshot(); !reflect.DeepEqual(got, wantListCalls) {
						t.Fatalf("listCalls = %+v, want %+v", got, wantListCalls)
					}
					if got := base.withScopeTxCalls.Load(); got != int64(tc.total) {
						t.Fatalf("withScopeTxCalls = %d, want %d", got, tc.total)
					}
					if got := db.lockedSnapshot(); !slices.Equal(got, wantLocked) {
						t.Fatalf("lockedIDs len=%d, want len=%d", len(got), len(wantLocked))
					}

					results[mode.name] = outcome{
						listCalls: db.listCallsSnapshot(),
						lockedIDs: db.lockedSnapshot(),
						txCalls:   base.withScopeTxCalls.Load(),
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback parity mismatch")
			}
		})
	}
}

func TestSweepWhenIdleImages_DBErrorPropagation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	page1QueryErr := errors.New("db page 1 list timeout")
	page1ScanErr := errors.New("db page 1 scan failed")
	page1RowsErr := errors.New("db page 1 rows stream broken")
	page2QueryErr := errors.New("db page 2 connection reset")
	page2RowsErr := errors.New("db page 2 rows stream broken")

	twoPageCandidates := makeWhenIdleCandidates(runtimeRolloutBatch + 10)
	page1ExpectedLocked := expectedLockedIDs(twoPageCandidates[:runtimeRolloutBatch])

	cases := []struct {
		name           string
		makeDB         func() *whenIdleFakeDB
		wantErr        error
		wantPages      int
		wantTxCalls    int64
		wantLocked     []string
		wantAfterIDSeq []string
	}{
		{
			name: "Page1_QueryError",
			makeDB: func() *whenIdleFakeDB {
				return &whenIdleFakeDB{
					candidates:    makeWhenIdleCandidates(3),
					listErrOnPage: map[int]error{1: page1QueryErr},
				}
			},
			wantErr:        page1QueryErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page1_ScanError",
			makeDB: func() *whenIdleFakeDB {
				return &whenIdleFakeDB{
					candidates:        makeWhenIdleCandidates(3),
					listScanErrOnPage: map[int]error{1: page1ScanErr},
				}
			},
			wantErr:        page1ScanErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page1_RowsError",
			makeDB: func() *whenIdleFakeDB {
				return &whenIdleFakeDB{
					candidates:        makeWhenIdleCandidates(3),
					listRowsErrOnPage: map[int]error{1: page1RowsErr},
				}
			},
			wantErr:        page1RowsErr,
			wantPages:      1,
			wantTxCalls:    0,
			wantLocked:     nil,
			wantAfterIDSeq: []string{""},
		},
		{
			name: "Page2_QueryError",
			makeDB: func() *whenIdleFakeDB {
				return &whenIdleFakeDB{
					candidates:    twoPageCandidates,
					listErrOnPage: map[int]error{2: page2QueryErr},
				}
			},
			wantErr:        page2QueryErr,
			wantPages:      2,
			wantTxCalls:    runtimeRolloutBatch,
			wantLocked:     page1ExpectedLocked,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
		{
			name: "Page2_RowsError",
			makeDB: func() *whenIdleFakeDB {
				return &whenIdleFakeDB{
					candidates:        twoPageCandidates,
					listRowsErrOnPage: map[int]error{2: page2RowsErr},
				}
			},
			wantErr:        page2RowsErr,
			wantPages:      2,
			wantTxCalls:    runtimeRolloutBatch,
			wantLocked:     page1ExpectedLocked,
			wantAfterIDSeq: []string{"", fmt.Sprintf("ins_%04d", runtimeRolloutBatch)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantListCalls := make([]whenIdleListCall, len(tc.wantAfterIDSeq))
			for i, after := range tc.wantAfterIDSeq {
				wantListCalls[i] = whenIdleListCall{TenantID: "", AfterID: after, MaxRows: runtimeRolloutBatch}
			}

			type outcome struct {
				errMsg    string
				listCalls []whenIdleListCall
				lockedIDs []string
				txCalls   int64
			}
			results := make(map[string]outcome, 2)

			for _, mode := range whenIdleStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := tc.makeDB()
					st, base := mode.make(db)
					svc := newWhenIdleTestRolloutService(st)

					err := svc.sweepWhenIdleImages(context.Background(), now)
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("expected errors.Is(err, %v), got %v", tc.wantErr, err)
					}
					if errors.Is(err, errWhenIdleBatchQueued) {
						t.Fatalf("internal batch-queued sentinel leaked: %v", err)
					}
					if !strings.HasPrefix(err.Error(), "list when-idle image instances: ") {
						t.Fatalf("err = %q, want prefix %q", err.Error(), "list when-idle image instances: ")
					}

					assertWhenIdleReadPages(t, base, mode, tc.wantPages, false)
					if got := db.listCallsSnapshot(); !reflect.DeepEqual(got, wantListCalls) {
						t.Fatalf("listCalls = %+v, want %+v", got, wantListCalls)
					}
					if got := base.withScopeTxCalls.Load(); got != tc.wantTxCalls {
						t.Fatalf("withScopeTxCalls = %d, want %d (no page-2 mutations/restarts on error)", got, tc.wantTxCalls)
					}
					if got := db.lockedSnapshot(); !slices.Equal(got, tc.wantLocked) {
						t.Fatalf("lockedIDs mismatch: got len=%d, want len=%d", len(got), len(tc.wantLocked))
					}

					results[mode.name] = outcome{
						errMsg:    err.Error(),
						listCalls: db.listCallsSnapshot(),
						lockedIDs: db.lockedSnapshot(),
						txCalls:   base.withScopeTxCalls.Load(),
					}
				})
			}

			if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("batch vs fallback error parity mismatch:\nbatch:    %+v\nfallback: %+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		})
	}
}

func TestSweepWhenIdleImages_ContextCancellation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("PreCanceled", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg  string
			queries int64
			txCalls int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range whenIdleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := &whenIdleFakeDB{candidates: makeWhenIdleCandidates(3)}
				st, base := mode.make(db)
				svc := newWhenIdleTestRolloutService(st)

				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				err := svc.sweepWhenIdleImages(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if !strings.HasPrefix(err.Error(), "list when-idle image instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list when-idle image instances: ")
				}
				if got := db.queries.Load(); got != 0 {
					t.Fatalf("queries = %d, want 0 on pre-canceled context", got)
				}
				if got := base.batchCalls.Load() + base.withScopeCalls.Load(); got != 0 {
					t.Fatalf("store read calls = %d, want 0 on pre-canceled context", got)
				}
				if got := base.withScopeTxCalls.Load(); got != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0", got)
				}

				results[mode.name] = outcome{
					errMsg:  err.Error(),
					queries: db.queries.Load(),
					txCalls: base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})

	t.Run("CanceledBeforeSingleCandidateRestart", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg  string
			txCalls int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range whenIdleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				db := &whenIdleFakeDB{
					candidates: makeWhenIdleCandidates(1),
					onListPage: func(page int, _ whenIdleListCall) {
						if page == 1 {
							cancel()
						}
					},
				}
				st, base := mode.make(db)
				svc := newWhenIdleTestRolloutService(st)

				err := svc.sweepWhenIdleImages(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if got := base.withScopeTxCalls.Load(); got != 0 {
					t.Fatalf("withScopeTxCalls = %d, want 0 after cancellation", got)
				}

				results[mode.name] = outcome{
					errMsg:  err.Error(),
					txCalls: base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})

	t.Run("CanceledBeforePage2Read", func(t *testing.T) {
		t.Parallel()
		type outcome struct {
			errMsg    string
			listCalls int64
			txCalls   int64
		}
		results := make(map[string]outcome, 2)

		for _, mode := range whenIdleStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				var lockedCount atomic.Int64
				db := &whenIdleFakeDB{
					candidates: makeWhenIdleCandidates(runtimeRolloutBatch + 5),
					onLockInstance: func(_, _ string) error {
						if lockedCount.Add(1) == runtimeRolloutBatch {
							cancel()
						}
						return nil
					},
				}
				st, base := mode.make(db)
				svc := newWhenIdleTestRolloutService(st)

				err := svc.sweepWhenIdleImages(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if !strings.HasPrefix(err.Error(), "list when-idle image instances: ") {
					t.Fatalf("err = %q, want prefix %q", err.Error(), "list when-idle image instances: ")
				}
				if got := db.listCallsN.Load(); got != 1 {
					t.Fatalf("ListWhenIdleImageInstances calls = %d, want 1 (page 2 blocked by ctx cancel)", got)
				}
				if got := base.withScopeTxCalls.Load(); got != runtimeRolloutBatch {
					t.Fatalf("withScopeTxCalls = %d, want %d", got, runtimeRolloutBatch)
				}

				results[mode.name] = outcome{
					errMsg:    err.Error(),
					listCalls: db.listCallsN.Load(),
					txCalls:   base.withScopeTxCalls.Load(),
				}
			})
		}

		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("batch vs fallback parity mismatch: %+v", results)
		}
	})
}

func TestSweepWhenIdleImages_CaptureReplaySafety(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("CaptureSentinelThenReplayRows", func(t *testing.T) {
		t.Parallel()
		candidates := makeWhenIdleCandidates(runtimeRolloutBatch)
		db := &whenIdleFakeDB{candidates: candidates}

		var txCallsAtCapture []int64
		var lockCallsAtCapture []int64
		var st *whenIdleBatchStore
		st = &whenIdleBatchStore{
			whenIdleBaseStore: whenIdleBaseStore{
				db: db,
				onAfterCapture: func(_ int) {
					txCallsAtCapture = append(txCallsAtCapture, st.withScopeTxCalls.Load())
					lockCallsAtCapture = append(lockCallsAtCapture, db.lockCallsN.Load())
				},
			},
		}
		svc := newWhenIdleTestRolloutService(st)

		if err := svc.sweepWhenIdleImages(context.Background(), now); err != nil {
			t.Fatalf("sweepWhenIdleImages: %v", err)
		}

		// 2 pages: page 1 (200 rows) + page 2 (trailing empty page).
		if got := st.capturePasses.Load(); got != 2 {
			t.Fatalf("capturePasses = %d, want 2", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 2 {
			t.Fatalf("captureReturnedSentinel = %d, want 2 (capture sentinel must propagate untouched)", got)
		}
		if got := st.replayPasses.Load(); got != 2 {
			t.Fatalf("replayPasses = %d, want 2", got)
		}
		// Before page 1 replay: 0 restarts; before page 2 replay: exactly page 1's 200 restarts (zero capture side effects).
		if !slices.Equal(txCallsAtCapture, []int64{0, runtimeRolloutBatch}) {
			t.Fatalf("txCallsAtCapture = %v, want [0 %d]", txCallsAtCapture, runtimeRolloutBatch)
		}
		if !slices.Equal(lockCallsAtCapture, []int64{0, runtimeRolloutBatch}) {
			t.Fatalf("lockCallsAtCapture = %v, want [0 %d]", lockCallsAtCapture, runtimeRolloutBatch)
		}
		if got := db.lockedSnapshot(); !slices.Equal(got, expectedLockedIDs(candidates)) {
			t.Fatalf("lockedIDs mismatch after replay: got len=%d, want %d", len(got), len(candidates))
		}
	})

	t.Run("CaptureSentinelThenReplayErrorLeavesRowsEmpty", func(t *testing.T) {
		t.Parallel()
		replayErr := errors.New("replay failure on list when-idle")
		db := &whenIdleFakeDB{
			candidates:    makeWhenIdleCandidates(4),
			listErrOnPage: map[int]error{1: replayErr},
		}
		st := &whenIdleBatchStore{whenIdleBaseStore: whenIdleBaseStore{db: db}}
		svc := newWhenIdleTestRolloutService(st)

		err := svc.sweepWhenIdleImages(context.Background(), now)
		if !errors.Is(err, replayErr) {
			t.Fatalf("expected errors.Is(err, %v), got %v", replayErr, err)
		}
		if errors.Is(err, errWhenIdleBatchQueued) {
			t.Fatalf("capture sentinel leaked: %v", err)
		}
		if got := st.capturePasses.Load(); got != 1 {
			t.Fatalf("capturePasses = %d, want 1", got)
		}
		if got := st.captureReturnedSentinel.Load(); got != 1 {
			t.Fatalf("captureReturnedSentinel = %d, want 1", got)
		}
		if got := st.replayPasses.Load(); got != 1 {
			t.Fatalf("replayPasses = %d, want 1", got)
		}
		if got := st.withScopeTxCalls.Load(); got != 0 {
			t.Fatalf("withScopeTxCalls = %d, want 0 (outer rows must not be populated on capture or replay error)", got)
		}
	})
}

func BenchmarkSweepWhenIdleImages(b *testing.B) {
	const simulatedRTT = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	scenarios := []struct {
		name       string
		candidates []sqlc.AgentInstance
		wantPages  int64
	}{
		{
			name:       "EmptyPage_1Page",
			candidates: nil,
			wantPages:  1,
		},
		{
			name:       "MultiPage_3Pages",
			candidates: makeWhenIdleCandidates(2 * runtimeRolloutBatch),
			wantPages:  3,
		},
	}

	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			rttLabel := func(n int64) string {
				if n == 1 {
					return "1RTT"
				}
				return fmt.Sprintf("%dRTTs", n)
			}
			modes := []struct {
				name  string
				batch bool
			}{
				{
					name:  fmt.Sprintf("5msRTT/Before_FallbackWithScope_%s", rttLabel(sc.wantPages*3)),
					batch: false,
				},
				{
					name:  fmt.Sprintf("5msRTT/After_WithScopeReadBatch_%s", rttLabel(sc.wantPages)),
					batch: true,
				},
			}

			for _, tc := range modes {
				b.Run(tc.name, func(b *testing.B) {
					db := &whenIdleFakeDB{
						skipHistory: true,
						candidates:  sc.candidates,
					}
					var (
						st   Store
						base *whenIdleBaseStore
					)
					if tc.batch {
						bs := &whenIdleBatchStore{
							whenIdleBaseStore: whenIdleBaseStore{
								db:          db,
								rttDelay:    simulatedRTT,
								skipHistory: true,
							},
						}
						st, base = bs, &bs.whenIdleBaseStore
					} else {
						fs := &whenIdleFallbackStore{
							whenIdleBaseStore: whenIdleBaseStore{
								db:          db,
								rttDelay:    simulatedRTT,
								skipHistory: true,
							},
						}
						st, base = fs, &fs.whenIdleBaseStore
					}
					svc := newWhenIdleTestRolloutService(st)

					b.ResetTimer()
					for range b.N {
						if err := svc.sweepWhenIdleImages(ctx, now); err != nil {
							b.Fatalf("sweepWhenIdleImages: %v", err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(base.readRTTs.Load())/float64(b.N), "read_rtts/op")
					b.ReportMetric(float64(db.listCallsN.Load())/float64(b.N), "pages/op")
					b.ReportMetric(float64(base.batchCalls.Load())/float64(b.N), "batch_calls/op")
					b.ReportMetric(float64(base.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				})
			}
		})
	}
}
