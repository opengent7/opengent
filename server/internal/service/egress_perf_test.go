package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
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

	sqlReads  atomic.Int64
	sqlWrites atomic.Int64

	mu     sync.Mutex
	hashes map[string]string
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
		rows := make([][]string, 0, len(db.nodes))
		for _, n := range db.nodes {
			rows = append(rows, []string{n.ID, n.TenantID, n.EgressPolicyHash})
		}
		return &stringTupleRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "ListNodeEgressInstances"):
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
	db *fleetEgressDB
}

func (s *fleetEgressStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fleetEgressStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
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
		if elapsed > 600*time.Millisecond {
			t.Fatalf("stalled node blocked sweep for %v (want <600ms)", elapsed)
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
