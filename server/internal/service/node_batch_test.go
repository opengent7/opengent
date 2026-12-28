package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type batchCountingDB struct {
	node            sqlc.TargetNode
	nodeErr         error
	recoveryTenants []string
	hasTenantDue    bool
	failOnSubstring string
	failErr         error
	rtt             time.Duration
	onQuery         func(query string, args []any)
	poolDueFn       func(asOf time.Time) []string
	tenantDueFn     func(asOf time.Time) bool

	queries     atomic.Int64
	wireRTTs    atomic.Int64
	lastSQLs    []string
	lastArgs    [][]any
	lastArgsLen int
}

func (d *batchCountingDB) sleepRTT(ctx context.Context) error {
	d.wireRTTs.Add(1)
	if d.rtt <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d.rtt)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *batchCountingDB) maybeFail(ctx context.Context, query string, args []any) error {
	if err := d.sleepRTT(ctx); err != nil {
		return err
	}
	d.queries.Add(1)
	d.lastSQLs = append(d.lastSQLs, query)
	d.lastArgs = append(d.lastArgs, args)
	if d.onQuery != nil {
		d.onQuery(query, args)
	}
	if d.failOnSubstring != "" && strings.Contains(query, d.failOnSubstring) {
		return d.failErr
	}
	return nil
}

func (d *batchCountingDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.lastArgsLen = len(args)
	if err := d.maybeFail(ctx, query, args); err != nil {
		return pgconn.CommandTag{}, err
	}
	return pgconn.NewCommandTag("OK 1"), nil
}

func (d *batchCountingDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := d.maybeFail(ctx, query, args); err != nil {
		return nil, err
	}
	if strings.Contains(query, "ListPoolNodeRecoveryTenants") && d.poolDueFn != nil && len(args) >= 2 {
		if asOf, ok := args[1].(pgtype.Timestamptz); ok {
			return &batchStringRows{items: d.poolDueFn(asOf.Time)}, nil
		}
	}
	if strings.Contains(query, "ListNodeRecoveryInstances") {
		return &batchStringRows{}, nil
	}
	return &batchStringRows{items: d.recoveryTenants}, nil
}

func (d *batchCountingDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := d.maybeFail(ctx, query, args); err != nil {
		return nodeResultRow{err: err}
	}
	if strings.Contains(query, "UpdateNodeHeartbeat") {
		if d.nodeErr != nil {
			return nodeResultRow{err: d.nodeErr}
		}
		return nodeResultRow{value: sqlc.UpdateNodeHeartbeatRow{
			ID:                 d.node.ID,
			TenantID:           d.node.TenantID,
			TargetID:           d.node.TargetID,
			Hostname:           d.node.Hostname,
			FirewallHealthy:    d.node.FirewallHealthy,
			FirewallIncidentID: d.node.FirewallIncidentID,
			FirewallSequence:   d.node.FirewallSequence,
			FirewallStatus:     d.node.FirewallStatus,
		}}
	}
	if strings.Contains(query, "GetNodeByID") {
		if d.nodeErr != nil {
			return nodeResultRow{err: d.nodeErr}
		}
		return nodeResultRow{value: d.node}
	}
	if strings.Contains(query, "HasTenantNodeRecoveryInstances") {
		if d.tenantDueFn != nil && len(args) >= 3 {
			if asOf, ok := args[2].(pgtype.Timestamptz); ok {
				return singleValueRow{val: d.tenantDueFn(asOf.Time)}
			}
		}
		return singleValueRow{val: d.hasTenantDue}
	}
	return nodeResultRow{err: pgx.ErrNoRows}
}

type singleValueRow struct {
	val any
	err error
}

func (r singleValueRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	reflect.ValueOf(dest[0]).Elem().Set(reflect.ValueOf(r.val))
	return nil
}

type batchStringRows struct {
	pgx.Rows
	items []string
	idx   int
	done  bool
}

func (r *batchStringRows) Close()                                       { r.done = true }
func (r *batchStringRows) Err() error                                   { return nil }
func (r *batchStringRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *batchStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *batchStringRows) RawValues() [][]byte                          { return nil }
func (r *batchStringRows) Conn() *pgx.Conn                              { return nil }
func (r *batchStringRows) Values() ([]any, error)                       { return []any{r.items[r.idx-1]}, nil }

func (r *batchStringRows) Next() bool {
	if r.done || r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *batchStringRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.items[r.idx-1]
	return nil
}

type batchCountingStore struct {
	db         *batchCountingDB
	txs        atomic.Int64
	committed  atomic.Int64
	rolledBack atomic.Int64
}

func (s *batchCountingStore) reset() {
	s.txs.Store(0)
	s.committed.Store(0)
	s.rolledBack.Store(0)
	s.db.queries.Store(0)
	s.db.wireRTTs.Store(0)
	s.db.lastSQLs = nil
	s.db.lastArgs = nil
}

func (s *batchCountingStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *batchCountingStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *batchCountingStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txs.Add(1)
	if err := s.db.sleepRTT(ctx); err != nil {
		return err
	}
	if err := s.db.sleepRTT(ctx); err != nil {
		return err
	}
	if err := fn(sqlc.New(s.db), nil); err != nil {
		s.rolledBack.Add(1)
		return err
	}
	s.committed.Add(1)
	return s.db.sleepRTT(ctx)
}

func (s *batchCountingStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func TestPrepareReconcileStatusesBoundaryMatrix(t *testing.T) {
	id1, id2 := ids.New(ids.Instance), ids.New(ids.Instance)
	longState := strings.Repeat("a", 40)
	longDetail := strings.Repeat("界", 100)

	idsList, states, details := prepareReconcileStatuses(nil)
	require.NotNil(t, idsList, "reported slice must be non-nil for PostgreSQL ANY($reported_ids)")
	require.Empty(t, idsList)
	require.Nil(t, states)
	require.Nil(t, details)

	idsList, states, details = prepareReconcileStatuses([]*tunnelv1.InstanceStatus{
		{InstanceId: "invalid-id", State: "running"},
		{InstanceId: id1, State: "running", Detail: "first"},
		{InstanceId: id2, State: longState, Detail: longDetail},
		{InstanceId: id1, State: "stopped\x00", Detail: "oom\x00\xffdetail"},
	})
	require.Equal(t, []string{id1, id2}, idsList)
	require.Equal(t, []string{"stopped", strings.Repeat("a", 32)}, states)
	require.Equal(t, "oomdetail", details[0])
	require.LessOrEqual(t, len(details[1]), 255)
	require.True(t, utf8.ValidString(details[1]))
	require.False(t, strings.ContainsRune(details[0], 0))
}

func TestSanitizePGTextBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		maxBytes int
		want     string
	}{
		{name: "empty", in: "", maxBytes: 32, want: ""},
		{name: "ascii_unchanged", in: "blocked.example.com", maxBytes: 253, want: "blocked.example.com"},
		{name: "embedded_nul", in: "bad\x00host\x00.test", maxBytes: 253, want: "badhost.test"},
		{name: "only_nuls", in: "\x00\x00\x00", maxBytes: 32, want: ""},
		{name: "invalid_utf8_within_limit", in: "abc\xff\xfe\x80def", maxBytes: 32, want: "abcdef"},
		{name: "invalid_utf8_trailing_partial_rune_within_limit", in: strings.Repeat("a", 31) + "\xc3", maxBytes: 32, want: strings.Repeat("a", 31)},
		{name: "leading_nuls_stripped_before_truncation", in: strings.Repeat("\x00", 64) + "ok.test", maxBytes: 32, want: "ok.test"},
		{name: "nul_invalid_utf8_and_multibyte_truncation", in: "\x00\xff" + strings.Repeat("界", 15), maxBytes: 32, want: strings.Repeat("界", 10)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizePGText(tc.in, tc.maxBytes)
			require.Equal(t, tc.want, got)
			require.LessOrEqual(t, len(got), tc.maxBytes)
			require.True(t, utf8.ValidString(got))
			require.NotContains(t, got, "\x00")
		})
	}
}

func TestPrepareEgressBlockBatchesBoundaryMatrix(t *testing.T) {
	tid := ids.New(ids.Tenant)
	iid := ids.New(ids.Instance)
	bid := ids.New(ids.CustomImageBuild)

	instB, buildB := prepareEgressBlockBatches(nil, true)
	require.Empty(t, instB.ids)
	require.Empty(t, buildB.ids)

	overCap := make([]*tunnelv1.EgressBlock, maxBlocksPerReport+5)
	for i := range overCap {
		overCap[i] = &tunnelv1.EgressBlock{TenantId: tid, InstanceId: iid, Host: "h", Port: 443, Reason: "r", Count: 1}
	}
	instB, _ = prepareEgressBlockBatches(&tunnelv1.EgressBlocks{Blocks: overCap}, true)
	require.Len(t, instB.ids, maxBlocksPerReport)

	blocks := []*tunnelv1.EgressBlock{
		{
			TenantId: tid, InstanceId: iid,
			Host: strings.Repeat("x", 300), Addr: strings.Repeat("1", 80),
			Port: 70000, Reason: strings.Repeat("界", 20), Count: 1 << 31,
			FirstAtUnix: 200, LastAtUnix: 100,
		},
		{
			TenantId: tid, InstanceId: iid,
			Host: "nul\x00host\xff.test", Addr: "10.0.\x000.1\xfe",
			Port: 443, Reason: "domain\x00_\xc3not_allowed", Count: 3,
			FirstAtUnix: 10, LastAtUnix: 20,
		},
		{TenantId: tid, InstanceId: bid, Host: "bld\x00\xff.test", Addr: "198.51.\x00100.1", Port: 443, Reason: "r\x00", Count: 2, FirstAtUnix: 10, LastAtUnix: 20},
		{TenantId: "bad-tnt", InstanceId: iid, Host: "drop"},
		{TenantId: tid, InstanceId: "bad-id", Host: "drop"},
	}
	instB, buildB = prepareEgressBlockBatches(&tunnelv1.EgressBlocks{Blocks: blocks}, true)
	require.Len(t, instB.ids, 2)
	require.Len(t, buildB.ids, 1)
	require.Len(t, instB.hosts[0], 253)
	require.Len(t, instB.addrs[0], 64)
	require.Equal(t, int32(65535), instB.ports[0])
	require.LessOrEqual(t, len(instB.reasons[0]), 32)
	require.True(t, utf8.ValidString(instB.reasons[0]))
	require.Equal(t, int32(1<<30), instB.counts[0])
	require.True(t, instB.firstSeenAts[0].Time.Equal(instB.lastSeenAts[0].Time))
	require.Equal(t, "nulhost.test", instB.hosts[1])
	require.Equal(t, "10.0.0.1", instB.addrs[1])
	require.Equal(t, "domain_not_allowed", instB.reasons[1])
	require.Equal(t, "bld.test", buildB.hosts[0])
	require.Equal(t, "198.51.100.1", buildB.addrs[0])
	require.Equal(t, "r", buildB.reasons[0])

	instB, buildB = prepareEgressBlockBatches(&tunnelv1.EgressBlocks{Blocks: blocks}, false)
	require.Len(t, instB.ids, 2)
	require.Empty(t, buildB.ids)
}

func TestReconcileRereadsClockBeforeRecoveryPrefilter(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name         string
		nodeTenantID string
		actualQuery  string
		missingQuery string
		prefilterSQL string
	}{
		{
			name:         "pool_node",
			nodeTenantID: ids.PoolTenant,
			actualQuery:  "RecordPoolNodeInstancesActualStateBatch",
			missingQuery: "MarkPoolNodeUnreportedInstancesMissing",
			prefilterSQL: "ListPoolNodeRecoveryTenants",
		},
		{
			name:         "tenant_node",
			nodeTenantID: tenantID,
			actualQuery:  "RecordTenantNodeInstancesActualStateBatch",
			missingQuery: "MarkUnreportedInstancesMissing",
			prefilterSQL: "HasTenantNodeRecoveryInstances",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
			notBefore := t0.Add(2 * time.Second)
			clk := clocktest.New(t0)

			var observedActualAt, observedMissingAt, prefilterAsOf, recoveryAsOf time.Time
			var recoveryQueried bool
			db := &batchCountingDB{
				node: sqlc.TargetNode{ID: nodeID, TenantID: tc.nodeTenantID, FirewallHealthy: true},
				poolDueFn: func(asOf time.Time) []string {
					prefilterAsOf = asOf
					if !asOf.Before(notBefore) {
						return []string{tenantID}
					}
					return nil
				},
				tenantDueFn: func(asOf time.Time) bool {
					prefilterAsOf = asOf
					return !asOf.Before(notBefore)
				},
				onQuery: func(query string, args []any) {
					switch {
					case strings.Contains(query, tc.actualQuery):
						for _, arg := range args {
							if tsVal, ok := arg.(pgtype.Timestamptz); ok {
								observedActualAt = tsVal.Time
								break
							}
						}
						clk.Advance(5 * time.Second)
					case strings.Contains(query, tc.missingQuery):
						for _, arg := range args {
							if tsVal, ok := arg.(pgtype.Timestamptz); ok {
								observedMissingAt = tsVal.Time
								break
							}
						}
					case strings.Contains(query, "ListNodeRecoveryInstances"):
						recoveryQueried = true
						for _, arg := range args {
							if tsVal, ok := arg.(pgtype.Timestamptz); ok {
								recoveryAsOf = tsVal.Time
								break
							}
						}
					}
				},
			}
			st := &batchCountingStore{db: db}
			svc := NewNodeService(st, nil, clk, nil, nil, discard)

			msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{
					Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "stopped"}},
				},
			}}
			require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
			require.True(t, observedActualAt.Equal(t0), "actual-state batch must keep observedAt")
			require.True(t, observedMissingAt.Equal(t0), "missing-mark query must keep observedAt")
			require.True(t, prefilterAsOf.Equal(t0.Add(5*time.Second)), "recovery prefilter must re-read clock after actual-state queries")
			require.True(t, recoveryQueried, "expired node_recovery_not_before must trigger recovery on the same tick")
			require.True(t, recoveryAsOf.Equal(t0.Add(5*time.Second)))
			require.Equal(t, int64(2), st.txs.Load())
		})
	}
}

func TestNodeServiceBatchQueryCountsAndSlowRTT(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.Real{}

	makeInstances := func(n int) []*tunnelv1.InstanceStatus {
		out := make([]*tunnelv1.InstanceStatus, n)
		for i := range n {
			out[i] = &tunnelv1.InstanceStatus{InstanceId: ids.New(ids.Instance), State: "running"}
		}
		return out
	}

	t.Run("pool_node_reconcile_I500_is_O1_queries", func(t *testing.T) {
		db := &batchCountingDB{node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true}}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: makeInstances(500)},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(4), db.queries.Load())
		require.Equal(t, int64(7), db.wireRTTs.Load())
	})

	t.Run("pool_node_reconcile_unhealthy_firewall_skips_recovery_check", func(t *testing.T) {
		db := &batchCountingDB{node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: false}}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: makeInstances(50)},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(3), db.queries.Load())
	})

	t.Run("pool_node_reconcile_empty_report_skips_batch_update", func(t *testing.T) {
		db := &batchCountingDB{node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true}}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(3), db.queries.Load())
	})

	t.Run("tenant_node_reconcile_I500_is_O1_queries", func(t *testing.T) {
		db := &batchCountingDB{node: sqlc.TargetNode{ID: nodeID, TenantID: tenantID, FirewallHealthy: true}}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: makeInstances(500)},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(4), db.queries.Load())
	})

	t.Run("pool_node_status_is_2_queries", func(t *testing.T) {
		db := &batchCountingDB{node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant}}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: ids.New(ids.Instance), State: "running"},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(2), db.queries.Load())
	})

	t.Run("volumeUsage_N2000_is_1_tx_1_query", func(t *testing.T) {
		db := &batchCountingDB{}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)

		items := make([]*tunnelv1.InstanceVolumeUsage, maxUsagePerReport)
		for i := range items {
			items[i] = &tunnelv1.InstanceVolumeUsage{TenantId: ids.New(ids.Tenant), InstanceId: ids.New(ids.Instance), Bytes: int64(i)}
		}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: items},
		}}))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(1), db.queries.Load())
		require.Equal(t, int64(4), db.wireRTTs.Load())

		st.reset()
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{
				{TenantId: "bad", InstanceId: ids.New(ids.Instance), Bytes: 100},
				{TenantId: tenantID, InstanceId: ids.New(ids.Instance), Bytes: -5},
			}},
		}}))
		require.Equal(t, int64(0), st.txs.Load())
		require.Equal(t, int64(0), db.queries.Load())
	})

	t.Run("egressBlocks_N500_is_1_tx_1_or_2_queries", func(t *testing.T) {
		db := &batchCountingDB{}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, nil, clk, nil, nil, discard)
		tunnelSvc := NewInstanceTunnelService(st, clk, InstallInfo{}, discard)

		blocks := make([]*tunnelv1.EgressBlock, maxBlocksPerReport)
		for i := range blocks {
			blocks[i] = &tunnelv1.EgressBlock{TenantId: ids.New(ids.Tenant), InstanceId: ids.New(ids.Instance), Host: "h", Port: 443, Reason: "r", Count: 1}
		}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blocks},
		}}))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(1), db.queries.Load())

		st.reset()
		blocks[0].InstanceId = ids.New(ids.CustomImageBuild)
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blocks},
		}}))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(2), db.queries.Load())

		st.reset()
		require.NoError(t, tunnelSvc.RecordEgressBlocks(t.Context(), &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blocks},
		}}))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(1), db.queries.Load())
	})

	t.Run("simulated_slow_rtt_1ms_and_5ms", func(t *testing.T) {
		for _, rtt := range []time.Duration{1 * time.Millisecond, 5 * time.Millisecond} {
			db := &batchCountingDB{
				node: sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
				rtt:  rtt,
			}
			st := &batchCountingStore{db: db}
			svc := NewNodeService(st, nil, clk, nil, nil, discard)

			start := time.Now()
			require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
				Reconcile: &tunnelv1.ReconcileReport{Instances: makeInstances(500)},
			}}))
			recDur := time.Since(start)
			require.Equal(t, int64(7), db.wireRTTs.Load())
			require.Less(t, recDur, 500*time.Millisecond)

			st.reset()
			items := make([]*tunnelv1.InstanceVolumeUsage, maxUsagePerReport)
			for i := range items {
				items[i] = &tunnelv1.InstanceVolumeUsage{TenantId: tenantID, InstanceId: ids.New(ids.Instance), Bytes: 1024}
			}
			start = time.Now()
			require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
				VolumeUsage: &tunnelv1.VolumeUsage{Instances: items},
			}}))
			useDur := time.Since(start)
			require.Equal(t, int64(4), db.wireRTTs.Load())
			require.Less(t, useDur, 500*time.Millisecond)
			t.Logf("MOCK_RTT_%s reconcile_I500=%v (rtts=7) volumeUsage_N2000=%v (rtts=4)", rtt, recDur, useDur)
		}
	})
}

func TestNodeServiceBatchCancellationAndErrors(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	instID := ids.New(ids.Instance)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.Real{}
	baseGoroutines := runtime.NumGoroutine()

	boom := errors.New("connection reset by peer")
	db := &batchCountingDB{
		node:            sqlc.TargetNode{ID: nodeID, TenantID: ids.PoolTenant, FirewallHealthy: true},
		failOnSubstring: "RecordPoolNodeInstancesActualStateBatch",
		failErr:         boom,
	}
	st := &batchCountingStore{db: db}
	svc := NewNodeService(st, nil, clk, nil, nil, discard)

	err := svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{{InstanceId: instID, State: "running"}}},
	}})
	require.ErrorIs(t, err, boom)

	db.failOnSubstring = ""
	db.rtt = 200 * time.Millisecond
	cctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	err = svc.NodeMessage(cctx, nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
		VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{{TenantId: tenantID, InstanceId: instID, Bytes: 1}}},
	}})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.LessOrEqual(t, runtime.NumGoroutine(), baseGoroutines+2)
}

func BenchmarkNodeServiceBatchSlowRTT(b *testing.B) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.Real{}

	reconcileInstances := make([]*tunnelv1.InstanceStatus, 500)
	for i := range reconcileInstances {
		reconcileInstances[i] = &tunnelv1.InstanceStatus{InstanceId: ids.New(ids.Instance), State: "running"}
	}
	reconcileMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{Instances: reconcileInstances},
	}}
	statusMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
		Status: &tunnelv1.InstanceStatus{InstanceId: reconcileInstances[0].InstanceId, State: "running"},
	}}
	usageItems := make([]*tunnelv1.InstanceVolumeUsage, maxUsagePerReport)
	for i := range usageItems {
		usageItems[i] = &tunnelv1.InstanceVolumeUsage{TenantId: tenantID, InstanceId: reconcileInstances[i%len(reconcileInstances)].InstanceId, Bytes: 4096}
	}
	usageMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
		VolumeUsage: &tunnelv1.VolumeUsage{Instances: usageItems},
	}}
	blockItems := make([]*tunnelv1.EgressBlock, maxBlocksPerReport)
	for i := range blockItems {
		blockItems[i] = &tunnelv1.EgressBlock{TenantId: tenantID, InstanceId: reconcileInstances[i%len(reconcileInstances)].InstanceId, Host: "blocked.test", Port: 443, Reason: "domain_not_allowed", Count: 1}
	}
	blocksMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
		EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blockItems},
	}}

	heartbeatMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
		Heartbeat: &tunnelv1.Heartbeat{
			Used:             &tunnelv1.Resources{CpuMillis: 2000, MemoryBytes: 4096 << 20, DiskBytes: 20 << 30},
			RunningInstances: 12,
			HostFirewall:     &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1},
		},
	}}

	for _, tc := range []struct {
		name string
		msg  *tunnelv1.AgentMessage
	}{
		{"heartbeat_steady_state", heartbeatMsg},
		{"reconcile_pool_I500", reconcileMsg},
		{"status_pool", statusMsg},
		{"volumeUsage_N2000", usageMsg},
		{"egressBlocks_N500", blocksMsg},
	} {
		for _, rtt := range []time.Duration{0, 1 * time.Millisecond} {
			b.Run(tc.name+"/rtt_"+rtt.String(), func(b *testing.B) {
				db := &batchCountingDB{
					node: sqlc.TargetNode{
						ID:               nodeID,
						TenantID:         ids.PoolTenant,
						FirewallHealthy:  true,
						FirewallStatus:   "healthy",
						FirewallSequence: 1,
					},
					rtt: rtt,
				}
				st := &batchCountingStore{db: db}
				svc := NewNodeService(st, nil, clk, nil, nil, discard)
				b.ResetTimer()
				for range b.N {
					if err := svc.NodeMessage(b.Context(), nodeID, tc.msg); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
				b.ReportMetric(float64(db.wireRTTs.Load())/float64(b.N), "rtts/op")
			})
		}
	}
}
