package service

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errIdleSweepBatchQueued = errors.New("idle-sweep test: query queued into read batch")

type idleSweepCapturedQuery struct {
	sql  string
	args []any
}

type idleSweepCaptureDBTX struct {
	queries []idleSweepCapturedQuery
}

func (c *idleSweepCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, idleSweepCapturedQuery{sql: sql, args: args})
	return pgconn.CommandTag{}, errIdleSweepBatchQueued
}

func (c *idleSweepCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, idleSweepCapturedQuery{sql: sql, args: args})
	return nil, errIdleSweepBatchQueued
}

func (c *idleSweepCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, idleSweepCapturedQuery{sql: sql, args: args})
	return idleErrRow{err: errIdleSweepBatchQueued}
}

type idleSweepReplayDBTX struct {
	db       *idleSweepFakeDB
	captured []idleSweepCapturedQuery
	used     int
}

func (r *idleSweepReplayDBTX) next(sql string, args []any) (idleSweepCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return idleSweepCapturedQuery{}, fmt.Errorf("replay exhausted at %d: %s", r.used, sql)
	}
	got := r.captured[r.used]
	if got.sql != sql {
		return idleSweepCapturedQuery{}, fmt.Errorf("replay sql mismatch at %d", r.used)
	}
	if !reflect.DeepEqual(got.args, args) {
		return idleSweepCapturedQuery{}, fmt.Errorf("replay args mismatch at %d: captured=%#v replay=%#v", r.used, got.args, args)
	}
	r.used++
	return got, nil
}

func (r *idleSweepReplayDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *idleSweepReplayDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q, err := r.next(sql, args)
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *idleSweepReplayDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q, err := r.next(sql, args)
	if err != nil {
		return idleErrRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type idleSweepFakeDB struct {
	mu sync.Mutex

	wakes         []sqlc.ListScheduledWakesRow
	wakesErr      error
	wakesFn       func(call int, before pgtype.Timestamptz) ([]sqlc.ListScheduledWakesRow, error)
	candidates    []sqlc.AgentInstance
	candidatesErr error
	candidatesFn  func(call int, arg sqlc.ListIdleCandidatesParams) ([]sqlc.AgentInstance, error)
	skipHistory   bool

	events        []string
	wakeBefores   []pgtype.Timestamptz
	candidateArgs []sqlc.ListIdleCandidatesParams
	touchedIDs    []string

	queries        atomic.Int64
	wakeQueryCalls atomic.Int64
	idleQueryCalls atomic.Int64
}

func (db *idleSweepFakeDB) recordEvent(ev string) {
	if db.skipHistory {
		return
	}
	db.mu.Lock()
	db.events = append(db.events, ev)
	db.mu.Unlock()
}

func (db *idleSweepFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db.queries.Add(1)
	if strings.Contains(sql, "TouchInstanceActivity") && len(args) >= 3 {
		if id, ok := args[2].(string); ok && !db.skipHistory {
			db.mu.Lock()
			db.touchedIDs = append(db.touchedIDs, id)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (db *idleSweepFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	switch {
	case strings.Contains(sql, "ListScheduledWakes"):
		call := int(db.wakeQueryCalls.Add(1))
		var before pgtype.Timestamptz
		if len(args) >= 1 {
			before, _ = args[0].(pgtype.Timestamptz)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.events = append(db.events, fmt.Sprintf("list_wakes#%d", call))
			db.wakeBefores = append(db.wakeBefores, before)
			db.mu.Unlock()
		}
		if db.wakesFn != nil {
			rows, err := db.wakesFn(call, before)
			if err != nil {
				return nil, err
			}
			return &structRows[sqlc.ListScheduledWakesRow]{rows: rows, idx: -1}, nil
		}
		if db.wakesErr != nil {
			return nil, db.wakesErr
		}
		return &structRows[sqlc.ListScheduledWakesRow]{rows: db.wakes, idx: -1}, nil

	case strings.Contains(sql, "ListIdleCandidates"):
		call := int(db.idleQueryCalls.Add(1))
		var arg sqlc.ListIdleCandidatesParams
		if len(args) >= 4 {
			arg.Cutoff, _ = args[0].(pgtype.Timestamptz)
			arg.AfterStateChangedAt, _ = args[1].(pgtype.Timestamptz)
			arg.AfterID, _ = args[2].(string)
			arg.MaxRows, _ = args[3].(int32)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.events = append(db.events, fmt.Sprintf("list_idle#%d", call))
			db.candidateArgs = append(db.candidateArgs, arg)
			db.mu.Unlock()
		}
		if db.candidatesFn != nil {
			rows, err := db.candidatesFn(call, arg)
			if err != nil {
				return nil, err
			}
			return &structRows[sqlc.AgentInstance]{rows: rows, idx: -1}, nil
		}
		if db.candidatesErr != nil {
			return nil, db.candidatesErr
		}
		return &structRows[sqlc.AgentInstance]{rows: db.candidates, idx: -1}, nil

	case strings.Contains(sql, "ListInstanceClasses"),
		strings.Contains(sql, "ListLifecyclePolicies"),
		strings.Contains(sql, "ListLifecyclePolicyLayers"):
		return idleEmptyRows{}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (db *idleSweepFakeDB) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	db.queries.Add(1)
	return idleErrRow{err: pgx.ErrNoRows}
}

type idleSweepCountingDBTX struct {
	db     *idleSweepFakeDB
	onCall func()
}

func (c *idleSweepCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *idleSweepCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *idleSweepCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type idleSweepBaseStore struct {
	Store
	db          *idleSweepFakeDB
	rttDelay    time.Duration
	skipHistory bool

	batchErrFn func(call int, stepCount int) error

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *idleSweepBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *idleSweepBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *idleSweepBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&idleSweepCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *idleSweepBaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

type idleSweepFallbackStore struct {
	idleSweepBaseStore
}

type idleSweepBatchStore struct {
	idleSweepBaseStore
}

func (s *idleSweepBatchStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	call := int(s.batchCalls.Add(1))
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &idleSweepCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errIdleSweepBatchQueued) {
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
	s.addRTT(1)
	if s.batchErrFn != nil {
		if err := s.batchErrFn(call, len(steps)); err != nil {
			return err
		}
	}

	repDB := &idleSweepReplayDBTX{db: s.db, captured: capDB.queries}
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

type recordingWaker struct {
	mu     sync.Mutex
	woken  []string
	errFor map[string]error
	onWake func(tenantID, instanceID string)
}

func (w *recordingWaker) WakeForSchedule(_ context.Context, tenantID, instanceID string) error {
	if w.onWake != nil {
		w.onWake(tenantID, instanceID)
	}
	w.mu.Lock()
	w.woken = append(w.woken, tenantID+"/"+instanceID)
	err := w.errFor[instanceID]
	w.mu.Unlock()
	return err
}

func (w *recordingWaker) snapshot() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := slices.Clone(w.woken)
	slices.Sort(out)
	return out
}

type recordingBusyActivity struct {
	mu      sync.Mutex
	checked []string
	onCheck func(inst sqlc.AgentInstance)
}

func (a *recordingBusyActivity) Activity(_ context.Context, inst sqlc.AgentInstance) (runtimeagent.Activity, error) {
	if a.onCheck != nil {
		a.onCheck(inst)
	}
	a.mu.Lock()
	a.checked = append(a.checked, inst.ID)
	a.mu.Unlock()
	return runtimeagent.Activity{Known: true, ActiveRuns: 1}, nil
}

func (a *recordingBusyActivity) snapshot() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := slices.Clone(a.checked)
	slices.Sort(out)
	return out
}

type idleSweepStoreMode struct {
	name      string
	usesBatch bool
	make      func(db *idleSweepFakeDB) (Store, *idleSweepBaseStore)
}

func idleSweepStoreModes() []idleSweepStoreMode {
	return []idleSweepStoreMode{
		{
			name:      "WithScopeReadBatch",
			usesBatch: true,
			make: func(db *idleSweepFakeDB) (Store, *idleSweepBaseStore) {
				st := &idleSweepBatchStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
				return st, &st.idleSweepBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			usesBatch: false,
			make: func(db *idleSweepFakeDB) (Store, *idleSweepBaseStore) {
				st := &idleSweepFallbackStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
				return st, &st.idleSweepBaseStore
			},
		},
	}
}

func sampleDurableIdleCandidate(id, tenantID string, stateChangedAt time.Time) sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:             id,
		TenantID:       tenantID,
		State:          string(domain.StateRunning),
		DesiredState:   "running",
		DataClass:      domain.DataClassDurable,
		StateChangedAt: pgtype.Timestamptz{Time: stateChangedAt, Valid: true},
	}
}

func TestIdleServiceSweepIdleReadBatch(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("idle_with_waker_uses_1rtt_combined_batch", func(t *testing.T) {
		t.Parallel()
		db := &idleSweepFakeDB{}
		st := &idleSweepBatchStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
		act := &recordingBusyActivity{}
		waker := &recordingWaker{}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetScheduledWaker(waker)

		if err := svc.SweepIdle(context.Background(), now); err != nil {
			t.Fatalf("SweepIdle: %v", err)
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
		if got := db.wakeQueryCalls.Load(); got != 1 {
			t.Fatalf("ListScheduledWakes calls = %d, want 1", got)
		}
		if got := db.idleQueryCalls.Load(); got != 1 {
			t.Fatalf("ListIdleCandidates calls = %d, want 1", got)
		}
		if !slices.Equal(st.batchStepCounts, []int{2}) {
			t.Fatalf("batchStepCounts = %v, want [2]", st.batchStepCounts)
		}
		wantScopes := []store.Scope{{Platform: true, ReadOnly: true}}
		if !slices.Equal(st.batchScopes, wantScopes) {
			t.Fatalf("batchScopes = %+v, want %+v", st.batchScopes, wantScopes)
		}
		wantWakeBefore := now.Add(scheduledWakeLead)
		if len(db.wakeBefores) != 1 || !db.wakeBefores[0].Time.Equal(wantWakeBefore) {
			t.Fatalf("wakeBefores = %+v, want [%v]", db.wakeBefores, wantWakeBefore)
		}
		wantCutoff := now.Add(-domain.MinIdleTimeoutMinutes * time.Minute)
		if len(db.candidateArgs) != 1 || !db.candidateArgs[0].Cutoff.Time.Equal(wantCutoff) || db.candidateArgs[0].MaxRows != idleBatch {
			t.Fatalf("candidateArgs = %+v, want cutoff=%v maxRows=%d", db.candidateArgs, wantCutoff, idleBatch)
		}
	})

	t.Run("idle_without_waker_uses_1rtt_candidates_only", func(t *testing.T) {
		t.Parallel()
		db := &idleSweepFakeDB{}
		st := &idleSweepBatchStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
		act := &recordingBusyActivity{}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))

		if err := svc.SweepIdle(context.Background(), now); err != nil {
			t.Fatalf("SweepIdle: %v", err)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.rtts.Load(); got != 1 {
			t.Fatalf("RTTs = %d, want 1", got)
		}
		if got := db.wakeQueryCalls.Load(); got != 0 {
			t.Fatalf("ListScheduledWakes calls = %d, want 0 when waker==nil", got)
		}
		if got := db.idleQueryCalls.Load(); got != 1 {
			t.Fatalf("ListIdleCandidates calls = %d, want 1", got)
		}
		if !slices.Equal(st.batchStepCounts, []int{1}) {
			t.Fatalf("batchStepCounts = %v, want [1]", st.batchStepCounts)
		}
	})

	t.Run("zero_wakes_reuses_first_page_and_paginates_via_read_batch", func(t *testing.T) {
		t.Parallel()
		page1 := make([]sqlc.AgentInstance, idleBatch)
		for i := range page1 {
			page1[i] = sqlc.AgentInstance{
				ID:             fmt.Sprintf("ins_p1_%04d", i),
				TenantID:       "tnt_1",
				State:          string(domain.StateRunning),
				DataClass:      domain.DataClassEphemeral,
				StateChangedAt: pgtype.Timestamptz{Time: now.Add(-time.Hour).Add(time.Duration(i) * time.Second), Valid: true},
			}
		}
		page2 := []sqlc.AgentInstance{
			{
				ID:             "ins_p2_0001",
				TenantID:       "tnt_1",
				State:          string(domain.StateRunning),
				DataClass:      domain.DataClassEphemeral,
				StateChangedAt: pgtype.Timestamptz{Time: now.Add(-30 * time.Minute), Valid: true},
			},
		}
		db := &idleSweepFakeDB{
			candidatesFn: func(call int, _ sqlc.ListIdleCandidatesParams) ([]sqlc.AgentInstance, error) {
				if call == 1 {
					return page1, nil
				}
				return page2, nil
			},
		}
		st := &idleSweepBatchStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
		svc := NewIdleService(st, nil, &recordingBusyActivity{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetScheduledWaker(&recordingWaker{})

		if err := svc.SweepIdle(context.Background(), now); err != nil {
			t.Fatalf("SweepIdle pagination: %v", err)
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 2 (1 combined + 1 page2)", got)
		}
		if !slices.Equal(st.batchStepCounts, []int{2, 1}) {
			t.Fatalf("batchStepCounts = %v, want [2 1]", st.batchStepCounts)
		}
		if got := st.rtts.Load(); got != 2 {
			t.Fatalf("RTTs = %d, want 2", got)
		}
		if got := db.idleQueryCalls.Load(); got != 2 {
			t.Fatalf("ListIdleCandidates calls = %d, want 2", got)
		}
		lastP1 := page1[len(page1)-1]
		if len(db.candidateArgs) != 2 {
			t.Fatalf("candidateArgs len = %d, want 2", len(db.candidateArgs))
		}
		if db.candidateArgs[1].AfterID != lastP1.ID || !db.candidateArgs[1].AfterStateChangedAt.Time.Equal(lastP1.StateChangedAt.Time) {
			t.Fatalf("page2 cursor = (%v, %q), want (%v, %q)",
				db.candidateArgs[1].AfterStateChangedAt, db.candidateArgs[1].AfterID,
				lastP1.StateChangedAt, lastP1.ID)
		}
	})

	t.Run("non_empty_wakes_run_first_and_refetch_fresh_page1", func(t *testing.T) {
		t.Parallel()
		old := now.Add(-3 * time.Hour)
		staleCand := sampleDurableIdleCandidate("ins_stale_pre_wake", "tnt_1", old)
		freshCand := sampleDurableIdleCandidate("ins_fresh_post_wake", "tnt_1", old)

		db := &idleSweepFakeDB{
			wakes: []sqlc.ListScheduledWakesRow{
				{TenantID: "tnt_1", ID: "ins_wake_1"},
				{TenantID: "tnt_2", ID: "ins_wake_2"},
			},
			candidatesFn: func(call int, _ sqlc.ListIdleCandidatesParams) ([]sqlc.AgentInstance, error) {
				if call == 1 {
					return []sqlc.AgentInstance{staleCand}, nil
				}
				return []sqlc.AgentInstance{freshCand}, nil
			},
		}
		st := &idleSweepBatchStore{idleSweepBaseStore: idleSweepBaseStore{db: db}}
		waker := &recordingWaker{
			errFor: map[string]error{"ins_wake_2": errors.New("wake failed warn-only")},
			onWake: func(_, id string) {
				db.recordEvent("wake:" + id)
			},
		}
		act := &recordingBusyActivity{
			onCheck: func(inst sqlc.AgentInstance) {
				db.recordEvent("check:" + inst.ID)
			},
		}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetScheduledWaker(waker)

		if err := svc.SweepIdle(context.Background(), now); err != nil {
			t.Fatalf("SweepIdle: %v", err)
		}
		if got := db.wakeQueryCalls.Load(); got != 1 {
			t.Fatalf("ListScheduledWakes calls = %d, want 1", got)
		}
		if got := db.idleQueryCalls.Load(); got != 2 {
			t.Fatalf("ListIdleCandidates calls = %d, want 2 (1 combined + 1 fresh post-wake re-fetch)", got)
		}
		if !slices.Equal(waker.snapshot(), []string{"tnt_1/ins_wake_1", "tnt_2/ins_wake_2"}) {
			t.Fatalf("woken = %v, want both scheduled wakes", waker.snapshot())
		}
		if !slices.Equal(act.snapshot(), []string{"ins_fresh_post_wake"}) {
			t.Fatalf("checked = %v, want ONLY [ins_fresh_post_wake] (stale pre-wake row must be discarded)", act.snapshot())
		}
		listIdle2Idx := slices.Index(db.events, "list_idle#2")
		wake1Idx := slices.Index(db.events, "wake:ins_wake_1")
		wake2Idx := slices.Index(db.events, "wake:ins_wake_2")
		checkIdx := slices.Index(db.events, "check:ins_fresh_post_wake")
		if listIdle2Idx == -1 || wake1Idx == -1 || wake2Idx == -1 || checkIdx == -1 {
			t.Fatalf("missing expected events in %v", db.events)
		}
		if wake1Idx >= listIdle2Idx || wake2Idx >= listIdle2Idx || listIdle2Idx >= checkIdx {
			t.Fatalf("wakes must complete before fresh idle re-fetch and checks: events=%v", db.events)
		}
		if len(st.batchStepCounts) < 2 || st.batchStepCounts[0] != 2 || st.batchStepCounts[1] != 1 {
			t.Fatalf("batchStepCounts = %v, want prefix [2, 1, ...]", st.batchStepCounts)
		}
	})
}

func TestIdleServiceSweepIdleCombinedBatchFailureFallback(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)
	wakeBoom := errors.New("list wakes failed")
	idleBoom := errors.New("list idle candidates failed")

	for _, mode := range idleSweepStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			t.Run("wakes_fail_idle_still_runs_and_returns_wake_error", func(t *testing.T) {
				t.Parallel()
				cand := sampleDurableIdleCandidate("ins_idle_ok", "tnt_1", old)
				db := &idleSweepFakeDB{
					wakesErr:   wakeBoom,
					candidates: []sqlc.AgentInstance{cand},
				}
				st, _ := mode.make(db)
				act := &recordingBusyActivity{}
				waker := &recordingWaker{}
				svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				svc.SetScheduledWaker(waker)

				err := svc.SweepIdle(context.Background(), now)
				if !errors.Is(err, wakeBoom) || !strings.Contains(err.Error(), "list scheduled wakes") {
					t.Fatalf("err = %v, want wrapped wakeBoom", err)
				}
				if !slices.Equal(act.snapshot(), []string{"ins_idle_ok"}) {
					t.Fatalf("checked = %v, want [ins_idle_ok] despite wake query failure", act.snapshot())
				}
				if len(waker.snapshot()) != 0 {
					t.Fatalf("woken = %v, want empty", waker.snapshot())
				}
			})

			t.Run("idle_fails_wakes_still_run_once_and_returns_idle_error", func(t *testing.T) {
				t.Parallel()
				db := &idleSweepFakeDB{
					wakes:         []sqlc.ListScheduledWakesRow{{TenantID: "tnt_1", ID: "ins_wake_only"}},
					candidatesErr: idleBoom,
				}
				st, _ := mode.make(db)
				act := &recordingBusyActivity{}
				waker := &recordingWaker{}
				svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				svc.SetScheduledWaker(waker)

				err := svc.SweepIdle(context.Background(), now)
				if !errors.Is(err, idleBoom) || !strings.Contains(err.Error(), "list idle candidates") {
					t.Fatalf("err = %v, want wrapped idleBoom", err)
				}
				if !slices.Equal(waker.snapshot(), []string{"tnt_1/ins_wake_only"}) {
					t.Fatalf("woken = %v, want [tnt_1/ins_wake_only] exactly once", waker.snapshot())
				}
				if len(act.snapshot()) != 0 {
					t.Fatalf("checked = %v, want empty", act.snapshot())
				}
			})

			t.Run("both_fail_joins_both_errors", func(t *testing.T) {
				t.Parallel()
				db := &idleSweepFakeDB{
					wakesErr:      wakeBoom,
					candidatesErr: idleBoom,
				}
				st, _ := mode.make(db)
				svc := NewIdleService(st, nil, &recordingBusyActivity{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				svc.SetScheduledWaker(&recordingWaker{})

				err := svc.SweepIdle(context.Background(), now)
				if !errors.Is(err, wakeBoom) || !errors.Is(err, idleBoom) {
					t.Fatalf("err = %v, want errors.Join(wakeBoom, idleBoom)", err)
				}
			})
		})
	}

	t.Run("transient_combined_batch_error_falls_back_cleanly", func(t *testing.T) {
		t.Parallel()
		cand := sampleDurableIdleCandidate("ins_after_fallback", "tnt_1", old)
		db := &idleSweepFakeDB{
			wakes:      []sqlc.ListScheduledWakesRow{{TenantID: "tnt_1", ID: "ins_wake_fb"}},
			candidates: []sqlc.AgentInstance{cand},
		}
		st := &idleSweepBatchStore{
			idleSweepBaseStore: idleSweepBaseStore{
				db: db,
				batchErrFn: func(call int, stepCount int) error {
					if call == 1 && stepCount == 2 {
						return errors.New("transient combined batch failure")
					}
					return nil
				},
			},
		}
		waker := &recordingWaker{onWake: func(_, id string) { db.recordEvent("wake:" + id) }}
		act := &recordingBusyActivity{onCheck: func(inst sqlc.AgentInstance) { db.recordEvent("check:" + inst.ID) }}
		svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
		svc.SetScheduledWaker(waker)

		if err := svc.SweepIdle(context.Background(), now); err != nil {
			t.Fatalf("SweepIdle fallback after transient combined error: %v", err)
		}
		if !slices.Equal(waker.snapshot(), []string{"tnt_1/ins_wake_fb"}) {
			t.Fatalf("woken = %v, want [tnt_1/ins_wake_fb]", waker.snapshot())
		}
		if !slices.Equal(act.snapshot(), []string{"ins_after_fallback"}) {
			t.Fatalf("checked = %v, want [ins_after_fallback]", act.snapshot())
		}
		wakeIdx := slices.Index(db.events, "wake:ins_wake_fb")
		idleIdx := slices.Index(db.events, "list_idle#1")
		if wakeIdx == -1 || idleIdx == -1 || wakeIdx > idleIdx {
			t.Fatalf("fallback must wake before listing idle candidates: events=%v", db.events)
		}
	})
}

func TestIdleServiceSweepIdleFallbackStoreParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)

	type parityResult struct {
		woken   []string
		checked []string
		errMsg  string
	}

	scenarios := []struct {
		name      string
		withWaker bool
		setupDB   func() *idleSweepFakeDB
	}{
		{
			name:      "idle_with_waker",
			withWaker: true,
			setupDB:   func() *idleSweepFakeDB { return &idleSweepFakeDB{} },
		},
		{
			name:      "idle_without_waker",
			withWaker: false,
			setupDB:   func() *idleSweepFakeDB { return &idleSweepFakeDB{} },
		},
		{
			name:      "wakes_then_fresh_candidates",
			withWaker: true,
			setupDB: func() *idleSweepFakeDB {
				stale := sampleDurableIdleCandidate("ins_stale", "tnt_1", old)
				fresh := sampleDurableIdleCandidate("ins_fresh", "tnt_1", old)
				return &idleSweepFakeDB{
					wakes: []sqlc.ListScheduledWakesRow{{TenantID: "tnt_1", ID: "ins_w1"}},
					candidatesFn: func(call int, _ sqlc.ListIdleCandidatesParams) ([]sqlc.AgentInstance, error) {
						if call == 1 {
							return []sqlc.AgentInstance{stale}, nil
						}
						return []sqlc.AgentInstance{fresh}, nil
					},
				}
			},
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			results := make([]parityResult, 0, 2)
			for _, mode := range idleSweepStoreModes() {
				db := sc.setupDB()
				st, base := mode.make(db)
				act := &recordingBusyActivity{}
				waker := &recordingWaker{}
				svc := NewIdleService(st, nil, act, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				if sc.withWaker {
					svc.SetScheduledWaker(waker)
				}
				err := svc.SweepIdle(context.Background(), now)
				errMsg := ""
				if err != nil {
					errMsg = err.Error()
				}
				if mode.usesBatch {
					if base.batchCalls.Load() == 0 {
						t.Fatalf("%s: expected WithScopeReadBatch to be used", mode.name)
					}
				} else {
					if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() == 0 {
						t.Fatalf("%s: expected fallback WithScope only, got batch=%d withScope=%d",
							mode.name, base.batchCalls.Load(), base.withScopeCalls.Load())
					}
				}
				results = append(results, parityResult{
					woken:   waker.snapshot(),
					checked: act.snapshot(),
					errMsg:  errMsg,
				})
			}
			if !reflect.DeepEqual(results[0], results[1]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results[0], results[1])
			}
		})
	}
}

func legacyIdleServiceSweepIdle(ctx context.Context, s *IdleService, now time.Time) error {
	var wakeErr error
	if s.waker != nil {
		var due []sqlc.ListScheduledWakesRow
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			due, err = q.ListScheduledWakes(ctx, ts(now.Add(scheduledWakeLead)))
			return err
		}); err != nil {
			wakeErr = fmt.Errorf("list scheduled wakes: %w", err)
		} else {
			s.runScheduledWakes(ctx, due)
		}
	}
	arg := sqlc.ListIdleCandidatesParams{
		Cutoff: ts(now.Add(-domain.MinIdleTimeoutMinutes * time.Minute)), MaxRows: idleBatch,
	}
	var candidates []sqlc.AgentInstance
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		candidates, err = q.ListIdleCandidates(ctx, arg)
		return err
	}); err != nil {
		return errors.Join(wakeErr, fmt.Errorf("list idle candidates: %w", err))
	}
	_ = candidates
	return wakeErr
}

func BenchmarkIdleServiceSweepIdle(b *testing.B) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_TwoWithScope_6RTTs", func(b *testing.B) {
				db := &idleSweepFakeDB{skipHistory: true}
				st := &idleSweepBatchStore{
					idleSweepBaseStore: idleSweepBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				svc := NewIdleService(st, nil, &recordingBusyActivity{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				svc.SetScheduledWaker(&recordingWaker{})

				b.ResetTimer()
				for range b.N {
					if err := legacyIdleServiceSweepIdle(ctx, svc, now); err != nil {
						b.Fatalf("legacyIdleServiceSweepIdle: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				db := &idleSweepFakeDB{skipHistory: true}
				st := &idleSweepBatchStore{
					idleSweepBaseStore: idleSweepBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true},
				}
				svc := NewIdleService(st, nil, &recordingBusyActivity{}, audit.NewRecorder(clock.Real{}), slog.New(slog.DiscardHandler))
				svc.SetScheduledWaker(&recordingWaker{})

				b.ResetTimer()
				for range b.N {
					if err := svc.SweepIdle(ctx, now); err != nil {
						b.Fatalf("SweepIdle: %v", err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope_calls/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
