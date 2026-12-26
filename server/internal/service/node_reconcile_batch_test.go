package service

import (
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
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type nodeReconcileRecordedCall struct {
	name string
	sql  string
	args []any
}

type nodeReconcileFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	node             sqlc.TargetNode
	nodeMissing      bool
	nodeErr          error
	statusErr        error
	batchErr         error
	missingErr       error
	recoveryErr      error
	recoveryTenants  []string
	recoveryListErr  error
	updatedInstances int64

	queries                atomic.Int64
	recoveryQueryCalls     atomic.Int64
	calls                  []nodeReconcileRecordedCall
	recoveryCalledTenants  []string
	recoveryCalledAfterTxC []int64
	committedRef           *atomic.Int64
}

func nodeReconcileSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func (db *nodeReconcileFakeDB) record(query string, args []any) string {
	db.queries.Add(1)
	name := nodeReconcileSQLName(query)
	if !db.skipHistory {
		db.mu.Lock()
		db.calls = append(db.calls, nodeReconcileRecordedCall{
			name: name,
			sql:  query,
			args: append([]any(nil), args...),
		})
		db.mu.Unlock()
	}
	return name
}

func (db *nodeReconcileFakeDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	name := db.record(query, args)
	switch name {
	case "RecordNodeInstancesActualStateBatch",
		"RecordPoolNodeInstancesActualStateBatch",
		"RecordTenantNodeInstancesActualStateBatch":
		if db.batchErr != nil {
			return pgconn.CommandTag{}, db.batchErr
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case "MarkNodeUnreportedInstancesMissing",
		"MarkPoolNodeUnreportedInstancesMissing",
		"MarkUnreportedInstancesMissing":
		if db.missingErr != nil {
			return pgconn.CommandTag{}, db.missingErr
		}
		return pgconn.NewCommandTag("UPDATE 0"), nil

	case "RecordPoolNodeInstanceActualState",
		"RecordInstanceActualState":
		if db.statusErr != nil {
			return pgconn.CommandTag{}, db.statusErr
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *nodeReconcileFakeDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := db.record(query, args)
	switch name {
	case "ListNodeRecoveryTenants", "ListPoolNodeRecoveryTenants":
		if db.recoveryErr != nil {
			return nil, db.recoveryErr
		}
		return &batchStringRows{items: slices.Clone(db.recoveryTenants)}, nil

	case "ListNodeRecoveryInstances":
		db.recoveryQueryCalls.Add(1)
		if !db.skipHistory {
			db.mu.Lock()
			if len(args) > 0 {
				db.recoveryCalledTenants = append(db.recoveryCalledTenants, fmt.Sprint(args[0]))
			}
			if db.committedRef != nil {
				db.recoveryCalledAfterTxC = append(db.recoveryCalledAfterTxC, db.committedRef.Load())
			}
			db.mu.Unlock()
		}
		if db.recoveryListErr != nil {
			return nil, db.recoveryListErr
		}
		return &structRows[sqlc.AgentInstance]{idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *nodeReconcileFakeDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return nodeResultRow{err: err}
	}
	name := db.record(query, args)
	switch name {
	case "GetNodeByID":
		if db.nodeErr != nil {
			return nodeResultRow{err: db.nodeErr}
		}
		if db.nodeMissing {
			return nodeResultRow{err: pgx.ErrNoRows}
		}
		return nodeResultRow{value: db.node}

	case "RecordNodeInstanceActualState":
		if db.statusErr != nil {
			return singleValueRow{err: db.statusErr}
		}
		if db.nodeErr != nil {
			return singleValueRow{err: db.nodeErr}
		}
		if db.nodeMissing {
			return singleValueRow{val: false}
		}
		if len(args) >= 8 {
			if id, _ := args[7].(string); id != "" {
				db.mu.Lock()
				db.updatedInstances++
				db.mu.Unlock()
			}
		}
		return singleValueRow{val: true}

	case "HasTenantNodeRecoveryInstances":
		if db.recoveryErr != nil {
			return singleValueRow{err: db.recoveryErr}
		}
		return singleValueRow{val: len(db.recoveryTenants) > 0}

	default:
		return nodeResultRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type nodeReconcileFakeStore struct {
	db          *nodeReconcileFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	batchSizes       []int
	batchQueryNames  [][]string

	txs              atomic.Int64
	committed        atomic.Int64
	rolledBack       atomic.Int64
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	sentBatches      atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	rtts             atomic.Int64
}

func newNodeReconcileFakeStore(db *nodeReconcileFakeDB, enableTx bool) *nodeReconcileFakeStore {
	s := &nodeReconcileFakeStore{db: db, enableTx: enableTx}
	db.committedRef = &s.committed
	return s
}

func (s *nodeReconcileFakeStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *nodeReconcileFakeStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *nodeReconcileFakeStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *nodeReconcileFakeStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&nodeReconcileDirectDBTX{store: s}))
	s.addRTT(1)
	if err != nil {
		s.rolledBack.Add(1)
		return err
	}
	s.committed.Add(1)
	return nil
}

func (s *nodeReconcileFakeStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if !s.enableTx {
		return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return fn(q, nil)
		})
	}
	s.txs.Add(1)
	s.withScopeTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	s.addRTT(2)
	tx := &nodeReconcileBatchTx{store: s}
	err := fn(sqlc.New(tx), tx)
	s.addRTT(1)
	if err != nil {
		s.rolledBack.Add(1)
		return err
	}
	s.committed.Add(1)
	return nil
}

type nodeReconcileDirectDBTX struct {
	store *nodeReconcileFakeStore
}

func (d *nodeReconcileDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.store.addRTT(1)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *nodeReconcileDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.store.addRTT(1)
	return d.store.db.Query(ctx, query, args...)
}

func (d *nodeReconcileDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.store.addRTT(1)
	return d.store.db.QueryRow(ctx, query, args...)
}

type nodeReconcileBatchTx struct {
	pgx.Tx
	store *nodeReconcileFakeStore
}

func (t *nodeReconcileBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&nodeReconcileDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *nodeReconcileBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&nodeReconcileDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *nodeReconcileBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&nodeReconcileDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *nodeReconcileBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sentBatches.Add(1)
	t.store.openBatches.Add(1)
	t.store.addRTT(1)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, nodeReconcileSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchSizes = append(t.store.batchSizes, b.Len())
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.mu.Unlock()
	}
	return &nodeReconcileBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type nodeReconcileBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *nodeReconcileFakeStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *nodeReconcileBatchResults) next() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *nodeReconcileBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *nodeReconcileBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.next()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *nodeReconcileBatchResults) QueryRow() pgx.Row {
	qq, err := r.next()
	if err != nil {
		return nodeResultRow{err: err}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *nodeReconcileBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

func TestNodeReconcileBatchPipelinePoolAndTenantHappyPaths(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantA := ids.New(ids.Tenant)
	tenantB := ids.New(ids.Tenant)
	inst1 := ids.New(ids.Instance)
	inst2 := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name            string
		nodeTenantID    string
		recoveryTenants []string
	}{
		{
			name:            "pool_node_no_recovery",
			nodeTenantID:    ids.PoolTenant,
			recoveryTenants: nil,
		},
		{
			name:            "tenant_node_no_recovery",
			nodeTenantID:    tenantA,
			recoveryTenants: nil,
		},
		{
			name:            "pool_node_with_recovery_after_commit",
			nodeTenantID:    ids.PoolTenant,
			recoveryTenants: []string{tenantA, tenantB},
		},
		{
			name:            "tenant_node_with_recovery_after_commit",
			nodeTenantID:    tenantA,
			recoveryTenants: []string{tenantA},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := clocktest.New(t0)
			db := &nodeReconcileFakeDB{
				node:            sqlc.TargetNode{ID: nodeID, TenantID: tc.nodeTenantID, FirewallHealthy: true},
				recoveryTenants: tc.recoveryTenants,
			}
			st := newNodeReconcileFakeStore(db, true)
			svc := NewNodeService(st, nil, clk, nil, nil, discard)

			msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{
					Instances: []*tunnelv1.InstanceStatus{
						{InstanceId: inst1, State: "running"},
						{InstanceId: inst2, State: "stopped", Detail: "oom"},
					},
				},
			}}
			require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))

			require.Equal(t, int64(1), st.sentBatches.Load())
			require.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
			require.Equal(t, []int{4}, st.batchSizes)
			require.Equal(t, [][]string{{
				"GetNodeByID",
				"RecordNodeInstancesActualStateBatch",
				"MarkNodeUnreportedInstancesMissing",
				"ListNodeRecoveryTenants",
			}}, st.batchQueryNames)
			require.Equal(t, store.Scope{Platform: true}, st.withScopeTxScope[0])
			var recoveryCall *nodeReconcileRecordedCall
			for i := range db.calls {
				if db.calls[i].name == "ListNodeRecoveryTenants" {
					recoveryCall = &db.calls[i]
					break
				}
			}
			require.NotNil(t, recoveryCall)
			require.Len(t, recoveryCall.args, 2)
			require.Equal(t, nodeID, recoveryCall.args[0])
			asOfArg, ok := recoveryCall.args[1].(pgtype.Timestamptz)
			require.True(t, ok)
			require.True(t, asOfArg.Valid && asOfArg.Time.Equal(t0))

			if len(tc.recoveryTenants) == 0 {
				require.Equal(t, int64(4), st.rtts.Load())
				require.Equal(t, int64(4), db.queries.Load())
				require.Equal(t, int64(1), st.txs.Load())
				require.Equal(t, int64(1), st.committed.Load())
				require.Zero(t, db.recoveryQueryCalls.Load())
			} else {
				require.Equal(t, int64(1+len(tc.recoveryTenants)), st.txs.Load())
				require.Equal(t, int64(1+len(tc.recoveryTenants)), st.committed.Load())
				require.Equal(t, tc.recoveryTenants, db.recoveryCalledTenants)
				for i, committedBefore := range db.recoveryCalledAfterTxC {
					require.GreaterOrEqual(t, committedBefore, int64(1+i), "recovery callback %d ran before commit", i)
				}
			}
		})
	}
}

func TestNodeReconcileBatchZeroReportedInstances(t *testing.T) {
	nodeID := ids.New(ids.Node)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name      string
		instances []*tunnelv1.InstanceStatus
	}{
		{name: "empty_report", instances: nil},
		{name: "all_invalid_instance_ids", instances: []*tunnelv1.InstanceStatus{{InstanceId: "bad-id", State: "running"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeReconcileFakeDB{
				node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
			}
			st := newNodeReconcileFakeStore(db, true)
			svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

			err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{Instances: tc.instances},
			}})
			require.NoError(t, err)

			require.Equal(t, int64(4), st.rtts.Load())
			require.Equal(t, int64(3), db.queries.Load())
			require.Equal(t, int64(1), st.sentBatches.Load())
			require.Equal(t, [][]string{{
				"GetNodeByID",
				"MarkNodeUnreportedInstancesMissing",
				"ListNodeRecoveryTenants",
			}}, st.batchQueryNames)

			var missingCall *nodeReconcileRecordedCall
			for i := range db.calls {
				if db.calls[i].name == "MarkNodeUnreportedInstancesMissing" {
					missingCall = &db.calls[i]
					break
				}
			}
			require.NotNil(t, missingCall)
			require.Len(t, missingCall.args, 3)
			reportedIDs, ok := missingCall.args[2].([]string)
			require.True(t, ok, "reported_ids argument must be []string")
			require.NotNil(t, reportedIDs, "reported_ids must be non-nil empty []string{} so PostgreSQL never evaluates NOT (id = ANY(NULL))")
			require.Empty(t, reportedIDs)
		})
	}
}

func TestNodeReconcileBatchMissingNodeRollsBackAndSkipsRecovery(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	db := &nodeReconcileFakeDB{
		nodeMissing:     true,
		recoveryTenants: []string{tenantID},
	}
	st := newNodeReconcileFakeStore(db, true)
	svc := NewNodeService(st, nil, clocktest.New(time.Now()), nil, nil, discard)

	err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{
			Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
		},
	}})
	require.ErrorIs(t, err, tunnel.ErrNodeRemoved)
	require.Equal(t, int64(1), st.txs.Load())
	require.Equal(t, int64(0), st.committed.Load())
	require.Equal(t, int64(1), st.rolledBack.Load())
	require.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
	require.Zero(t, db.recoveryQueryCalls.Load())
}

func TestNodeReconcileBatchDualFirewallRaceGuard(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, enableTx := range []bool{true, false} {
		mode := "batched_tx"
		if !enableTx {
			mode = "fallback_withscope"
		}
		t.Run(mode, func(t *testing.T) {
			db := &nodeReconcileFakeDB{
				node:            sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: false},
				recoveryTenants: []string{tenantID},
			}
			st := newNodeReconcileFakeStore(db, enableTx)
			svc := NewNodeService(st, nil, clocktest.New(time.Now()), nil, nil, discard)

			err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{
					Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
				},
			}})
			require.NoError(t, err)
			require.Equal(t, int64(1), st.txs.Load())
			require.Equal(t, int64(1), st.committed.Load())
			require.Zero(t, db.recoveryQueryCalls.Load(), "Step 1 FirewallHealthy==false must suppress recovery callbacks even when Step 4 returns tenants")
		})
	}
}

func TestNodeReconcileBatchMidBatchErrorRollsBack(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	boom := errors.New("db write failed")

	for _, tc := range []struct {
		name  string
		setup func(*nodeReconcileFakeDB)
	}{
		{name: "step2_batch_error", setup: func(d *nodeReconcileFakeDB) { d.batchErr = boom }},
		{name: "step3_missing_error", setup: func(d *nodeReconcileFakeDB) { d.missingErr = boom }},
		{name: "step4_recovery_prefilter_error", setup: func(d *nodeReconcileFakeDB) { d.recoveryErr = boom }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeReconcileFakeDB{
				node:            sqlc.TargetNode{ID: nodeID, TenantID: tenantID, FirewallHealthy: true},
				recoveryTenants: []string{tenantID},
			}
			tc.setup(db)
			st := newNodeReconcileFakeStore(db, true)
			svc := NewNodeService(st, nil, clocktest.New(time.Now()), nil, nil, discard)

			err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{
					Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
				},
			}})
			require.ErrorIs(t, err, boom)
			require.Equal(t, int64(0), st.committed.Load())
			require.Equal(t, int64(1), st.rolledBack.Load())
			require.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
			require.Zero(t, db.recoveryQueryCalls.Load())
		})
	}
}

func TestNodeReconcileFallbackWhenWithScopeTxUsesWithScope(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("happy_path_sequential_fallback", func(t *testing.T) {
		db := &nodeReconcileFakeDB{
			node:            sqlc.TargetNode{ID: nodeID, TenantID: tenantID, FirewallHealthy: true},
			recoveryTenants: []string{tenantID},
		}
		st := newNodeReconcileFakeStore(db, false)
		svc := NewNodeService(st, nil, clocktest.New(time.Now()), nil, nil, discard)

		err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{
				Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
			},
		}})
		require.NoError(t, err)
		require.Zero(t, st.sentBatches.Load())
		require.Equal(t, int64(2), st.withScopeCalls.Load())
		require.Equal(t, int64(2), st.committed.Load())
		require.Equal(t, []string{tenantID}, db.recoveryCalledTenants)
	})

	t.Run("missing_node_short_circuits_sequential_fallback", func(t *testing.T) {
		db := &nodeReconcileFakeDB{
			nodeMissing:     true,
			recoveryTenants: []string{tenantID},
		}
		st := newNodeReconcileFakeStore(db, false)
		svc := NewNodeService(st, nil, clocktest.New(time.Now()), nil, nil, discard)

		err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{
				Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
			},
		}})
		require.ErrorIs(t, err, tunnel.ErrNodeRemoved)
		require.Equal(t, int64(1), db.queries.Load())
		require.Equal(t, int64(1), st.rolledBack.Load())
		require.Zero(t, db.recoveryQueryCalls.Load())
	})
}

func TestNodeRecordStatusUnifiedAtomicQuery(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name         string
		nodeTenantID string
	}{
		{name: "pool_node_3_rtts", nodeTenantID: ids.PoolTenant},
		{name: "tenant_node_3_rtts", nodeTenantID: tenantID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &nodeReconcileFakeDB{
				node: sqlc.TargetNode{ID: nodeID, TenantID: tc.nodeTenantID},
			}
			st := newNodeReconcileFakeStore(db, true)
			svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

			err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
				Status: &tunnelv1.InstanceStatus{InstanceId: instID, State: "stopped", Detail: "oom"},
			}})
			require.NoError(t, err)
			require.Equal(t, int64(3), st.rtts.Load())
			require.Equal(t, int64(1), db.queries.Load())
			require.Equal(t, int64(1), st.txs.Load())
			require.Equal(t, int64(1), st.withScopeCalls.Load())
			require.Equal(t, int64(0), st.withScopeTxCalls.Load())
			require.Equal(t, int64(1), st.committed.Load())
			require.Equal(t, int64(1), db.updatedInstances)
			require.Len(t, db.calls, 1)
			require.Equal(t, "RecordNodeInstanceActualState", db.calls[0].name)
			require.Equal(t, nodeID, db.calls[0].args[0])
			require.Equal(t, "stopped", db.calls[0].args[1])
			require.Equal(t, "oom", db.calls[0].args[2])
			require.Equal(t, instID, db.calls[0].args[7])
		})
	}

	t.Run("missing_node_returns_err_node_removed_even_with_invalid_or_empty_instance_id", func(t *testing.T) {
		for _, idCase := range []struct {
			name string
			id   string
		}{
			{name: "valid_instance_id", id: instID},
			{name: "invalid_instance_id", id: "not-a-valid-instance"},
			{name: "empty_instance_id", id: ""},
		} {
			t.Run(idCase.name, func(t *testing.T) {
				db := &nodeReconcileFakeDB{nodeMissing: true}
				st := newNodeReconcileFakeStore(db, true)
				svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

				err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
					Status: &tunnelv1.InstanceStatus{InstanceId: idCase.id, State: "stopped"},
				}})
				require.ErrorIs(t, err, tunnel.ErrNodeRemoved)
				require.Equal(t, int64(3), st.rtts.Load())
				require.Equal(t, int64(1), db.queries.Load())
				require.Equal(t, int64(0), st.committed.Load())
				require.Equal(t, int64(1), st.rolledBack.Load())
			})
		}
	})

	t.Run("invalid_or_empty_instance_id_on_existing_node_preserves_nil_error_and_updates_0_rows", func(t *testing.T) {
		for _, badID := range []string{"", "bad-instance-id", ids.New(ids.Node)} {
			db := &nodeReconcileFakeDB{
				node: sqlc.TargetNode{ID: nodeID, TenantID: tenantID},
			}
			st := newNodeReconcileFakeStore(db, true)
			svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

			err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
				Status: &tunnelv1.InstanceStatus{InstanceId: badID, State: "stopped", Detail: "ignored"},
			}})
			require.NoError(t, err)
			require.Equal(t, int64(3), st.rtts.Load())
			require.Equal(t, int64(1), db.queries.Load())
			require.Equal(t, int64(1), st.committed.Load())
			require.Equal(t, int64(0), db.updatedInstances)
			require.Len(t, db.calls, 1)
			require.Equal(t, "", db.calls[0].args[1], "actual_state should be empty for invalid instance id")
			require.Equal(t, "", db.calls[0].args[2], "actual_detail should be empty for invalid instance id")
			require.Equal(t, "", db.calls[0].args[7], "id parameter must be empty string so updated CTE matches 0 rows")
		}
	})

	t.Run("db_error_propagates_and_rolls_back", func(t *testing.T) {
		boom := errors.New("connection lost")
		db := &nodeReconcileFakeDB{
			node:      sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant},
			statusErr: boom,
		}
		st := newNodeReconcileFakeStore(db, true)
		svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

		err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: instID, State: "running"},
		}})
		require.ErrorIs(t, err, boom)
		require.Equal(t, int64(0), st.committed.Load())
		require.Equal(t, int64(1), st.rolledBack.Load())
	})
}

func TestNodeReconcileAndStatusSQLContracts(t *testing.T) {
	nodeID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	db := &nodeReconcileFakeDB{
		node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
	}
	st := newNodeReconcileFakeStore(db, true)
	svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)

	require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
		Status: &tunnelv1.InstanceStatus{InstanceId: instID, State: "running"},
	}}))
	require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{
			Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
		},
	}}))

	sqlByName := make(map[string]string, len(db.calls))
	for _, c := range db.calls {
		sqlByName[c.name] = c.sql
	}

	statusSQL := sqlByName["RecordNodeInstanceActualState"]
	require.NotEmpty(t, statusSQL)
	for _, want := range []string{
		"WITH node AS",
		"FROM target_nodes WHERE id =",
		"updated AS",
		"UPDATE agent_instances i",
		"FROM node n",
		"<> ''",
		"i.node_id = n.id",
		"(n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)",
		"identity_missing",
		"node_recovery_attempts",
		"node_recovery_not_before",
		"make_interval",
		"RETURNING 1",
		"SELECT EXISTS(SELECT 1 FROM node)::boolean AS node_exists",
	} {
		require.Contains(t, statusSQL, want, "RecordNodeInstanceActualState SQL missing %q", want)
	}

	batchSQL := sqlByName["RecordNodeInstancesActualStateBatch"]
	require.NotEmpty(t, batchSQL)
	for _, want := range []string{
		"WITH batch AS",
		"unnest(",
		"UPDATE agent_instances i",
		"JOIN target_nodes n ON n.id =",
		"i.node_id = n.id",
		"(n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)",
		"identity_missing",
		"node_recovery_attempts",
		"node_recovery_not_before",
		"make_interval",
	} {
		require.Contains(t, batchSQL, want, "RecordNodeInstancesActualStateBatch SQL missing %q", want)
	}

	missingSQL := sqlByName["MarkNodeUnreportedInstancesMissing"]
	require.NotEmpty(t, missingSQL)
	for _, want := range []string{
		"UPDATE agent_instances i",
		"SET actual_state = 'missing'",
		"FROM target_nodes n",
		"i.node_id = n.id",
		"(n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)",
		"NOT (i.id = ANY(",
		"i.actual_state <> 'missing'",
	} {
		require.Contains(t, missingSQL, want, "MarkNodeUnreportedInstancesMissing SQL missing %q", want)
	}

	recoverySQL := sqlByName["ListNodeRecoveryTenants"]
	require.NotEmpty(t, recoverySQL)
	for _, want := range []string{
		"SELECT DISTINCT i.tenant_id",
		"JOIN target_nodes n",
		"(n.tenant_id = app_pool_tenant() OR i.tenant_id = n.tenant_id)",
		"n.firewall_healthy",
		"i.node_recovery_not_before <=",
		"NOT EXISTS",
		"ORDER BY i.tenant_id",
	} {
		require.Contains(t, recoverySQL, want, "ListNodeRecoveryTenants SQL missing %q", want)
	}
}

func legacySequentialReconcile(ctx context.Context, st Store, nodeID string, observedAt time.Time, reported, states, details []string) error {
	stableBefore := observedAt.Add(-nodeRecoveryStableWindow)
	return st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		node, err := q.GetNodeByID(ctx, nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrNodeRemoved
		}
		if err != nil {
			return err
		}
		if len(reported) > 0 {
			if _, err := q.RecordPoolNodeInstancesActualStateBatch(ctx, sqlc.RecordPoolNodeInstancesActualStateBatchParams{
				NodeID: nodeID, Ids: reported, ActualStates: states, ActualDetails: details,
				ObservedAt: ts(observedAt), StableBefore: ts(stableBefore),
				RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
			}); err != nil {
				return err
			}
		}
		if err := q.MarkPoolNodeUnreportedInstancesMissing(ctx, sqlc.MarkPoolNodeUnreportedInstancesMissingParams{
			NodeID: nodeID, ReportedIds: reported, ObservedAt: ts(observedAt),
		}); err != nil {
			return err
		}
		if node.FirewallHealthy {
			_, err = q.ListPoolNodeRecoveryTenants(ctx, sqlc.ListPoolNodeRecoveryTenantsParams{
				NodeID: nodeID, AsOf: ts(observedAt),
			})
			return err
		}
		return nil
	})
}

func legacySequentialRecordStatus(ctx context.Context, st Store, nodeID string, observedAt time.Time, stMsg *tunnelv1.InstanceStatus) error {
	return st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.GetNodeByID(ctx, nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrNodeRemoved
		}
		if err != nil {
			return err
		}
		if !ids.Valid(ids.Instance, stMsg.GetInstanceId()) {
			return nil
		}
		_, err = q.RecordPoolNodeInstanceActualState(ctx, sqlc.RecordPoolNodeInstanceActualStateParams{
			ID: stMsg.GetInstanceId(), NodeID: nodeID,
			ActualState: truncate(stMsg.GetState(), 32), ActualDetail: truncate(stMsg.GetDetail(), 255),
			ObservedAt: ts(observedAt), StableBefore: ts(observedAt.Add(-nodeRecoveryStableWindow)),
			RecoveryBaseSeconds: nodeRecoveryBaseDelay.Seconds(), RecoveryMaxSeconds: nodeRecoveryMaxDelay.Seconds(),
		})
		return err
	})
}

func BenchmarkNodeReconcile(b *testing.B) {
	nodeID := ids.New(ids.Node)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	instances := make([]*tunnelv1.InstanceStatus, 50)
	for i := range instances {
		instances[i] = &tunnelv1.InstanceStatus{InstanceId: ids.New(ids.Instance), State: "running"}
	}
	report := &tunnelv1.ReconcileReport{Instances: instances}
	msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{Reconcile: report}}
	reported, states, details := prepareReconcileStatuses(instances)

	b.Run("legacy_6rtt/rtt_1ms", func(b *testing.B) {
		db := &nodeReconcileFakeDB{
			skipHistory: true,
			node:        sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
		}
		st := newNodeReconcileFakeStore(db, true)
		st.skipHistory = true
		st.rttDelay = time.Millisecond
		b.ResetTimer()
		for range b.N {
			if err := legacySequentialReconcile(b.Context(), st, nodeID, t0, reported, states, details); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("batched_4rtt/rtt_1ms", func(b *testing.B) {
		db := &nodeReconcileFakeDB{
			skipHistory: true,
			node:        sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
		}
		st := newNodeReconcileFakeStore(db, true)
		st.skipHistory = true
		st.rttDelay = time.Millisecond
		svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)
		b.ResetTimer()
		for range b.N {
			if err := svc.NodeMessage(b.Context(), nodeID, msg); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})
}

func BenchmarkNodeRecordStatus(b *testing.B) {
	nodeID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	stMsg := &tunnelv1.InstanceStatus{InstanceId: instID, State: "running"}
	msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{Status: stMsg}}

	b.Run("legacy_4rtt/rtt_1ms", func(b *testing.B) {
		db := &nodeReconcileFakeDB{
			skipHistory: true,
			node:        sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant},
		}
		st := newNodeReconcileFakeStore(db, true)
		st.skipHistory = true
		st.rttDelay = time.Millisecond
		b.ResetTimer()
		for range b.N {
			if err := legacySequentialRecordStatus(b.Context(), st, nodeID, t0, stMsg); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("unified_3rtt/rtt_1ms", func(b *testing.B) {
		db := &nodeReconcileFakeDB{
			skipHistory: true,
			node:        sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant},
		}
		st := newNodeReconcileFakeStore(db, true)
		st.skipHistory = true
		st.rttDelay = time.Millisecond
		svc := NewNodeService(st, nil, clocktest.New(t0), nil, nil, discard)
		b.ResetTimer()
		for range b.N {
			if err := svc.NodeMessage(b.Context(), nodeID, msg); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})
}
