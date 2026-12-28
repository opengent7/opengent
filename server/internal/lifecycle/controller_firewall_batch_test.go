package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type firewallSetPhaseRecord struct {
	phase         string
	phaseAttempts int32
	tenantID      string
	operationID   string
}

type firewallFakeDB struct {
	mu sync.Mutex

	op         *sqlc.Operation
	inst       *sqlc.AgentInstance
	node       *sqlc.TargetNode
	nodes      map[string]sqlc.TargetNode
	nodeInPool bool

	getNodeErr  error
	setPhaseErr error
	onClaim     func()

	skipHistory bool

	queries            atomic.Int64
	getOpCalls         atomic.Int64
	getInstCalls       atomic.Int64
	getInstDirectCalls atomic.Int64
	claimOpCalls       atomic.Int64
	getNodeCalls       atomic.Int64
	setPhaseCalls      atomic.Int64

	queryOrder      []string
	setPhaseRecords []firewallSetPhaseRecord
}

func (d *firewallFakeDB) recordQuery(name string) {
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *firewallFakeDB) queryNames() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.queryOrder...)
}

func (d *firewallFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *firewallFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *firewallFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetOperation :one"):
		d.recordQuery("GetOperation")
		d.getOpCalls.Add(1)
		if d.op == nil {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.op.TenantID || args[1] != d.op.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: *d.op}

	case strings.Contains(sql, "name: GetInstanceByOperation :one"):
		d.recordQuery("GetInstanceByOperation")
		d.getInstCalls.Add(1)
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
		d.recordQuery("GetInstance")
		d.getInstCalls.Add(1)
		d.getInstDirectCalls.Add(1)
		if d.inst == nil || d.inst.State == "purged" {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.inst.TenantID || args[1] != d.inst.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: *d.inst}

	case strings.Contains(sql, "name: ClaimOperationV2 :one"):
		d.recordQuery("ClaimOperationV2")
		d.claimOpCalls.Add(1)
		if d.onClaim != nil {
			d.onClaim()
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

	case strings.Contains(sql, "name: GetInstanceNode :one"):
		d.recordQuery("GetInstanceNode")
		d.getNodeCalls.Add(1)
		if d.getNodeErr != nil {
			return structScanRow{err: d.getNodeErr}
		}
		if d.inst == nil || !d.inst.NodeID.Valid || !d.inst.TargetID.Valid {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if len(args) != 2 || args[0] != d.inst.TenantID || args[1] != d.inst.ID {
			return structScanRow{err: pgx.ErrNoRows}
		}
		var targetNode sqlc.TargetNode
		if d.nodes != nil {
			n, ok := d.nodes[d.inst.NodeID.String]
			if !ok {
				return structScanRow{err: pgx.ErrNoRows}
			}
			targetNode = n
		} else {
			if d.node == nil {
				return structScanRow{err: pgx.ErrNoRows}
			}
			targetNode = *d.node
		}
		if targetNode.ID != d.inst.NodeID.String || targetNode.TargetID != d.inst.TargetID.String {
			return structScanRow{err: pgx.ErrNoRows}
		}
		if targetNode.TenantID != d.inst.TenantID && !d.nodeInPool {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: targetNode}

	case strings.Contains(sql, "name: SetOperationPhase :one"):
		d.recordQuery("SetOperationPhase")
		d.setPhaseCalls.Add(1)
		if d.setPhaseErr != nil {
			return structScanRow{err: d.setPhaseErr}
		}
		if d.op == nil || len(args) != 4 {
			return structScanRow{err: pgx.ErrNoRows}
		}
		phase := fmt.Sprint(args[0])
		phaseAttempts, _ := args[1].(int32)
		tenantID := fmt.Sprint(args[2])
		opID := fmt.Sprint(args[3])
		if !d.skipHistory {
			d.mu.Lock()
			d.setPhaseRecords = append(d.setPhaseRecords, firewallSetPhaseRecord{
				phase:         phase,
				phaseAttempts: phaseAttempts,
				tenantID:      tenantID,
				operationID:   opID,
			})
			d.mu.Unlock()
		}
		updated := *d.op
		updated.Phase = phase
		updated.PhaseAttempts = phaseAttempts
		return structScanRow{val: updated}

	default:
		return structScanRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type firewallCountingDBTX struct {
	db     *firewallFakeDB
	onCall func()
}

func (c *firewallCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *firewallCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *firewallCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type firewallReplayDBTX struct {
	db       *firewallFakeDB
	captured []capturedStepQuery
	used     int
}

func (r *firewallReplayDBTX) nextCaptured() (capturedStepQuery, error) {
	if r.used >= len(r.captured) {
		return capturedStepQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *firewallReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *firewallReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *firewallReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return structScanRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type firewallBaseStore struct {
	db             *firewallFakeDB
	rttDelay       time.Duration
	skipHistory    bool
	batchCommitErr error

	mu              sync.Mutex
	batchScopes     []store.Scope
	batchStepCounts []int
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope

	batchCalls     atomic.Int64
	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	rwTxCalls      atomic.Int64
	rtts           atomic.Int64
}

func (s *firewallBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *firewallBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.rwTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&firewallCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *firewallBaseStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !scope.ReadOnly {
		s.rwTxCalls.Add(1)
	}
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	err := fn(sqlc.New(&firewallCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}), nil)
	s.addRTT(1)
	return err
}

type firewallBatchStore struct {
	firewallBaseStore
}

func (s *firewallBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	repDB := &firewallReplayDBTX{db: s.db, captured: capDB.queries}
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
	if s.batchCommitErr != nil {
		return fmt.Errorf("commit tx: %w", s.batchCommitErr)
	}
	return nil
}

type firewallFallbackStore struct {
	firewallBaseStore
}

type firewallStoreMode struct {
	name     string
	hasBatch bool
	make     func(db *firewallFakeDB) (Store, *firewallBaseStore)
}

func firewallStoreModes() []firewallStoreMode {
	return []firewallStoreMode{
		{
			name:     "WithScopeReadBatch",
			hasBatch: true,
			make: func(db *firewallFakeDB) (Store, *firewallBaseStore) {
				st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
				return st, &st.firewallBaseStore
			},
		},
		{
			name:     "FallbackWithScope",
			hasBatch: false,
			make: func(db *firewallFakeDB) (Store, *firewallBaseStore) {
				st := &firewallFallbackStore{firewallBaseStore: firewallBaseStore{db: db}}
				return st, &st.firewallBaseStore
			},
		},
	}
}

func newFirewallTestController(st Store, logWriter io.Writer) *Controller {
	if logWriter == nil {
		logWriter = io.Discard
	}
	return NewController(Options{
		Logger:        slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Store:         st,
		PollInterval:  250 * time.Millisecond,
		PollJitter:    func(d time.Duration) time.Duration { return d },
		EnsureTimeout: 2 * time.Minute,
		StopTimeout:   2 * time.Minute,
	})
}

func sampleFirewallFixture(now time.Time, phase string, healthy bool) (sqlc.Operation, sqlc.AgentInstance, sqlc.TargetNode) {
	op := sqlc.Operation{
		ID:             "op_fw_1",
		TenantID:       "tnt_fw_1",
		ProjectID:      "prj_fw_1",
		InstanceID:     "ins_fw_1",
		Type:           OpStart,
		Status:         OpStatusRunning,
		Phase:          phase,
		PhaseStartedAt: pgtype.Timestamptz{Time: now, Valid: true},
		ActorType:      "user",
		Attempts:       1,
		PhaseAttempts:  2,
		WorkerVersion:  2,
		CreatedAt:      pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:      pgtype.Timestamptz{Time: now, Valid: true},
	}
	inst := sqlc.AgentInstance{
		ID:           "ins_fw_1",
		TenantID:     "tnt_fw_1",
		ProjectID:    "prj_fw_1",
		OwnerID:      "usr_fw_1",
		Name:         "node-box",
		State:        "starting",
		DesiredState: "running",
		ActualState:  "starting",
		TargetID:     pgtype.Text{String: "tgt_fw_1", Valid: true},
		NodeID:       pgtype.Text{String: "nod_fw_1", Valid: true},
	}
	targetNode := sqlc.TargetNode{
		ID:              "nod_fw_1",
		TenantID:        "tnt_fw_1",
		TargetID:        "tgt_fw_1",
		Hostname:        "worker-1",
		FirewallHealthy: healthy,
		FirewallStatus:  "healthy",
	}
	if !healthy {
		targetNode.FirewallStatus = "unhealthy"
	}
	return op, inst, targetNode
}

func TestPauseForUnhealthyFirewallHealthyEligiblePhases(t *testing.T) {
	t.Parallel()
	eligiblePhases := []string{
		phaseEnsure,
		phaseAwaitEnsure,
		phaseRevokeBeforeConfigure,
		phaseConfigure,
		phaseAwaitReady,
	}

	for _, mode := range firewallStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			for _, phase := range eligiblePhases {
				t.Run(phase, func(t *testing.T) {
					t.Parallel()
					now := time.Now().UTC()
					op, inst, targetNode := sampleFirewallFixture(now, phase, true)
					db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
					st, base := mode.make(db)
					var logs bytes.Buffer
					ctrl := newFirewallTestController(st, &logs)

					paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
					if err != nil {
						t.Fatalf("pauseForUnhealthyFirewall: %v", err)
					}
					if paused || n != (next{}) {
						t.Fatalf("got (paused=%v, next=%+v), want (false, zero)", paused, n)
					}
					if got := db.getNodeCalls.Load(); got != 1 {
						t.Fatalf("GetInstanceNode calls = %d, want 1", got)
					}
					if got := base.withTxCalls.Load(); got != 0 {
						t.Fatalf("WithScopeTx calls = %d, want 0", got)
					}
					if got := base.rwTxCalls.Load(); got != 0 {
						t.Fatalf("rwTxCalls = %d, want 0", got)
					}
					wantScope := store.Scope{TenantID: inst.TenantID, ReadOnly: true}
					if mode.hasBatch {
						if got := base.batchCalls.Load(); got != 1 {
							t.Fatalf("WithScopeReadBatch calls = %d, want 1", got)
						}
						if got := base.withScopeCalls.Load(); got != 0 {
							t.Fatalf("WithScope calls = %d, want 0", got)
						}
						if got := base.rtts.Load(); got != 1 {
							t.Fatalf("rtts = %d, want 1", got)
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0] != wantScope {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if len(base.batchStepCounts) != 1 || base.batchStepCounts[0] != 1 {
							t.Fatalf("batchStepCounts = %+v, want [1]", base.batchStepCounts)
						}
					} else {
						if got := base.withScopeCalls.Load(); got != 1 {
							t.Fatalf("WithScope calls = %d, want 1", got)
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0] != wantScope {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
					if logs.Len() != 0 {
						t.Fatalf("expected no recovery log without prior pause, got %q", logs.String())
					}
				})
			}
		})
	}
}

func TestPauseForUnhealthyFirewallSkipsIneligiblePhasesAndUnboundInstances(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()

	cases := []struct {
		name     string
		phase    string
		targetID pgtype.Text
		nodeID   pgtype.Text
	}{
		{name: "empty_phase", phase: "", targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_schedule", phase: phaseSchedule, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_stop", phase: phaseStop, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_await_stop", phase: phaseAwaitStop, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_drain_before_stop", phase: phaseDrainBeforeStop, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_delete", phase: phaseDelete, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "phase_hibernate", phase: "hibernate", targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "missing_target_id", phase: phaseEnsure, targetID: pgtype.Text{}, nodeID: pgtype.Text{String: "nod_1", Valid: true}},
		{name: "missing_node_id", phase: phaseAwaitEnsure, targetID: pgtype.Text{String: "tgt_1", Valid: true}, nodeID: pgtype.Text{}},
		{name: "missing_both_bindings", phase: phaseConfigure, targetID: pgtype.Text{}, nodeID: pgtype.Text{}},
	}

	for _, mode := range firewallStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					op, inst, targetNode := sampleFirewallFixture(now, tc.phase, false)
					inst.TargetID = tc.targetID
					inst.NodeID = tc.nodeID
					db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
					st, base := mode.make(db)
					ctrl := newFirewallTestController(st, nil)

					paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
					if err != nil {
						t.Fatalf("pauseForUnhealthyFirewall: %v", err)
					}
					if paused || n != (next{}) {
						t.Fatalf("got (paused=%v, next=%+v), want (false, zero)", paused, n)
					}
					if got := db.queries.Load(); got != 0 {
						t.Fatalf("DB queries = %d, want 0", got)
					}
					if got := base.batchCalls.Load(); got != 0 {
						t.Fatalf("batchCalls = %d, want 0", got)
					}
					if got := base.withScopeCalls.Load(); got != 0 {
						t.Fatalf("withScopeCalls = %d, want 0", got)
					}
					if got := base.withTxCalls.Load(); got != 0 {
						t.Fatalf("withTxCalls = %d, want 0", got)
					}
				})
			}
		})
	}
}

func TestPauseForUnhealthyFirewallMissingNodeAndErrors(t *testing.T) {
	t.Parallel()
	queryBoom := errors.New("target_nodes read timeout")
	commitBoom := errors.New("read batch commit failed")

	for _, mode := range firewallStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			t.Run("missing_node_err_no_rows", func(t *testing.T) {
				t.Parallel()
				op, inst, _ := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: nil}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if !paused || n != (next{}) {
					t.Fatalf("got (paused=%v, next=%+v), want (true, zero)", paused, n)
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("err = %v, want errors.Is(pgx.ErrNoRows)", err)
				}
				if !strings.Contains(err.Error(), "check firewall health of node "+inst.NodeID.String) {
					t.Fatalf("err = %q, want prefix 'check firewall health of node %s'", err.Error(), inst.NodeID.String)
				}
				if got := base.rwTxCalls.Load(); got != 0 {
					t.Fatalf("rwTxCalls = %d, want 0", got)
				}
				if got := db.setPhaseCalls.Load(); got != 0 {
					t.Fatalf("setPhaseCalls = %d, want 0", got)
				}
			})

			t.Run("rls_invisible_other_tenant_node", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseEnsure, true)
				targetNode.TenantID = "tnt_other"
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, _ := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, _, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if !paused {
					t.Fatalf("paused = false, want true when node is RLS-invisible")
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("err = %v, want pgx.ErrNoRows", err)
				}
			})

			t.Run("db_query_error", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseConfigure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, getNodeErr: queryBoom}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if !paused || n != (next{}) {
					t.Fatalf("got (paused=%v, next=%+v), want (true, zero)", paused, n)
				}
				if !errors.Is(err, queryBoom) {
					t.Fatalf("err = %v, want %v", err, queryBoom)
				}
				if !strings.Contains(err.Error(), "check firewall health of node "+inst.NodeID.String) {
					t.Fatalf("err = %q, want wrapped node id", err.Error())
				}
				if got := base.rwTxCalls.Load(); got != 0 {
					t.Fatalf("rwTxCalls = %d, want 0", got)
				}
			})

			if mode.hasBatch {
				t.Run("batch_commit_error_blocks_even_after_healthy_replay", func(t *testing.T) {
					t.Parallel()
					op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitReady, true)
					db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
					st, base := mode.make(db)
					base.batchCommitErr = commitBoom
					ctrl := newFirewallTestController(st, nil)

					paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
					if !paused || n != (next{}) {
						t.Fatalf("got (paused=%v, next=%+v), want (true, zero)", paused, n)
					}
					if !errors.Is(err, commitBoom) {
						t.Fatalf("err = %v, want %v", err, commitBoom)
					}
					if !strings.Contains(err.Error(), "check firewall health of node "+inst.NodeID.String) {
						t.Fatalf("err = %q, want wrapped node id", err.Error())
					}
				})
			}
		})
	}
}

func TestPauseForUnhealthyFirewallUnhealthyTransitionsAndRecovery(t *testing.T) {
	t.Parallel()

	for _, mode := range firewallStoreModes() {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()

			t.Run("phase_ensure_pauses_without_set_phase", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseEnsure, false)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("pauseForUnhealthyFirewall: %v", err)
				}
				if !paused || n.done || n.wait != 250*time.Millisecond {
					t.Fatalf("got (paused=%v, next=%+v), want (true, wait=250ms)", paused, n)
				}
				if got := db.setPhaseCalls.Load(); got != 0 {
					t.Fatalf("setPhaseCalls = %d, want 0", got)
				}
				if got := base.rwTxCalls.Load(); got != 0 {
					t.Fatalf("rwTxCalls = %d, want 0", got)
				}
				if !ctrl.forgetStartupPause(op.ID) {
					t.Fatalf("expected startup pause to be recorded")
				}
			})

			t.Run("await_ensure_inflight_waits_without_reset", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, false)
				op.NodeResult = ""
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("pauseForUnhealthyFirewall: %v", err)
				}
				if !paused || n.done || n.wait != 250*time.Millisecond {
					t.Fatalf("got (paused=%v, next=%+v), want (true, wait=250ms)", paused, n)
				}
				if got := db.setPhaseCalls.Load(); got != 0 {
					t.Fatalf("setPhaseCalls = %d, want 0", got)
				}
				if got := base.rwTxCalls.Load(); got != 0 {
					t.Fatalf("rwTxCalls = %d, want 0", got)
				}
			})

			t.Run("await_ensure_non_firewall_node_error_proceeds_to_await_node", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, false)
				op.NodeResult = "error"
				op.NodeError = "IMAGE_PULL_FAILED: registry 500"
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("pauseForUnhealthyFirewall: %v", err)
				}
				if paused || n != (next{}) {
					t.Fatalf("got (paused=%v, next=%+v), want (false, zero)", paused, n)
				}
				if got := db.setPhaseCalls.Load(); got != 0 {
					t.Fatalf("setPhaseCalls = %d, want 0", got)
				}
				if got := base.rwTxCalls.Load(); got != 0 {
					t.Fatalf("rwTxCalls = %d, want 0", got)
				}
			})

			t.Run("await_ensure_firewall_error_resets_phase_and_decrements_attempts", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, false)
				op.NodeResult = "error"
				op.NodeError = ReasonHostFirewallUnhealthy + ": nftables rules degraded"
				op.PhaseAttempts = 3
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, base := mode.make(db)
				ctrl := newFirewallTestController(st, nil)
				ctrl.configByOp[op.ID] = &configEntry{}

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("pauseForUnhealthyFirewall: %v", err)
				}
				if !paused || n.done || n.wait != 250*time.Millisecond {
					t.Fatalf("got (paused=%v, next=%+v), want (true, wait=250ms)", paused, n)
				}
				if got := base.withTxCalls.Load(); got != 0 {
					t.Fatalf("WithScopeTx calls = %d, want 0 (setPhaseFor uses WithScope)", got)
				}
				if got := base.rwTxCalls.Load(); got != 1 {
					t.Fatalf("rwTxCalls = %d, want 1", got)
				}
				if len(db.setPhaseRecords) != 1 {
					t.Fatalf("setPhaseRecords = %+v, want 1", db.setPhaseRecords)
				}
				rec := db.setPhaseRecords[0]
				if rec.phase != phaseEnsure || rec.phaseAttempts != 2 {
					t.Fatalf("setPhaseRecord = %+v, want phase=%s attempts=2", rec, phaseEnsure)
				}
				if _, ok := ctrl.configByOp[op.ID]; ok {
					t.Fatalf("expected cached config to be cleared after phase reset")
				}
			})

			t.Run("await_ensure_ok_with_zero_attempts_clamps_to_zero", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, false)
				op.NodeResult = "ok"
				op.PhaseAttempts = 0
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, _ := mode.make(db)
				ctrl := newFirewallTestController(st, nil)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("pauseForUnhealthyFirewall: %v", err)
				}
				if !paused || n.wait != 250*time.Millisecond {
					t.Fatalf("got (paused=%v, next=%+v), want (true, wait=250ms)", paused, n)
				}
				if len(db.setPhaseRecords) != 1 || db.setPhaseRecords[0].phase != phaseEnsure || db.setPhaseRecords[0].phaseAttempts != 0 {
					t.Fatalf("setPhaseRecords = %+v, want phase=%s attempts=0", db.setPhaseRecords, phaseEnsure)
				}
			})

			for _, phase := range []string{phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady} {
				t.Run("reset_from_"+phase, func(t *testing.T) {
					t.Parallel()
					op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phase, false)
					op.PhaseAttempts = 4
					db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
					st, base := mode.make(db)
					ctrl := newFirewallTestController(st, nil)
					ctrl.configByOp[op.ID] = &configEntry{}

					paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
					if err != nil {
						t.Fatalf("pauseForUnhealthyFirewall: %v", err)
					}
					if !paused || n.wait != 250*time.Millisecond {
						t.Fatalf("got (paused=%v, next=%+v), want (true, wait=250ms)", paused, n)
					}
					if got := base.withTxCalls.Load(); got != 0 {
						t.Fatalf("WithScopeTx calls = %d, want 0", got)
					}
					if got := base.rwTxCalls.Load(); got != 1 {
						t.Fatalf("rwTxCalls = %d, want 1", got)
					}
					if len(db.setPhaseRecords) != 1 || db.setPhaseRecords[0].phase != phaseEnsure || db.setPhaseRecords[0].phaseAttempts != 0 {
						t.Fatalf("setPhaseRecords = %+v, want phase=%s attempts=0", db.setPhaseRecords, phaseEnsure)
					}
					if _, ok := ctrl.configByOp[op.ID]; ok {
						t.Fatalf("expected cached config to be cleared")
					}
				})
			}

			t.Run("set_phase_error_propagates", func(t *testing.T) {
				t.Parallel()
				setBoom := errors.New("set phase failed")
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseConfigure, false)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, setPhaseErr: setBoom}
				st, _ := mode.make(db)
				ctrl := newFirewallTestController(st, nil)
				ctrl.configByOp[op.ID] = &configEntry{}

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if !paused || n != (next{}) {
					t.Fatalf("got (paused=%v, next=%+v), want (true, zero)", paused, n)
				}
				if !errors.Is(err, setBoom) {
					t.Fatalf("err = %v, want %v", err, setBoom)
				}
				if _, ok := ctrl.configByOp[op.ID]; !ok {
					t.Fatalf("expected cached config to remain when setPhaseFor fails")
				}
			})

			t.Run("recovery_clears_pause_and_logs_once", func(t *testing.T) {
				t.Parallel()
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseEnsure, false)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
				st, _ := mode.make(db)
				var logs bytes.Buffer
				ctrl := newFirewallTestController(st, &logs)

				paused, n, err := ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil || !paused || n.wait != 250*time.Millisecond {
					t.Fatalf("unhealthy tick: paused=%v next=%+v err=%v", paused, n, err)
				}
				if !strings.Contains(logs.String(), "instance startup paused for unhealthy host firewall") {
					t.Fatalf("expected pause log, got %q", logs.String())
				}

				logs.Reset()
				targetNode.FirewallHealthy = true
				targetNode.FirewallStatus = "healthy"
				paused, n, err = ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil || paused || n != (next{}) {
					t.Fatalf("recovery tick: paused=%v next=%+v err=%v", paused, n, err)
				}
				if !strings.Contains(logs.String(), "instance startup resumed after host firewall recovered") {
					t.Fatalf("expected recovery log, got %q", logs.String())
				}
				if ctrl.forgetStartupPause(op.ID) {
					t.Fatalf("expected pause state to already be cleared")
				}

				logs.Reset()
				paused, n, err = ctrl.pauseForUnhealthyFirewall(context.Background(), op, inst)
				if err != nil || paused || n != (next{}) {
					t.Fatalf("post-recovery tick: paused=%v next=%+v err=%v", paused, n, err)
				}
				if logs.Len() != 0 {
					t.Fatalf("expected no duplicate recovery log, got %q", logs.String())
				}
			})
		})
	}
}

func TestControllerStepFirewallStartupTicks(t *testing.T) {
	t.Parallel()

	t.Run("v2_healthy_startup_tick_uses_2_ro_batches_0_rw_txs", func(t *testing.T) {
		t.Parallel()
		op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
		db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		ctrl := newFirewallTestController(st, nil)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 2 (loadStep + pauseForUnhealthyFirewall)", got)
		}
		if got := st.rtts.Load(); got != 2 {
			t.Fatalf("rtts = %d, want 2", got)
		}
		if got := st.rwTxCalls.Load(); got != 0 {
			t.Fatalf("rwTxCalls = %d, want 0", got)
		}
		if got := st.withScopeCalls.Load(); got != 0 {
			t.Fatalf("withScopeCalls = %d, want 0", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("withTxCalls = %d, want 0", got)
		}
		if got := db.getOpCalls.Load(); got != 1 {
			t.Fatalf("GetOperation calls = %d, want 1", got)
		}
		if got := db.getInstCalls.Load(); got != 1 {
			t.Fatalf("GetInstanceByOperation calls = %d, want 1", got)
		}
		if got := db.getNodeCalls.Load(); got != 1 {
			t.Fatalf("GetInstanceNode calls = %d, want 1", got)
		}
		wantScopes := []store.Scope{
			{TenantID: op.TenantID, ReadOnly: true, RepeatableRead: true},
			{TenantID: op.TenantID, ReadOnly: true},
		}
		if len(st.batchScopes) != 2 || st.batchScopes[0] != wantScopes[0] || st.batchScopes[1] != wantScopes[1] {
			t.Fatalf("batchScopes = %+v, want %+v", st.batchScopes, wantScopes)
		}
	})

	t.Run("v1_claim_recheck_runs_before_firewall_batch", func(t *testing.T) {
		t.Parallel()
		op, inst, preClaimNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
		op.WorkerVersion = 1
		reboundNode := preClaimNode
		reboundNode.ID = "nod_fw_rebound"
		db := &firewallFakeDB{
			op:   &op,
			inst: &inst,
			nodes: map[string]sqlc.TargetNode{
				preClaimNode.ID: preClaimNode,
				reboundNode.ID:  reboundNode,
			},
		}
		db.onClaim = func() {
			db.inst.NodeID = pgtype.Text{String: reboundNode.ID, Valid: true}
		}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		ctrl := newFirewallTestController(st, nil)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		wantOrder := []string{"GetOperation", "GetInstanceByOperation", "ClaimOperationV2", "GetInstance", "GetInstanceNode"}
		if got := db.queryNames(); !slices.Equal(got, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", got, wantOrder)
		}
		if got := db.claimOpCalls.Load(); got != 1 {
			t.Fatalf("ClaimOperationV2 calls = %d, want 1", got)
		}
		if got := db.getInstDirectCalls.Load(); got != 1 {
			t.Fatalf("GetInstance re-read calls = %d, want 1", got)
		}
		if got := db.getNodeCalls.Load(); got != 1 {
			t.Fatalf("GetInstanceNode calls = %d, want 1", got)
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("WithScopeReadBatch calls = %d, want 2", got)
		}
		if got := st.withScopeCalls.Load(); got != 1 {
			t.Fatalf("WithScope calls = %d, want 1 (V1 claim)", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
	})

	t.Run("v1_claim_rebound_to_unhealthy_node_pauses_instead_of_using_stale_healthy_node", func(t *testing.T) {
		t.Parallel()
		op, inst, preClaimNode := sampleFirewallFixture(time.Now().UTC(), phaseConfigure, true)
		op.WorkerVersion = 1
		reboundUnhealthy := preClaimNode
		reboundUnhealthy.ID = "nod_fw_rebound_unhealthy"
		reboundUnhealthy.FirewallHealthy = false
		reboundUnhealthy.FirewallStatus = "unhealthy"
		db := &firewallFakeDB{
			op:   &op,
			inst: &inst,
			nodes: map[string]sqlc.TargetNode{
				preClaimNode.ID:     preClaimNode,
				reboundUnhealthy.ID: reboundUnhealthy,
			},
		}
		db.onClaim = func() {
			db.inst.NodeID = pgtype.Text{String: reboundUnhealthy.ID, Valid: true}
		}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		var logs bytes.Buffer
		ctrl := newFirewallTestController(st, &logs)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		wantOrder := []string{"GetOperation", "GetInstanceByOperation", "ClaimOperationV2", "GetInstance", "GetInstanceNode", "SetOperationPhase"}
		if got := db.queryNames(); !slices.Equal(got, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", got, wantOrder)
		}
		if len(db.setPhaseRecords) != 1 || db.setPhaseRecords[0].phase != phaseEnsure || db.setPhaseRecords[0].phaseAttempts != 0 {
			t.Fatalf("setPhaseRecords = %+v, want phase=%s attempts=0", db.setPhaseRecords, phaseEnsure)
		}
		if !strings.Contains(logs.String(), "node_id="+reboundUnhealthy.ID) {
			t.Fatalf("expected pause log for rebound node %s, got %q", reboundUnhealthy.ID, logs.String())
		}
	})

	t.Run("v1_claim_rebound_to_missing_node_blocks_with_rebound_node_id", func(t *testing.T) {
		t.Parallel()
		op, inst, preClaimNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
		op.WorkerVersion = 1
		const missingReboundNodeID = "nod_fw_rebound_missing"
		db := &firewallFakeDB{
			op:   &op,
			inst: &inst,
			nodes: map[string]sqlc.TargetNode{
				preClaimNode.ID: preClaimNode,
			},
		}
		db.onClaim = func() {
			db.inst.NodeID = pgtype.Text{String: missingReboundNodeID, Valid: true}
		}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		ctrl := newFirewallTestController(st, nil)

		_, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want pgx.ErrNoRows", err)
		}
		if !strings.Contains(err.Error(), "check firewall health of node "+missingReboundNodeID) {
			t.Fatalf("err = %q, want wrapped rebound node id %s", err.Error(), missingReboundNodeID)
		}
		wantOrder := []string{"GetOperation", "GetInstanceByOperation", "ClaimOperationV2", "GetInstance", "GetInstanceNode"}
		if got := db.queryNames(); !slices.Equal(got, wantOrder) {
			t.Fatalf("queryOrder = %v, want %v", got, wantOrder)
		}
	})

	t.Run("missing_node_blocks_step_with_wrapped_error", func(t *testing.T) {
		t.Parallel()
		op, inst, _ := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
		db := &firewallFakeDB{op: &op, inst: &inst, node: nil}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		ctrl := newFirewallTestController(st, nil)

		_, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("err = %v, want pgx.ErrNoRows", err)
		}
		if !strings.Contains(err.Error(), "check firewall health of node "+inst.NodeID.String) {
			t.Fatalf("err = %q, want firewall node error prefix", err.Error())
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("batchCalls = %d, want 2", got)
		}
		if got := st.rwTxCalls.Load(); got != 0 {
			t.Fatalf("rwTxCalls = %d, want 0", got)
		}
	})

	t.Run("unhealthy_configure_tick_resets_phase_via_separate_write_tx", func(t *testing.T) {
		t.Parallel()
		op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseConfigure, false)
		db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode}
		st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db}}
		ctrl := newFirewallTestController(st, nil)

		n, err := ctrl.step(context.Background(), op.TenantID, op.ID)
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n.done || n.wait != 250*time.Millisecond {
			t.Fatalf("next = %+v, want wait=250ms", n)
		}
		if got := st.batchCalls.Load(); got != 2 {
			t.Fatalf("batchCalls = %d, want 2", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("withTxCalls = %d, want 0 (setPhaseFor uses WithScope)", got)
		}
		if got := st.rwTxCalls.Load(); got != 1 {
			t.Fatalf("rwTxCalls = %d, want 1", got)
		}
		if len(db.setPhaseRecords) != 1 || db.setPhaseRecords[0].phase != phaseEnsure || db.setPhaseRecords[0].phaseAttempts != 0 {
			t.Fatalf("setPhaseRecords = %+v, want phase=%s attempts=0", db.setPhaseRecords, phaseEnsure)
		}
	})
}

func legacyPauseForUnhealthyFirewall(ctx context.Context, c *Controller, op sqlc.Operation, inst sqlc.AgentInstance) (bool, next, error) {
	switch op.Phase {
	case phaseEnsure, phaseAwaitEnsure, phaseRevokeBeforeConfigure, phaseConfigure, phaseAwaitReady:
	default:
		return false, next{}, nil
	}
	if !inst.TargetID.Valid || !inst.NodeID.Valid {
		return false, next{}, nil
	}

	var healthy bool
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		node, err := q.GetInstanceNode(ctx, sqlc.GetInstanceNodeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err != nil {
			return err
		}
		healthy = node.FirewallHealthy
		return nil
	})
	if err != nil {
		return true, next{}, fmt.Errorf("check firewall health of node %s: %w", inst.NodeID.String, err)
	}
	if healthy {
		if c.forgetStartupPause(op.ID) {
			c.o.Logger.InfoContext(ctx, "instance startup resumed after host firewall recovered",
				"operation_id", op.ID, "instance_id", inst.ID, "node_id", inst.NodeID.String)
		}
		return false, next{}, nil
	}
	return true, waitFor(c.o.PollInterval), nil
}

func legacyControllerStepAwaitEnsure(ctx context.Context, c *Controller, tenantID, operationID string) (next, error) {
	op, inst, gone, err := c.loadStep(ctx, tenantID, operationID)
	if err != nil {
		return next{}, err
	}
	if gone || op.Status == OpStatusSucceeded || op.Status == OpStatusFailed {
		return finished, nil
	}
	if redirected, n, err := c.redirectStartupForDesiredState(ctx, op, inst); redirected || err != nil {
		return n, err
	}
	if paused, n, err := legacyPauseForUnhealthyFirewall(ctx, c, op, inst); paused || err != nil {
		return n, err
	}
	if op.Phase != phaseConfigure {
		c.clearConfig(op.ID)
	}
	return c.awaitNode(ctx, op, inst, c.o.EnsureTimeout, phaseEnsure, c.ensured)
}

func reportFirewallBenchMetrics(b *testing.B, db *firewallFakeDB, st *firewallBaseStore, delay time.Duration) {
	b.Helper()
	b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	b.ReportMetric(float64(st.rwTxCalls.Load())/float64(b.N), "rw_txs/op")
	b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
	if delay > 0 {
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
	}
}

func BenchmarkPauseForUnhealthyFirewall(b *testing.B) {
	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_WithScopeTx_4RTTs", func(b *testing.B) {
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, skipHistory: true}
				st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
				ctrl := newFirewallTestController(st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					paused, _, err := legacyPauseForUnhealthyFirewall(ctx, ctrl, op, inst)
					if err != nil || paused {
						b.Fatalf("legacyPauseForUnhealthyFirewall: paused=%v err=%v", paused, err)
					}
				}
				b.StopTimer()
				reportFirewallBenchMetrics(b, db, &st.firewallBaseStore, rtt.delay)
			})

			b.Run("After_WithScopeReadBatch_1RTT", func(b *testing.B) {
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, skipHistory: true}
				st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
				ctrl := newFirewallTestController(st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					paused, _, err := ctrl.pauseForUnhealthyFirewall(ctx, op, inst)
					if err != nil || paused {
						b.Fatalf("pauseForUnhealthyFirewall: paused=%v err=%v", paused, err)
					}
				}
				b.StopTimer()
				reportFirewallBenchMetrics(b, db, &st.firewallBaseStore, rtt.delay)
			})
		})
	}
}

func BenchmarkControllerStepFirewall(b *testing.B) {
	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_LoadBatchPlusFirewallTx_5RTTs", func(b *testing.B) {
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, skipHistory: true}
				st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
				ctrl := newFirewallTestController(st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					n, err := legacyControllerStepAwaitEnsure(ctx, ctrl, op.TenantID, op.ID)
					if err != nil || n.done || n.wait != 250*time.Millisecond {
						b.Fatalf("legacyControllerStepAwaitEnsure: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				reportFirewallBenchMetrics(b, db, &st.firewallBaseStore, rtt.delay)
			})

			b.Run("After_LoadBatchPlusFirewallBatch_2RTTs", func(b *testing.B) {
				op, inst, targetNode := sampleFirewallFixture(time.Now().UTC(), phaseAwaitEnsure, true)
				db := &firewallFakeDB{op: &op, inst: &inst, node: &targetNode, skipHistory: true}
				st := &firewallBatchStore{firewallBaseStore: firewallBaseStore{db: db, rttDelay: rtt.delay, skipHistory: true}}
				ctrl := newFirewallTestController(st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					n, err := ctrl.step(ctx, op.TenantID, op.ID)
					if err != nil || n.done || n.wait != 250*time.Millisecond {
						b.Fatalf("step: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				reportFirewallBenchMetrics(b, db, &st.firewallBaseStore, rtt.delay)
			})
		})
	}
}
