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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errRolloutSweepBatchQueued = errors.New("test: sqlc query queued into rollout sweep read batch")

type rolloutSweepCapturedQuery struct {
	sql  string
	args []any
}

type rolloutSweepCaptureDBTX struct {
	queries []rolloutSweepCapturedQuery
}

func (c *rolloutSweepCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, rolloutSweepCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errRolloutSweepBatchQueued
}

func (c *rolloutSweepCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, rolloutSweepCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errRolloutSweepBatchQueued
}

func (c *rolloutSweepCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, rolloutSweepCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return rolloutSweepCaptureRow{}
}

type rolloutSweepCaptureRow struct{}

func (rolloutSweepCaptureRow) Scan(_ ...any) error { return errRolloutSweepBatchQueued }

type rolloutSweepReplayDBTX struct {
	db       *runtimeRolloutSweepFakeDB
	captured []rolloutSweepCapturedQuery
	used     int
}

func (r *rolloutSweepReplayDBTX) nextCaptured() (rolloutSweepCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return rolloutSweepCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *rolloutSweepReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *rolloutSweepReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *rolloutSweepReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return rolloutSweepRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type rolloutSweepCountingDBTX struct {
	db     *runtimeRolloutSweepFakeDB
	onCall func()
}

func (c *rolloutSweepCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *rolloutSweepCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *rolloutSweepCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type rolloutSweepRow struct {
	val any
	err error
}

func (r rolloutSweepRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanStructFields(r.val, dest...)
}

type runtimeRolloutSweepFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	blockedRows     []sqlc.AgentInstance
	blockedErr      error
	cancelledRows   []sqlc.RuntimeRolloutInstance
	cancelledErr    error
	failedBuildsFn  func(call int64) ([]sqlc.ListUnnotifiedFailedAutoBuildsRow, error)
	whenIdleRows    []sqlc.AgentInstance
	whenIdleErr     error
	rollingBackRows []sqlc.RuntimeRollout
	rollingBackErr  error
	openRollout     *sqlc.RuntimeRollout
	openRolloutErr  error
	clearFailedRows []sqlc.ClearFailedRolloutChangesRow
	clearFailedErr  error
	lockedRollouts  map[string]sqlc.RuntimeRollout
	forwardRowsByID map[string][]sqlc.RuntimeRolloutInstance
	lockedInstances map[string]sqlc.AgentInstance

	queries             atomic.Int64
	blockedCalls        atomic.Int64
	cancelledCalls      atomic.Int64
	failedBuildsCalls   atomic.Int64
	whenIdleCalls       atomic.Int64
	rollingBackCalls    atomic.Int64
	openRolloutCalls    atomic.Int64
	clearFailedCalls    atomic.Int64
	lockInstanceCalls   atomic.Int64
	lockRolloutCalls    atomic.Int64
	listForwardCalls    atomic.Int64
	markBuildNotified   atomic.Int64
	updateStateSeqCalls atomic.Int64
	auditInsertCalls    atomic.Int64

	queryOrder        []string
	blockedArgs       [][]any
	cancelledArgs     [][]any
	whenIdleArgs      [][]any
	clearFailedArgs   [][]any
	lockedRolloutIDs  []string
	lockedInstanceIDs []string
	notifiedBuildIDs  []string
	auditActions      []string
}

func (d *runtimeRolloutSweepFakeDB) record(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *runtimeRolloutSweepFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: MarkImageBuildFailureNotified "):
		d.markBuildNotified.Add(1)
		d.record("MarkImageBuildFailureNotified")
		if !d.skipHistory && len(args) >= 2 {
			d.mu.Lock()
			d.notifiedBuildIDs = append(d.notifiedBuildIDs, fmt.Sprint(args[1]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.HasPrefix(sql, "-- name: UpdateRuntimeRolloutInstanceStateAndSeq "):
		d.updateStateSeqCalls.Add(1)
		d.record("UpdateRuntimeRolloutInstanceStateAndSeq")
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.HasPrefix(sql, "-- name: InsertAuditLog "):
		d.auditInsertCalls.Add(1)
		d.record("InsertAuditLog")
		if !d.skipHistory && len(args) >= 8 {
			d.mu.Lock()
			d.auditActions = append(d.auditActions, fmt.Sprint(args[7]))
			d.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *runtimeRolloutSweepFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: ListBlockedRuntimeInstances "):
		d.blockedCalls.Add(1)
		d.record("ListBlockedRuntimeInstances")
		if !d.skipHistory {
			d.mu.Lock()
			d.blockedArgs = append(d.blockedArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}
		if d.blockedErr != nil {
			return nil, d.blockedErr
		}
		return &structRows[sqlc.AgentInstance]{rows: d.blockedRows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListCancelledRolloutChanges "):
		d.cancelledCalls.Add(1)
		d.record("ListCancelledRolloutChanges")
		if !d.skipHistory {
			d.mu.Lock()
			d.cancelledArgs = append(d.cancelledArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}
		if d.cancelledErr != nil {
			return nil, d.cancelledErr
		}
		return &structRows[sqlc.RuntimeRolloutInstance]{rows: d.cancelledRows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListUnnotifiedFailedAutoBuilds "):
		call := d.failedBuildsCalls.Add(1)
		d.record("ListUnnotifiedFailedAutoBuilds")
		if d.failedBuildsFn != nil {
			rows, err := d.failedBuildsFn(call)
			if err != nil {
				return nil, err
			}
			return &structRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{rows: rows, idx: -1}, nil
		}
		return &structRows[sqlc.ListUnnotifiedFailedAutoBuildsRow]{idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListWhenIdleImageInstances "):
		d.whenIdleCalls.Add(1)
		d.record("ListWhenIdleImageInstances")
		if !d.skipHistory {
			d.mu.Lock()
			d.whenIdleArgs = append(d.whenIdleArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}
		if d.whenIdleErr != nil {
			return nil, d.whenIdleErr
		}
		return &structRows[sqlc.AgentInstance]{rows: d.whenIdleRows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListRollingBackRuntimeRollouts "):
		d.rollingBackCalls.Add(1)
		d.record("ListRollingBackRuntimeRollouts")
		if d.rollingBackErr != nil {
			return nil, d.rollingBackErr
		}
		return &structRows[sqlc.RuntimeRollout]{rows: d.rollingBackRows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ClearFailedRolloutChanges "):
		d.clearFailedCalls.Add(1)
		d.record("ClearFailedRolloutChanges")
		if !d.skipHistory {
			d.mu.Lock()
			d.clearFailedArgs = append(d.clearFailedArgs, append([]any(nil), args...))
			d.mu.Unlock()
		}
		if d.clearFailedErr != nil {
			return nil, d.clearFailedErr
		}
		return &structRows[sqlc.ClearFailedRolloutChangesRow]{rows: d.clearFailedRows, idx: -1}, nil

	case strings.HasPrefix(sql, "-- name: ListForwardRolloutChanges "):
		d.listForwardCalls.Add(1)
		d.record("ListForwardRolloutChanges")
		rolloutID := fmt.Sprint(args[1])
		return &structRows[sqlc.RuntimeRolloutInstance]{rows: d.forwardRowsByID[rolloutID], idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *runtimeRolloutSweepFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.HasPrefix(sql, "-- name: GetOpenRuntimeRollout "):
		d.openRolloutCalls.Add(1)
		d.record("GetOpenRuntimeRollout")
		if d.openRolloutErr != nil {
			return rolloutSweepRow{err: d.openRolloutErr}
		}
		if d.openRollout == nil {
			return rolloutSweepRow{err: pgx.ErrNoRows}
		}
		return rolloutSweepRow{val: *d.openRollout}

	case strings.HasPrefix(sql, "-- name: LockInstance "):
		d.lockInstanceCalls.Add(1)
		d.record("LockInstance")
		id := fmt.Sprint(args[1])
		if !d.skipHistory {
			d.mu.Lock()
			d.lockedInstanceIDs = append(d.lockedInstanceIDs, id)
			d.mu.Unlock()
		}
		if inst, ok := d.lockedInstances[id]; ok {
			return rolloutSweepRow{val: inst}
		}
		return rolloutSweepRow{err: pgx.ErrNoRows}

	case strings.HasPrefix(sql, "-- name: LockRuntimeRollout "):
		d.lockRolloutCalls.Add(1)
		d.record("LockRuntimeRollout")
		id := fmt.Sprint(args[0])
		if !d.skipHistory {
			d.mu.Lock()
			d.lockedRolloutIDs = append(d.lockedRolloutIDs, id)
			d.mu.Unlock()
		}
		if r, ok := d.lockedRollouts[id]; ok {
			return rolloutSweepRow{val: r}
		}
		return rolloutSweepRow{err: pgx.ErrNoRows}

	default:
		return rolloutSweepRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type runtimeRolloutSweepBaseStore struct {
	db          *runtimeRolloutSweepFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *runtimeRolloutSweepBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *runtimeRolloutSweepBaseStore) totalTxs() int64 {
	return s.batchCalls.Load() + s.withScopeCalls.Load() + s.withTxCalls.Load()
}

func (s *runtimeRolloutSweepBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *runtimeRolloutSweepBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *runtimeRolloutSweepBaseStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&rolloutSweepCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *runtimeRolloutSweepBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	s.withTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&rolloutSweepCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type runtimeRolloutSweepFallbackStore struct {
	runtimeRolloutSweepBaseStore
}

type runtimeRolloutSweepBatchStore struct {
	runtimeRolloutSweepBaseStore
	directBatchErr func(scope store.Scope) error
}

func (s *runtimeRolloutSweepBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true

	capDB := &rolloutSweepCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errRolloutSweepBatchQueued) {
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
	if s.directBatchErr != nil {
		if err := s.directBatchErr(scope); err != nil {
			return err
		}
	}

	repDB := &rolloutSweepReplayDBTX{db: s.db, captured: capDB.queries}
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

type rolloutSweepStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore)
}

func rolloutSweepStoreModes() []rolloutSweepStoreMode {
	return []rolloutSweepStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore) {
				st := &runtimeRolloutSweepBatchStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
				return st, &st.runtimeRolloutSweepBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *runtimeRolloutSweepFakeDB) (Store, *runtimeRolloutSweepBaseStore) {
				st := &runtimeRolloutSweepFallbackStore{runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db}}
				return st, &st.runtimeRolloutSweepBaseStore
			},
		},
	}
}

func newTestRolloutSweepService(st Store) *RuntimeRolloutService {
	return &RuntimeRolloutService{
		store: st,
		audit: audit.NewRecorder(clock.Real{}),
	}
}

func TestRuntimeRolloutSweepBatchIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep idle: %v", err)
			}

			wantOrder := []string{
				"ListBlockedRuntimeInstances",
				"ListCancelledRolloutChanges",
				"ListUnnotifiedFailedAutoBuilds",
				"ListWhenIdleImageInstances",
				"ListRollingBackRuntimeRollouts",
				"GetOpenRuntimeRollout",
				"ClearFailedRolloutChanges",
			}
			if !reflect.DeepEqual(db.queryOrder, wantOrder) {
				t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
			}
			if got := db.queries.Load(); got != 7 {
				t.Fatalf("queries = %d, want 7", got)
			}

			if want := [][]any{{"", "", int32(runtimeRolloutBatch)}}; !reflect.DeepEqual(db.blockedArgs, want) {
				t.Fatalf("blockedArgs = %#v, want %#v", db.blockedArgs, want)
			}
			if want := [][]any{{"", "", "", int32(runtimeRolloutBatch)}}; !reflect.DeepEqual(db.cancelledArgs, want) {
				t.Fatalf("cancelledArgs = %#v, want %#v", db.cancelledArgs, want)
			}
			if want := [][]any{{"", "", int32(runtimeRolloutBatch)}}; !reflect.DeepEqual(db.whenIdleArgs, want) {
				t.Fatalf("whenIdleArgs = %#v, want %#v", db.whenIdleArgs, want)
			}
			if want := [][]any{{"", int32(runtimeRolloutBatch)}}; !reflect.DeepEqual(db.clearFailedArgs, want) {
				t.Fatalf("clearFailedArgs = %#v, want %#v", db.clearFailedArgs, want)
			}

			if got := base.totalTxs(); got != 2 {
				t.Fatalf("txs = %d, want 2", got)
			}
			if mode.usesBatch {
				if got := base.batchCalls.Load(); got != 1 {
					t.Fatalf("batchCalls = %d, want 1", got)
				}
				if got := base.withScopeCalls.Load(); got != 1 {
					t.Fatalf("withScopeCalls = %d, want 1", got)
				}
				if got := base.rtts.Load(); got != 4 {
					t.Fatalf("rtts = %d, want 4 (1-RTT 6-way prefetch + 3-RTT Phase 7)", got)
				}
				if want := []store.Scope{{Platform: true, ReadOnly: true}}; !reflect.DeepEqual(base.batchScopes, want) {
					t.Fatalf("batchScopes = %+v, want %+v", base.batchScopes, want)
				}
				if want := []int{6}; !reflect.DeepEqual(base.batchStepCounts, want) {
					t.Fatalf("batchStepCounts = %v, want %v", base.batchStepCounts, want)
				}
				if want := []store.Scope{{Platform: true}}; !reflect.DeepEqual(base.withScopeScopes, want) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, want)
				}
			} else {
				if got := base.batchCalls.Load(); got != 0 {
					t.Fatalf("batchCalls = %d, want 0", got)
				}
				if got := base.withScopeCalls.Load(); got != 2 {
					t.Fatalf("withScopeCalls = %d, want 2", got)
				}
				if got := base.rtts.Load(); got != 11 {
					t.Fatalf("rtts = %d, want 11 (8-RTT fallback read tx + 3-RTT Phase 7)", got)
				}
				wantScopes := []store.Scope{
					{Platform: true, ReadOnly: true},
					{Platform: true},
				}
				if !reflect.DeepEqual(base.withScopeScopes, wantScopes) {
					t.Fatalf("withScopeScopes = %+v, want %+v", base.withScopeScopes, wantScopes)
				}
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchIdleStillRunsPhase7Cleanup(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				clearFailedRows: []sqlc.ClearFailedRolloutChangesRow{
					{
						TenantID:                  "tnt_1",
						ID:                        "ins_stale_1",
						RolloutID:                 "rro_1",
						PendingRuntimeVersionID:   pgtype.Text{String: "rtv_2", Valid: true},
						Status:                    "failed",
						RuntimeVersionMutationSeq: 9,
					},
				},
			}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if got := base.totalTxs(); got != 2 {
				t.Fatalf("txs = %d, want 2", got)
			}
			if got := db.updateStateSeqCalls.Load(); got != 1 {
				t.Fatalf("UpdateRuntimeRolloutInstanceStateAndSeq calls = %d, want 1", got)
			}
			if got := db.auditInsertCalls.Load(); got != 1 {
				t.Fatalf("InsertAuditLog calls = %d, want 1", got)
			}
			if want := []string{"clearStaleRuntimeRolloutInstance"}; !reflect.DeepEqual(db.auditActions, want) {
				t.Fatalf("auditActions = %v, want %v", db.auditActions, want)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchPrefetchErrorOnPhase4Fallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	whenIdleBoom := errors.New("when-idle db boom")

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				blockedRows: []sqlc.AgentInstance{
					{ID: "ins_blocked_1", TenantID: "tnt_1", State: "running"},
				},
				whenIdleErr: whenIdleBoom,
			}
			st, base := mode.make(db)
			svc := newTestRolloutSweepService(st)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, whenIdleBoom) {
				t.Fatalf("Sweep err = %v, want errors.Is(%v)", err, whenIdleBoom)
			}
			if !strings.Contains(err.Error(), "list when-idle image instances:") {
				t.Fatalf("Sweep err = %q, want original Phase 4 error wrapping", err.Error())
			}

			if got := db.blockedCalls.Load(); got != 2 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 2 (prefetch + fallback Phase 1)", got)
			}
			if got := db.lockInstanceCalls.Load(); got != 1 {
				t.Fatalf("LockInstance calls = %d, want 1 (Phase 1 processed blocked instance)", got)
			}
			if want := []string{"ins_blocked_1"}; !reflect.DeepEqual(db.lockedInstanceIDs, want) {
				t.Fatalf("lockedInstanceIDs = %v, want %v", db.lockedInstanceIDs, want)
			}
			if got := db.cancelledCalls.Load(); got != 2 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 2 (prefetch + fallback Phase 2)", got)
			}
			if got := db.failedBuildsCalls.Load(); got != 2 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 2 (prefetch + fallback Phase 3)", got)
			}
			if got := db.whenIdleCalls.Load(); got != 2 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 2 (prefetch + fallback Phase 4)", got)
			}
			if got := db.rollingBackCalls.Load(); got != 0 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 0 (aborted on step 4)", got)
			}
			if got := db.openRolloutCalls.Load(); got != 0 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 0 (aborted on step 4)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 0 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 0 (Phase 7 must not be reached)", got)
			}
			if wantTxScopes := []store.Scope{{TenantID: "tnt_1"}}; !reflect.DeepEqual(base.withTxScopes, wantTxScopes) {
				t.Fatalf("withTxScopes = %+v, want %+v", base.withTxScopes, wantTxScopes)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchOpenRolloutDBErrorNotSwallowed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	openBoom := errors.New("open rollout query failed")

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				openRolloutErr: openBoom,
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			err := svc.Sweep(t.Context(), now)
			if !errors.Is(err, openBoom) {
				t.Fatalf("Sweep err = %v, want errors.Is(%v)", err, openBoom)
			}
			if got := db.openRolloutCalls.Load(); got != 2 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 2 (prefetch + fallback Phase 6)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 0 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 0 (Phase 7 must not run on Phase 6 error)", got)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchTransientPrefetchErrorFallbackSucceeds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := &runtimeRolloutSweepFakeDB{}
	var failedPrefetch atomic.Bool
	st := &runtimeRolloutSweepBatchStore{
		runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{db: db},
		directBatchErr: func(store.Scope) error {
			if failedPrefetch.CompareAndSwap(false, true) {
				return errors.New("transient read-batch error")
			}
			return nil
		},
	}
	svc := newTestRolloutSweepService(st)

	if err := svc.Sweep(t.Context(), now); err != nil {
		t.Fatalf("Sweep with transient batch error: %v", err)
	}
	if got := st.batchCalls.Load(); got != 4 {
		t.Fatalf("batchCalls = %d, want 4 (1 failed prefetch + 3 read-batch fallback phases)", got)
	}
	if got := st.withScopeCalls.Load(); got != 4 {
		t.Fatalf("withScopeCalls = %d, want 4 (remaining sequential fallback phases)", got)
	}
	if got := db.clearFailedCalls.Load(); got != 1 {
		t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
	}
}

func TestRuntimeRolloutSweepBatchPhase2MutatedRequeriesLaterPhases(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			db := &runtimeRolloutSweepFakeDB{
				cancelledRows: []sqlc.RuntimeRolloutInstance{
					{TenantID: "tnt_c1", RolloutID: "rro_c1", InstanceID: "ins_c1", Status: "pending"},
				},
				lockedRollouts: map[string]sqlc.RuntimeRollout{
					"rro_c1": {ID: "rro_c1", Status: "completed"},
				},
				failedBuildsFn: func(call int64) ([]sqlc.ListUnnotifiedFailedAutoBuildsRow, error) {
					if call == 1 {
						return nil, nil
					}
					return []sqlc.ListUnnotifiedFailedAutoBuildsRow{
						{ID: "bld_live_1", TenantID: "tnt_b1", CustomImageID: "img_1", RuntimeVersionID: "rtv_2"},
					}, nil
				},
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}

			if got := db.blockedCalls.Load(); got != 1 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 1 (Phase 1 skipped via prefetch)", got)
			}
			if got := db.cancelledCalls.Load(); got != 2 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 2 (prefetch + live Phase 2)", got)
			}
			if want := []string{"rro_c1"}; !reflect.DeepEqual(db.lockedRolloutIDs, want) {
				t.Fatalf("lockedRolloutIDs = %v, want %v", db.lockedRolloutIDs, want)
			}
			if got := db.failedBuildsCalls.Load(); got != 2 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 2 (live re-query after mutated=true)", got)
			}
			if want := []string{"bld_live_1"}; !reflect.DeepEqual(db.notifiedBuildIDs, want) {
				t.Fatalf("notifiedBuildIDs = %v, want %v (Phase 3 must process live rows)", db.notifiedBuildIDs, want)
			}
			if got := db.whenIdleCalls.Load(); got != 2 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 2 (live re-query after mutated=true)", got)
			}
			if got := db.rollingBackCalls.Load(); got != 2 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 2 (live re-query after mutated=true)", got)
			}
			if got := db.openRolloutCalls.Load(); got != 2 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 2 (live re-query after mutated=true)", got)
			}
			if got := db.clearFailedCalls.Load(); got != 1 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
			}
		})
	}
}

func TestRuntimeRolloutSweepBatchOpenRolloutOnlySkipsPhases1To5(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, mode := range rolloutSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			open := sqlc.RuntimeRollout{
				ID:               "rro_open_1",
				RuntimeVersionID: "rtv_2",
				Status:           "paused",
			}
			db := &runtimeRolloutSweepFakeDB{
				openRollout:    &open,
				lockedRollouts: map[string]sqlc.RuntimeRollout{"rro_open_1": open},
			}
			st, _ := mode.make(db)
			svc := newTestRolloutSweepService(st)

			if err := svc.Sweep(t.Context(), now); err != nil {
				t.Fatalf("Sweep: %v", err)
			}

			if got := db.blockedCalls.Load(); got != 1 {
				t.Fatalf("ListBlockedRuntimeInstances calls = %d, want 1", got)
			}
			if got := db.cancelledCalls.Load(); got != 1 {
				t.Fatalf("ListCancelledRolloutChanges calls = %d, want 1", got)
			}
			if got := db.failedBuildsCalls.Load(); got != 1 {
				t.Fatalf("ListUnnotifiedFailedAutoBuilds calls = %d, want 1", got)
			}
			if got := db.whenIdleCalls.Load(); got != 1 {
				t.Fatalf("ListWhenIdleImageInstances calls = %d, want 1", got)
			}
			if got := db.rollingBackCalls.Load(); got != 1 {
				t.Fatalf("ListRollingBackRuntimeRollouts calls = %d, want 1", got)
			}
			if got := db.openRolloutCalls.Load(); got != 2 {
				t.Fatalf("GetOpenRuntimeRollout calls = %d, want 2 (prefetch + live Phase 6)", got)
			}
			if want := []string{"rro_open_1"}; !reflect.DeepEqual(db.lockedRolloutIDs, want) {
				t.Fatalf("lockedRolloutIDs = %v, want %v", db.lockedRolloutIDs, want)
			}
			if got := db.listForwardCalls.Load(); got != 1 {
				t.Fatalf("ListForwardRolloutChanges calls = %d, want 1", got)
			}
			if got := db.clearFailedCalls.Load(); got != 1 {
				t.Fatalf("ClearFailedRolloutChanges calls = %d, want 1", got)
			}
		})
	}
}

func legacySequentialRuntimeRolloutSweep(ctx context.Context, s *RuntimeRolloutService, now time.Time) error {
	if err := s.sweepBlocked(ctx, now); err != nil {
		return err
	}
	if err := s.reconcileCancelledRollouts(ctx, now); err != nil {
		return err
	}
	if err := s.notifyFailedAutoBuilds(ctx, now); err != nil {
		return err
	}
	if err := s.sweepWhenIdleImages(ctx, now); err != nil {
		return err
	}
	if err := s.sweepRollbacks(ctx, now); err != nil {
		return err
	}
	if err := s.sweepForward(ctx, now); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ClearFailedRolloutChanges(ctx, sqlc.ClearFailedRolloutChangesParams{MaxRows: runtimeRolloutBatch})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
				TenantID: row.TenantID, RolloutID: row.RolloutID, InstanceID: row.ID,
				Status: row.Status, OperationID: row.OperationID, AppliedMutationSeq: row.RuntimeVersionMutationSeq,
			}); err != nil {
				return err
			}
			if err := s.auditFailedRolloutCleanup(ctx, q, row.TenantID, row.ID, row.RolloutID, row.PendingRuntimeVersionID.String); err != nil {
				return err
			}
		}
		return nil
	})
}

func BenchmarkRuntimeRolloutSweep(b *testing.B) {
	const rttDelay = time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	b.Run("IdleSweep/Before_Sequential_7Txs_21RTTs", func(b *testing.B) {
		db := &runtimeRolloutSweepFakeDB{skipHistory: true}
		st := &runtimeRolloutSweepFallbackStore{
			runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := newTestRolloutSweepService(st)

		b.ResetTimer()
		for range b.N {
			if err := legacySequentialRuntimeRolloutSweep(ctx, svc, now); err != nil {
				b.Fatalf("legacySequentialRuntimeRolloutSweep: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})

	b.Run("IdleSweep/After_WithScopeReadBatch_2Txs_4RTTs", func(b *testing.B) {
		db := &runtimeRolloutSweepFakeDB{skipHistory: true}
		st := &runtimeRolloutSweepBatchStore{
			runtimeRolloutSweepBaseStore: runtimeRolloutSweepBaseStore{
				db:          db,
				rttDelay:    rttDelay,
				skipHistory: true,
			},
		}
		svc := newTestRolloutSweepService(st)

		b.ResetTimer()
		for range b.N {
			if err := svc.Sweep(ctx, now); err != nil {
				b.Fatalf("Sweep: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.totalTxs())/float64(b.N), "txs/op")
	})
}
