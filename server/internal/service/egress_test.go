package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestEgressInstanceStatesIncludesReclaimingWithoutCountingAsRunning(t *testing.T) {
	if domain.StateReclaiming.CountsAsRunning() {
		t.Fatal("StateReclaiming must not count as running")
	}
	running := domain.RunningStates()
	if slices.Contains(running, string(domain.StateReclaiming)) {
		t.Fatalf("domain.RunningStates() must not include reclaiming: %v", running)
	}

	got := egressInstanceStates()
	if !slices.Contains(got, string(domain.StateReclaiming)) {
		t.Fatalf("egressInstanceStates() = %v, want %q included", got, domain.StateReclaiming)
	}
	for _, st := range running {
		if !slices.Contains(got, st) {
			t.Fatalf("egressInstanceStates() = %v, missing running state %q", got, st)
		}
	}
}

type fakeEgressInstance struct {
	id        string
	tenantID  string
	projectID string
	nodeID    string
	state     string
}

type fakeEgressSyncDB struct {
	nodes     []sqlc.ListEgressNodesRow
	instances []fakeEgressInstance
	hashes    map[string]string
}

func (db *fakeEgressSyncDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "SetNodeEgressPolicyHash") {
		if db.hashes == nil {
			db.hashes = map[string]string{}
		}
		db.hashes[args[1].(string)] = args[2].(string)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *fakeEgressSyncDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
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
	case strings.Contains(query, "ListEgressRulesForProjects"),
		strings.Contains(query, "ListEgressPresetSettings"),
		strings.Contains(query, "ListModelProviderEndpoints"),
		strings.Contains(query, "ListAgentDefinitions"),
		strings.Contains(query, "ListTenantAgents"),
		strings.Contains(query, "ListTenantProviders"),
		strings.Contains(query, "ListRuntimeCLIOverrides"):
		return &stringTupleRows{idx: -1}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

func (db *fakeEgressSyncDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "-- name: GetInstance ") {
		tenantID, _ := args[0].(string)
		instID, _ := args[1].(string)
		for _, inst := range db.instances {
			if inst.tenantID == tenantID && inst.id == instID {
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = inst.id
					*dest[1].(*string) = inst.tenantID
					*dest[2].(*string) = inst.projectID
					*dest[5].(*string) = inst.state
					return nil
				}}
			}
		}
		return errRow{err: pgx.ErrNoRows}
	}
	return errRow{err: errors.New("unexpected query row: " + query)}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type stringTupleRows struct {
	rows [][]string
	idx  int
}

func (*stringTupleRows) Close()                                       {}
func (*stringTupleRows) Err() error                                   { return nil }
func (*stringTupleRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*stringTupleRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*stringTupleRows) RawValues() [][]byte                          { return nil }
func (*stringTupleRows) Conn() *pgx.Conn                              { return nil }
func (*stringTupleRows) TypeMap() *pgtype.Map                         { return nil }

func (r *stringTupleRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *stringTupleRows) Values() ([]any, error) {
	out := make([]any, len(r.rows[r.idx]))
	for i, v := range r.rows[r.idx] {
		out[i] = v
	}
	return out, nil
}

func (r *stringTupleRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	if len(dest) != len(row) {
		return errors.New("unexpected scan column count")
	}
	for i, d := range dest {
		ptr, ok := d.(*string)
		if !ok {
			return errors.New("expected *string scan destination")
		}
		*ptr = row[i]
	}
	return nil
}

type fakeEgressSyncStore struct {
	db           *fakeEgressSyncDB
	advisoryKeys []string
}

func (s *fakeEgressSyncStore) WithAdvisoryLock(_ context.Context, lockKey string, fn func(store.SessionTxRunner) error) error {
	s.advisoryKeys = append(s.advisoryKeys, lockKey)
	return fn(s)
}

func (s *fakeEgressSyncStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeEgressSyncStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeEgressSyncStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *fakeEgressSyncStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

type recordingEgressSender struct {
	sent map[string]*tunnelv1.EgressPolicy
}

func (r *recordingEgressSender) SendControl(_ context.Context, targetID string, msg *tunnelv1.ControlMessage) error {
	if r.sent == nil {
		r.sent = map[string]*tunnelv1.EgressPolicy{}
	}
	r.sent[targetID] = msg.GetEgressPolicy()
	return nil
}

func TestSyncEgressRendersPolicyForReclaimingInstances(t *testing.T) {
	db := &fakeEgressSyncDB{
		nodes: []sqlc.ListEgressNodesRow{
			{ID: "nod_1", TenantID: "tnt_1"},
		},
		instances: []fakeEgressInstance{
			{id: "ins_node_reclaiming", tenantID: "tnt_1", projectID: "prj_1", nodeID: "nod_1", state: string(domain.StateReclaiming)},
			{id: "ins_node_stopped", tenantID: "tnt_1", projectID: "prj_1", nodeID: "nod_1", state: string(domain.StateStopped)},
			{id: "ins_tunnel_reclaiming", tenantID: "tnt_1", projectID: "prj_1", nodeID: "", state: string(domain.StateReclaiming)},
			{id: "ins_tunnel_archived", tenantID: "tnt_1", projectID: "prj_1", nodeID: "", state: string(domain.StateArchived)},
		},
	}
	sender := &recordingEgressSender{}
	svc := NewEgressService(&fakeEgressSyncStore{db: db}, nil, nil, nil, sender, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetPlatformRules([]domain.EgressRule{{Domain: "storage.platform.test", Ports: []int32{443}, Action: "allow", Platform: true}})

	if err := svc.SyncEgress(context.Background(), time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("SyncEgress: %v", err)
	}

	nodePolicy := sender.sent["nod_1"]
	if nodePolicy == nil {
		t.Fatal("expected egress policy pushed to nod_1")
	}
	if len(nodePolicy.GetInstances()) != 1 || nodePolicy.GetInstances()[0].GetInstanceId() != "ins_node_reclaiming" {
		t.Fatalf("node policy instances = %+v, want only ins_node_reclaiming", nodePolicy.GetInstances())
	}
	if rules := nodePolicy.GetPolicies()["tnt_1/prj_1"]; rules == nil || len(rules.GetRules()) == 0 {
		t.Fatalf("expected rendered policy rules for tnt_1/prj_1, got %+v", rules)
	}
	if db.hashes["nod_1"] != nodePolicy.GetVersion() || db.hashes["nod_1"] == "" {
		t.Fatalf("node policy hash = %q, want %q", db.hashes["nod_1"], nodePolicy.GetVersion())
	}

	tunnelPolicy := sender.sent["ins_tunnel_reclaiming"]
	if tunnelPolicy == nil {
		t.Fatal("expected egress policy pushed to reclaiming tunnel instance")
	}
	if len(tunnelPolicy.GetInstances()) != 1 || tunnelPolicy.GetInstances()[0].GetInstanceId() != "ins_tunnel_reclaiming" {
		t.Fatalf("tunnel policy instances = %+v, want only ins_tunnel_reclaiming", tunnelPolicy.GetInstances())
	}
	if _, ok := sender.sent["ins_tunnel_archived"]; ok {
		t.Fatal("archived instance must not receive egress policy")
	}
}

func TestSyncTunnelInstanceEgressNowUsesAdvisoryLockAndReverifiesState(t *testing.T) {
	db := &fakeEgressSyncDB{
		instances: []fakeEgressInstance{
			{id: "ins_run", tenantID: "tnt_1", projectID: "prj_1", state: string(domain.StateRunning)},
			{id: "ins_stop", tenantID: "tnt_1", projectID: "prj_1", state: string(domain.StateStopped)},
		},
	}
	st := &fakeEgressSyncStore{db: db}
	sender := &recordingEgressSender{}
	svc := NewEgressService(st, nil, nil, nil, sender, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetPlatformRules([]domain.EgressRule{{Domain: "api.example.test", Ports: []int32{443}, Action: "allow", Platform: true}})

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	if err := svc.SyncTunnelInstanceEgressNow(context.Background(), "tnt_1", "prj_1", "ins_run", now); err != nil {
		t.Fatalf("SyncTunnelInstanceEgressNow(running): %v", err)
	}
	if err := svc.SyncTunnelInstanceEgressNow(context.Background(), "tnt_1", "prj_1", "ins_stop", now); err != nil {
		t.Fatalf("SyncTunnelInstanceEgressNow(stopped): %v", err)
	}
	if !slices.Equal(st.advisoryKeys, []string{egressSyncAdvisoryKey, egressSyncAdvisoryKey}) {
		t.Fatalf("advisory locks = %v, want [%s %s]", st.advisoryKeys, egressSyncAdvisoryKey, egressSyncAdvisoryKey)
	}
	if sender.sent["ins_run"] == nil {
		t.Fatal("expected policy delivered for running tunnel instance")
	}
	if sender.sent["ins_stop"] != nil {
		t.Fatal("stopped instance must not receive immediate tunnel egress policy")
	}
}

func TestMergeEgressApprovalRulePartialOverrides(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	reqExpiry := now.Add(48 * time.Hour)
	tighterExpiry := now.Add(12 * time.Hour)
	requested := domain.EgressRule{
		Domain:    "*.example.com",
		Ports:     []int32{80, 443},
		Action:    "allow",
		ExpiresAt: &reqExpiry,
	}

	t.Run("ports-only override preserves requested domain and expiry", func(t *testing.T) {
		got, err := mergeEgressApprovalRule(requested, &EgressDecision{
			Rule:     &domain.EgressRule{Ports: []int32{443}},
			PortsSet: true,
		}, now)
		if err != nil {
			t.Fatalf("mergeEgressApprovalRule: %v", err)
		}
		if got.Domain != "*.example.com" || !slices.Equal(got.Ports, []int32{443}) {
			t.Fatalf("unexpected merged rule: %+v", got)
		}
		if got.ExpiresAt == nil || !got.ExpiresAt.Equal(reqExpiry) {
			t.Fatalf("expected requested expiry preserved, got %v", got.ExpiresAt)
		}
	})

	t.Run("expires_at-only override preserves requested domain and ports", func(t *testing.T) {
		got, err := mergeEgressApprovalRule(requested, &EgressDecision{
			Rule:         &domain.EgressRule{ExpiresAt: &tighterExpiry},
			ExpiresAtSet: true,
		}, now)
		if err != nil {
			t.Fatalf("mergeEgressApprovalRule: %v", err)
		}
		if got.Domain != "*.example.com" || !slices.Equal(got.Ports, []int32{80, 443}) {
			t.Fatalf("unexpected merged rule: %+v", got)
		}
		if got.ExpiresAt == nil || !got.ExpiresAt.Equal(tighterExpiry) {
			t.Fatalf("expected tighter expiry %v, got %v", tighterExpiry, got.ExpiresAt)
		}
	})

	t.Run("expanding ports beyond requested scope is rejected", func(t *testing.T) {
		_, err := mergeEgressApprovalRule(requested, &EgressDecision{
			Rule:     &domain.EgressRule{Ports: []int32{8443}},
			PortsSet: true,
		}, now)
		if err == nil {
			t.Fatal("expected expanding ports to be rejected")
		}
	})
}
