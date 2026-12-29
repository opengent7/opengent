package lifecycle

import (
	"context"
	"encoding/json"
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
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errSweepIdleBatchQueued = errors.New("sweep-idle test: query queued into read batch")

type sweepIdleCapturedQuery struct {
	sql  string
	args []any
}

type sweepIdleCaptureDBTX struct {
	queries []sweepIdleCapturedQuery
}

func (c *sweepIdleCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, sweepIdleCapturedQuery{sql: sql, args: args})
	return pgconn.CommandTag{}, errSweepIdleBatchQueued
}

func (c *sweepIdleCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, sweepIdleCapturedQuery{sql: sql, args: args})
	return nil, errSweepIdleBatchQueued
}

func (c *sweepIdleCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, sweepIdleCapturedQuery{sql: sql, args: args})
	return sweepIdleErrRow{err: errSweepIdleBatchQueued}
}

type sweepIdleReplayDBTX struct {
	db       *sweepIdleFakeDB
	captured []sweepIdleCapturedQuery
	used     int
}

func (r *sweepIdleReplayDBTX) next(sql string, args []any) (sweepIdleCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return sweepIdleCapturedQuery{}, fmt.Errorf("replay exhausted at %d: %s", r.used, sql)
	}
	got := r.captured[r.used]
	if got.sql != sql {
		return sweepIdleCapturedQuery{}, fmt.Errorf("replay sql mismatch at %d", r.used)
	}
	if !reflect.DeepEqual(got.args, args) {
		return sweepIdleCapturedQuery{}, fmt.Errorf("replay args mismatch at %d: captured=%#v replay=%#v", r.used, got.args, args)
	}
	r.used++
	return got, nil
}

func (r *sweepIdleReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *sweepIdleReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *sweepIdleReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.next(sql, args)
	if err != nil {
		return sweepIdleErrRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type sweepIdleErrRow struct{ err error }

func (r sweepIdleErrRow) Scan(...any) error { return r.err }

type sweepIdleStructRows[T any] struct {
	pgx.Rows
	rows []T
	idx  int
}

func (r *sweepIdleStructRows[T]) Close()     {}
func (r *sweepIdleStructRows[T]) Err() error { return nil }
func (r *sweepIdleStructRows[T]) CommandTag() pgconn.CommandTag {
	return pgconn.NewCommandTag("SELECT")
}
func (r *sweepIdleStructRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *sweepIdleStructRows[T]) RawValues() [][]byte                          { return nil }
func (r *sweepIdleStructRows[T]) Conn() *pgx.Conn                              { return nil }
func (r *sweepIdleStructRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *sweepIdleStructRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *sweepIdleStructRows[T]) Scan(dest ...any) error {
	rv := reflect.ValueOf(r.rows[r.idx-1])
	if len(dest) != rv.NumField() {
		return fmt.Errorf("scan dest len %d != struct %T fields %d", len(dest), r.rows[r.idx-1], rv.NumField())
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(rv.Field(i))
	}
	return nil
}

type sweepIdleRecordedRiverInsert struct {
	Kind      string
	Queue     string
	Args      CapabilityDrainReleaseArgs
	UniqueKey []byte
}

type sweepIdleFakeDB struct {
	mu sync.Mutex

	probeHolders  []sqlc.CapabilityDrainHolder
	txHolders     []sqlc.CapabilityDrainHolder
	drainProbeErr error
	drainTxErr    error
	drainFn       func(call int, staleBefore pgtype.Timestamptz) ([]sqlc.CapabilityDrainHolder, error)
	riverErr      error

	stuckInstances []sqlc.ListStuckDeletingInstanceCandidatesRow
	stuckErr       error
	stuckFn        func(call int, afterAt pgtype.Timestamptz, afterID pgtype.Text, maxRows int32) ([]sqlc.ListStuckDeletingInstanceCandidatesRow, error)

	lockInstanceFn func(tenantID, id string) (sqlc.AgentInstance, error)

	skipHistory bool

	events            []string
	drainStaleBefores []pgtype.Timestamptz
	stuckAfterAts     []pgtype.Timestamptz
	stuckAfterIDs     []pgtype.Text
	stuckMaxRows      []int32
	lockedIDs         []string
	riverInserts      []sweepIdleRecordedRiverInsert

	queries         atomic.Int64
	drainQueryCalls atomic.Int64
	stuckQueryCalls atomic.Int64
	riverCalls      atomic.Int64
}

func (db *sweepIdleFakeDB) recordEvent(ev string) {
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	db.events = append(db.events, ev)
	db.mu.Unlock()
}

func (db *sweepIdleFakeDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	return pgconn.NewCommandTag("OK"), nil
}

func (db *sweepIdleFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "ListPendingCapabilityDrainHoldersScope"):
		call := int(db.drainQueryCalls.Add(1))
		var staleBefore pgtype.Timestamptz
		if len(args) >= 2 {
			staleBefore, _ = args[1].(pgtype.Timestamptz)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.drainStaleBefores = append(db.drainStaleBefores, staleBefore)
			if call == 1 {
				db.events = append(db.events, "drain_probe")
			} else {
				db.events = append(db.events, "drain_tx_reread")
			}
			db.mu.Unlock()
		}
		if db.drainFn != nil {
			rows, err := db.drainFn(call, staleBefore)
			if err != nil {
				return nil, err
			}
			return &sweepIdleStructRows[sqlc.CapabilityDrainHolder]{rows: rows}, nil
		}
		if call == 1 {
			if db.drainProbeErr != nil {
				return nil, db.drainProbeErr
			}
			return &sweepIdleStructRows[sqlc.CapabilityDrainHolder]{rows: db.probeHolders}, nil
		}
		if db.drainTxErr != nil {
			return nil, db.drainTxErr
		}
		rows := db.txHolders
		if rows == nil {
			rows = db.probeHolders
		}
		return &sweepIdleStructRows[sqlc.CapabilityDrainHolder]{rows: rows}, nil

	case strings.Contains(sql, "ListStuckDeletingInstanceCandidates"):
		call := int(db.stuckQueryCalls.Add(1))
		var (
			afterAt pgtype.Timestamptz
			afterID pgtype.Text
			maxRows int32
		)
		if len(args) >= 4 {
			afterAt, _ = args[1].(pgtype.Timestamptz)
			afterID, _ = args[2].(pgtype.Text)
			maxRows, _ = args[3].(int32)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.events = append(db.events, "stuck_deleting")
			db.stuckAfterAts = append(db.stuckAfterAts, afterAt)
			db.stuckAfterIDs = append(db.stuckAfterIDs, afterID)
			db.stuckMaxRows = append(db.stuckMaxRows, maxRows)
			db.mu.Unlock()
		}
		if db.stuckFn != nil {
			rows, err := db.stuckFn(call, afterAt, afterID, maxRows)
			if err != nil {
				return nil, err
			}
			return &sweepIdleStructRows[sqlc.ListStuckDeletingInstanceCandidatesRow]{rows: rows}, nil
		}
		if db.stuckErr != nil {
			return nil, db.stuckErr
		}
		return &sweepIdleStructRows[sqlc.ListStuckDeletingInstanceCandidatesRow]{rows: db.stuckInstances}, nil

	case strings.Contains(sql, "river_job"):
		db.riverCalls.Add(1)
		if db.riverErr != nil {
			return nil, db.riverErr
		}
		return db.handleRiverInsert(args...)

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (db *sweepIdleFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "server_version_num") || strings.Contains(sql, "version()"):
		return capFanoutVersionRow{}
	case strings.Contains(sql, "LockInstance"):
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		if !db.skipHistory {
			db.mu.Lock()
			db.lockedIDs = append(db.lockedIDs, id)
			db.mu.Unlock()
		}
		if db.lockInstanceFn != nil {
			inst, err := db.lockInstanceFn(tenantID, id)
			if err != nil {
				return sweepIdleErrRow{err: err}
			}
			return structScanRow{val: inst}
		}
		return sweepIdleErrRow{err: pgx.ErrNoRows}
	default:
		return sweepIdleErrRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (db *sweepIdleFakeDB) handleRiverInsert(args ...any) (pgx.Rows, error) {
	var (
		kinds   []string
		queues  []string
		rawArgs [][]byte
		ukeys   [][]byte
	)
	for _, a := range args {
		switch v := a.(type) {
		case []string:
			if len(v) > 0 && v[0] == (CapabilityDrainReleaseArgs{}).Kind() {
				kinds = v
			} else if len(v) > 0 && (v[0] == QueueCapabilityAutoRestart || v[0] == "default") {
				queues = v
			}
		case [][]byte:
			if len(v) > 0 && len(v[0]) > 0 && v[0][0] == '{' && rawArgs == nil {
				rawArgs = v
			} else if len(v) > 0 && ukeys == nil {
				allNonJSON := true
				for _, b := range v {
					if len(b) > 0 && json.Valid(b) {
						allNonJSON = false
						break
					}
				}
				if allNonJSON {
					ukeys = v
				}
			}
		}
	}
	n := len(kinds)
	if n == 0 {
		n = 1
	}
	now := time.Now().UTC()
	rows := make([][]any, n)
	for i := range n {
		kind := (CapabilityDrainReleaseArgs{}).Kind()
		if i < len(kinds) {
			kind = kinds[i]
		}
		queue := QueueCapabilityAutoRestart
		if i < len(queues) {
			queue = queues[i]
		}
		argBytes := []byte(`{}`)
		if i < len(rawArgs) {
			argBytes = rawArgs[i]
		}
		var ukey []byte
		if i < len(ukeys) {
			ukey = slices.Clone(ukeys[i])
		}
		var decoded CapabilityDrainReleaseArgs
		_ = json.Unmarshal(argBytes, &decoded)
		if !db.skipHistory {
			db.mu.Lock()
			db.riverInserts = append(db.riverInserts, sweepIdleRecordedRiverInsert{
				Kind:      kind,
				Queue:     queue,
				Args:      decoded,
				UniqueKey: ukey,
			})
			db.mu.Unlock()
		}
		rows[i] = []any{
			int64(i + 1), argBytes, int16(0), nil, nil, now, nil, nil,
			kind, int16(25), []byte(`{}`), int16(1), queue, "available", now, nil, nil, nil, false,
		}
	}
	return &capFanoutFakeRows{rows: rows}, nil
}

type sweepIdleCountingDBTX struct {
	db     *sweepIdleFakeDB
	onCall func()
}

func (c *sweepIdleCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *sweepIdleCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *sweepIdleCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type sweepIdleFakeTx struct {
	pgx.Tx
	db     *sweepIdleFakeDB
	onCall func()
}

func (t *sweepIdleFakeTx) Conn() *pgx.Conn { return nil }

func (t *sweepIdleFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.onCall()
	return t.db.Exec(ctx, sql, args...)
}

func (t *sweepIdleFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.onCall()
	return t.db.Query(ctx, sql, args...)
}

func (t *sweepIdleFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	t.onCall()
	return t.db.QueryRow(ctx, sql, args...)
}

type sweepIdleBaseStore struct {
	db          *sweepIdleFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	writeTxCalls   atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *sweepIdleBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *sweepIdleBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&sweepIdleCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *sweepIdleBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	tx := &sweepIdleFakeTx{db: s.db, onCall: func() { s.addRTT(1) }}
	err := fn(sqlc.New(&sweepIdleCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), tx)
	s.addRTT(1)
	return err
}

type sweepIdleFallbackStore struct {
	sweepIdleBaseStore
}

type sweepIdleBatchStore struct {
	sweepIdleBaseStore
}

func (s *sweepIdleBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &sweepIdleCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSweepIdleBatchQueued) {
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

	s.addRTT(1)

	repDB := &sweepIdleReplayDBTX{db: s.db, captured: capDB.queries}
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

type stubIdleSweeper struct {
	fn func(ctx context.Context, now time.Time) error
}

func (s stubIdleSweeper) SweepIdle(ctx context.Context, now time.Time) error {
	if s.fn != nil {
		return s.fn(ctx, now)
	}
	return nil
}

func newSweepIdleTestController(tb testing.TB, st Store) *Controller {
	tb.Helper()
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		tb.Fatalf("river.NewClient: %v", err)
	}
	ctrl := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  st,
	})
	ctrl.queue = &Queue{client: riverClient, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return ctrl
}

func TestEnqueuePendingDrainHoldersReadBatch(t *testing.T) {
	fixedNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { timeNow = origNow })

	t.Run("idle_zero_holders_uses_1rtt_read_batch_and_zero_write_tx", func(t *testing.T) {
		db := &sweepIdleFakeDB{}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("enqueuePendingDrainHolders: %v", err)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 0 {
			t.Fatalf("WithScope calls = %d, want 0", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
		if got := st.writeTxCalls.Load(); got != 0 {
			t.Fatalf("writeTxCalls = %d, want 0", got)
		}
		if got := st.rtts.Load(); got != 1 {
			t.Fatalf("RTTs = %d, want 1", got)
		}
		if got := db.drainQueryCalls.Load(); got != 1 {
			t.Fatalf("ListPendingCapabilityDrainHoldersScope calls = %d, want 1", got)
		}
		if got := db.riverCalls.Load(); got != 0 {
			t.Fatalf("river insert calls = %d, want 0", got)
		}
		wantScope := store.Scope{Platform: true, ReadOnly: true}
		if !slices.Equal(st.batchScopes, []store.Scope{wantScope}) {
			t.Fatalf("batchScopes = %+v, want [%+v]", st.batchScopes, wantScope)
		}
		if !slices.Equal(st.batchStepCounts, []int{1}) {
			t.Fatalf("batchStepCounts = %v, want [1]", st.batchStepCounts)
		}
		wantStaleBefore := fixedNow.Add(-staleCapabilityDrainHolderAge)
		if len(db.drainStaleBefores) != 1 || !db.drainStaleBefores[0].Valid || !db.drainStaleBefores[0].Time.Equal(wantStaleBefore) {
			t.Fatalf("drainStaleBefores = %+v, want [%v]", db.drainStaleBefores, wantStaleBefore)
		}
	})

	t.Run("non_empty_rereads_inside_write_tx_and_enqueues_via_river", func(t *testing.T) {
		db := &sweepIdleFakeDB{
			probeHolders: []sqlc.CapabilityDrainHolder{
				{
					TenantID:    "tnt_1",
					InstanceID:  "ins_1",
					RunOpID:     "op_run_1",
					Holder:      "h_1",
					RestartOpID: "op_rst_stale_probe",
				},
			},
			txHolders: []sqlc.CapabilityDrainHolder{
				{
					TenantID:    "tnt_1",
					InstanceID:  "ins_1",
					RunOpID:     "op_run_1",
					Holder:      "h_1",
					RestartOpID: "op_rst_fresh_tx",
				},
				{
					TenantID:    "tnt_2",
					InstanceID:  "ins_2",
					RunOpID:     "op_run_2",
					Holder:      "h_2",
					RestartOpID: "",
				},
			},
		}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("enqueuePendingDrainHolders: %v", err)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.withTxCalls.Load(); got != 1 {
			t.Fatalf("WithScopeTx calls = %d, want 1", got)
		}
		if got := st.writeTxCalls.Load(); got != 1 {
			t.Fatalf("writeTxCalls = %d, want 1", got)
		}
		if got := db.drainQueryCalls.Load(); got != 2 {
			t.Fatalf("ListPendingCapabilityDrainHoldersScope calls = %d, want 2 (1 probe + 1 in-tx re-read)", got)
		}
		wantTxScopes := []store.Scope{{Platform: true}}
		if !slices.Equal(st.withTxScopes, wantTxScopes) {
			t.Fatalf("withTxScopes = %+v, want %+v", st.withTxScopes, wantTxScopes)
		}
		if len(db.riverInserts) != 2 {
			t.Fatalf("riverInserts = %d, want 2: %+v", len(db.riverInserts), db.riverInserts)
		}
		if got := db.riverCalls.Load(); got != 1 {
			t.Fatalf("riverCalls = %d, want 1 (batched via InsertManyTx)", got)
		}
		wantArgs := []CapabilityDrainReleaseArgs{
			{TenantID: "tnt_1", InstanceID: "ins_1", RunOpID: "op_run_1", Holder: "h_1", RestartOpID: "op_rst_fresh_tx"},
			{TenantID: "tnt_2", InstanceID: "ins_2", RunOpID: "op_run_2", Holder: "h_2", RestartOpID: ""},
		}
		for i, want := range wantArgs {
			got := db.riverInserts[i]
			if got.Kind != (CapabilityDrainReleaseArgs{}).Kind() {
				t.Fatalf("insert[%d] kind = %q, want %q", i, got.Kind, (CapabilityDrainReleaseArgs{}).Kind())
			}
			if got.Queue != QueueCapabilityAutoRestart {
				t.Fatalf("insert[%d] queue = %q, want %q", i, got.Queue, QueueCapabilityAutoRestart)
			}
			if got.Args != want {
				t.Fatalf("insert[%d] args = %+v, want %+v (must use in-tx re-read)", i, got.Args, want)
			}
			if len(got.UniqueKey) == 0 {
				t.Fatalf("insert[%d] unique key must be populated", i)
			}
		}
	})

	t.Run("probe_non_empty_reread_empty_enqueues_nothing", func(t *testing.T) {
		db := &sweepIdleFakeDB{
			probeHolders: []sqlc.CapabilityDrainHolder{
				{TenantID: "tnt_1", InstanceID: "ins_1", RunOpID: "op_run_1", Holder: "h_1"},
			},
			txHolders: []sqlc.CapabilityDrainHolder{},
		}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("enqueuePendingDrainHolders: %v", err)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.withTxCalls.Load(); got != 1 {
			t.Fatalf("WithScopeTx calls = %d, want 1", got)
		}
		if got := len(db.riverInserts); got != 0 {
			t.Fatalf("riverInserts = %d, want 0", got)
		}
	})

	t.Run("probe_error_propagates_without_starting_write_tx", func(t *testing.T) {
		boom := errors.New("drain probe timeout")
		db := &sweepIdleFakeDB{drainProbeErr: boom}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		err := ctrl.enqueuePendingDrainHolders(context.Background())
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if !strings.Contains(err.Error(), "list pending drain holders") {
			t.Fatalf("err = %q, want wrapped context", err.Error())
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0 on probe error", got)
		}
		if got := len(db.riverInserts); got != 0 {
			t.Fatalf("riverInserts = %d, want 0", got)
		}
	})

	t.Run("fallback_store_only_parity", func(t *testing.T) {
		dbIdle := &sweepIdleFakeDB{}
		stIdle := &sweepIdleFallbackStore{sweepIdleBaseStore: sweepIdleBaseStore{db: dbIdle}}
		ctrlIdle := newSweepIdleTestController(t, stIdle)
		if err := ctrlIdle.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("idle fallback: %v", err)
		}
		if got := stIdle.withScopeCalls.Load(); got != 1 {
			t.Fatalf("idle fallback WithScope calls = %d, want 1", got)
		}
		if got := stIdle.withTxCalls.Load(); got != 0 {
			t.Fatalf("idle fallback WithScopeTx calls = %d, want 0", got)
		}
		wantReadScope := []store.Scope{{Platform: true, ReadOnly: true}}
		if !slices.Equal(stIdle.withScopeScopes, wantReadScope) {
			t.Fatalf("idle fallback scopes = %+v, want %+v", stIdle.withScopeScopes, wantReadScope)
		}

		dbActive := &sweepIdleFakeDB{
			probeHolders: []sqlc.CapabilityDrainHolder{
				{TenantID: "tnt_fb", InstanceID: "ins_fb", RunOpID: "op_fb", Holder: "h_fb", RestartOpID: "op_rst_fb"},
			},
		}
		stActive := &sweepIdleFallbackStore{sweepIdleBaseStore: sweepIdleBaseStore{db: dbActive}}
		ctrlActive := newSweepIdleTestController(t, stActive)
		if err := ctrlActive.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("active fallback: %v", err)
		}
		if got := stActive.withScopeCalls.Load(); got != 1 || stActive.withTxCalls.Load() != 1 {
			t.Fatalf("active fallback calls: withScope=%d withTx=%d, want 1/1", stActive.withScopeCalls.Load(), stActive.withTxCalls.Load())
		}
		if got := len(dbActive.riverInserts); got != 1 || dbActive.riverInserts[0].Args.RestartOpID != "op_rst_fb" {
			t.Fatalf("active fallback riverInserts = %+v, want 1 insert for op_rst_fb", dbActive.riverInserts)
		}
	})
}

func TestSweepStuckDeletingReadBatchAndCursorWrapAround(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("idle_uses_1rtt_read_batch", func(t *testing.T) {
		db := &sweepIdleFakeDB{}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.sweepStuckDeleting(context.Background(), now); err != nil {
			t.Fatalf("sweepStuckDeleting: %v", err)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 0 {
			t.Fatalf("WithScope calls = %d, want 0", got)
		}
		if got := st.rtts.Load(); got != 1 {
			t.Fatalf("RTTs = %d, want 1", got)
		}
		wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
		if !slices.Equal(st.batchScopes, wantScopes) {
			t.Fatalf("batchScopes = %+v, want %+v", st.batchScopes, wantScopes)
		}
	})

	t.Run("fallback_store_only_parity", func(t *testing.T) {
		db := &sweepIdleFakeDB{}
		st := &sweepIdleFallbackStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.sweepStuckDeleting(context.Background(), now); err != nil {
			t.Fatalf("sweepStuckDeleting fallback: %v", err)
		}
		if got := st.withScopeCalls.Load(); got != 1 {
			t.Fatalf("WithScope calls = %d, want 1", got)
		}
		wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
		if !slices.Equal(st.withScopeScopes, wantScopes) {
			t.Fatalf("withScopeScopes = %+v, want %+v", st.withScopeScopes, wantScopes)
		}
	})

	t.Run("cursor_wrap_around_and_page_limit", func(t *testing.T) {
		origBatch, origMaxPages := stuckDeletingBatch, stuckDeletingMaxPages
		stuckDeletingBatch = 2
		stuckDeletingMaxPages = 10
		t.Cleanup(func() {
			stuckDeletingBatch = origBatch
			stuckDeletingMaxPages = origMaxPages
		})

		t1 := pgtype.Timestamptz{Time: now.Add(-4 * time.Hour), Valid: true}
		t2 := pgtype.Timestamptz{Time: now.Add(-3 * time.Hour), Valid: true}
		t3 := pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true}
		t4 := pgtype.Timestamptz{Time: now.Add(-1 * time.Hour), Valid: true}
		all := []sqlc.ListStuckDeletingInstanceCandidatesRow{
			{ID: "ins_1", TenantID: "tnt_1", StateChangedAt: t1},
			{ID: "ins_2", TenantID: "tnt_1", StateChangedAt: t2},
			{ID: "ins_3", TenantID: "tnt_1", StateChangedAt: t3},
			{ID: "ins_4", TenantID: "tnt_1", StateChangedAt: t4},
		}

		db := &sweepIdleFakeDB{
			stuckFn: func(_ int, afterAt pgtype.Timestamptz, afterID pgtype.Text, maxRows int32) ([]sqlc.ListStuckDeletingInstanceCandidatesRow, error) {
				var out []sqlc.ListStuckDeletingInstanceCandidatesRow
				for _, inst := range all {
					if afterAt.Valid && afterID.Valid {
						if inst.StateChangedAt.Time.Before(afterAt.Time) {
							continue
						}
						if inst.StateChangedAt.Time.Equal(afterAt.Time) && inst.ID <= afterID.String {
							continue
						}
					}
					out = append(out, inst)
					if len(out) >= int(maxRows) {
						break
					}
				}
				return out, nil
			},
		}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)
		ctrl.stuckAfterStateChangedAt = t2
		ctrl.stuckAfterID = pgtype.Text{String: "ins_2", Valid: true}

		if err := ctrl.sweepStuckDeleting(context.Background(), now); err != nil {
			t.Fatalf("sweepStuckDeleting wrap-around: %v", err)
		}
		if got := st.batchCalls.Load(); got != 3 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 3 (page1=[3,4], page2=[], wrapped page3=[1,2])", got)
		}
		if got := st.withScopeCalls.Load(); got != 0 {
			t.Fatalf("WithScope calls = %d, want 0", got)
		}
		wantAfterIDs := []pgtype.Text{
			{String: "ins_2", Valid: true},
			{String: "ins_4", Valid: true},
			{},
		}
		if !slices.Equal(db.stuckAfterIDs, wantAfterIDs) {
			t.Fatalf("stuckAfterIDs = %+v, want %+v", db.stuckAfterIDs, wantAfterIDs)
		}
		if !slices.Equal(db.stuckMaxRows, []int32{2, 2, 2}) {
			t.Fatalf("stuckMaxRows = %v, want [2 2 2]", db.stuckMaxRows)
		}
		wantLocked := []string{"ins_3", "ins_4", "ins_1"}
		if !slices.Equal(db.lockedIDs, wantLocked) {
			t.Fatalf("lockedIDs = %v, want %v (must stop at wrap boundary ins_2)", db.lockedIDs, wantLocked)
		}
		if ctrl.stuckAfterStateChangedAt.Valid || ctrl.stuckAfterID.Valid {
			t.Fatalf("cursor after wrap boundary = (%+v, %+v), want reset", ctrl.stuckAfterStateChangedAt, ctrl.stuckAfterID)
		}

		stuckDeletingMaxPages = 1
		db2 := &sweepIdleFakeDB{stuckFn: db.stuckFn}
		st2 := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db2}}
		ctrl2 := newSweepIdleTestController(t, st2)
		if err := ctrl2.sweepStuckDeleting(context.Background(), now); err != nil {
			t.Fatalf("sweepStuckDeleting maxPages: %v", err)
		}
		if got := st2.batchCalls.Load(); got != 1 {
			t.Fatalf("maxPages=1 WithScopeReadBatch calls = %d, want 1", got)
		}
		if !slices.Equal(db2.lockedIDs, []string{"ins_1", "ins_2"}) {
			t.Fatalf("maxPages=1 lockedIDs = %v, want [ins_1 ins_2]", db2.lockedIDs)
		}
		if !ctrl2.stuckAfterID.Valid || ctrl2.stuckAfterID.String != "ins_2" {
			t.Fatalf("maxPages=1 saved cursor = %+v, want ins_2", ctrl2.stuckAfterID)
		}
	})

	t.Run("runs_strictly_after_idle_service", func(t *testing.T) {
		db := &sweepIdleFakeDB{}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)
		ctrl.SetIdleSweeper(stubIdleSweeper{fn: func(_ context.Context, _ time.Time) error {
			db.recordEvent("idle_sweep")
			return nil
		}})

		if err := ctrl.sweepIdle(context.Background()); err != nil {
			t.Fatalf("sweepIdle: %v", err)
		}
		wantOrder := []string{"drain_probe", "idle_sweep", "stuck_deleting"}
		if !slices.Equal(db.events, wantOrder) {
			t.Fatalf("execution order = %v, want %v", db.events, wantOrder)
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("controller WithScopeReadBatch calls = %d, want 2 (drain + stuck deleting)", got)
		}
		if got := st.rtts.Load(); got != 2 {
			t.Fatalf("controller DB RTTs = %d, want 2", got)
		}
		if got := st.writeTxCalls.Load(); got != 0 {
			t.Fatalf("controller writeTxCalls = %d, want 0", got)
		}
	})
}

func TestControllerSweepIdleErrorIsolationMatrix(t *testing.T) {
	drainBoom := errors.New("drain probe failed")
	idleBoom := errors.New("idle sweep failed")
	stuckBoom := errors.New("stuck deleting failed")

	cases := []struct {
		name      string
		drainErr  error
		idleErr   error
		stuckErr  error
		wantErr   error
		wantOrder []string
	}{
		{
			name:      "all_succeed",
			wantErr:   nil,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
		{
			name:      "drain_fails_idle_and_stuck_still_run",
			drainErr:  drainBoom,
			wantErr:   nil,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
		{
			name:      "idle_fails_stuck_still_runs_and_idle_error_returned",
			idleErr:   idleBoom,
			wantErr:   idleBoom,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
		{
			name:      "stuck_fails_error_returned",
			stuckErr:  stuckBoom,
			wantErr:   stuckBoom,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
		{
			name:      "both_idle_and_stuck_fail_idle_takes_precedence",
			idleErr:   idleBoom,
			stuckErr:  stuckBoom,
			wantErr:   idleBoom,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
		{
			name:      "all_three_fail_idle_takes_precedence",
			drainErr:  drainBoom,
			idleErr:   idleBoom,
			stuckErr:  stuckBoom,
			wantErr:   idleBoom,
			wantOrder: []string{"drain_probe", "idle_sweep", "stuck_deleting"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := &sweepIdleFakeDB{
				drainProbeErr: tc.drainErr,
				stuckErr:      tc.stuckErr,
			}
			st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
			ctrl := newSweepIdleTestController(t, st)
			ctrl.SetIdleSweeper(stubIdleSweeper{fn: func(_ context.Context, _ time.Time) error {
				db.recordEvent("idle_sweep")
				return tc.idleErr
			}})

			err := ctrl.sweepIdle(context.Background())
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("sweepIdle error = %v, want nil", err)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("sweepIdle error = %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(db.events, tc.wantOrder) {
				t.Fatalf("events = %v, want %v", db.events, tc.wantOrder)
			}
			if got := st.withTxCalls.Load(); got != 0 {
				t.Fatalf("WithScopeTx calls = %d, want 0", got)
			}
		})
	}
}

func TestEnqueuePendingDrainHoldersBatchChunkingAndCancel(t *testing.T) {
	fixedNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	origNow := timeNow
	timeNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { timeNow = origNow })

	t.Run("1001_holders_chunked_500_500_1_with_unique_opts", func(t *testing.T) {
		holders := make([]sqlc.CapabilityDrainHolder, 1001)
		for i := range holders {
			holders[i] = sqlc.CapabilityDrainHolder{
				TenantID:    "tnt_chunk",
				InstanceID:  fmt.Sprintf("ins_%04d", i),
				RunOpID:     fmt.Sprintf("op_run_%04d", i),
				Holder:      fmt.Sprintf("idle:op_%04d", i),
				RestartOpID: fmt.Sprintf("op_rst_%04d", i),
			}
		}
		db := &sweepIdleFakeDB{probeHolders: holders, txHolders: holders}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		if err := ctrl.enqueuePendingDrainHolders(context.Background()); err != nil {
			t.Fatalf("enqueuePendingDrainHolders: %v", err)
		}
		if got := db.riverCalls.Load(); got != 3 {
			t.Fatalf("riverCalls = %d, want 3 (chunks of 500, 500, 1)", got)
		}
		if len(db.riverInserts) != 1001 {
			t.Fatalf("riverInserts = %d, want 1001", len(db.riverInserts))
		}
		for i, ins := range db.riverInserts {
			if ins.Queue != QueueCapabilityAutoRestart || len(ins.UniqueKey) == 0 {
				t.Fatalf("insert[%d] queue=%q ukeyLen=%d, want %q and non-empty UniqueKey",
					i, ins.Queue, len(ins.UniqueKey), QueueCapabilityAutoRestart)
			}
		}
	})

	t.Run("cancelled_context_aborts_before_insertMany", func(t *testing.T) {
		holders := []sqlc.CapabilityDrainHolder{
			{TenantID: "tnt_c", InstanceID: "ins_c", RunOpID: "op_c", Holder: "idle:c"},
		}
		db := &sweepIdleFakeDB{probeHolders: holders, txHolders: holders}
		st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
		ctrl := newSweepIdleTestController(t, st)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := ctrl.enqueuePendingDrainHolders(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := db.riverCalls.Load(); got != 0 {
			t.Fatalf("riverCalls = %d, want 0 on cancelled ctx", got)
		}
	})
}

func TestSweepStuckDeletingSkipsNonEligibleWithoutWriteTx(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	candidates := []sqlc.ListStuckDeletingInstanceCandidatesRow{
		{
			ID:                "ins_1_live",
			TenantID:          "tnt_1",
			StateChangedAt:    pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			ActiveOpID:        "op_1",
			ActiveOpType:      OpPurge,
			ActiveOpUpdatedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			JobLive:           true,
		},
		{
			ID:             "ins_2_non_purge",
			TenantID:       "tnt_1",
			StateChangedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			ActiveOpID:     "op_2",
			ActiveOpType:   OpStop,
		},
		{
			ID:                 "ins_3_active_backoff",
			TenantID:           "tnt_1",
			StateChangedAt:     pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			ActiveOpID:         "op_3",
			ActiveOpType:       OpPurge,
			ActiveOpUpdatedAt:  pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true},
			FailedCount:        1,
			JobDeadCount:       1,
			JobLastFinalizedAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Second), Valid: true},
		},
		{
			ID:             "ins_4_fresh_deleting",
			TenantID:       "tnt_1",
			StateChangedAt: pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true},
		},
		{
			ID:             "ins_5_failed_backoff",
			TenantID:       "tnt_1",
			StateChangedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			FailedCount:    3,
			LastFinishedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Minute), Valid: true},
		},
		{
			ID:                 "ins_6_eligible_active",
			TenantID:           "tnt_1",
			StateChangedAt:     pgtype.Timestamptz{Time: now.Add(-2 * time.Hour), Valid: true},
			ActiveOpID:         "op_6",
			ActiveOpType:       OpPurge,
			ActiveOpUpdatedAt:  pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true},
			FailedCount:        1,
			JobDeadCount:       1,
			JobLastFinalizedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true},
		},
		{
			ID:             "ins_7_eligible_no_op",
			TenantID:       "tnt_1",
			StateChangedAt: pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true},
			FailedCount:    1,
			LastFinishedAt: pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true},
		},
	}

	db := &sweepIdleFakeDB{stuckInstances: candidates}
	st := &sweepIdleBatchStore{sweepIdleBaseStore: sweepIdleBaseStore{db: db}}
	ctrl := newSweepIdleTestController(t, st)

	if err := ctrl.sweepStuckDeleting(context.Background(), now); err != nil {
		t.Fatalf("sweepStuckDeleting: %v", err)
	}
	if got := st.writeTxCalls.Load(); got != 2 {
		t.Fatalf("writeTxCalls = %d, want 2 (only ins_6_eligible_active and ins_7_eligible_no_op)", got)
	}
	wantLocked := []string{"ins_6_eligible_active", "ins_7_eligible_no_op"}
	if !slices.Equal(db.lockedIDs, wantLocked) {
		t.Fatalf("lockedIDs = %v, want %v", db.lockedIDs, wantLocked)
	}
}
