package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type multiTenantPlatformSweepDB struct {
	mu             sync.Mutex
	latency        time.Duration
	nodes          []sqlc.ListEgressNodesRow
	nodeInstances  []sqlc.ListNodesEgressInstancesRow
	platformRows   []sqlc.ListPlatformEgressInstancesRow
	rulesByTenant  map[string][]sqlc.EgressRule
	ruleErrTenants map[string]error
	targetDrivers  map[string]string
	egressStates   map[string]*sqlc.InstancePlatformEgress
	leases         map[string]*fakePlatformLeaseRow

	sqlQueries        atomic.Int64
	sqlWrites         atomic.Int64
	platformPreloads  atomic.Int64
	presetReads       atomic.Int64
	rulesReads        atomic.Int64
	rulesReadsByKey   map[string]int
	acquireLeaseCalls atomic.Int64
	releaseLeaseCalls atomic.Int64
}

func (db *multiTenantPlatformSweepDB) sleep(ctx context.Context) error {
	if db.latency <= 0 {
		return nil
	}
	t := time.NewTimer(db.latency)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (db *multiTenantPlatformSweepDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := db.sleep(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return db.execNoSleep(ctx, query, args...)
}

func (db *multiTenantPlatformSweepDB) execNoSleep(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.sqlQueries.Add(1)
	db.sqlWrites.Add(1)
	switch {
	case strings.Contains(query, "-- name: SetNodeEgressPolicyHash"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: ClearInstanceEgressWarning"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: ReleaseInstancePlatformEgressLease"):
		db.releaseLeaseCalls.Add(1)
		id := args[1].(string)
		owner := args[2].(pgtype.Text).String
		db.mu.Lock()
		if lr := db.leases[id]; lr != nil && lr.leaseOwner == owner {
			lr.leaseOwner = ""
			lr.leaseUntil = time.Time{}
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: RecordInstancePlatformEgressAppliedFenced"):
		id := args[5].(string)
		owner := args[6].(pgtype.Text).String
		ver := args[7].(int64)
		db.mu.Lock()
		defer db.mu.Unlock()
		lr := db.leases[id]
		if lr == nil || lr.leaseOwner != owner || lr.leaseVersion != ver {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		lr.leaseVersion++
		if db.egressStates == nil {
			db.egressStates = map[string]*sqlc.InstancePlatformEgress{}
		}
		st := db.egressStates[id]
		if st == nil {
			st = &sqlc.InstancePlatformEgress{InstanceID: id, TenantID: args[4].(string)}
			db.egressStates[id] = st
		}
		st.AppliedPolicy = append([]byte(nil), args[1].([]byte)...)
		st.AppliedDigest = args[2].(string)
		st.PendingDigest = ""
		st.LeaseVersion = lr.leaseVersion
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: DeleteInstancePlatformEgressFenced"):
		id := args[1].(string)
		owner := args[2].(pgtype.Text).String
		ver := args[3].(int64)
		db.mu.Lock()
		defer db.mu.Unlock()
		lr := db.leases[id]
		if lr == nil || lr.leaseOwner != owner || lr.leaseVersion != ver {
			return pgconn.NewCommandTag("DELETE 0"), nil
		}
		delete(db.egressStates, id)
		delete(db.leases, id)
		return pgconn.NewCommandTag("DELETE 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
	}
}

func (db *multiTenantPlatformSweepDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := db.sleep(ctx); err != nil {
		return nil, err
	}
	return db.queryNoSleep(ctx, query, args...)
}

func (db *multiTenantPlatformSweepDB) queryNoSleep(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.sqlQueries.Add(1)
	switch {
	case strings.Contains(query, "-- name: ListPlatformEgressInstances :many"):
		db.mu.Lock()
		rows := append([]sqlc.ListPlatformEgressInstancesRow(nil), db.platformRows...)
		db.mu.Unlock()
		return &structRows[sqlc.ListPlatformEgressInstancesRow]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "-- name: ListEgressNodes :many"):
		db.mu.Lock()
		rows := append([]sqlc.ListEgressNodesRow(nil), db.nodes...)
		db.mu.Unlock()
		return &structRows[sqlc.ListEgressNodesRow]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "-- name: ListNodesEgressInstances :many"):
		nodeIDs := args[0].([]string)
		db.mu.Lock()
		var out []sqlc.ListNodesEgressInstancesRow
		for _, r := range db.nodeInstances {
			if slices.Contains(nodeIDs, r.NodeID) {
				out = append(out, r)
			}
		}
		db.mu.Unlock()
		return &structRows[sqlc.ListNodesEgressInstancesRow]{rows: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListTunnelEgressInstances :many"):
		return &structRows[sqlc.ListTunnelEgressInstancesRow]{idx: -1}, nil
	case strings.Contains(query, "-- name: ListEgressRulesForProjects :many"):
		tenantID := args[0].(string)
		projectIDs := args[1].([]string)
		db.rulesReads.Add(1)
		db.mu.Lock()
		if db.rulesReadsByKey == nil {
			db.rulesReadsByKey = map[string]int{}
		}
		db.rulesReadsByKey[tenantID]++
		err := db.ruleErrTenants[tenantID]
		var out []sqlc.EgressRule
		if err == nil {
			for _, r := range db.rulesByTenant[tenantID] {
				if !r.ProjectID.Valid || slices.Contains(projectIDs, r.ProjectID.String) {
					out = append(out, r)
				}
			}
		}
		db.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.EgressRule]{rows: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListRuntimeCLIOverrides :many"):
		db.platformPreloads.Add(1)
		return &stringTupleRows{idx: -1}, nil
	case strings.Contains(query, "-- name: ListEgressPresetSettings :many"):
		db.presetReads.Add(1)
		return &stringTupleRows{idx: -1}, nil
	case strings.Contains(query, "ListModelProviderEndpoints"),
		strings.Contains(query, "ListAgentDefinitions"),
		strings.Contains(query, "ListTenantAgents"),
		strings.Contains(query, "ListTenantProviders"),
		strings.Contains(query, "ListEgressPackageRuntimes"),
		strings.Contains(query, "ListEgressPackageTargets"),
		strings.Contains(query, "ListAllAgentVersions"):
		return &stringTupleRows{idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *multiTenantPlatformSweepDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := db.sleep(ctx); err != nil {
		return errRow{err: err}
	}
	return db.queryRowNoSleep(ctx, query, args...)
}

func (db *multiTenantPlatformSweepDB) queryRowNoSleep(_ context.Context, query string, args ...any) pgx.Row {
	db.sqlQueries.Add(1)
	if strings.Contains(query, "GetAgentPackageSettings") || strings.Contains(query, "GetTenantAgentPackagePolicy") {
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = []byte("{}")
			return nil
		}}
	}
	switch {
	case strings.Contains(query, "-- name: AcquireInstancePlatformEgressLease :one"):
		db.sqlWrites.Add(1)
		db.acquireLeaseCalls.Add(1)
		id := args[0].(string)
		owner := args[4].(pgtype.Text).String
		until := args[5].(pgtype.Timestamptz).Time
		now := args[6].(pgtype.Timestamptz).Time
		db.mu.Lock()
		defer db.mu.Unlock()
		if db.leases == nil {
			db.leases = map[string]*fakePlatformLeaseRow{}
		}
		lr := db.leases[id]
		if lr == nil {
			lr = &fakePlatformLeaseRow{leaseOwner: owner, leaseUntil: until, leaseVersion: 1}
			db.leases[id] = lr
		} else if lr.leaseUntil.IsZero() || !lr.leaseUntil.After(now) || lr.leaseOwner == owner {
			lr.leaseOwner = owner
			lr.leaseUntil = until
			lr.leaseVersion++
		} else {
			return errRow{err: pgx.ErrNoRows}
		}
		ver := lr.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = ver
			return nil
		}}
	case strings.Contains(query, "-- name: MarkInstancePlatformEgressInFlight :one"):
		db.sqlWrites.Add(1)
		digest := args[0].(string)
		now := args[1].(pgtype.Timestamptz)
		until := args[2].(pgtype.Timestamptz).Time
		id := args[4].(string)
		owner := args[5].(pgtype.Text).String
		ver := args[6].(int64)
		db.mu.Lock()
		defer db.mu.Unlock()
		lr := db.leases[id]
		if lr == nil || lr.leaseOwner != owner || lr.leaseVersion != ver || !lr.leaseUntil.After(now.Time) {
			return errRow{err: pgx.ErrNoRows}
		}
		lr.leaseUntil = until
		lr.leaseVersion++
		if db.egressStates == nil {
			db.egressStates = map[string]*sqlc.InstancePlatformEgress{}
		}
		st := db.egressStates[id]
		if st == nil {
			st = &sqlc.InstancePlatformEgress{InstanceID: id}
			db.egressStates[id] = st
		}
		if st.PendingDigest == "" {
			st.PendingSince = now
		}
		st.PendingDigest = digest
		newVer := lr.leaseVersion
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = newVer
			return nil
		}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig :one"):
		targetID := args[1].(string)
		db.mu.Lock()
		drv := db.targetDrivers[targetID]
		db.mu.Unlock()
		if drv == "" {
			drv = "opensandbox"
		}
		return egressPlatformRBRow{val: sqlc.TargetSandboxConfig{TenantID: args[0].(string), TargetID: targetID, Driver: drv}}
	case strings.Contains(query, "-- name: GetInstancePlatformEgress :one"):
		id := args[1].(string)
		db.mu.Lock()
		st := db.egressStates[id]
		db.mu.Unlock()
		if st == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return egressPlatformRBRow{val: *st}
	case strings.Contains(query, "-- name: GetPlatformEgressInstance :one"),
		strings.Contains(query, "-- name: GetPlatformEgressInstanceForce :one"):
		id := args[1].(string)
		db.mu.Lock()
		var found *sqlc.ListPlatformEgressInstancesRow
		for i := range db.platformRows {
			if db.platformRows[i].ID == id {
				r := db.platformRows[i]
				found = &r
				break
			}
		}
		db.mu.Unlock()
		if found == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = found.ID
			*dest[1].(*string) = found.TenantID
			*dest[2].(*string) = found.ProjectID
			*dest[3].(*string) = found.TargetID
			*dest[4].(*string) = found.PlatformEntry
			*dest[5].(*string) = found.EgressMode
			return nil
		}}
	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type multiTenantPlatformSweepStore struct {
	db         *multiTenantPlatformSweepDB
	txCount    atomic.Int64
	readTx     atomic.Int64
	writeTx    atomic.Int64
	batchCalls atomic.Int64
}

func (s *multiTenantPlatformSweepStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *multiTenantPlatformSweepStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txCount.Add(1)
	s.writeTx.Add(1)
	return fn(sqlc.New(s.db))
}

func (s *multiTenantPlatformSweepStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txCount.Add(1)
	if scope.ReadOnly {
		s.readTx.Add(1)
	} else {
		s.writeTx.Add(1)
	}
	return fn(sqlc.New(s.db))
}

func (s *multiTenantPlatformSweepStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCount.Add(1)
	if scope.ReadOnly {
		s.readTx.Add(1)
	} else {
		s.writeTx.Add(1)
	}
	return fn(sqlc.New(s.db), nil)
}

func (s *multiTenantPlatformSweepStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	s.txCount.Add(1)
	s.readTx.Add(1)
	s.batchCalls.Add(1)
	if err := s.db.sleep(ctx); err != nil {
		return err
	}
	q := sqlc.New(&batchStepCountingDB{inner: s.db})
	for _, step := range steps {
		if err := step(q); err != nil {
			return err
		}
	}
	return nil
}

type batchStepCountingDB struct {
	inner *multiTenantPlatformSweepDB
}

func (b *batchStepCountingDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return b.inner.execNoSleep(ctx, query, args...)
}

func (b *batchStepCountingDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return b.inner.queryNoSleep(ctx, query, args...)
}

func (b *batchStepCountingDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return b.inner.queryRowNoSleep(ctx, query, args...)
}

type multiSpecPlatformDriver struct {
	specs      map[string]provider.EgressSpec
	mu         sync.Mutex
	appliedIDs []string
}

func (d *multiSpecPlatformDriver) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	spec, ok := d.specs[driver]
	return spec, ok
}

func (d *multiSpecPlatformDriver) ApplyEgress(_ context.Context, inst provider.Instance, _ provider.NativeEgress) error {
	d.mu.Lock()
	d.appliedIDs = append(d.appliedIDs, inst.ID)
	d.mu.Unlock()
	return nil
}

type noopSenderForSweep struct{}

func (noopSenderForSweep) SendControl(context.Context, string, *tunnelv1.ControlMessage) error {
	return nil
}

func computeExpectedDigest(t testing.TB, svc *EgressService, rules []domain.EgressRule, now time.Time, addrs []string, spec provider.EgressSpec) (provider.NativeEgress, string) {
	t.Helper()
	var presetDomains []string
	for _, p := range domain.EgressPresets {
		presetDomains = append(presetDomains, p.Domains...)
	}
	_ = svc
	pol := domain.BuildEgressPolicy(rules, presetDomains, now)
	desired, dig, _ := desiredPlatformEgress(domain.SandboxEgressModePlatform, pol.Rules, addrs, spec)
	return desired, dig
}

func TestPlatformEgressFilterBoundaryMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	specOSB := provider.EgressSpec{Domains: true, Wildcards: true, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}
	specE2B := provider.EgressSpec{Domains: true, Wildcards: false, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}
	specLimited := provider.EgressSpec{Domains: true, PrivateDenied: true, MaxRules: 1}

	drv := &multiSpecPlatformDriver{
		specs: map[string]provider.EgressSpec{
			"opensandbox": specOSB,
			"e2b":         specE2B,
			"limited":     specLimited,
		},
	}

	tenantRule := sqlc.EgressRule{ID: "r1", TenantID: "tnt_1", Domain: "api.t1.example", Action: "allow", Source: "manual"}
	projRule := sqlc.EgressRule{ID: "r2", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_2", Valid: true}, Domain: "*.wild.example", Action: "allow", Source: "manual"}
	expiredRule := sqlc.EgressRule{
		ID: "r3", TenantID: "tnt_exp", Domain: "expired.example", Action: "allow", Source: "manual",
		ExpiresAt: pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true},
	}

	db := &multiTenantPlatformSweepDB{
		rulesByTenant: map[string][]sqlc.EgressRule{
			"tnt_1":   {tenantRule, projRule},
			"tnt_exp": {expiredRule},
		},
		ruleErrTenants: map[string]error{
			"tnt_err": errors.New("transient db timeout"),
		},
	}
	st := &multiTenantPlatformSweepStore{db: db}
	svc := NewEgressService(st, nil, fixedPlatformClock{t: now}, nil, noopSenderForSweep{}, nil, slog.New(slog.DiscardHandler))
	svc.SetPlatformEgress(drv, func(entry string) (PlatformAddrs, error) {
		switch entry {
		case "":
			return PlatformAddrs{Enroll: "api.default.example:443"}, nil
		case "alt":
			return PlatformAddrs{Enroll: "api.alt.example:443"}, nil
		case "bad-entry":
			return PlatformAddrs{}, errors.New("invalid entry")
		default:
			return PlatformAddrs{Enroll: entry + ":443"}, nil
		}
	})

	_, digT1P1OSB := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(tenantRule)}, now, []string{"api.default.example:443"}, specOSB)
	_, digT1P2OSB := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(tenantRule), ruleFromRow(projRule)}, now, []string{"api.default.example:443"}, specOSB)
	_, digT1P2E2B := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(tenantRule), ruleFromRow(projRule)}, now, []string{"api.default.example:443"}, specE2B)
	_, digT1P1Alt := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(tenantRule)}, now, []string{"api.alt.example:443"}, specOSB)
	_, digExpBefore := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(expiredRule)}, now.Add(-time.Minute), []string{"api.default.example:443"}, specOSB)
	minimalLimited := domain.MinimalPlatformEgress([]string{"api.default.example:443"}, specLimited)

	db.platformRows = []sqlc.ListPlatformEgressInstancesRow{
		{ID: "ins_converged_p1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_converged_p2_osb", TenantID: "tnt_1", ProjectID: "prj_2", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P2OSB, HasState: true},
		{ID: "ins_converged_p2_e2b", TenantID: "tnt_1", ProjectID: "prj_2", TargetID: "tgt_2", EgressMode: "platform", Driver: "e2b", AppliedDigest: digT1P2E2B, HasState: true},
		{ID: "ins_converged_alt_entry", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", PlatformEntry: "alt", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1Alt, HasState: true},
		{ID: "ins_converged_limited_min", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_3", EgressMode: "platform", Driver: "limited", AppliedDigest: minimalLimited.Digest(), HasState: true},

		{ID: "ins_drifted_digest", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: "old-digest", HasState: true},
		{ID: "ins_wrong_proj_digest", TenantID: "tnt_1", ProjectID: "prj_2", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_wrong_entry_digest", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", PlatformEntry: "alt", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_pending_nonempty", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, PendingDigest: "pending-1", HasState: true},
		{ID: "ins_missing_state", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: false},
		{ID: "ins_empty_applied", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: "", HasState: true},
		{ID: "ins_tunnel_cleanup", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "tunnel", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_unsupported_driver", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_4", EgressMode: "platform", Driver: "unknown", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_bad_entry", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", PlatformEntry: "bad-entry", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_rule_expired", TenantID: "tnt_exp", ProjectID: "prj_e", TargetID: "tgt_e", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digExpBefore, HasState: true},
		{ID: "ins_tenant_load_err", TenantID: "tnt_err", ProjectID: "prj_err", TargetID: "tgt_err", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1OSB, HasState: true},
		{ID: "ins_limited_drifted", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_3", EgressMode: "platform", Driver: "limited", AppliedDigest: digT1P1OSB, HasState: true},
	}

	got, err := svc.ListPlatformEgressTargets(t.Context())
	if err != nil {
		t.Fatalf("ListPlatformEgressTargets: %v", err)
	}
	gotIDs := make([]string, len(got))
	for i, target := range got {
		gotIDs[i] = target.InstanceID
	}
	wantIDs := []string{
		"ins_converged_limited_min",
		"ins_drifted_digest",
		"ins_wrong_proj_digest",
		"ins_wrong_entry_digest",
		"ins_pending_nonempty",
		"ins_missing_state",
		"ins_empty_applied",
		"ins_tunnel_cleanup",
		"ins_unsupported_driver",
		"ins_bad_entry",
		"ins_rule_expired",
		"ins_tenant_load_err",
		"ins_limited_drifted",
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("filtered targets = %v, want %v", gotIDs, wantIDs)
	}
}

func TestSyncEgressRetrySharesSweepCacheAndIncrementallyLoadsProjects(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	specOSB := provider.EgressSpec{Domains: true, Wildcards: true, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}
	drv := &multiSpecPlatformDriver{specs: map[string]provider.EgressSpec{"opensandbox": specOSB}}

	ruleT1Base := sqlc.EgressRule{ID: "r1", TenantID: "tnt_1", Domain: "base.t1.example", Action: "allow", Source: "manual"}
	ruleT1P2 := sqlc.EgressRule{ID: "r2", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_2", Valid: true}, Domain: "extra.p2.example", Action: "allow", Source: "manual"}
	ruleT2Base := sqlc.EgressRule{ID: "r3", TenantID: "tnt_2", Domain: "base.t2.example", Action: "allow", Source: "manual"}

	db := &multiTenantPlatformSweepDB{
		nodes: []sqlc.ListEgressNodesRow{
			{ID: "nod_1", TenantID: "tnt_1", EgressPolicyHash: ""},
		},
		nodeInstances: []sqlc.ListNodesEgressInstancesRow{
			{NodeID: "nod_1", ID: "ins_node_1", TenantID: "tnt_1", ProjectID: "prj_1"},
		},
		rulesByTenant: map[string][]sqlc.EgressRule{
			"tnt_1": {ruleT1Base, ruleT1P2},
			"tnt_2": {ruleT2Base},
		},
		egressStates: map[string]*sqlc.InstancePlatformEgress{},
	}
	st := &multiTenantPlatformSweepStore{db: db}
	svc := NewEgressService(st, nil, fixedPlatformClock{t: now}, nil, noopSenderForSweep{}, nil, slog.New(slog.DiscardHandler))
	svc.SetPlatformEgress(drv, func(_ string) (PlatformAddrs, error) {
		return PlatformAddrs{Enroll: "api.opengent.example:443"}, nil
	})

	_, digT1P1 := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(ruleT1Base)}, now, []string{"api.opengent.example:443"}, specOSB)
	_, digT2P1 := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(ruleT2Base)}, now, []string{"api.opengent.example:443"}, specOSB)

	db.platformRows = []sqlc.ListPlatformEgressInstancesRow{
		{ID: "ins_p1_ok", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1, HasState: true},
		{ID: "ins_p2_drifted_missing_p2_rule", TenantID: "tnt_1", ProjectID: "prj_2", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT1P1, HasState: true},
		{ID: "ins_t2_ok", TenantID: "tnt_2", ProjectID: "prj_2a", TargetID: "tgt_2", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digT2P1, HasState: true},
	}
	rawP1, _ := json.Marshal(provider.NativeEgress{Platform: []string{"api.opengent.example:443"}})
	db.egressStates["ins_p2_drifted_missing_p2_rule"] = &sqlc.InstancePlatformEgress{
		InstanceID: "ins_p2_drifted_missing_p2_rule", TenantID: "tnt_1", AppliedPolicy: rawP1, AppliedDigest: digT1P1,
	}

	retry, err := svc.SyncEgressRetry(t.Context(), now)
	if err != nil {
		t.Fatalf("SyncEgressRetry: %v", err)
	}
	if retry != 0 {
		t.Fatalf("retry = %v, want 0", retry)
	}
	if got := db.platformPreloads.Load(); got != 3 {
		t.Logf("platformPreloads=%d (1 sweep preload + 2 single-instance reads for drifted ins_p2)", got)
	}
	if got := db.acquireLeaseCalls.Load(); got != 1 {
		t.Fatalf("acquireLeaseCalls = %d, want 1 (only ins_p2_drifted_missing_p2_rule)", got)
	}
	if !slices.Equal(drv.appliedIDs, []string{"ins_p2_drifted_missing_p2_rule"}) {
		t.Fatalf("appliedIDs = %v, want [ins_p2_drifted_missing_p2_rule]", drv.appliedIDs)
	}
	if got := db.presetReads.Load(); got != 5 {
		t.Fatalf("presetReads = %d, want 5 (1 tnt_1 node sweep + 1 tnt_1 full refresh for prj_2 + 1 tnt_2 sweep + 1 pre-apply + 1 post-apply for drifted ins_p2)", got)
	}
}

type hookSenderForSweep struct {
	onSend func()
}

func (h *hookSenderForSweep) SendControl(context.Context, string, *tunnelv1.ControlMessage) error {
	if h.onSend != nil {
		h.onSend()
	}
	return nil
}

func TestSyncEgressRetryDetectsTenantRuleRevocationOnProjectRefresh(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	specOSB := provider.EgressSpec{Domains: true, Wildcards: true, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}
	drv := &multiSpecPlatformDriver{specs: map[string]provider.EgressSpec{"opensandbox": specOSB}}

	ruleKept := sqlc.EgressRule{ID: "r_kept", TenantID: "tnt_1", Domain: "kept.t1.example", Action: "allow", Source: "manual"}
	ruleRevoked := sqlc.EgressRule{ID: "r_revoked", TenantID: "tnt_1", Domain: "revoked.t1.example", Action: "allow", Source: "manual"}
	ruleP2 := sqlc.EgressRule{ID: "r_p2", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_2", Valid: true}, Domain: "p2.t1.example", Action: "allow", Source: "manual"}

	db := &multiTenantPlatformSweepDB{
		nodes: []sqlc.ListEgressNodesRow{
			{ID: "nod_1", TenantID: "tnt_1", EgressPolicyHash: ""},
		},
		nodeInstances: []sqlc.ListNodesEgressInstancesRow{
			{NodeID: "nod_1", ID: "ins_node_1", TenantID: "tnt_1", ProjectID: "prj_1"},
		},
		rulesByTenant: map[string][]sqlc.EgressRule{
			"tnt_1": {ruleKept, ruleRevoked, ruleP2},
		},
		egressStates: map[string]*sqlc.InstancePlatformEgress{},
	}
	var revoked atomic.Bool
	sender := &hookSenderForSweep{
		onSend: func() {
			if revoked.CompareAndSwap(false, true) {
				db.mu.Lock()
				db.rulesByTenant["tnt_1"] = []sqlc.EgressRule{ruleKept, ruleP2}
				db.mu.Unlock()
			}
		},
	}
	st := &multiTenantPlatformSweepStore{db: db}
	svc := NewEgressService(st, nil, fixedPlatformClock{t: now}, nil, sender, nil, slog.New(slog.DiscardHandler))
	svc.SetPlatformEgress(drv, func(_ string) (PlatformAddrs, error) {
		return PlatformAddrs{Enroll: "api.opengent.example:443"}, nil
	})

	polP1Old, digP1Old := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(ruleKept), ruleFromRow(ruleRevoked)}, now, []string{"api.opengent.example:443"}, specOSB)
	polP2Old, digP2Old := computeExpectedDigest(t, svc, []domain.EgressRule{ruleFromRow(ruleKept), ruleFromRow(ruleRevoked), ruleFromRow(ruleP2)}, now, []string{"api.opengent.example:443"}, specOSB)
	rawP1Old, _ := json.Marshal(polP1Old)
	rawP2Old, _ := json.Marshal(polP2Old)

	db.platformRows = []sqlc.ListPlatformEgressInstancesRow{
		{ID: "ins_p1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digP1Old, HasState: true},
		{ID: "ins_p2", TenantID: "tnt_1", ProjectID: "prj_2", TargetID: "tgt_1", EgressMode: "platform", Driver: "opensandbox", AppliedDigest: digP2Old, HasState: true},
	}
	db.egressStates["ins_p1"] = &sqlc.InstancePlatformEgress{InstanceID: "ins_p1", TenantID: "tnt_1", AppliedPolicy: rawP1Old, AppliedDigest: digP1Old}
	db.egressStates["ins_p2"] = &sqlc.InstancePlatformEgress{InstanceID: "ins_p2", TenantID: "tnt_1", AppliedPolicy: rawP2Old, AppliedDigest: digP2Old}

	if retry, err := svc.SyncEgressRetry(t.Context(), now); err != nil || retry != 0 {
		t.Fatalf("SyncEgressRetry: retry=%v err=%v", retry, err)
	}
	if !revoked.Load() {
		t.Fatal("expected between-phase revocation hook to run during node sync")
	}
	drv.mu.Lock()
	applied := append([]string(nil), drv.appliedIDs...)
	drv.mu.Unlock()
	slices.Sort(applied)
	want := []string{"ins_p1", "ins_p2"}
	if !slices.Equal(applied, want) {
		t.Fatalf("appliedIDs = %v, want %v (tenant-wide revocation must reconcile both projects)", applied, want)
	}
}

func TestEgressSweepCacheRejectsUnloadedProject(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	db := &multiTenantPlatformSweepDB{
		rulesByTenant: map[string][]sqlc.EgressRule{
			"tnt_1": {{ID: "r1", TenantID: "tnt_1", Domain: "base.t1.example", Action: "allow", Source: "manual"}},
		},
	}
	st := &multiTenantPlatformSweepStore{db: db}
	svc := NewEgressService(st, nil, fixedPlatformClock{t: now}, nil, noopSenderForSweep{}, nil, slog.New(slog.DiscardHandler))
	cache := newEgressSweepCache(svc, now)
	cache.preloadTenants(t.Context(), map[string][]string{"tnt_1": {"prj_loaded"}})

	if _, err := cache.platformEgressRules("tnt_1", "prj_loaded"); err != nil {
		t.Fatalf("platformEgressRules(prj_loaded): %v", err)
	}
	if _, err := cache.platformEgressRules("tnt_1", "prj_unloaded"); err == nil || !strings.Contains(err.Error(), "project snapshot not loaded") {
		t.Fatalf("platformEgressRules(prj_unloaded) err = %v, want project snapshot not loaded", err)
	}
	if _, err := cache.compiledRules("tnt_1", "prj_unloaded", false); err == nil || !strings.Contains(err.Error(), "project snapshot not loaded") {
		t.Fatalf("compiledRules(prj_unloaded) err = %v, want project snapshot not loaded", err)
	}
}

func BenchmarkPlatformEgressSweep500Instances(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	specOSB := provider.EgressSpec{Domains: true, Wildcards: true, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}

	build := func(drifted int, latency time.Duration) (*EgressService, *multiTenantPlatformSweepStore, *multiTenantPlatformSweepDB) {
		drv := &multiSpecPlatformDriver{specs: map[string]provider.EgressSpec{"opensandbox": specOSB}}
		db := &multiTenantPlatformSweepDB{
			latency:       latency,
			rulesByTenant: map[string][]sqlc.EgressRule{},
			egressStates:  map[string]*sqlc.InstancePlatformEgress{},
		}
		st := &multiTenantPlatformSweepStore{db: db}
		svc := NewEgressService(st, nil, fixedPlatformClock{t: now}, nil, noopSenderForSweep{}, nil, slog.New(slog.DiscardHandler))
		svc.SetPlatformEgress(drv, func(_ string) (PlatformAddrs, error) {
			return PlatformAddrs{Enroll: "api.opengent.example:443"}, nil
		})
		for ti := range 20 {
			tid := fmt.Sprintf("tnt_%02d", ti)
			pid := fmt.Sprintf("prj_%02d", ti)
			tgt := fmt.Sprintf("tgt_%02d", ti)
			rule := sqlc.EgressRule{ID: fmt.Sprintf("r_%02d", ti), TenantID: tid, Domain: fmt.Sprintf("api.t%02d.example", ti), Action: "allow", Source: "manual"}
			db.rulesByTenant[tid] = []sqlc.EgressRule{rule}
			pol, dig := computeExpectedDigest(b, svc, []domain.EgressRule{ruleFromRow(rule)}, now, []string{"api.opengent.example:443"}, specOSB)
			rawPol, _ := json.Marshal(pol)
			for ii := range 25 {
				idx := ti*25 + ii
				iid := fmt.Sprintf("ins_%03d", idx)
				appliedDig := dig
				if idx < drifted {
					appliedDig = "stale-digest"
				}
				db.platformRows = append(db.platformRows, sqlc.ListPlatformEgressInstancesRow{
					ID: iid, TenantID: tid, ProjectID: pid, TargetID: tgt,
					EgressMode: domain.SandboxEgressModePlatform, Driver: "opensandbox",
					AppliedDigest: appliedDig, HasState: true,
				})
				db.egressStates[iid] = &sqlc.InstancePlatformEgress{
					InstanceID: iid, TenantID: tid, AppliedPolicy: rawPol, AppliedDigest: appliedDig,
				}
			}
		}
		return svc, st, db
	}

	for _, tc := range []struct {
		name    string
		drifted int
		latency time.Duration
	}{
		{name: "0pct_drifted_0ms", drifted: 0, latency: 0},
		{name: "1pct_drifted_0ms", drifted: 5, latency: 0},
		{name: "0pct_drifted_2ms", drifted: 0, latency: 2 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				svc, st, db := build(tc.drifted, tc.latency)
				b.StartTimer()
				if _, err := svc.SyncPlatformEgress(b.Context(), now); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				b.ReportMetric(float64(db.sqlQueries.Load()), "sql-queries/op")
				b.ReportMetric(float64(st.txCount.Load()), "tx/op")
				b.ReportMetric(float64(st.writeTx.Load()), "write-tx/op")
			}
		})
	}
}
