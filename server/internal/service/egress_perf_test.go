package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type egressRuleRows struct {
	rows []sqlc.EgressRule
	idx  int
}

func (*egressRuleRows) Close()                                       {}
func (*egressRuleRows) Err() error                                   { return nil }
func (*egressRuleRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*egressRuleRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*egressRuleRows) RawValues() [][]byte                          { return nil }
func (*egressRuleRows) Conn() *pgx.Conn                              { return nil }
func (*egressRuleRows) TypeMap() *pgtype.Map                         { return nil }
func (r *egressRuleRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *egressRuleRows) Values() ([]any, error)                     { return nil, nil }
func (r *egressRuleRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*pgtype.Text) = row.ProjectID
	*dest[3].(*string) = row.Domain
	*dest[4].(*string) = row.Cidr
	*dest[5].(*[]int32) = row.Ports
	*dest[6].(*string) = row.Action
	*dest[7].(*pgtype.Timestamptz) = row.ExpiresAt
	*dest[8].(*string) = row.Description
	*dest[9].(*string) = row.Source
	*dest[10].(*string) = row.CreatedBy
	*dest[11].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[12].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type fleetEgressDB struct {
	nodes         []sqlc.ListEgressNodesRow
	instances     []fakeEgressInstance
	rulesByTenant map[string][]sqlc.EgressRule
	dbLatency     time.Duration

	listNodesErr  error
	listTunnelErr error
	nodeBatchErr  func(nodeIDs []string) error

	sqlReads       atomic.Int64
	sqlWrites      atomic.Int64
	listQueryReads atomic.Int64
	listNodesCalls atomic.Int64

	mu             sync.Mutex
	hashes         map[string]string
	nodeBatchSizes []int
}

func (db *fleetEgressDB) sleepDB(ctx context.Context) error {
	if db.dbLatency <= 0 {
		return nil
	}
	t := time.NewTimer(db.dbLatency)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (db *fleetEgressDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := db.sleepDB(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	db.sqlWrites.Add(1)
	if strings.Contains(query, "SetNodeEgressPolicyHash") {
		db.mu.Lock()
		if db.hashes == nil {
			db.hashes = map[string]string{}
		}
		db.hashes[args[1].(string)] = args[2].(string)
		db.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *fleetEgressDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := db.sleepDB(ctx); err != nil {
		return nil, err
	}
	db.sqlReads.Add(1)
	switch {
	case strings.Contains(query, "ListEgressNodes"):
		db.listQueryReads.Add(1)
		db.listNodesCalls.Add(1)
		if db.listNodesErr != nil {
			return nil, db.listNodesErr
		}
		rows := make([][]string, 0, len(db.nodes))
		for _, n := range db.nodes {
			rows = append(rows, []string{n.ID, n.TenantID, n.EgressPolicyHash})
		}
		return &stringTupleRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListNodesEgressInstances"):
		db.listQueryReads.Add(1)
		nodeIDs := args[0].([]string)
		states := args[1].([]string)
		db.mu.Lock()
		db.nodeBatchSizes = append(db.nodeBatchSizes, len(nodeIDs))
		db.mu.Unlock()
		if db.nodeBatchErr != nil {
			if err := db.nodeBatchErr(nodeIDs); err != nil {
				return nil, err
			}
		}
		var rows [][]string
		for _, inst := range db.instances {
			if inst.nodeID != "" && slices.Contains(nodeIDs, inst.nodeID) && slices.Contains(states, inst.state) {
				rows = append(rows, []string{inst.nodeID, inst.id, inst.tenantID, inst.projectID})
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i][0] != rows[j][0] {
				return rows[i][0] < rows[j][0]
			}
			return rows[i][1] < rows[j][1]
		})
		return &stringTupleRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListNodeEgressInstances"):
		db.listQueryReads.Add(1)
		nodeID := args[0].(pgtype.Text).String
		states := args[1].([]string)
		var rows [][]string
		for _, inst := range db.instances {
			if inst.nodeID == nodeID && slices.Contains(states, inst.state) {
				rows = append(rows, []string{inst.id, inst.tenantID, inst.projectID})
			}
		}
		return &stringTupleRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListTunnelEgressInstances"):
		db.listQueryReads.Add(1)
		if db.listTunnelErr != nil {
			return nil, db.listTunnelErr
		}
		states := args[0].([]string)
		var rows [][]string
		for _, inst := range db.instances {
			if inst.nodeID == "" && slices.Contains(states, inst.state) {
				rows = append(rows, []string{inst.id, inst.tenantID, inst.projectID})
			}
		}
		return &stringTupleRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListEgressRulesForProjects"):
		tenantID := args[0].(string)
		projectIDs := args[1].([]string)
		var out []sqlc.EgressRule
		for _, r := range db.rulesByTenant[tenantID] {
			if !r.ProjectID.Valid || slices.Contains(projectIDs, r.ProjectID.String) {
				out = append(out, r)
			}
		}
		return &egressRuleRows{rows: out, idx: -1}, nil
	case strings.Contains(query, "ListEgressPresetSettings"),
		strings.Contains(query, "ListModelProviderEndpoints"),
		strings.Contains(query, "ListAgentDefinitions"),
		strings.Contains(query, "ListTenantAgents"),
		strings.Contains(query, "ListTenantProviders"),
		strings.Contains(query, "ListEgressPackageRuntimes"),
		strings.Contains(query, "ListEgressPackageTargets"),
		strings.Contains(query, "ListAllAgentVersions"),
		strings.Contains(query, "ListRuntimeCLIOverrides"):
		return &stringTupleRows{idx: -1}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

func (db *fleetEgressDB) QueryRow(ctx context.Context, query string, _ ...any) pgx.Row {
	if err := db.sleepDB(ctx); err != nil {
		return errRow{err: err}
	}
	db.sqlReads.Add(1)
	if strings.Contains(query, "GetAgentPackageSettings") || strings.Contains(query, "GetTenantAgentPackagePolicy") {
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte("{}")
			return nil
		}}
	}
	return errRow{err: errors.New("unexpected query row: " + query)}
}

type fleetEgressStore struct {
	db              *fleetEgressDB
	commitErr       error
	commitErrOnCall int64
	scopeCalls      atomic.Int64
}

func (s *fleetEgressStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fleetEgressStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	n := s.scopeCalls.Add(1)
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	if s.commitErr != nil && (s.commitErrOnCall == 0 || s.commitErrOnCall == n) {
		return s.commitErr
	}
	return nil
}

func (s *fleetEgressStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *fleetEgressStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

type fleetEgressSender struct {
	latency     time.Duration
	stalledID   string
	stallDelay  time.Duration
	sendCount   atomic.Int64
	healthyDone atomic.Int64

	mu   sync.Mutex
	sent map[string]*tunnelv1.EgressPolicy
}

func (s *fleetEgressSender) SendControl(ctx context.Context, targetID string, msg *tunnelv1.ControlMessage) error {
	delay := s.latency
	if s.stalledID != "" && targetID == s.stalledID {
		delay = s.stallDelay
	}
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	s.sendCount.Add(1)
	if targetID != s.stalledID {
		s.healthyDone.Add(1)
	}
	s.mu.Lock()
	if s.sent == nil {
		s.sent = map[string]*tunnelv1.EgressPolicy{}
	}
	s.sent[targetID] = msg.GetEgressPolicy()
	s.mu.Unlock()
	return nil
}

func buildHugeEgressFleetDB(numNodes, tenantsPerNode, numTunnelInstances int, dbLatency time.Duration) *fleetEgressDB {
	db := &fleetEgressDB{
		rulesByTenant: map[string][]sqlc.EgressRule{},
		dbLatency:     dbLatency,
	}
	for t := range tenantsPerNode {
		tid := fmt.Sprintf("tnt_%02d", t)
		pid := fmt.Sprintf("prj_%02d", t)
		db.rulesByTenant[tid] = []sqlc.EgressRule{
			{
				ID:       fmt.Sprintf("egr_%02d_pub", t),
				TenantID: tid,
				Domain:   fmt.Sprintf("api.tenant-%02d.example", t),
				Ports:    []int32{443},
				Action:   "allow",
			},
			{
				ID:        fmt.Sprintf("egr_%02d_priv", t),
				TenantID:  tid,
				ProjectID: pgtype.Text{String: pid, Valid: true},
				Cidr:      fmt.Sprintf("10.%d.0.0/16", t+1),
				Ports:     []int32{5432},
				Action:    "allow",
			},
		}
	}
	for n := range numNodes {
		nid := fmt.Sprintf("nod_%02d", n)
		db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{ID: nid, TenantID: ids.PoolTenant})
		for t := range tenantsPerNode {
			db.instances = append(db.instances, fakeEgressInstance{
				id:        fmt.Sprintf("ins_n%02d_t%02d", n, t),
				tenantID:  fmt.Sprintf("tnt_%02d", t),
				projectID: fmt.Sprintf("prj_%02d", t),
				nodeID:    nid,
				state:     string(domain.StateRunning),
			})
		}
	}
	for i := range numTunnelInstances {
		t := i % tenantsPerNode
		db.instances = append(db.instances, fakeEgressInstance{
			id:        fmt.Sprintf("ins_tun_%03d", i),
			tenantID:  fmt.Sprintf("tnt_%02d", t),
			projectID: fmt.Sprintf("prj_%02d", t),
			nodeID:    "",
			state:     string(domain.StateRunning),
		})
	}
	return db
}

func TestSyncEgressSweepCacheReducesSQLAndPreservesTenantIsolation(t *testing.T) {
	db := buildHugeEgressFleetDB(30, 10, 100, 0)
	db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{ID: "nod_dedicated", TenantID: "tnt_00"})
	db.instances = append(db.instances, fakeEgressInstance{
		id: "ins_ded_00", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_dedicated", state: string(domain.StateRunning),
	})

	sender := &fleetEgressSender{}
	svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if err := svc.SyncEgress(t.Context(), now); err != nil {
		t.Fatalf("SyncEgress: %v", err)
	}

	reads := db.sqlReads.Load()
	if reads > 140 {
		t.Fatalf("expected <=140 SQL reads with sweep cache, got %d", reads)
	}
	if got := sender.sendCount.Load(); got != 131 {
		t.Fatalf("expected 131 SendControl calls (31 nodes + 100 tunnel instances), got %d", got)
	}

	poolPol := sender.sent["nod_00"]
	if poolPol == nil {
		t.Fatal("missing policy for nod_00")
	}
	for tIdx := range 10 {
		key := fmt.Sprintf("tnt_%02d/prj_%02d", tIdx, tIdx)
		rules := poolPol.GetPolicies()[key].GetRules()
		wantDomain := fmt.Sprintf("api.tenant-%02d.example", tIdx)
		foundOwn := false
		for _, r := range rules {
			if r.GetDomain() == wantDomain {
				foundOwn = true
			}
			if strings.HasPrefix(r.GetDomain(), "api.tenant-") && r.GetDomain() != wantDomain {
				t.Fatalf("cross-tenant domain leak in %s: %q", key, r.GetDomain())
			}
			if strings.HasPrefix(r.GetCidr(), "10.") {
				t.Fatalf("pool node must strip private CIDR allow rule in %s: %q", key, r.GetCidr())
			}
		}
		if !foundOwn {
			t.Fatalf("missing tenant %s domain %q in pool node policy", key, wantDomain)
		}
	}

	dedPol := sender.sent["nod_dedicated"]
	if dedPol == nil {
		t.Fatal("missing policy for nod_dedicated")
	}
	hasPrivate := false
	for _, r := range dedPol.GetPolicies()["tnt_00/prj_00"].GetRules() {
		if r.GetCidr() == "10.1.0.0/16" {
			hasPrivate = true
		}
	}
	if !hasPrivate {
		t.Fatal("dedicated node must preserve tenant private CIDR allow rule")
	}

	tunPol := sender.sent["ins_tun_003"]
	if tunPol == nil || len(tunPol.GetInstances()) != 1 {
		t.Fatalf("unexpected tunnel policy: %+v", tunPol)
	}
	if _, ok := tunPol.GetPolicies()["tnt_03/prj_03"]; !ok || len(tunPol.GetPolicies()) != 1 {
		t.Fatalf("tunnel instance must only receive its own tenant/project policy, got keys=%v", tunPol.GetPolicies())
	}
}

func TestSyncEgressStalledNodeIsolationAndCleanCancel(t *testing.T) {
	t.Run("stalled node bounded by per-target timeout without blocking healthy fleet", func(t *testing.T) {
		db := buildHugeEgressFleetDB(30, 10, 100, 0)
		sender := &fleetEgressSender{
			latency:    5 * time.Millisecond,
			stalledID:  "nod_00",
			stallDelay: 2 * time.Second,
		}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		svc.sendTimeout = 150 * time.Millisecond

		start := time.Now()
		err := svc.SyncEgress(t.Context(), time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
		elapsed := time.Since(start)

		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline exceeded for stalled node, got %v", err)
		}
		if got := sender.healthyDone.Load(); got != 129 {
			t.Fatalf("expected all 129 healthy targets delivered despite stalled nod_00, got %d", got)
		}
		if elapsed > 1500*time.Millisecond {
			t.Fatalf("stalled node blocked sweep for %v (want <1.5s)", elapsed)
		}
	})

	t.Run("context cancellation exits cleanly with zero goroutine leaks", func(t *testing.T) {
		before := runtime.NumGoroutine()
		db := buildHugeEgressFleetDB(30, 5, 50, 0)
		sender := &fleetEgressSender{
			latency:    5 * time.Second,
			stalledID:  "nod_00",
			stallDelay: 5 * time.Second,
		}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		_ = svc.SyncEgress(ctx, time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))

		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if runtime.NumGoroutine() <= before+4 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("goroutine leak after SyncEgress cancel: before=%d after=%d", before, runtime.NumGoroutine())
	})
}

func baselineSyncEgressSerial(ctx context.Context, svc *EgressService, now time.Time) error {
	var nodes []sqlc.ListEgressNodesRow
	if err := svc.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		nodes, err = q.ListEgressNodes(ctx, ts(now.Add(-nodeHeartbeatGrace)))
		return err
	}); err != nil {
		return err
	}
	for _, n := range nodes {
		var insts []sqlc.ListNodeEgressInstancesRow
		if err := svc.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			insts, err = q.ListNodeEgressInstances(ctx, sqlc.ListNodeEgressInstancesParams{NodeID: text(n.ID), States: egressInstanceStates()})
			return err
		}); err != nil {
			return err
		}
		msg, err := svc.nodePolicy(ctx, insts, now, n.TenantID == ids.PoolTenant)
		if err != nil {
			return err
		}
		if msg.Version == n.EgressPolicyHash {
			continue
		}
		if err := svc.nodes.SendControl(ctx, n.ID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}}); err != nil {
			return err
		}
		if err := svc.store.WithScope(ctx, store.Scope{TenantID: n.TenantID}, func(q *sqlc.Queries) error {
			return q.SetNodeEgressPolicyHash(ctx, sqlc.SetNodeEgressPolicyHashParams{TenantID: n.TenantID, ID: n.ID, EgressPolicyHash: msg.Version})
		}); err != nil {
			return err
		}
	}
	var tunnelRows []sqlc.ListTunnelEgressInstancesRow
	if err := svc.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		tunnelRows, err = q.ListTunnelEgressInstances(ctx, egressInstanceStates())
		return err
	}); err != nil {
		return err
	}
	insts := make([]sqlc.ListNodeEgressInstancesRow, 0, len(tunnelRows))
	for _, r := range tunnelRows {
		insts = append(insts, sqlc.ListNodeEgressInstancesRow(r))
	}
	all, err := svc.nodePolicy(ctx, insts, now, true)
	if err != nil {
		return err
	}
	for _, in := range all.GetInstances() {
		msg := &tunnelv1.EgressPolicy{
			Version:   all.GetVersion(),
			Instances: []*tunnelv1.EgressInstance{in},
			Policies:  map[string]*tunnelv1.EgressRules{in.GetPolicy(): all.GetPolicies()[in.GetPolicy()]},
		}
		if err := svc.nodes.SendControl(ctx, in.GetInstanceId(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: msg}}); err != nil {
			return err
		}
	}
	return nil
}

func BenchmarkSyncEgressFleet(b *testing.B) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	b.Run("in-memory-30nodes-10tenants-100tunnel/before-serial-uncached", func(b *testing.B) {
		db := buildHugeEgressFleetDB(30, 10, 100, 0)
		sender := &fleetEgressSender{}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			db.sqlReads.Store(0)
			if err := baselineSyncEgressSerial(b.Context(), svc, now.Add(time.Duration(i)*time.Second)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("in-memory-30nodes-10tenants-100tunnel/after-cached-concurrent", func(b *testing.B) {
		db := buildHugeEgressFleetDB(30, 10, 100, 0)
		sender := &fleetEgressSender{}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			db.sqlReads.Store(0)
			if err := svc.SyncEgress(b.Context(), now.Add(time.Duration(i)*time.Second)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("simulated-rtt-30nodes-10tenants-100tunnel/before-serial-uncached", func(b *testing.B) {
		db := buildHugeEgressFleetDB(30, 10, 100, 500*time.Microsecond)
		sender := &fleetEgressSender{latency: 5 * time.Millisecond}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			db.sqlReads.Store(0)
			if err := baselineSyncEgressSerial(b.Context(), svc, now.Add(time.Duration(i)*time.Second)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("simulated-rtt-30nodes-10tenants-100tunnel/after-cached-concurrent", func(b *testing.B) {
		db := buildHugeEgressFleetDB(30, 10, 100, 500*time.Microsecond)
		sender := &fleetEgressSender{latency: 5 * time.Millisecond}
		svc := NewEgressService(&fleetEgressStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			db.sqlReads.Store(0)
			if err := svc.SyncEgress(b.Context(), now.Add(time.Duration(i)*time.Second)); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})
}

var errFakeBatchQueued = errors.New("fake: sqlc query queued into read batch")

type fakeBatchCaptureDB struct {
	queued int
}

func (c *fakeBatchCaptureDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, errFakeBatchQueued
}

func (c *fakeBatchCaptureDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	c.queued++
	return nil, errFakeBatchQueued
}

func (c *fakeBatchCaptureDB) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	c.queued++
	return errRow{err: errFakeBatchQueued}
}

type captureReplayEgressStore struct {
	db                 *fleetEgressDB
	prepareErr         error
	commitErr          error
	withScopeCommitErr error
	txCount            atomic.Int64
	batchTxCount       atomic.Int64
	withScopeCount     atomic.Int64
}

func (s *captureReplayEgressStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txCount.Add(1)
	return fn(sqlc.New(s.db))
}

func (s *captureReplayEgressStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txCount.Add(1)
	s.withScopeCount.Add(1)
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	return s.withScopeCommitErr
}

func (s *captureReplayEgressStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCount.Add(1)
	return fn(sqlc.New(s.db), nil)
}

func (s *captureReplayEgressStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *captureReplayEgressStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if !scope.ReadOnly {
		return errors.New("expected ReadOnly scope for WithScopeReadBatch")
	}
	if len(steps) == 0 {
		return nil
	}
	s.txCount.Add(1)
	if n := s.batchTxCount.Add(1); n == 1 && s.prepareErr != nil {
		return s.prepareErr
	}
	capDB := &fakeBatchCaptureDB{}
	capQ := sqlc.New(capDB)
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := capDB.queued
		if err := step(capQ); err != nil && !errors.Is(err, errFakeBatchQueued) {
			return err
		}
		if capDB.queued-before > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, capDB.queued-before)
		}
	}
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	if s.commitErr != nil {
		return s.commitErr
	}
	return nil
}

func TestSyncEgressBatchNodeInstances100NodesTXReduction(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("100 online idle nodes with up-to-date hashes drops 102 TXs to 2 TXs", func(t *testing.T) {
		tmpSvc := NewEgressService(nil, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
		emptyBatchMsg, err := newEgressSweepCache(tmpSvc, now).buildNodePolicy(nil, true)
		if err != nil {
			t.Fatalf("buildNodePolicy(empty): %v", err)
		}
		emptyLegacyMsg, err := tmpSvc.nodePolicy(t.Context(), nil, now, true)
		if err != nil {
			t.Fatalf("nodePolicy(empty): %v", err)
		}

		makeIdle100 := func(hash string) *fleetEgressDB {
			db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}}
			for n := range 100 {
				db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{
					ID:               fmt.Sprintf("nod_%03d", n),
					TenantID:         ids.PoolTenant,
					EgressPolicyHash: hash,
				})
			}
			return db
		}

		beforeDB := makeIdle100(emptyLegacyMsg.GetVersion())
		beforeStore := &fleetEgressStore{db: beforeDB}
		beforeSvc := NewEgressService(beforeStore, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		if err := baselineSyncEgressSerial(t.Context(), beforeSvc, now); err != nil {
			t.Fatalf("baselineSyncEgressSerial: %v", err)
		}
		if got := beforeStore.scopeCalls.Load(); got != 102 {
			t.Fatalf("before TX count = %d, want 102", got)
		}
		if got := beforeDB.sqlReads.Load(); got != 102 {
			t.Fatalf("before SQL read count = %d, want 102", got)
		}

		afterDB := makeIdle100(emptyBatchMsg.GetVersion())
		afterStore := &captureReplayEgressStore{db: afterDB}
		afterSvc := NewEgressService(afterStore, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		if err := afterSvc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("SyncEgress(batch): %v", err)
		}
		if got := afterStore.txCount.Load(); got != 2 {
			t.Fatalf("after TX count (WithScopeReadBatch) = %d, want 2", got)
		}
		if got := afterStore.batchTxCount.Load(); got != 2 {
			t.Fatalf("after batch TX count = %d, want 2", got)
		}
		if got := afterDB.sqlReads.Load(); got != 3 {
			t.Fatalf("after SQL read count = %d, want 3", got)
		}
		if !slices.Equal(afterDB.nodeBatchSizes, []int{100}) {
			t.Fatalf("nodeBatchSizes = %v, want [100]", afterDB.nodeBatchSizes)
		}

		fallbackDB := makeIdle100(emptyBatchMsg.GetVersion())
		fallbackStore := &fleetEgressStore{db: fallbackDB}
		fallbackSvc := NewEgressService(fallbackStore, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		if err := fallbackSvc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("SyncEgress(fallback): %v", err)
		}
		if got := fallbackStore.scopeCalls.Load(); got != 2 {
			t.Fatalf("after TX count (WithScope fallback) = %d, want 2", got)
		}
		if got := fallbackDB.sqlReads.Load(); got != 3 {
			t.Fatalf("after SQL read count (fallback) = %d, want 3", got)
		}
	})

	t.Run("100 online mixed nodes match baseline digests byte-for-byte with 2 listing TXs / 3 queries", func(t *testing.T) {
		makeMixed100 := func() *fleetEgressDB {
			db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}}
			for tIdx := range 5 {
				tid := fmt.Sprintf("tnt_%02d", tIdx)
				pid := fmt.Sprintf("prj_%02d", tIdx)
				db.rulesByTenant[tid] = []sqlc.EgressRule{
					{
						ID:       fmt.Sprintf("egr_%02d_pub", tIdx),
						TenantID: tid,
						Domain:   fmt.Sprintf("api.t%02d.example", tIdx),
						Ports:    []int32{443},
						Action:   "allow",
					},
					{
						ID:        fmt.Sprintf("egr_%02d_priv", tIdx),
						TenantID:  tid,
						ProjectID: pgtype.Text{String: pid, Valid: true},
						Cidr:      fmt.Sprintf("10.%d.0.0/16", tIdx+1),
						Ports:     []int32{5432},
						Action:    "allow",
					},
				}
			}
			for n := range 100 {
				nid := fmt.Sprintf("nod_%03d", n)
				tenantID := ids.PoolTenant
				if n%10 == 1 {
					tenantID = fmt.Sprintf("tnt_%02d", (n/10)%5)
				}
				db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{ID: nid, TenantID: tenantID})
				if n%5 == 0 {
					continue
				}
				if tenantID == ids.PoolTenant {
					tA := n % 5
					tB := (n + 1) % 5
					db.instances = append(db.instances,
						fakeEgressInstance{
							id: fmt.Sprintf("ins_n%03d_a", n), tenantID: fmt.Sprintf("tnt_%02d", tA),
							projectID: fmt.Sprintf("prj_%02d", tA), nodeID: nid, state: string(domain.StateRunning),
						},
						fakeEgressInstance{
							id: fmt.Sprintf("ins_n%03d_b", n), tenantID: fmt.Sprintf("tnt_%02d", tB),
							projectID: fmt.Sprintf("prj_%02d", tB), nodeID: nid, state: string(domain.StateReclaiming),
						},
					)
				} else {
					tIdx := (n / 10) % 5
					db.instances = append(db.instances, fakeEgressInstance{
						id: fmt.Sprintf("ins_n%03d_ded", n), tenantID: tenantID,
						projectID: fmt.Sprintf("prj_%02d", tIdx), nodeID: nid, state: string(domain.StateRunning),
					})
				}
			}
			for i := range 20 {
				tIdx := i % 5
				db.instances = append(db.instances, fakeEgressInstance{
					id: fmt.Sprintf("ins_tun_%02d", i), tenantID: fmt.Sprintf("tnt_%02d", tIdx),
					projectID: fmt.Sprintf("prj_%02d", tIdx), nodeID: "", state: string(domain.StateRunning),
				})
			}
			return db
		}

		baseDB := makeMixed100()
		baseSender := &fleetEgressSender{}
		baseSvc := NewEgressService(&fleetEgressStore{db: baseDB}, nil, nil, nil, baseSender, nil, slog.New(slog.DiscardHandler))
		if err := baselineSyncEgressSerial(t.Context(), baseSvc, now); err != nil {
			t.Fatalf("baselineSyncEgressSerial: %v", err)
		}
		if got := baseDB.listQueryReads.Load(); got != 102 {
			t.Fatalf("baseline listing query count = %d, want 102", got)
		}

		afterDB := makeMixed100()
		afterStore := &captureReplayEgressStore{db: afterDB}
		afterSender := &fleetEgressSender{}
		afterSvc := NewEgressService(afterStore, nil, nil, nil, afterSender, nil, slog.New(slog.DiscardHandler))
		if err := afterSvc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("SyncEgress: %v", err)
		}

		if got := afterStore.batchTxCount.Load(); got != 13 {
			t.Fatalf("batch TX count = %d, want 13 (2 listing + 1 platform preload + 5 tenants x 2 staged preset batches)", got)
		}
		if got := afterStore.withScopeCount.Load(); got != 100 {
			t.Fatalf("withScopeCount = %d, want 100 (only node hash writes; zero unbatched read TXs)", got)
		}
		if got := afterDB.listQueryReads.Load(); got != 3 {
			t.Fatalf("listing query count = %d, want 3", got)
		}
		if got := afterSender.sendCount.Load(); got != 120 {
			t.Fatalf("sendCount = %d, want 120 (100 nodes + 20 tunnel instances)", got)
		}

		emptyBatchPol, err := newEgressSweepCache(afterSvc, now).buildNodePolicy(nil, true)
		if err != nil {
			t.Fatalf("buildNodePolicy(empty): %v", err)
		}
		for targetID, wantPol := range baseSender.sent {
			gotPol := afterSender.sent[targetID]
			if gotPol == nil {
				t.Fatalf("missing policy for %s", targetID)
			}
			if len(gotPol.GetInstances()) != len(wantPol.GetInstances()) {
				t.Fatalf("%s instances len = %d, want %d", targetID, len(gotPol.GetInstances()), len(wantPol.GetInstances()))
			}
			if len(wantPol.GetInstances()) == 0 {
				if gotPol.GetVersion() != emptyBatchPol.GetVersion() || len(gotPol.GetPolicies()) != 0 {
					t.Fatalf("empty node %s version = %q policies=%d, want %q policies=0",
						targetID, gotPol.GetVersion(), len(gotPol.GetPolicies()), emptyBatchPol.GetVersion())
				}
				continue
			}
			if gotPol.GetVersion() != wantPol.GetVersion() {
				t.Fatalf("%s version = %q, want %q", targetID, gotPol.GetVersion(), wantPol.GetVersion())
			}
		}

		dedPol := afterSender.sent["nod_001"]
		hasPrivate := false
		for _, r := range dedPol.GetPolicies()["tnt_00/prj_00"].GetRules() {
			if r.GetCidr() == "10.1.0.0/16" {
				hasPrivate = true
			}
		}
		if !hasPrivate {
			t.Fatal("dedicated node nod_001 must preserve tenant private CIDR allow rule")
		}

		poolPol := afterSender.sent["nod_002"]
		for _, r := range poolPol.GetPolicies()["tnt_02/prj_02"].GetRules() {
			if strings.HasPrefix(r.GetCidr(), "10.") {
				t.Fatalf("PoolTenant nod_002 leaked private CIDR %q", r.GetCidr())
			}
			if strings.HasPrefix(r.GetDomain(), "api.t") && r.GetDomain() != "api.t02.example" {
				t.Fatalf("PoolTenant nod_002 leaked cross-tenant domain %q", r.GetDomain())
			}
		}
	})
}

func TestSyncEgressBatchNodeInstancesEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("0 online nodes empty fleet skips node instance batch query", func(t *testing.T) {
		db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}}
		st := &captureReplayEgressStore{db: db}
		sender := &fleetEgressSender{}
		svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

		if err := svc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("SyncEgress: %v", err)
		}
		if got := st.txCount.Load(); got != 1 {
			t.Fatalf("txCount = %d, want 1", got)
		}
		if got := db.sqlReads.Load(); got != 2 {
			t.Fatalf("sqlReads = %d, want 2 (ListEgressNodes + ListTunnelEgressInstances)", got)
		}
		if len(db.nodeBatchSizes) != 0 {
			t.Fatalf("expected 0 ListNodesEgressInstances calls, got %v", db.nodeBatchSizes)
		}
		if got := sender.sendCount.Load(); got != 0 {
			t.Fatalf("sendCount = %d, want 0", got)
		}
	})

	t.Run("0 online nodes with tunnel instances only", func(t *testing.T) {
		db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}}
		for i := range 5 {
			db.instances = append(db.instances, fakeEgressInstance{
				id: fmt.Sprintf("ins_tun_%02d", i), tenantID: "tnt_00", projectID: "prj_00", state: string(domain.StateRunning),
			})
		}
		st := &captureReplayEgressStore{db: db}
		sender := &fleetEgressSender{}
		svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

		if err := svc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("SyncEgress: %v", err)
		}
		if got := st.batchTxCount.Load(); got != 4 {
			t.Fatalf("batchTxCount = %d, want 4 (1 listing + 1 platform preload + 2 staged tenant batches)", got)
		}
		if got := st.withScopeCount.Load(); got != 0 {
			t.Fatalf("withScopeCount = %d, want 0", got)
		}
		if len(db.nodeBatchSizes) != 0 {
			t.Fatalf("expected 0 ListNodesEgressInstances calls, got %v", db.nodeBatchSizes)
		}
		if got := sender.sendCount.Load(); got != 5 {
			t.Fatalf("sendCount = %d, want 5", got)
		}
	})

	t.Run("chunking over 256 nodes splits batches cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			numNodes   int
			wantChunks []int
		}{
			{numNodes: 256, wantChunks: []int{256}},
			{numNodes: 257, wantChunks: []int{1, 256}},
			{numNodes: 300, wantChunks: []int{44, 256}},
			{numNodes: 513, wantChunks: []int{1, 256, 256}},
		} {
			t.Run(fmt.Sprintf("%d_nodes", tc.numNodes), func(t *testing.T) {
				db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}}
				for n := range tc.numNodes {
					nid := fmt.Sprintf("nod_%04d", n)
					db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{ID: nid, TenantID: ids.PoolTenant})
					if n%3 != 0 {
						db.instances = append(db.instances, fakeEgressInstance{
							id: fmt.Sprintf("ins_%04d", n), tenantID: "tnt_00", projectID: "prj_00", nodeID: nid, state: string(domain.StateRunning),
						})
					}
				}
				st := &captureReplayEgressStore{db: db}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				if err := svc.SyncEgress(t.Context(), now); err != nil {
					t.Fatalf("SyncEgress: %v", err)
				}
				gotChunks := slices.Clone(db.nodeBatchSizes)
				sort.Ints(gotChunks)
				if !slices.Equal(gotChunks, tc.wantChunks) {
					t.Fatalf("chunk sizes = %v, want %v", gotChunks, tc.wantChunks)
				}
				if got := st.batchTxCount.Load(); got != int64(4+len(tc.wantChunks)) {
					t.Fatalf("batchTxCount = %d, want %d (1 listing + %d node chunks + 1 platform preload + 2 staged tenant batches)",
						got, 4+len(tc.wantChunks), len(tc.wantChunks))
				}
				if got := st.withScopeCount.Load(); got != int64(tc.numNodes) {
					t.Fatalf("withScopeCount = %d, want %d (node hash writes only)", got, tc.numNodes)
				}
				if got := sender.sendCount.Load(); got != int64(tc.numNodes) {
					t.Fatalf("sendCount = %d, want %d", got, tc.numNodes)
				}
				for n := range tc.numNodes {
					nid := fmt.Sprintf("nod_%04d", n)
					pol := sender.sent[nid]
					if pol == nil {
						t.Fatalf("missing policy for %s", nid)
					}
					wantInsts := 1
					if n%3 == 0 {
						wantInsts = 0
					}
					if len(pol.GetInstances()) != wantInsts {
						t.Fatalf("%s instances = %d, want %d", nid, len(pol.GetInstances()), wantInsts)
					}
				}
			})
		}
	})

	t.Run("empty nodes receive baseline policy and transition from active to empty", func(t *testing.T) {
		db := &fleetEgressDB{
			rulesByTenant: map[string][]sqlc.EgressRule{
				"tnt_00": {
					{ID: "egr_priv", TenantID: "tnt_00", Cidr: "10.9.0.0/16", Ports: []int32{5432}, Action: "allow"},
				},
			},
			nodes: []sqlc.ListEgressNodesRow{
				{ID: "nod_empty", TenantID: ids.PoolTenant},
				{ID: "nod_draining", TenantID: "tnt_00"},
			},
			instances: []fakeEgressInstance{
				{id: "ins_drain", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_draining", state: string(domain.StateRunning)},
				{id: "ins_tun", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
			},
		}
		st := &captureReplayEgressStore{db: db}
		sender := &fleetEgressSender{}
		svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

		if err := svc.SyncEgress(t.Context(), now); err != nil {
			t.Fatalf("sweep 1: %v", err)
		}
		emptyPol := sender.sent["nod_empty"]
		if emptyPol == nil || emptyPol.GetVersion() == "" || len(emptyPol.GetInstances()) != 0 {
			t.Fatalf("nod_empty must receive baseline policy, got %+v", emptyPol)
		}
		if db.hashes["nod_empty"] != emptyPol.GetVersion() {
			t.Fatalf("nod_empty hash not persisted: got %q want %q", db.hashes["nod_empty"], emptyPol.GetVersion())
		}
		hasPriv := false
		for _, r := range sender.sent["nod_draining"].GetPolicies()["tnt_00/prj_00"].GetRules() {
			if r.GetCidr() == "10.9.0.0/16" {
				hasPriv = true
			}
		}
		if !hasPriv {
			t.Fatal("dedicated node nod_draining must preserve private CIDR rule")
		}
		for _, r := range sender.sent["ins_tun"].GetPolicies()["tnt_00/prj_00"].GetRules() {
			if r.GetCidr() == "10.9.0.0/16" {
				t.Fatal("tunnel instance ins_tun must strip private CIDR rule")
			}
		}

		db.nodes[0].EgressPolicyHash = db.hashes["nod_empty"]
		db.nodes[1].EgressPolicyHash = db.hashes["nod_draining"]
		db.instances[0].state = string(domain.StateStopped)
		sender.sent = nil
		if err := svc.SyncEgress(t.Context(), now.Add(15*time.Second)); err != nil {
			t.Fatalf("sweep 2: %v", err)
		}
		if sender.sent["nod_empty"] != nil {
			t.Fatal("nod_empty with unchanged baseline hash should not be resent")
		}
		drainedPol := sender.sent["nod_draining"]
		if drainedPol == nil || len(drainedPol.GetInstances()) != 0 || drainedPol.GetVersion() != emptyPol.GetVersion() {
			t.Fatalf("nod_draining must receive empty baseline policy after drain, got %+v", drainedPol)
		}
		if sender.sent["ins_tun"] == nil {
			t.Fatal("tunnel instance ins_tun must always be renewed on subsequent sweep")
		}
	})

	t.Run("chunk error isolates failing chunk without breaking healthy chunks or tunnel instances", func(t *testing.T) {
		chunkErr := errors.New("db chunk 2 timeout")
		db := &fleetEgressDB{
			rulesByTenant: map[string][]sqlc.EgressRule{},
			nodeBatchErr: func(nodeIDs []string) error {
				if slices.Contains(nodeIDs, "nod_0256") {
					return chunkErr
				}
				return nil
			},
		}
		for n := range 300 {
			nid := fmt.Sprintf("nod_%04d", n)
			db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{ID: nid, TenantID: ids.PoolTenant})
			db.instances = append(db.instances, fakeEgressInstance{
				id: fmt.Sprintf("ins_%04d", n), tenantID: "tnt_00", projectID: "prj_00", nodeID: nid, state: string(domain.StateRunning),
			})
		}
		db.instances = append(db.instances, fakeEgressInstance{
			id: "ins_tun_ok", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning),
		})

		st := &captureReplayEgressStore{db: db}
		sender := &fleetEgressSender{}
		svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

		err := svc.SyncEgress(t.Context(), now)
		if !errors.Is(err, chunkErr) {
			t.Fatalf("expected chunk error wrapped, got %v", err)
		}
		if !strings.Contains(err.Error(), "sync egress policy for node nod_0256") {
			t.Fatalf("expected per-node error attribution for failed chunk, got %v", err)
		}
		for n := range 256 {
			if sender.sent[fmt.Sprintf("nod_%04d", n)] == nil {
				t.Fatalf("healthy chunk 0 node nod_%04d was not synced", n)
			}
		}
		if sender.sent["ins_tun_ok"] == nil {
			t.Fatal("tunnel instance was not synced despite node batch chunk failure")
		}
		for n := 256; n < 300; n++ {
			if sender.sent[fmt.Sprintf("nod_%04d", n)] != nil {
				t.Fatalf("failed chunk 1 node nod_%04d must not receive policy on fetch error", n)
			}
		}
	})

	t.Run("ListTunnelEgressInstances error rereads nodes in committed tx before syncing", func(t *testing.T) {
		tunErr := errors.New("tunnel query failed")
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					listTunnelErr: tunErr,
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_1", state: string(domain.StateRunning)},
					},
				}
				var (
					st    Store
					capSt *captureReplayEgressStore
				)
				if mode == "WithScope_fallback" {
					st = &fleetEgressStore{db: db}
				} else {
					capSt = &captureReplayEgressStore{db: db}
					st = capSt
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if !errors.Is(err, tunErr) || !strings.Contains(err.Error(), "list tunnel egress instances") {
					t.Fatalf("expected tunnel list error, got %v", err)
				}
				if strings.Contains(err.Error(), "list egress nodes") {
					t.Fatalf("unexpected nodes error: %v", err)
				}
				if got := db.listNodesCalls.Load(); got != 2 {
					t.Fatalf("listNodesCalls = %d, want 2 (failed batch + committed independent re-read)", got)
				}
				if capSt != nil && capSt.withScopeCount.Load() == 0 {
					t.Fatal("expected independent WithScope re-read transaction after step 2 batch failure")
				}
				if sender.sent["nod_1"] == nil {
					t.Fatal("nod_1 should still sync after committed independent ListEgressNodes re-read")
				}
			})
		}
	})

	t.Run("ListTunnelEgressInstances error with failed node reread commit sends zero policies", func(t *testing.T) {
		tunErr := errors.New("tunnel query failed")
		rereadCommitErr := errors.New("independent node reread commit failed")
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					listTunnelErr: tunErr,
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_1", state: string(domain.StateRunning)},
					},
				}
				var st Store = &captureReplayEgressStore{db: db, withScopeCommitErr: rereadCommitErr}
				if mode == "WithScope_fallback" {
					st = &fleetEgressStore{db: db, commitErr: rereadCommitErr, commitErrOnCall: 2}
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if !errors.Is(err, tunErr) || !errors.Is(err, rereadCommitErr) {
					t.Fatalf("expected both tunnel error and reread commit error, got %v", err)
				}
				if !strings.Contains(err.Error(), "list tunnel egress instances") || !strings.Contains(err.Error(), "list egress nodes") {
					t.Fatalf("expected both list error contexts, got %v", err)
				}
				if got := db.listNodesCalls.Load(); got != 2 {
					t.Fatalf("listNodesCalls = %d, want 2", got)
				}
				if got := sender.sendCount.Load(); got != 0 {
					t.Fatalf("sendCount = %d, want 0 when independent ListEgressNodes re-read fails to commit", got)
				}
			})
		}
	})

	t.Run("pre-replay context cancellation skips independent fallback and sends zero policies", func(t *testing.T) {
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_tun_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
					},
				}
				var (
					st    Store
					capSt *captureReplayEgressStore
					fbSt  *fleetEgressStore
				)
				if mode == "WithScope_fallback" {
					db.listNodesErr = context.Canceled
					fbSt = &fleetEgressStore{db: db}
					st = fbSt
				} else {
					capSt = &captureReplayEgressStore{db: db, prepareErr: context.Canceled}
					st = capSt
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				err := svc.SyncEgress(ctx, now)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				if got := sender.sendCount.Load(); got != 0 {
					t.Fatalf("sendCount = %d, want 0", got)
				}
				if capSt != nil {
					if got := capSt.withScopeCount.Load(); got != 0 {
						t.Fatalf("withScopeCount = %d, want 0 on pre-replay context cancellation", got)
					}
					if got := db.listNodesCalls.Load(); got != 0 {
						t.Fatalf("listNodesCalls = %d, want 0", got)
					}
				}
				if fbSt != nil && fbSt.scopeCalls.Load() != 1 {
					t.Fatalf("scopeCalls = %d, want 1 (no fallback retries after context cancel)", fbSt.scopeCalls.Load())
				}
			})
		}
	})

	t.Run("ListEgressNodes error still renews healthy tunnel instances", func(t *testing.T) {
		nodesErr := errors.New("nodes query failed")
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					listNodesErr:  nodesErr,
					nodes: []sqlc.ListEgressNodesRow{
						{ID: "nod_1", TenantID: ids.PoolTenant},
						{ID: "nod_2", TenantID: "tnt_00"},
					},
					instances: []fakeEgressInstance{
						{id: "ins_node_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_1", state: string(domain.StateRunning)},
						{id: "ins_tun_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
						{id: "ins_tun_2", tenantID: "tnt_01", projectID: "prj_01", nodeID: "", state: string(domain.StateRunning)},
					},
				}
				var st Store = &captureReplayEgressStore{db: db}
				if mode == "WithScope_fallback" {
					st = &fleetEgressStore{db: db}
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if !errors.Is(err, nodesErr) || !strings.Contains(err.Error(), "list egress nodes") {
					t.Fatalf("expected nodes list error, got %v", err)
				}
				if strings.Contains(err.Error(), "list tunnel egress instances") {
					t.Fatalf("unexpected tunnel list error: %v", err)
				}
				if sender.sent["ins_tun_1"] == nil || sender.sent["ins_tun_2"] == nil {
					t.Fatalf("healthy tunnel instances must still receive policies when ListEgressNodes fails, sent=%v", sender.sent)
				}
				if sender.sent["nod_1"] != nil || sender.sent["nod_2"] != nil {
					t.Fatalf("nodes must not receive bogus policies when ListEgressNodes fails, sent=%v", sender.sent)
				}
			})
		}
	})

	t.Run("whole-batch prepare failure falls back independently and attributes exact error", func(t *testing.T) {
		prepErr := errors.New("pgx batch prepare failed")
		nodesErr := errors.New("nodes fallback query failed")
		tunErr := errors.New("tunnel fallback query failed")
		for _, tc := range []struct {
			name          string
			listNodesErr  error
			listTunnelErr error
			wantNodeSent  bool
			wantTunSent   bool
			wantErrs      []error
			wantSubstrs   []string
		}{
			{
				name:         "both paths healthy recover via independent fallback",
				wantNodeSent: true,
				wantTunSent:  true,
			},
			{
				name:         "only ListEgressNodes broken still renews tunnel and attributes nodes error",
				listNodesErr: nodesErr,
				wantNodeSent: false,
				wantTunSent:  true,
				wantErrs:     []error{nodesErr},
				wantSubstrs:  []string{"list egress nodes"},
			},
			{
				name:          "only ListTunnelEgressInstances broken still syncs nodes and attributes tunnel error",
				listTunnelErr: tunErr,
				wantNodeSent:  true,
				wantTunSent:   false,
				wantErrs:      []error{tunErr},
				wantSubstrs:   []string{"list tunnel egress instances"},
			},
			{
				name:          "both queries broken attributes both exact errors",
				listNodesErr:  nodesErr,
				listTunnelErr: tunErr,
				wantNodeSent:  false,
				wantTunSent:   false,
				wantErrs:      []error{nodesErr, tunErr},
				wantSubstrs:   []string{"list egress nodes", "list tunnel egress instances"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					listNodesErr:  tc.listNodesErr,
					listTunnelErr: tc.listTunnelErr,
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_node_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "nod_1", state: string(domain.StateRunning)},
						{id: "ins_tun_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
					},
				}
				st := &captureReplayEgressStore{db: db, prepareErr: prepErr}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if len(tc.wantErrs) == 0 {
					if err != nil {
						t.Fatalf("expected clean fallback recovery, got %v", err)
					}
				} else {
					if err == nil {
						t.Fatalf("expected errors %v, got nil", tc.wantErrs)
					}
					if errors.Is(err, prepErr) {
						t.Fatalf("expected exact fallback query error rather than prepare error: %v", err)
					}
					for _, wantErr := range tc.wantErrs {
						if !errors.Is(err, wantErr) {
							t.Fatalf("expected %v wrapped in %v", wantErr, err)
						}
					}
					for _, sub := range tc.wantSubstrs {
						if !strings.Contains(err.Error(), sub) {
							t.Fatalf("expected %q in %v", sub, err)
						}
					}
				}
				if got := sender.sent["nod_1"] != nil; got != tc.wantNodeSent {
					t.Fatalf("nod_1 sent = %v, want %v", got, tc.wantNodeSent)
				}
				if got := sender.sent["ins_tun_1"] != nil; got != tc.wantTunSent {
					t.Fatalf("ins_tun_1 sent = %v, want %v", got, tc.wantTunSent)
				}
			})
		}
	})

	t.Run("both ListEgressNodes and ListTunnelEgressInstances fail attributes both errors with zero sends", func(t *testing.T) {
		nodesErr := errors.New("nodes query failed")
		tunErr := errors.New("tunnel query failed")
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					listNodesErr:  nodesErr,
					listTunnelErr: tunErr,
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_tun_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
					},
				}
				var st Store = &captureReplayEgressStore{db: db}
				if mode == "WithScope_fallback" {
					st = &fleetEgressStore{db: db}
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if !errors.Is(err, nodesErr) || !errors.Is(err, tunErr) {
					t.Fatalf("expected both nodes and tunnel errors, got %v", err)
				}
				if !strings.Contains(err.Error(), "list egress nodes") || !strings.Contains(err.Error(), "list tunnel egress instances") {
					t.Fatalf("expected both error contexts, got %v", err)
				}
				if got := sender.sendCount.Load(); got != 0 {
					t.Fatalf("sendCount = %d, want 0", got)
				}
			})
		}
	})

	t.Run("commit failure after reads sends zero policies", func(t *testing.T) {
		commitErr := errors.New("commit failed")
		for _, mode := range []string{"WithScopeReadBatch", "WithScope_fallback"} {
			t.Run(mode, func(t *testing.T) {
				db := &fleetEgressDB{
					rulesByTenant: map[string][]sqlc.EgressRule{},
					nodes:         []sqlc.ListEgressNodesRow{{ID: "nod_1", TenantID: ids.PoolTenant}},
					instances: []fakeEgressInstance{
						{id: "ins_tun_1", tenantID: "tnt_00", projectID: "prj_00", nodeID: "", state: string(domain.StateRunning)},
					},
				}
				var st Store = &captureReplayEgressStore{db: db, commitErr: commitErr}
				if mode == "WithScope_fallback" {
					st = &fleetEgressStore{db: db, commitErr: commitErr}
				}
				sender := &fleetEgressSender{}
				svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.DiscardHandler))

				err := svc.SyncEgress(t.Context(), now)
				if !errors.Is(err, commitErr) {
					t.Fatalf("expected commit error, got %v", err)
				}
				if got := sender.sendCount.Load(); got != 0 {
					t.Fatalf("sendCount = %d, want 0", got)
				}
			})
		}
	})
}

func BenchmarkSyncEgress100Nodes(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	tmpSvc := NewEgressService(nil, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))
	emptyBatchMsg, err := newEgressSweepCache(tmpSvc, now).buildNodePolicy(nil, true)
	if err != nil {
		b.Fatal(err)
	}
	emptyLegacyMsg, err := tmpSvc.nodePolicy(b.Context(), nil, now, true)
	if err != nil {
		b.Fatal(err)
	}
	makeIdle100 := func(hash string, dbLatency time.Duration) *fleetEgressDB {
		db := &fleetEgressDB{rulesByTenant: map[string][]sqlc.EgressRule{}, dbLatency: dbLatency}
		for n := range 100 {
			db.nodes = append(db.nodes, sqlc.ListEgressNodesRow{
				ID:               fmt.Sprintf("nod_%03d", n),
				TenantID:         ids.PoolTenant,
				EgressPolicyHash: hash,
			})
		}
		return db
	}

	b.Run("idle-100nodes/before-per-node-tx", func(b *testing.B) {
		db := makeIdle100(emptyLegacyMsg.GetVersion(), 0)
		st := &fleetEgressStore{db: db}
		svc := NewEgressService(st, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			st.scopeCalls.Store(0)
			db.sqlReads.Store(0)
			if err := baselineSyncEgressSerial(b.Context(), svc, now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.scopeCalls.Load()), "txs/op")
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("idle-100nodes/after-batched-tx", func(b *testing.B) {
		db := makeIdle100(emptyBatchMsg.GetVersion(), 0)
		st := &captureReplayEgressStore{db: db}
		svc := NewEgressService(st, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			st.txCount.Store(0)
			db.sqlReads.Store(0)
			if err := svc.SyncEgress(b.Context(), now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.txCount.Load()), "txs/op")
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("simulated-rtt-idle-100nodes/before-per-node-tx", func(b *testing.B) {
		db := makeIdle100(emptyLegacyMsg.GetVersion(), 500*time.Microsecond)
		st := &fleetEgressStore{db: db}
		svc := NewEgressService(st, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			st.scopeCalls.Store(0)
			db.sqlReads.Store(0)
			if err := baselineSyncEgressSerial(b.Context(), svc, now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.scopeCalls.Load()), "txs/op")
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})

	b.Run("simulated-rtt-idle-100nodes/after-batched-tx", func(b *testing.B) {
		db := makeIdle100(emptyBatchMsg.GetVersion(), 500*time.Microsecond)
		st := &captureReplayEgressStore{db: db}
		svc := NewEgressService(st, nil, nil, nil, &fleetEgressSender{}, nil, slog.New(slog.DiscardHandler))
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			st.txCount.Store(0)
			db.sqlReads.Store(0)
			if err := svc.SyncEgress(b.Context(), now); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(st.txCount.Load()), "txs/op")
		b.ReportMetric(float64(db.sqlReads.Load()), "sql-reads/op")
	})
}
