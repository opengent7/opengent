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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errEnsureBatchQueued = errors.New("test: ensure sqlc query queued into batch")

type capturedEnsureQuery struct {
	sql  string
	args []any
}

type ensureCaptureDBTX struct {
	queries []capturedEnsureQuery
}

func (c *ensureCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, capturedEnsureQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEnsureBatchQueued
}

func (c *ensureCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, capturedEnsureQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEnsureBatchQueued
}

func (c *ensureCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, capturedEnsureQuery{sql: sql, args: append([]any(nil), args...)})
	return ensureCaptureRow{}
}

type ensureCaptureRow struct{}

func (ensureCaptureRow) Scan(_ ...any) error { return errEnsureBatchQueued }

type ensureReplayDBTX struct {
	db       *ensureFakeDB
	captured []capturedEnsureQuery
	used     int
}

func (r *ensureReplayDBTX) nextCaptured() (capturedEnsureQuery, error) {
	if r.used >= len(r.captured) {
		return capturedEnsureQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *ensureReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *ensureReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *ensureReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return ensureErrRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type ensureCountingDBTX struct {
	db     *ensureFakeDB
	onCall func()
}

func (c *ensureCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *ensureCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *ensureCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type ensureErrRow struct{ err error }

func (r ensureErrRow) Scan(_ ...any) error { return r.err }

type ensureBytesRow struct {
	val []byte
	err error
}

func (r ensureBytesRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("expected 1 scan dest, got %d", len(dest))
	}
	p, ok := dest[0].(*[]byte)
	if !ok {
		return fmt.Errorf("unexpected scan dest %T", dest[0])
	}
	*p = append([]byte(nil), r.val...)
	return nil
}

type ensureBoolRow struct {
	val bool
	err error
}

func (r ensureBoolRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return fmt.Errorf("expected 1 scan dest, got %d", len(dest))
	}
	p, ok := dest[0].(*bool)
	if !ok {
		return fmt.Errorf("unexpected scan dest %T", dest[0])
	}
	*p = r.val
	return nil
}

type ensureHistoryCall struct {
	tenantID           string
	instanceID         string
	excludeOperationID string
}

type ensureFinishCall struct {
	status       string
	errorCode    string
	errorMessage string
	tenantID     string
	operationID  string
}

type ensureFakeDB struct {
	mu sync.Mutex

	platformPolicyRaw []byte
	platformPolicyErr error

	tenantPolicyRaw []byte
	tenantPolicyErr error

	hasEnsureHistory bool
	ensureHistoryErr error

	skipHistory bool

	queries            atomic.Int64
	platformCalls      atomic.Int64
	tenantCalls        atomic.Int64
	ensureHistoryCalls atomic.Int64
	beginCmdCalls      atomic.Int64
	finishOpCalls      atomic.Int64

	tenantPolicyArgs []string
	historyCalls     []ensureHistoryCall
	beginCmdPhases   []string
	finishOpRecords  []ensureFinishCall
	attempts         int32
	phaseAttempts    int32
}

func (d *ensureFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	if strings.Contains(sql, "SetInstanceLastEnsureOpID") {
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *ensureFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *ensureFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetPlatformT3Policy :one"):
		d.platformCalls.Add(1)
		return ensureBytesRow{val: d.platformPolicyRaw, err: d.platformPolicyErr}

	case strings.Contains(sql, "name: GetTenantT3Policy :one"):
		d.tenantCalls.Add(1)
		if !d.skipHistory && len(args) == 1 {
			d.mu.Lock()
			d.tenantPolicyArgs = append(d.tenantPolicyArgs, fmt.Sprint(args[0]))
			d.mu.Unlock()
		}
		return ensureBytesRow{val: d.tenantPolicyRaw, err: d.tenantPolicyErr}

	case strings.Contains(sql, "name: InstanceHasEnsureHistory :one"):
		d.ensureHistoryCalls.Add(1)
		if !d.skipHistory && len(args) == 3 {
			d.mu.Lock()
			d.historyCalls = append(d.historyCalls, ensureHistoryCall{
				tenantID:           fmt.Sprint(args[0]),
				instanceID:         fmt.Sprint(args[1]),
				excludeOperationID: fmt.Sprint(args[2]),
			})
			d.mu.Unlock()
		}
		return ensureBoolRow{val: d.hasEnsureHistory, err: d.ensureHistoryErr}

	case strings.Contains(sql, "name: LockInstance :one"):
		return ensureErrRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetInstanceNodeFenceSeq :one"):
		return ensureErrRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: BeginOperationCommand :one") && len(args) >= 3:
		d.beginCmdCalls.Add(1)
		phase := fmt.Sprint(args[0])
		tenantID := fmt.Sprint(args[1])
		id := fmt.Sprint(args[2])
		d.mu.Lock()
		d.attempts++
		d.phaseAttempts++
		attempts := d.attempts
		phaseAttempts := d.phaseAttempts
		if !d.skipHistory {
			d.beginCmdPhases = append(d.beginCmdPhases, phase)
		}
		d.mu.Unlock()
		return commandScanRow{id: id, tenantID: tenantID, attempts: attempts, phaseAttempts: phaseAttempts}

	case strings.Contains(sql, "name: FinishOperation :one") && len(args) == 5:
		d.finishOpCalls.Add(1)
		if !d.skipHistory {
			d.mu.Lock()
			d.finishOpRecords = append(d.finishOpRecords, ensureFinishCall{
				status:       fmt.Sprint(args[0]),
				errorCode:    fmt.Sprint(args[1]),
				errorMessage: fmt.Sprint(args[2]),
				tenantID:     fmt.Sprint(args[3]),
				operationID:  fmt.Sprint(args[4]),
			})
			d.mu.Unlock()
		}
		return reliabilityRow{}

	default:
		return ensureErrRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type ensureBatchStore struct {
	db       *ensureFakeDB
	rttDelay time.Duration
	batchErr error

	mu              sync.Mutex
	batchScopes     []store.Scope
	batchStepCounts []int
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope
	skipHistory     bool

	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	rtts           atomic.Int64
}

func (s *ensureBatchStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *ensureBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&ensureCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *ensureBatchStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	err := fn(sqlc.New(&ensureCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

func (s *ensureBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &ensureCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEnsureBatchQueued) {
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
	if s.batchErr != nil {
		return s.batchErr
	}

	repDB := &ensureReplayDBTX{db: s.db, captured: capDB.queries}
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

type ensureFallbackOnlyStore struct {
	db *ensureFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
}

func (s *ensureFallbackOnlyStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()
	return fn(sqlc.New(s.db))
}

func (s *ensureFallbackOnlyStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	s.mu.Lock()
	s.withTxScopes = append(s.withTxScopes, scope)
	s.mu.Unlock()
	return fn(sqlc.New(s.db), nil)
}

func newEnsureTestController(st Store, prov Provider) *Controller {
	return NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:        st,
		PollInterval: 250 * time.Millisecond,
		PollJitter:   func(d time.Duration) time.Duration { return d },
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return prov
		},
	})
}

func sampleEnsureInstance() sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:        "ins_ens_1",
		TenantID:  "tnt_ens_1",
		NodeID:    pgtype.Text{String: "nod_ens_1", Valid: true},
		Image:     "img@sha256:1",
		State:     string(domain.StateStarting),
		DataClass: domain.DataClassDurable,
	}
}

func sampleEnsureOp(opType string) sqlc.Operation {
	return sqlc.Operation{
		ID:         "op_ens_1",
		TenantID:   "tnt_ens_1",
		InstanceID: "ins_ens_1",
		Type:       opType,
		Status:     OpStatusRunning,
		Phase:      phaseEnsure,
		ActorType:  "user",
	}
}

func legacyEnsurePrechecks(ctx context.Context, ctrl *Controller, op sqlc.Operation, inst sqlc.AgentInstance, sendPhase string) (inPlaceRepair, allowCreateData bool, err error) {
	if err := ctrl.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return checkRunnablePolicy(ctx, q, inst.TenantID)
	}); err != nil {
		if errors.Is(err, errManagedPolicyNotRunnable) {
			return false, false, err
		}
		return false, false, fmt.Errorf("check startup policy of %s: %w", inst.ID, err)
	}
	inPlaceRepair = IsSystemInPlaceIdentityRepair(op)
	allowCreateData = !inPlaceRepair && op.Type == OpCreate && sendPhase != phaseSnapshotEnsure
	if !inPlaceRepair && !allowCreateData && (op.Type == OpRetry || op.Type == OpStart) && sendPhase != phaseSnapshotEnsure && !inst.SandboxImage.Valid && inst.ActualState == "" {
		var ensured bool
		if err := ctrl.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var qerr error
			ensured, qerr = q.InstanceHasEnsureHistory(ctx, sqlc.InstanceHasEnsureHistoryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, ExcludeOperationID: op.ID,
			})
			return qerr
		}); err != nil {
			return false, false, fmt.Errorf("check ensure history of %s: %w", inst.ID, err)
		}
		allowCreateData = !ensured
	}
	return inPlaceRepair, allowCreateData, nil
}

func TestSendEnsureReadBatchStepCountScopeAndAllowCreateDataMatrix(t *testing.T) {
	t.Parallel()

	inPlaceRepairOp := func() sqlc.Operation {
		op := sampleEnsureOp(OpStart)
		op.ActorType = "system"
		op.IdempotencyKey = pgtype.Text{String: IdentityRepairIdempotencyPrefix + "1", Valid: true}
		return op
	}

	cases := []struct {
		name            string
		op              sqlc.Operation
		mutateInst      func(*sqlc.AgentInstance)
		sendPhase       string
		awaitPhase      string
		hasHistory      bool
		wantSteps       int
		wantHistoryCall bool
		wantAllowCreate bool
	}{
		{
			name:            "op_create_standard_2_steps",
			op:              sampleEnsureOp(OpCreate),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      true,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: true,
		},
		{
			name:            "op_start_first_ensure_no_history_3_steps",
			op:              sampleEnsureOp(OpStart),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       3,
			wantHistoryCall: true,
			wantAllowCreate: true,
		},
		{
			name:            "op_start_first_ensure_with_history_3_steps",
			op:              sampleEnsureOp(OpStart),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      true,
			wantSteps:       3,
			wantHistoryCall: true,
			wantAllowCreate: false,
		},
		{
			name:            "op_retry_first_ensure_no_history_3_steps",
			op:              sampleEnsureOp(OpRetry),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       3,
			wantHistoryCall: true,
			wantAllowCreate: true,
		},
		{
			name:            "op_retry_first_ensure_with_history_3_steps",
			op:              sampleEnsureOp(OpRetry),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      true,
			wantSteps:       3,
			wantHistoryCall: true,
			wantAllowCreate: false,
		},
		{
			name: "op_start_with_sandbox_image_skips_history_2_steps",
			op:   sampleEnsureOp(OpStart),
			mutateInst: func(i *sqlc.AgentInstance) {
				i.SandboxImage = pgtype.Text{String: "img@sha256:1", Valid: true}
			},
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name: "op_start_with_actual_state_skips_history_2_steps",
			op:   sampleEnsureOp(OpStart),
			mutateInst: func(i *sqlc.AgentInstance) {
				i.ActualState = "stopped"
			},
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name:            "op_start_snapshot_ensure_skips_history_2_steps",
			op:              sampleEnsureOp(OpStart),
			sendPhase:       phaseSnapshotEnsure,
			awaitPhase:      phaseAwaitSnapshotEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name:            "op_create_snapshot_ensure_skips_create_data_2_steps",
			op:              sampleEnsureOp(OpCreate),
			sendPhase:       phaseSnapshotEnsure,
			awaitPhase:      phaseAwaitSnapshotEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name:            "op_start_in_place_repair_skips_history_2_steps",
			op:              inPlaceRepairOp(),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name:            "op_wake_skips_history_2_steps",
			op:              sampleEnsureOp(OpWake),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
		{
			name:            "op_restart_skips_history_2_steps",
			op:              sampleEnsureOp(OpRestart),
			sendPhase:       phaseEnsure,
			awaitPhase:      phaseAwaitEnsure,
			hasHistory:      false,
			wantSteps:       2,
			wantHistoryCall: false,
			wantAllowCreate: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inst := sampleEnsureInstance()
			if tc.mutateInst != nil {
				tc.mutateInst(&inst)
			}
			wantScope := store.Scope{
				TenantID:       inst.TenantID,
				ReadOnly:       true,
				RepeatableRead: true,
			}

			batchDB := &ensureFakeDB{hasEnsureHistory: tc.hasHistory}
			batchStore := &ensureBatchStore{db: batchDB}
			batchProv := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
			batchCtrl := newEnsureTestController(batchStore, batchProv)

			batchNext, batchErr := batchCtrl.sendEnsureTo(context.Background(), tc.op, inst, tc.sendPhase, tc.awaitPhase)
			if batchErr != nil {
				t.Fatalf("batch sendEnsureTo: %v", batchErr)
			}
			if batchNext.done {
				t.Fatalf("batch next = %+v, want wait (not done)", batchNext)
			}
			if got := batchStore.batchCalls.Load(); got != 1 {
				t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
			}
			if got := batchStore.withScopeCalls.Load(); got != 1 {
				t.Fatalf("WithScope calls on batch store = %d, want 1 (beginCommand write)", got)
			}
			for _, sc := range batchStore.withScopeScopes {
				if sc.ReadOnly {
					t.Fatalf("unexpected ReadOnly WithScope call on batch store: %+v", sc)
				}
			}
			if len(batchStore.batchScopes) != 1 || batchStore.batchScopes[0] != wantScope {
				t.Fatalf("batchScopes = %+v, want [%+v]", batchStore.batchScopes, wantScope)
			}
			if len(batchStore.batchStepCounts) != 1 || batchStore.batchStepCounts[0] != tc.wantSteps {
				t.Fatalf("batchStepCounts = %v, want [%d]", batchStore.batchStepCounts, tc.wantSteps)
			}
			if got := batchDB.platformCalls.Load(); got != 1 {
				t.Fatalf("GetPlatformT3Policy calls = %d, want 1", got)
			}
			if got := batchDB.tenantCalls.Load(); got != 1 {
				t.Fatalf("GetTenantT3Policy calls = %d, want 1", got)
			}
			if len(batchDB.tenantPolicyArgs) != 1 || batchDB.tenantPolicyArgs[0] != inst.TenantID {
				t.Fatalf("GetTenantT3Policy args = %v, want [%s]", batchDB.tenantPolicyArgs, inst.TenantID)
			}
			wantHistCalls := int64(0)
			if tc.wantHistoryCall {
				wantHistCalls = 1
			}
			if got := batchDB.ensureHistoryCalls.Load(); got != wantHistCalls {
				t.Fatalf("InstanceHasEnsureHistory calls = %d, want %d", got, wantHistCalls)
			}
			if tc.wantHistoryCall {
				wantArg := ensureHistoryCall{tenantID: inst.TenantID, instanceID: inst.ID, excludeOperationID: tc.op.ID}
				if len(batchDB.historyCalls) != 1 || batchDB.historyCalls[0] != wantArg {
					t.Fatalf("historyCalls = %+v, want [%+v]", batchDB.historyCalls, wantArg)
				}
			}
			if len(batchProv.ensures) != 1 {
				t.Fatalf("batch Ensure calls = %d, want 1", len(batchProv.ensures))
			}
			if batchProv.ensures[0].AllowCreateData != tc.wantAllowCreate {
				t.Fatalf("batch AllowCreateData = %v, want %v", batchProv.ensures[0].AllowCreateData, tc.wantAllowCreate)
			}

			fbDB := &ensureFakeDB{hasEnsureHistory: tc.hasHistory}
			fbStore := &ensureFallbackOnlyStore{db: fbDB}
			fbProv := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
			fbCtrl := newEnsureTestController(fbStore, fbProv)

			fbNext, fbErr := fbCtrl.sendEnsureTo(context.Background(), tc.op, inst, tc.sendPhase, tc.awaitPhase)
			if fbErr != nil {
				t.Fatalf("fallback sendEnsureTo: %v", fbErr)
			}
			if fbNext != batchNext {
				t.Fatalf("fallback next = %+v, batch next = %+v", fbNext, batchNext)
			}
			if got := fbStore.withScopeCalls.Load(); got != 2 {
				t.Fatalf("fallback WithScope calls = %d, want 2 (1 read fallback + 1 beginCommand write)", got)
			}
			if len(fbStore.withScopeScopes) != 2 || fbStore.withScopeScopes[0] != wantScope || fbStore.withScopeScopes[1].ReadOnly {
				t.Fatalf("fallback withScopeScopes = %+v, want [%+v, write]", fbStore.withScopeScopes, wantScope)
			}
			if len(fbProv.ensures) != 1 || fbProv.ensures[0].AllowCreateData != tc.wantAllowCreate {
				t.Fatalf("fallback ensures = %+v, want AllowCreateData=%v", fbProv.ensures, tc.wantAllowCreate)
			}
			if fbDB.ensureHistoryCalls.Load() != wantHistCalls {
				t.Fatalf("fallback InstanceHasEnsureHistory calls = %d, want %d", fbDB.ensureHistoryCalls.Load(), wantHistCalls)
			}
		})
	}
}

func TestSendEnsureReadBatchPolicyDefaultsBlockedAndErrorPrecedenceParity(t *testing.T) {
	t.Parallel()

	errPlatformDB := errors.New("platform_settings connection reset")
	errTenantDB := errors.New("tenants read timeout")
	errHistoryDB := errors.New("operations ensure history timeout")
	errBatchConn := errors.New("begin tx: pool exhausted")

	cases := []struct {
		name             string
		opType           string
		platformRaw      []byte
		platformErr      error
		tenantRaw        []byte
		tenantErr        error
		hasHistory       bool
		historyErr       error
		wantAllow        bool
		wantFailBlocked  bool
		wantErrIs        error
		wantErrSubstr    string
		wantTenantCalls  int64
		wantHistoryCalls int64
	}{
		{
			name:             "default_empty_bytes_runnable",
			opType:           OpStart,
			platformRaw:      nil,
			tenantRaw:        nil,
			hasHistory:       false,
			wantAllow:        true,
			wantTenantCalls:  1,
			wantHistoryCalls: 1,
		},
		{
			name:             "default_empty_json_and_null_runnable",
			opType:           OpStart,
			platformRaw:      []byte("{}"),
			tenantRaw:        []byte("null"),
			hasHistory:       true,
			wantAllow:        false,
			wantTenantCalls:  1,
			wantHistoryCalls: 1,
		},
		{
			name:             "blocked_policy_fails_op_without_calling_ensure",
			opType:           OpCreate,
			platformRaw:      []byte(`{}`),
			tenantRaw:        []byte(`{"allowed_clients":["remote"]}`),
			wantFailBlocked:  true,
			wantTenantCalls:  1,
			wantHistoryCalls: 0,
		},
		{
			name:             "blocked_policy_beats_ensure_history_db_error",
			opType:           OpStart,
			platformRaw:      []byte(`{}`),
			tenantRaw:        []byte(`{"allowed_clients":["remote"]}`),
			historyErr:       errHistoryDB,
			wantFailBlocked:  true,
			wantTenantCalls:  1,
			wantHistoryCalls: 0,
		},
		{
			name:             "platform_err_no_rows_propagates_and_skips_later_steps",
			opType:           OpStart,
			platformErr:      pgx.ErrNoRows,
			tenantErr:        errTenantDB,
			historyErr:       errHistoryDB,
			wantErrIs:        pgx.ErrNoRows,
			wantErrSubstr:    "check startup policy of ins_ens_1: read platform T3 policy:",
			wantTenantCalls:  0,
			wantHistoryCalls: 0,
		},
		{
			name:             "platform_db_error_beats_tenant_and_history_errors",
			opType:           OpStart,
			platformErr:      errPlatformDB,
			tenantErr:        errTenantDB,
			historyErr:       errHistoryDB,
			wantErrIs:        errPlatformDB,
			wantErrSubstr:    "check startup policy of ins_ens_1: read platform T3 policy:",
			wantTenantCalls:  0,
			wantHistoryCalls: 0,
		},
		{
			name:             "platform_invalid_json_beats_tenant_and_history_errors",
			opType:           OpStart,
			platformRaw:      []byte(`{invalid`),
			tenantErr:        errTenantDB,
			historyErr:       errHistoryDB,
			wantErrIs:        domain.ErrInvalidT3Policy,
			wantErrSubstr:    "check startup policy of ins_ens_1: parse platform T3 policy:",
			wantTenantCalls:  0,
			wantHistoryCalls: 0,
		},
		{
			name:             "tenant_err_no_rows_beats_history_error",
			opType:           OpStart,
			platformRaw:      []byte(`{}`),
			tenantErr:        pgx.ErrNoRows,
			historyErr:       errHistoryDB,
			wantErrIs:        pgx.ErrNoRows,
			wantErrSubstr:    "check startup policy of ins_ens_1: read tenant T3 policy:",
			wantTenantCalls:  1,
			wantHistoryCalls: 0,
		},
		{
			name:             "tenant_db_error_beats_history_error",
			opType:           OpStart,
			platformRaw:      []byte(`{}`),
			tenantErr:        errTenantDB,
			historyErr:       errHistoryDB,
			wantErrIs:        errTenantDB,
			wantErrSubstr:    "check startup policy of ins_ens_1: read tenant T3 policy:",
			wantTenantCalls:  1,
			wantHistoryCalls: 0,
		},
		{
			name:             "tenant_invalid_json_beats_history_error",
			opType:           OpStart,
			platformRaw:      []byte(`{}`),
			tenantRaw:        []byte(`{invalid`),
			historyErr:       errHistoryDB,
			wantErrIs:        domain.ErrInvalidT3Policy,
			wantErrSubstr:    "check startup policy of ins_ens_1: parse tenant T3 policy:",
			wantTenantCalls:  1,
			wantHistoryCalls: 0,
		},
		{
			name:             "history_db_error_propagates_after_runnable_policy",
			opType:           OpStart,
			platformRaw:      []byte(`{}`),
			tenantRaw:        []byte(`{}`),
			historyErr:       errHistoryDB,
			wantErrIs:        errHistoryDB,
			wantErrSubstr:    "check ensure history of ins_ens_1:",
			wantTenantCalls:  1,
			wantHistoryCalls: 1,
		},
		{
			name:             "history_err_no_rows_propagates_after_runnable_policy",
			opType:           OpRetry,
			platformRaw:      []byte(`{}`),
			tenantRaw:        []byte(`{}`),
			historyErr:       pgx.ErrNoRows,
			wantErrIs:        pgx.ErrNoRows,
			wantErrSubstr:    "check ensure history of ins_ens_1:",
			wantTenantCalls:  1,
			wantHistoryCalls: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inst := sampleEnsureInstance()
			op := sampleEnsureOp(tc.opType)

			makeDB := func() *ensureFakeDB {
				return &ensureFakeDB{
					platformPolicyRaw: tc.platformRaw,
					platformPolicyErr: tc.platformErr,
					tenantPolicyRaw:   tc.tenantRaw,
					tenantPolicyErr:   tc.tenantErr,
					hasEnsureHistory:  tc.hasHistory,
					ensureHistoryErr:  tc.historyErr,
				}
			}

			legacyDB := makeDB()
			legacyCtrl := newEnsureTestController(&ensureBatchStore{db: legacyDB}, &recordingProvider{})
			legacyRepair, legacyAllow, legacyErr := legacyEnsurePrechecks(context.Background(), legacyCtrl, op, inst, phaseEnsure)

			for _, mode := range []string{"WithScopeReadBatch", "FallbackWithScope"} {
				t.Run(mode, func(t *testing.T) {
					db := makeDB()
					var st Store
					if mode == "WithScopeReadBatch" {
						st = &ensureBatchStore{db: db}
					} else {
						st = &ensureFallbackOnlyStore{db: db}
					}
					prov := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
					ctrl := newEnsureTestController(st, prov)

					gotRepair, gotAllow, preErr := ctrl.readEnsurePrechecks(context.Background(), op, inst, phaseEnsure)
					if (preErr == nil) != (legacyErr == nil) {
						t.Fatalf("readEnsurePrechecks err = %v, legacy err = %v", preErr, legacyErr)
					}
					if preErr != nil && preErr.Error() != legacyErr.Error() {
						t.Fatalf("readEnsurePrechecks err = %q, legacy err = %q", preErr.Error(), legacyErr.Error())
					}
					if preErr == nil && (gotRepair != legacyRepair || gotAllow != legacyAllow) {
						t.Fatalf("readEnsurePrechecks = (%v, %v), legacy = (%v, %v)", gotRepair, gotAllow, legacyRepair, legacyAllow)
					}

					e2eDB := makeDB()
					var e2eStore Store
					if mode == "WithScopeReadBatch" {
						e2eStore = &ensureBatchStore{db: e2eDB}
					} else {
						e2eStore = &ensureFallbackOnlyStore{db: e2eDB}
					}
					e2eProv := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
					e2eCtrl := newEnsureTestController(e2eStore, e2eProv)

					n, err := e2eCtrl.sendEnsureTo(context.Background(), op, inst, phaseEnsure, phaseAwaitEnsure)
					if tc.wantFailBlocked {
						if err != nil {
							t.Fatalf("blocked policy returned error %v, want nil (fail op)", err)
						}
						if !n.done {
							t.Fatalf("blocked policy next = %+v, want done=true", n)
						}
						if len(e2eProv.ensures) != 0 {
							t.Fatalf("blocked policy dispatched %d Ensure calls, want 0", len(e2eProv.ensures))
						}
						if len(e2eDB.finishOpRecords) != 1 {
							t.Fatalf("finishOpRecords = %+v, want 1 record", e2eDB.finishOpRecords)
						}
						rec := e2eDB.finishOpRecords[0]
						if rec.status != OpStatusFailed || rec.errorCode != ReasonRuntimeNotReady || rec.errorMessage != errManagedPolicyNotRunnable.Error() {
							t.Fatalf("finishOp record = %+v, want failed/%s/%q", rec, ReasonRuntimeNotReady, errManagedPolicyNotRunnable.Error())
						}
					} else if tc.wantErrIs != nil {
						if !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErrIs)
						}
						if !strings.Contains(err.Error(), tc.wantErrSubstr) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSubstr)
						}
						if len(e2eProv.ensures) != 0 {
							t.Fatalf("error path dispatched %d Ensure calls, want 0", len(e2eProv.ensures))
						}
						if len(e2eDB.finishOpRecords) != 0 {
							t.Fatalf("error path finished op = %+v, want 0 (retryable error)", e2eDB.finishOpRecords)
						}
					} else {
						if err != nil {
							t.Fatalf("sendEnsureTo unexpected err: %v", err)
						}
						if len(e2eProv.ensures) != 1 || e2eProv.ensures[0].AllowCreateData != tc.wantAllow {
							t.Fatalf("ensures = %+v, want AllowCreateData=%v", e2eProv.ensures, tc.wantAllow)
						}
					}
					if got := e2eDB.tenantCalls.Load(); got != tc.wantTenantCalls {
						t.Fatalf("GetTenantT3Policy calls = %d, want %d", got, tc.wantTenantCalls)
					}
					if got := e2eDB.ensureHistoryCalls.Load(); got != tc.wantHistoryCalls {
						t.Fatalf("InstanceHasEnsureHistory calls = %d, want %d", got, tc.wantHistoryCalls)
					}
				})
			}
		})
	}

	t.Run("direct_batch_transport_error_wraps_startup_policy", func(t *testing.T) {
		t.Parallel()
		db := &ensureFakeDB{}
		st := &ensureBatchStore{db: db, batchErr: errBatchConn}
		prov := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
		ctrl := newEnsureTestController(st, prov)

		_, err := ctrl.sendEnsureTo(context.Background(), sampleEnsureOp(OpStart), sampleEnsureInstance(), phaseEnsure, phaseAwaitEnsure)
		if !errors.Is(err, errBatchConn) {
			t.Fatalf("err = %v, want %v", err, errBatchConn)
		}
		if !strings.Contains(err.Error(), "check startup policy of ins_ens_1:") {
			t.Fatalf("err = %q, want startup policy wrapper", err.Error())
		}
		if len(prov.ensures) != 0 {
			t.Fatalf("Ensure calls = %d, want 0", len(prov.ensures))
		}
	})
}

func BenchmarkSendEnsurePrechecksComparison(b *testing.B) {
	scenarios := []struct {
		name         string
		opType       string
		beforeLabel  string
		wantBefore   int64
		wantAfterQry int64
	}{
		{
			name:         "StandardEnsure_OpCreate",
			opType:       OpCreate,
			beforeLabel:  "Before_WithScopeTx_5RTTs",
			wantBefore:   5,
			wantAfterQry: 2,
		},
		{
			name:         "FirstEnsure_OpStart_WithHistory",
			opType:       OpStart,
			beforeLabel:  "Before_WithScopeTx_9RTTs",
			wantBefore:   9,
			wantAfterQry: 3,
		},
		{
			name:         "FirstEnsure_OpRetry_WithHistory",
			opType:       OpRetry,
			beforeLabel:  "Before_WithScopeTx_9RTTs",
			wantBefore:   9,
			wantAfterQry: 3,
		},
	}

	for _, sc := range scenarios {
		b.Run(sc.name, func(b *testing.B) {
			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "0msRTT", delay: 0},
				{name: "1msRTT", delay: time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					inst := sampleEnsureInstance()
					op := sampleEnsureOp(sc.opType)
					ctx := context.Background()

					b.Run(sc.beforeLabel, func(b *testing.B) {
						db := &ensureFakeDB{skipHistory: true}
						st := &ensureBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
						ctrl := newEnsureTestController(st, &recordingProvider{})

						b.ResetTimer()
						for range b.N {
							_, allow, err := legacyEnsurePrechecks(ctx, ctrl, op, inst, phaseEnsure)
							if err != nil || !allow {
								b.Fatalf("legacyEnsurePrechecks: allow=%v err=%v", allow, err)
							}
						}
						b.StopTimer()
						gotRTTs := st.rtts.Load() / int64(b.N)
						if gotRTTs != sc.wantBefore {
							b.Fatalf("simulated RTTs/op = %d, want %d", gotRTTs, sc.wantBefore)
						}
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.withTxCalls.Load())/float64(b.N), "txs/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})

					b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
						db := &ensureFakeDB{skipHistory: true}
						st := &ensureBatchStore{db: db, rttDelay: rtt.delay, skipHistory: true}
						ctrl := newEnsureTestController(st, &recordingProvider{})

						b.ResetTimer()
						for range b.N {
							_, allow, err := ctrl.readEnsurePrechecks(ctx, op, inst, phaseEnsure)
							if err != nil || !allow {
								b.Fatalf("readEnsurePrechecks: allow=%v err=%v", allow, err)
							}
						}
						b.StopTimer()
						gotRTTs := st.rtts.Load() / int64(b.N)
						if gotRTTs != 1 {
							b.Fatalf("simulated RTTs/op = %d, want 1", gotRTTs)
						}
						gotQueries := db.queries.Load() / int64(b.N)
						if gotQueries != sc.wantAfterQry {
							b.Fatalf("queries/op = %d, want %d", gotQueries, sc.wantAfterQry)
						}
						b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "read_batches/op")
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
					})
				})
			}
		})
	}
}
