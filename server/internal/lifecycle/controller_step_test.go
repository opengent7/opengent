package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

var errStepBatchQueued = errors.New("test: sqlc query queued into batch")

type capturedStepQuery struct {
	sql  string
	args []any
}

type stepCaptureDBTX struct {
	queries []capturedStepQuery
}

func (c *stepCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, capturedStepQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errStepBatchQueued
}

func (c *stepCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, capturedStepQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errStepBatchQueued
}

func (c *stepCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, capturedStepQuery{sql: sql, args: append([]any(nil), args...)})
	return stepCaptureRow{}
}

type stepCaptureRow struct{}

func (stepCaptureRow) Scan(_ ...any) error { return errStepBatchQueued }

type stepReplayDBTX struct {
	db       *stepFakeDB
	captured []capturedStepQuery
	used     int
}

func (r *stepReplayDBTX) nextCaptured() (capturedStepQuery, error) {
	if r.used >= len(r.captured) {
		return capturedStepQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *stepReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *stepReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *stepReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return structScanRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type stepCountingDBTX struct {
	db     *stepFakeDB
	onCall func()
}

func (c *stepCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *stepCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *stepCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type finishOpRecord struct {
	tenantID     string
	operationID  string
	status       string
	errorCode    string
	errorMessage string
}

type stepFakeDB struct {
	mu sync.Mutex

	op        *sqlc.Operation
	inst      *sqlc.AgentInstance
	claimedOp *sqlc.Operation

	getOpErr    error
	getInstErr  error
	claimOpErr  error
	finishOpErr error
	onClaim     func()

	skipHistory bool

	queries            atomic.Int64
	getOpCalls         atomic.Int64
	getInstCalls       atomic.Int64
	getInstDirectCalls atomic.Int64
	claimOpCalls       atomic.Int64
	finishOpCalls      atomic.Int64
	setPhaseCalls      atomic.Int64

	finishRecords []finishOpRecord
	setPhases     []string
}

func (d *stepFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *stepFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *stepFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetOperation :one"):
		d.getOpCalls.Add(1)
		if d.getOpErr != nil {
			return structScanRow{err: d.getOpErr}
		}
		if d.op == nil {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.op.TenantID || args[1] != d.op.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: *d.op}

	case strings.Contains(sql, "name: GetInstanceByOperation :one"):
		d.getInstCalls.Add(1)
		if d.getInstErr != nil {
			return structScanRow{err: d.getInstErr}
		}
		if d.op == nil || d.inst == nil || d.inst.State == "purged" {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.op.TenantID || args[1] != d.op.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if d.inst.TenantID != d.op.TenantID || d.inst.ID != d.op.InstanceID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: *d.inst}

	case strings.Contains(sql, "name: GetInstance :one"):
		d.getInstCalls.Add(1)
		d.getInstDirectCalls.Add(1)
		if d.getInstErr != nil {
			return structScanRow{err: d.getInstErr}
		}
		if d.inst == nil || d.inst.State == "purged" {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.inst.TenantID || args[1] != d.inst.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: *d.inst}

	case strings.Contains(sql, "name: ClaimOperationV2 :one"):
		d.claimOpCalls.Add(1)
		if d.onClaim != nil {
			d.onClaim()
		}
		if d.claimOpErr != nil {
			return structScanRow{err: d.claimOpErr}
		}
		if d.claimedOp != nil {
			return structScanRow{val: *d.claimedOp}
		}
		if d.op == nil {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.op.TenantID || args[1] != d.op.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		claimed := *d.op
		if claimed.WorkerVersion < 2 {
			claimed.PhaseAttempts = claimed.Attempts
		}
		claimed.WorkerVersion = 2
		return structScanRow{val: claimed}

	case strings.Contains(sql, "name: SetOperationPhase :one"):
		d.setPhaseCalls.Add(1)
		if d.op == nil {
			return structScanRow{err: pgx.ErrNoRows}
		}
		updated := *d.op
		if len(args) >= 1 {
			phase := fmt.Sprint(args[0])
			updated.Phase = phase
			if !d.skipHistory {
				d.mu.Lock()
				d.setPhases = append(d.setPhases, phase)
				d.mu.Unlock()
			}
		}
		return structScanRow{val: updated}

	case strings.Contains(sql, "name: FinishOperation :one"):
		d.finishOpCalls.Add(1)
		if d.finishOpErr != nil {
			return structScanRow{err: d.finishOpErr}
		}
		if !d.skipHistory && len(args) == 5 {
			d.mu.Lock()
			d.finishRecords = append(d.finishRecords, finishOpRecord{
				status:       fmt.Sprint(args[0]),
				errorCode:    fmt.Sprint(args[1]),
				errorMessage: fmt.Sprint(args[2]),
				tenantID:     fmt.Sprint(args[3]),
				operationID:  fmt.Sprint(args[4]),
			})
			d.mu.Unlock()
		}
		if d.op == nil {
			return structScanRow{err: pgx.ErrNoRows}
		}
		finished := *d.op
		if len(args) == 5 {
			finished.Status = fmt.Sprint(args[0])
			finished.ErrorCode = fmt.Sprint(args[1])
			finished.ErrorMessage = fmt.Sprint(args[2])
		}
		return structScanRow{val: finished}

	default:
		return structScanRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type stepBatchStore struct {
	db       *stepFakeDB
	rttDelay time.Duration

	mu              sync.Mutex
	batchScopes     []store.Scope
	batchStepCounts []int
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	skipHistory     bool

	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	writeTxCalls   atomic.Int64
	rtts           atomic.Int64
}

func (s *stepBatchStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *stepBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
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
	err := fn(sqlc.New(&stepCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *stepBatchStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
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
	err := fn(sqlc.New(&stepCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

func (s *stepBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &stepCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errStepBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.addRTT(1)

	repDB := &stepReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	return nil
}

type stepFallbackOnlyStore struct {
	db *stepFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	writeTxCalls   atomic.Int64
}

func (s *stepFallbackOnlyStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()
	return fn(sqlc.New(s.db))
}

func (s *stepFallbackOnlyStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	s.mu.Lock()
	s.withTxScopes = append(s.withTxScopes, scope)
	s.mu.Unlock()
	return fn(sqlc.New(s.db), nil)
}

func newStepTestController(st Store) *Controller {
	return NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:        st,
		PollInterval: 250 * time.Millisecond,
		StopTimeout:  2 * time.Minute,
	})
}

func sampleActiveV2Op(now time.Time) sqlc.Operation {
	return sqlc.Operation{
		ID:             "op_step_1",
		TenantID:       "tnt_step_1",
		ProjectID:      "prj_step_1",
		InstanceID:     "ins_step_1",
		Type:           OpStop,
		Status:         OpStatusRunning,
		Phase:          phaseAwaitStop,
		PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		ActorType:      "user",
		Attempts:       1,
		PhaseAttempts:  1,
		WorkerVersion:  2,
		CreatedAt:      pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:      pgtype.Timestamptz{Time: now, Valid: true},
	}
}

func sampleActiveInstance() sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:           "ins_step_1",
		TenantID:     "tnt_step_1",
		ProjectID:    "prj_step_1",
		OwnerID:      "usr_step_1",
		Name:         "dev-box",
		State:        "stopping",
		DesiredState: "running",
		ActualState:  "stopping",
	}
}

func TestControllerStepV2ActivePipelinesReadBatch(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	op := sampleActiveV2Op(now)
	inst := sampleActiveInstance()
	db := &stepFakeDB{op: &op, inst: &inst}
	st := &stepBatchStore{db: db}
	ctrl := newStepTestController(st)

	n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
	if err != nil {
		t.Fatalf("step: %v", err)
	}
	if n.done || n.wait != 250*time.Millisecond {
		t.Fatalf("next = %+v, want wait=250ms", n)
	}
	if got := st.batchCalls.Load(); got != 1 {
		t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
	}
	if got := st.rtts.Load(); got != 1 {
		t.Fatalf("DB RTTs = %d, want 1", got)
	}
	if got := st.writeTxCalls.Load(); got != 0 {
		t.Fatalf("write transactions = %d, want 0", got)
	}
	if got := st.withScopeCalls.Load(); got != 0 {
		t.Fatalf("WithScope calls = %d, want 0", got)
	}
	if got := st.withTxCalls.Load(); got != 0 {
		t.Fatalf("WithScopeTx calls = %d, want 0", got)
	}
	if got := db.claimOpCalls.Load(); got != 0 {
		t.Fatalf("ClaimOperationV2 calls = %d, want 0", got)
	}
	if got := db.getOpCalls.Load(); got != 1 {
		t.Fatalf("GetOperation calls = %d, want 1", got)
	}
	if got := db.getInstCalls.Load(); got != 1 {
		t.Fatalf("GetInstanceByOperation calls = %d, want 1", got)
	}
	wantScope := store.Scope{TenantID: op.TenantID, ReadOnly: true, RepeatableRead: true}
	if len(st.batchScopes) != 1 || st.batchScopes[0] != wantScope {
		t.Fatalf("batchScopes = %+v, want [%+v]", st.batchScopes, wantScope)
	}
	if len(st.batchStepCounts) != 1 || st.batchStepCounts[0] != 2 {
		t.Fatalf("batchStepCounts = %+v, want [2]", st.batchStepCounts)
	}
}

func TestControllerStepDeletedInstanceFinishesOp(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	op := sampleActiveV2Op(now)
	db := &stepFakeDB{op: &op, inst: nil}
	st := &stepBatchStore{db: db}
	ctrl := newStepTestController(st)

	n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
	if err != nil {
		t.Fatalf("step: %v", err)
	}
	if !n.done {
		t.Fatalf("next = %+v, want done=true", n)
	}
	if got := st.batchCalls.Load(); got != 1 {
		t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
	}
	if got := db.finishOpCalls.Load(); got != 1 {
		t.Fatalf("FinishOperation calls = %d, want 1", got)
	}
	if len(db.finishRecords) != 1 {
		t.Fatalf("finishRecords = %+v, want 1 record", db.finishRecords)
	}
	rec := db.finishRecords[0]
	if rec.tenantID != op.TenantID || rec.operationID != op.ID || rec.status != OpStatusFailed || rec.errorCode != ReasonInstanceNotFound {
		t.Fatalf("finishRecord = %+v, want tenant=%s op=%s status=%s code=%s", rec, op.TenantID, op.ID, OpStatusFailed, ReasonInstanceNotFound)
	}
}

func TestControllerStepMissingOperationReturnsFinishedWithoutGone(t *testing.T) {
	t.Parallel()
	db := &stepFakeDB{op: nil, inst: nil}
	st := &stepBatchStore{db: db}
	ctrl := newStepTestController(st)
	ctrl.logStartupPaused(context.Background(), sqlc.Operation{ID: "op_missing"}, sqlc.AgentInstance{}, "paused")

	n, err := ctrl.step(context.Background(), "tnt_step_1", "op_missing")
	if err != nil {
		t.Fatalf("step: %v", err)
	}
	if !n.done {
		t.Fatalf("next = %+v, want done=true", n)
	}
	if got := st.batchCalls.Load(); got != 1 {
		t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
	}
	if got := st.rtts.Load(); got != 1 {
		t.Fatalf("DB RTTs = %d, want 1", got)
	}
	if got := st.writeTxCalls.Load(); got != 0 {
		t.Fatalf("write transactions = %d, want 0", got)
	}
	if got := db.getOpCalls.Load(); got != 1 {
		t.Fatalf("GetOperation calls = %d, want 1", got)
	}
	if got := db.getInstCalls.Load(); got != 0 {
		t.Fatalf("GetInstanceByOperation replay calls = %d, want 0 when GetOperation returns ErrNoRows", got)
	}
	if got := db.finishOpCalls.Load(); got != 0 {
		t.Fatalf("FinishOperation calls = %d, want 0 (must not fabricate gone)", got)
	}
	if got := db.claimOpCalls.Load(); got != 0 {
		t.Fatalf("ClaimOperationV2 calls = %d, want 0", got)
	}
	if ctrl.forgetStartupPause("op_missing") {
		t.Fatalf("expected startup pause cache to be cleared for missing operation")
	}
}

func TestControllerStepLegacyV1NonTerminalClaimsInWriteScope(t *testing.T) {
	t.Parallel()

	t.Run("claims_and_advances", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		op.Attempts = 3
		op.PhaseAttempts = 0
		inst := sampleActiveInstance()
		db := &stepFakeDB{op: &op, inst: &inst}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		if got := st.batchCalls.Load(); got != 1 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 1 {
			t.Fatalf("WithScope calls = %d, want 1", got)
		}
		if got := st.writeTxCalls.Load(); got != 1 {
			t.Fatalf("writeTxCalls = %d, want 1", got)
		}
		if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != (store.Scope{TenantID: op.TenantID}) {
			t.Fatalf("withScopeScopes = %+v, want writable tenant scope", st.withScopeScopes)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 1 {
			t.Fatalf("GetInstance re-read calls = %d, want 1", got)
		}
	})

	t.Run("claim_returns_err_no_rows", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		inst := sampleActiveInstance()
		db := &stepFakeDB{op: &op, inst: &inst, claimOpErr: pgx.ErrNoRows}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true when ClaimOperationV2 returns ErrNoRows", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.finishOpCalls.Load(); got != 0 {
			t.Fatalf("FinishOperation calls = %d, want 0", got)
		}
	})

	t.Run("claim_returns_db_error", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		inst := sampleActiveInstance()
		boom := errors.New("claim write failed")
		db := &stepFakeDB{op: &op, inst: &inst, claimOpErr: boom}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		_, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if !strings.Contains(err.Error(), "load operation "+op.ID) {
			t.Fatalf("err = %q, want prefix 'load operation %s'", err.Error(), op.ID)
		}
	})

	t.Run("claim_returns_concurrently_terminal_op", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		claimed := op
		claimed.WorkerVersion = 2
		claimed.Status = OpStatusSucceeded
		db := &stepFakeDB{op: &op, inst: nil, claimedOp: &claimed}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.finishOpCalls.Load(); got != 0 {
			t.Fatalf("FinishOperation calls = %d, want 0 for terminal claimed op", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 0 {
			t.Fatalf("GetInstance re-read calls = %d, want 0 for terminal claimed op", got)
		}
	})

	t.Run("claim_then_finish_when_instance_gone", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		db := &stepFakeDB{op: &op, inst: nil}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 1 {
			t.Fatalf("GetInstance re-read calls = %d, want 1", got)
		}
		if got := db.finishOpCalls.Load(); got != 1 {
			t.Fatalf("FinishOperation calls = %d, want 1", got)
		}
		if len(db.finishRecords) != 1 || db.finishRecords[0].errorCode != ReasonInstanceNotFound {
			t.Fatalf("finishRecords = %+v, want ReasonInstanceNotFound", db.finishRecords)
		}
	})

	t.Run("instance_desired_state_changes_between_read_and_v1_claim", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		op.Type = OpStart
		op.Phase = phaseEnsure
		inst := sampleActiveInstance()
		inst.State = "starting"
		inst.DesiredState = "running"
		db := &stepFakeDB{op: &op, inst: &inst}
		db.onClaim = func() {
			db.inst.DesiredState = "stopped"
		}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed after desired_state redirect", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 1 {
			t.Fatalf("GetInstance re-read calls = %d, want 1", got)
		}
		if len(db.setPhases) != 1 || db.setPhases[0] != phaseStop {
			t.Fatalf("setPhases = %+v, want [%s]", db.setPhases, phaseStop)
		}
	})

	t.Run("instance_purged_between_read_and_v1_claim", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		inst := sampleActiveInstance()
		db := &stepFakeDB{op: &op, inst: &inst}
		db.onClaim = func() {
			db.inst.State = "purged"
		}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true when instance purged before V1 claim", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 1 {
			t.Fatalf("GetInstance re-read calls = %d, want 1", got)
		}
		if got := db.finishOpCalls.Load(); got != 1 {
			t.Fatalf("FinishOperation calls = %d, want 1", got)
		}
		if len(db.finishRecords) != 1 || db.finishRecords[0].errorCode != ReasonInstanceNotFound {
			t.Fatalf("finishRecords = %+v, want ReasonInstanceNotFound", db.finishRecords)
		}
	})

	t.Run("reread_instance_db_error_propagates", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		inst := sampleActiveInstance()
		boom := errors.New("instance reread failed")
		db := &stepFakeDB{op: &op, inst: &inst}
		db.onClaim = func() {
			db.getInstErr = boom
		}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		_, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if !strings.Contains(err.Error(), "load operation "+op.ID) {
			t.Fatalf("err = %q, want prefix 'load operation %s'", err.Error(), op.ID)
		}
		if got := db.finishOpCalls.Load(); got != 0 {
			t.Fatalf("FinishOperation calls = %d, want 0 on reread DB error", got)
		}
	})
}

func TestControllerStepLegacyV1TerminalSkipsClaim(t *testing.T) {
	t.Parallel()
	for _, status := range []string{OpStatusSucceeded, OpStatusFailed} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC()
			op := sampleActiveV2Op(now)
			op.WorkerVersion = 1
			op.Status = status
			inst := sampleActiveInstance()
			db := &stepFakeDB{op: &op, inst: &inst}
			st := &stepBatchStore{db: db}
			ctrl := newStepTestController(st)

			n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
			if err != nil {
				t.Fatalf("step: %v", err)
			}
			if !n.done {
				t.Fatalf("next = %+v, want done=true", n)
			}
			if got := st.batchCalls.Load(); got != 1 {
				t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
			}
			if got := st.writeTxCalls.Load(); got != 0 {
				t.Fatalf("writeTxCalls = %d, want 0", got)
			}
			if got := db.claimOpCalls.Load(); got != 0 {
				t.Fatalf("ClaimOperationV2 calls = %d, want 0 for terminal status %s", got, status)
			}
		})
	}
}

func TestControllerStepFallbackWithoutReadBatch(t *testing.T) {
	t.Parallel()

	t.Run("v2_active_uses_readonly_with_scope", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		inst := sampleActiveInstance()
		db := &stepFakeDB{op: &op, inst: &inst}
		st := &stepFallbackOnlyStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		if got := st.withScopeCalls.Load(); got != 1 {
			t.Fatalf("WithScope calls = %d, want 1", got)
		}
		if got := st.writeTxCalls.Load(); got != 0 {
			t.Fatalf("writeTxCalls = %d, want 0", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
		wantScope := store.Scope{TenantID: op.TenantID, ReadOnly: true, RepeatableRead: true}
		if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != wantScope {
			t.Fatalf("withScopeScopes = %+v, want [%+v]", st.withScopeScopes, wantScope)
		}
	})

	t.Run("missing_operation_parity", func(t *testing.T) {
		t.Parallel()
		db := &stepFakeDB{}
		st := &stepFallbackOnlyStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), "tnt_step_1", "op_missing")
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true", n)
		}
		if got := db.getInstCalls.Load(); got != 0 {
			t.Fatalf("GetInstanceByOperation calls = %d, want 0", got)
		}
		if got := db.finishOpCalls.Load(); got != 0 {
			t.Fatalf("FinishOperation calls = %d, want 0", got)
		}
	})

	t.Run("deleted_instance_parity", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		db := &stepFakeDB{op: &op, inst: nil}
		st := &stepFallbackOnlyStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if !n.done {
			t.Fatalf("next = %+v, want done=true", n)
		}
		if got := db.finishOpCalls.Load(); got != 1 {
			t.Fatalf("FinishOperation calls = %d, want 1", got)
		}
		if len(db.finishRecords) != 1 || db.finishRecords[0].errorCode != ReasonInstanceNotFound {
			t.Fatalf("finishRecords = %+v, want ReasonInstanceNotFound", db.finishRecords)
		}
	})

	t.Run("legacy_v1_claim_parity", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		op.WorkerVersion = 1
		inst := sampleActiveInstance()
		db := &stepFakeDB{op: &op, inst: &inst}
		st := &stepFallbackOnlyStore{db: db}
		ctrl := newStepTestController(st)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := st.writeTxCalls.Load(); got != 1 {
			t.Fatalf("writeTxCalls = %d, want 1", got)
		}
		if len(st.withScopeScopes) != 2 || !st.withScopeScopes[0].ReadOnly || st.withScopeScopes[1].ReadOnly {
			t.Fatalf("withScopeScopes = %+v, want [ReadOnly=true, ReadOnly=false]", st.withScopeScopes)
		}
	})
}

func TestControllerStepDBErrorPropagation(t *testing.T) {
	t.Parallel()

	t.Run("get_operation_error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("operations table timeout")
		db := &stepFakeDB{getOpErr: boom}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		_, err := ctrl.step(context.Background(), "tnt_step_1", "op_step_1")
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if !strings.Contains(err.Error(), "load operation op_step_1") {
			t.Fatalf("err = %q, want wrapped operation id", err.Error())
		}
		if got := db.getInstCalls.Load(); got != 0 {
			t.Fatalf("GetInstanceByOperation replay calls = %d, want 0", got)
		}
	})

	t.Run("get_instance_error", func(t *testing.T) {
		t.Parallel()
		now := time.Now().UTC()
		op := sampleActiveV2Op(now)
		boom := errors.New("agent_instances connection reset")
		db := &stepFakeDB{op: &op, getInstErr: boom}
		st := &stepBatchStore{db: db}
		ctrl := newStepTestController(st)

		_, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if !strings.Contains(err.Error(), "load operation "+op.ID) {
			t.Fatalf("err = %q, want wrapped operation id", err.Error())
		}
		if got := db.finishOpCalls.Load(); got != 0 {
			t.Fatalf("FinishOperation calls = %d, want 0 on DB error", got)
		}
	})
}

func legacyStepLoad(ctx context.Context, ctrl *Controller, tenantID, operationID string) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
	var (
		op   sqlc.Operation
		inst sqlc.AgentInstance
		gone bool
	)
	err := ctrl.tx(ctx, tenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		if op, err = q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: operationID}); err != nil {
			return err
		}
		if op.WorkerVersion == 1 && op.Status != OpStatusSucceeded && op.Status != OpStatusFailed {
			if op, err = q.ClaimOperationV2(ctx, sqlc.ClaimOperationV2Params{TenantID: tenantID, ID: operationID}); err != nil {
				return err
			}
		}
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: op.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			gone = true
			return nil
		}
		return err
	})
	return op, inst, gone, err
}

func BenchmarkControllerStepLoadComparison(b *testing.B) {
	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScopeTx_5RTTs", func(b *testing.B) {
				now := time.Now().UTC()
				op := sampleActiveV2Op(now)
				inst := sampleActiveInstance()
				db := &stepFakeDB{op: &op, inst: &inst, skipHistory: true}
				st := &stepBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				ctrl := newStepTestController(st)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					loadedOp, loadedInst, gone, err := legacyStepLoad(ctx, ctrl, op.TenantID, op.ID)
					if err != nil || gone || loadedOp.ID != op.ID || loadedInst.ID != inst.ID {
						b.Fatalf("legacyStepLoad: op=%s inst=%s gone=%v err=%v", loadedOp.ID, loadedInst.ID, gone, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
				b.ReportMetric(float64(st.writeTxCalls.Load())/float64(b.N), "write_txs/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				now := time.Now().UTC()
				op := sampleActiveV2Op(now)
				inst := sampleActiveInstance()
				db := &stepFakeDB{op: &op, inst: &inst, skipHistory: true}
				st := &stepBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				ctrl := newStepTestController(st)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					loadedOp, loadedInst, gone, err := ctrl.loadStep(ctx, op.TenantID, op.ID)
					if err != nil || gone || loadedOp.ID != op.ID || loadedInst.ID != inst.ID {
						b.Fatalf("loadStep: op=%s inst=%s gone=%v err=%v", loadedOp.ID, loadedInst.ID, gone, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
				b.ReportMetric(float64(st.writeTxCalls.Load())/float64(b.N), "write_txs/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
