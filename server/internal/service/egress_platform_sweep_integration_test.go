//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type countingPlatformSweepStore struct {
	inner           *store.Store
	totalTx         atomic.Int64
	readOnlyTx      atomic.Int64
	writeTx         atomic.Int64
	batchCalls      atomic.Int64
	batchSteps      atomic.Int64
	withScopeCalls  atomic.Int64
	withScopeTxCall atomic.Int64
}

func (s *countingPlatformSweepStore) reset() {
	s.totalTx.Store(0)
	s.readOnlyTx.Store(0)
	s.writeTx.Store(0)
	s.batchCalls.Store(0)
	s.batchSteps.Store(0)
	s.withScopeCalls.Store(0)
	s.withScopeTxCall.Store(0)
}

func (s *countingPlatformSweepStore) Queries() *sqlc.Queries { return s.inner.Queries() }

func (s *countingPlatformSweepStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	s.totalTx.Add(1)
	s.writeTx.Add(1)
	return s.inner.WithTx(ctx, fn)
}

func (s *countingPlatformSweepStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.totalTx.Add(1)
	s.withScopeCalls.Add(1)
	if scope.ReadOnly {
		s.readOnlyTx.Add(1)
	} else {
		s.writeTx.Add(1)
	}
	return s.inner.WithScope(ctx, scope, fn)
}

func (s *countingPlatformSweepStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.totalTx.Add(1)
	s.withScopeTxCall.Add(1)
	if scope.ReadOnly {
		s.readOnlyTx.Add(1)
	} else {
		s.writeTx.Add(1)
	}
	return s.inner.WithScopeTx(ctx, scope, fn)
}

func (s *countingPlatformSweepStore) WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	s.totalTx.Add(1)
	s.readOnlyTx.Add(1)
	s.batchCalls.Add(1)
	s.batchSteps.Add(int64(len(steps)))
	return s.inner.WithScopeReadBatch(ctx, scope, steps...)
}

type noopSweepNodeSender struct {
	sent atomic.Int64
}

func (n *noopSweepNodeSender) SendControl(context.Context, string, *tunnelv1.ControlMessage) error {
	n.sent.Add(1)
	return nil
}

type timingPlatformDriver struct {
	delay    time.Duration
	applyCnt atomic.Int64
	mu       sync.Mutex
	byInst   map[string][]provider.NativeEgress
	onApply  func(inst provider.Instance, pol provider.NativeEgress) error
}

func (d *timingPlatformDriver) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	if driver != "opensandbox" {
		return provider.EgressSpec{}, false
	}
	return provider.EgressSpec{Domains: true, Wildcards: true, PrivateDenied: true, PlainHTTP: true, DomainPorts: []uint16{80, 443}}, true
}

func (d *timingPlatformDriver) ApplyEgress(ctx context.Context, inst provider.Instance, pol provider.NativeEgress) error {
	if d.delay > 0 {
		t := time.NewTimer(d.delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	d.applyCnt.Add(1)
	d.mu.Lock()
	if d.byInst == nil {
		d.byInst = map[string][]provider.NativeEgress{}
	}
	d.byInst[inst.ID] = append(d.byInst[inst.ID], pol)
	cb := d.onApply
	d.mu.Unlock()
	if cb != nil {
		return cb(inst, pol)
	}
	return nil
}

type seededPlatformFleet struct {
	tenants   []string
	projects  []string
	targets   []string
	instances []lifecycle.PlatformEgressTarget
	now       time.Time
	adminID   string
	driver    *timingPlatformDriver
	sender    *noopSweepNodeSender
	svc       *EgressService
	cstore    *countingPlatformSweepStore
	rawDB     *store.Store
	proxy     *svcTCPDelayProxy
}

func seedPlatformEgressFleet(t *testing.T, numTenants, instancesPerTenant int, simRTT time.Duration) *seededPlatformFleet {
	t.Helper()
	ctx := context.Background()
	rawDB, rawURL := openIntegrationDB(t)
	proxiedURL, proxy := startServiceTCPDelayProxy(t, rawURL, simRTT)
	proxiedDB, err := store.Open(ctx, proxiedURL, 16, "opengent_app")
	if err != nil {
		t.Fatalf("open proxied store: %v", err)
	}
	t.Cleanup(proxiedDB.Close)

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	adminID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)

	fleet := &seededPlatformFleet{
		tenants:   make([]string, numTenants),
		projects:  make([]string, numTenants),
		targets:   make([]string, numTenants),
		instances: make([]lifecycle.PlatformEgressTarget, 0, numTenants*instancesPerTenant),
		now:       now,
		adminID:   adminID,
		driver:    &timingPlatformDriver{},
		sender:    &noopSweepNodeSender{},
		cstore:    &countingPlatformSweepStore{inner: proxiedDB},
		rawDB:     rawDB,
		proxy:     proxy,
	}

	if err := rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: adminID, Email: "fleet-platform-egress@example.com", Name: "Fleet Admin"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '0.1.0-platform-sweep', 'example.com/rt@sha256:' || repeat('a', 64), '0.1.0', 'published', true)`, rtID); err != nil {
			return err
		}
		for ti := range numTenants {
			tid := ids.New(ids.Tenant)
			pid := ids.New(ids.Project)
			tgtID := ids.New(ids.Target)
			nodeTgtID := ids.New(ids.Target)
			nodeID := ids.New(ids.Node)
			slug := fmt.Sprintf("pf-fleet-%02d", ti)
			fleet.tenants[ti] = tid
			fleet.projects[ti] = pid
			fleet.targets[ti] = tgtID

			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
				VALUES ($1, $2, $2, 'pln_default', 'en-US', 'UTC')`, tid, slug); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, created_by)
				VALUES ($1, $2, $3, $3, $4)`, pid, tid, slug, adminID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO egress_rules (id, tenant_id, project_id, domain, cidr, ports, action, description, source, created_by)
				VALUES ($1, $2, NULL, $3, '', '{443}', 'allow', 'tenant rule', 'manual', $4),
				       ($5, $2, $6, $7, '', '{443}', 'allow', 'project rule', 'manual', $4)`,
				ids.New(ids.EgressRule), tid, fmt.Sprintf("api.t%02d.example.test", ti), adminID,
				ids.New(ids.EgressRule), pid, fmt.Sprintf("proj.t%02d.example.test", ti)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type)
				VALUES ($1, $2, $3, 'sandbox'), ($4, $2, $5, 'docker')`,
				tgtID, tid, fmt.Sprintf("sbx-%02d", ti), nodeTgtID, fmt.Sprintf("nod-%02d", ti)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, max_concurrency, egress_mode)
				VALUES ($1, $2, 'opensandbox', 'self-hosted', 'http://10.0.0.5:3000', 500, 'platform')`, tgtID, tid); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, agent_version, arch, connected_at, last_heartbeat_at)
				VALUES ($1, $2, $3, $4, '1.0.0', 'amd64', $5, $5)`, nodeID, tid, nodeTgtID, fmt.Sprintf("host-%02d", ti), now); err != nil {
				return err
			}
			nodeInstID := ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class,
				cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, target_id, node_id)
				VALUES ($1, $2, $3, $4, $5, 'running', 'standard-2c4g', 1000, 1073741824, 4294967296, $6, 'img', 'standard', $7, $8)`,
				nodeInstID, tid, pid, adminID, fmt.Sprintf("node-ins-%02d", ti), rtID, nodeTgtID, nodeID); err != nil {
				return err
			}
			for ii := range instancesPerTenant {
				iid := ids.New(ids.Instance)
				fleet.instances = append(fleet.instances, lifecycle.PlatformEgressTarget{TenantID: tid, InstanceID: iid})
				if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class,
					cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, target_id)
					VALUES ($1, $2, $3, $4, $5, 'running', 'standard-2c4g', 1000, 1073741824, 4294967296, $6, 'img', 'standard', $7)`,
					iid, tid, pid, adminID, fmt.Sprintf("sbx-%02d-%03d", ti, ii), rtID, tgtID); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed platform fleet: %v", err)
	}

	svc := NewEgressService(fleet.cstore, nil, fixedPlatformClock{t: now}, nil, fleet.sender, nil, slog.New(slog.DiscardHandler))
	svc.SetPlatformEgress(fleet.driver, func(_ string) (PlatformAddrs, error) {
		return PlatformAddrs{Enroll: "https://api.opengent.example:443"}, nil
	})
	fleet.svc = svc

	seedSvc := NewEgressService(rawDB, nil, fixedPlatformClock{t: now}, nil, fleet.sender, nil, slog.New(slog.DiscardHandler))
	seedSvc.SetPlatformEgress(fleet.driver, func(_ string) (PlatformAddrs, error) {
		return PlatformAddrs{Enroll: "https://api.opengent.example:443"}, nil
	})
	spec, _ := fleet.driver.EgressSpecOf("opensandbox")
	addrs := []string{"https://api.opengent.example:443"}
	for ti, tid := range fleet.tenants {
		pid := fleet.projects[ti]
		tgtID := fleet.targets[ti]
		var pol provider.NativeEgress
		if err := rawDB.WithScope(ctx, store.Scope{TenantID: tid}, func(q *sqlc.Queries) error {
			rules, err := seedSvc.instanceEgressRules(ctx, q, tid, pid, now)
			if err != nil {
				return err
			}
			var terr error
			pol, _, terr = domain.TranslatePlatformEgress(rules, addrs, spec)
			return terr
		}); err != nil {
			t.Fatalf("compute initial policy for tenant %s: %v", tid, err)
		}
		rawPol, err := json.Marshal(pol)
		if err != nil {
			t.Fatal(err)
		}
		dig := pol.Digest()
		start := ti * instancesPerTenant
		end := start + instancesPerTenant
		if err := rawDB.WithScopeTx(ctx, store.Scope{TenantID: tid}, func(q *sqlc.Queries, _ pgx.Tx) error {
			for _, inst := range fleet.instances[start:end] {
				if err := q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
					InstanceID:    inst.InstanceID,
					TenantID:      tid,
					ProjectID:     pid,
					TargetID:      tgtID,
					AppliedPolicy: rawPol,
					AppliedDigest: dig,
					AppliedAt:     ts(now),
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed converged state for tenant %s: %v", tid, err)
		}
	}

	if err := seedSvc.SyncEgress(ctx, now); err != nil {
		t.Fatalf("warm node egress hashes: %v", err)
	}
	fleet.driver.applyCnt.Store(0)
	fleet.sender.sent.Store(0)
	return fleet
}

type pgTableWriteStats struct {
	tupIns int64
	tupUpd int64
	tupDel int64
}

func readPlatformEgressTableStats(t *testing.T, db *store.Store) pgTableWriteStats {
	t.Helper()
	ctx := context.Background()
	var st pgTableWriteStats
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(n_tup_ins, 0), coalesce(n_tup_upd, 0), coalesce(n_tup_del, 0)
			FROM pg_stat_user_tables WHERE relname = 'instance_platform_egress'`).Scan(&st.tupIns, &st.tupUpd, &st.tupDel)
	}); err != nil {
		t.Fatalf("read pg_stat_user_tables: %v", err)
	}
	return st
}

func TestPlatformEgressSweepMeasurementLivePG18(t *testing.T) {
	ctx := context.Background()

	measure := func(t *testing.T, label string, fleet *seededPlatformFleet, fn func() error) {
		t.Helper()
		fleet.cstore.reset()
		fleet.driver.applyCnt.Store(0)
		fleet.proxy.turns.Store(0)
		beforeStats := readPlatformEgressTableStats(t, fleet.rawDB)
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		elapsed := time.Since(start)
		afterStats := readPlatformEgressTableStats(t, fleet.rawDB)
		t.Logf("[%s] wall=%v total_tx=%d read_tx=%d write_tx=%d batch_calls=%d batch_steps=%d wire_turns=%d apply_calls=%d epe_ins=%d epe_upd=%d epe_del=%d",
			label, elapsed,
			fleet.cstore.totalTx.Load(),
			fleet.cstore.readOnlyTx.Load(),
			fleet.cstore.writeTx.Load(),
			fleet.cstore.batchCalls.Load(),
			fleet.cstore.batchSteps.Load(),
			fleet.proxy.turns.Load(),
			fleet.driver.applyCnt.Load(),
			afterStats.tupIns-beforeStats.tupIns,
			afterStats.tupUpd-beforeStats.tupUpd,
			afterStats.tupDel-beforeStats.tupDel,
		)
	}

	t.Run("500inst_20tenants_0msRTT", func(t *testing.T) {
		fleet := seedPlatformEgressFleet(t, 20, 25, 0)

		measure(t, "0%_drifted/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		if fleet.cstore.writeTx.Load() != 0 || fleet.driver.applyCnt.Load() != 0 {
			t.Fatalf("0%% drifted SyncPlatformEgress writeTx=%d apply=%d, want 0/0", fleet.cstore.writeTx.Load(), fleet.driver.applyCnt.Load())
		}

		measure(t, "0%_drifted/SyncEgressRetry", fleet, func() error {
			_, err := fleet.svc.SyncEgressRetry(ctx, fleet.now)
			return err
		})
		if fleet.cstore.writeTx.Load() != 0 || fleet.cstore.totalTx.Load() > 45 {
			t.Fatalf("0%% drifted SyncEgressRetry totalTx=%d writeTx=%d, want <=45 / 0", fleet.cstore.totalTx.Load(), fleet.cstore.writeTx.Load())
		}

		measure(t, "0%_drifted/ListPlatformEgressTargets", fleet, func() error {
			targets, err := fleet.svc.ListPlatformEgressTargets(ctx)
			if err != nil {
				return err
			}
			if len(targets) != 0 {
				t.Fatalf("0%% drifted ListPlatformEgressTargets len=%d, want 0", len(targets))
			}
			t.Logf("[0%%_drifted/ListPlatformEgressTargets] returned_targets=%d", len(targets))
			return nil
		})

		prev := runtime.GOMAXPROCS(1)
		measure(t, "0%_drifted/GOMAXPROCS=1/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		runtime.GOMAXPROCS(prev)
		if fleet.cstore.writeTx.Load() != 0 {
			t.Fatalf("GOMAXPROCS=1 0%% drifted writeTx=%d, want 0", fleet.cstore.writeTx.Load())
		}

		driftFive := func() {
			t.Helper()
			if err := fleet.rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				for i := range 5 {
					inst := fleet.instances[i]
					if _, err := tx.Exec(ctx, `UPDATE instance_platform_egress SET applied_digest = 'stale-digest' WHERE tenant_id = $1 AND instance_id = $2`,
						inst.TenantID, inst.InstanceID); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		driftFive()
		measure(t, "1%_drifted/ListPlatformEgressTargets", fleet, func() error {
			targets, err := fleet.svc.ListPlatformEgressTargets(ctx)
			if err != nil {
				return err
			}
			if len(targets) != 5 {
				t.Fatalf("1%% drifted ListPlatformEgressTargets len=%d, want 5", len(targets))
			}
			t.Logf("[1%%_drifted/ListPlatformEgressTargets] returned_targets=%d", len(targets))
			return nil
		})
		measure(t, "1%_drifted/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		if fleet.driver.applyCnt.Load() != 5 || fleet.cstore.writeTx.Load() > 30 {
			t.Fatalf("1%% drifted apply=%d writeTx=%d, want 5 / <=30", fleet.driver.applyCnt.Load(), fleet.cstore.writeTx.Load())
		}

		driftFive()
		fleet.driver.delay = 200 * time.Millisecond
		measure(t, "1%_drifted_200ms_provider/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		fleet.driver.delay = 0
		if fleet.driver.applyCnt.Load() != 5 {
			t.Fatalf("slow provider apply=%d, want 5", fleet.driver.applyCnt.Load())
		}
	})

	t.Run("500inst_20tenants_2msRTT", func(t *testing.T) {
		fleet := seedPlatformEgressFleet(t, 20, 25, 2*time.Millisecond)

		measure(t, "2msRTT_0%_drifted/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		if fleet.cstore.writeTx.Load() != 0 {
			t.Fatalf("2msRTT 0%% drifted writeTx=%d, want 0", fleet.cstore.writeTx.Load())
		}
		measure(t, "2msRTT_0%_drifted/SyncEgressRetry", fleet, func() error {
			_, err := fleet.svc.SyncEgressRetry(ctx, fleet.now)
			return err
		})
		if fleet.cstore.writeTx.Load() != 0 || fleet.cstore.totalTx.Load() > 45 {
			t.Fatalf("2msRTT 0%% drifted SyncEgressRetry totalTx=%d writeTx=%d, want <=45 / 0", fleet.cstore.totalTx.Load(), fleet.cstore.writeTx.Load())
		}
		measure(t, "2msRTT_0%_drifted/ListPlatformEgressTargets", fleet, func() error {
			targets, err := fleet.svc.ListPlatformEgressTargets(ctx)
			if err != nil {
				return err
			}
			if len(targets) != 0 {
				t.Fatalf("2msRTT 0%% drifted targets=%d, want 0", len(targets))
			}
			t.Logf("[2msRTT_0%%_drifted/ListPlatformEgressTargets] returned_targets=%d", len(targets))
			return nil
		})

		if err := fleet.rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			for i := range 5 {
				inst := fleet.instances[i]
				if _, err := tx.Exec(ctx, `UPDATE instance_platform_egress SET applied_digest = 'stale-digest' WHERE tenant_id = $1 AND instance_id = $2`,
					inst.TenantID, inst.InstanceID); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		measure(t, "2msRTT_1%_drifted/SyncPlatformEgress", fleet, func() error {
			_, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now)
			return err
		})
		if fleet.driver.applyCnt.Load() != 5 {
			t.Fatalf("2msRTT 1%% drifted apply=%d, want 5", fleet.driver.applyCnt.Load())
		}
	})

	t.Run("bad_conditions_tunnel_cleanup_force_sync_and_post_apply_drift", func(t *testing.T) {
		fleet := seedPlatformEgressFleet(t, 2, 2, 0)
		inst0 := fleet.instances[0]
		inst1 := fleet.instances[1]

		if err := fleet.rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE target_sandbox_configs SET egress_mode = 'tunnel' WHERE tenant_id = $1 AND target_id = $2`,
				fleet.tenants[0], fleet.targets[0])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		targets, err := fleet.svc.ListPlatformEgressTargets(ctx)
		if err != nil {
			t.Fatalf("ListPlatformEgressTargets tunnel cleanup: %v", err)
		}
		gotIDs := make([]string, len(targets))
		for i, tg := range targets {
			gotIDs[i] = tg.InstanceID
		}
		if !slices.Contains(gotIDs, inst0.InstanceID) || !slices.Contains(gotIDs, inst1.InstanceID) || len(gotIDs) != 2 {
			t.Fatalf("tunnel cleanup targets = %v, want [%s %s]", gotIDs, inst0.InstanceID, inst1.InstanceID)
		}
		if _, err := fleet.svc.SyncPlatformEgress(ctx, fleet.now); err != nil {
			t.Fatalf("SyncPlatformEgress tunnel cleanup: %v", err)
		}
		var left int
		if err := fleet.rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM instance_platform_egress WHERE tenant_id = $1`, fleet.tenants[0]).Scan(&left)
		}); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Fatalf("instance_platform_egress rows remaining after tunnel cleanup = %d, want 0", left)
		}

		convInst := fleet.instances[2]
		fleet.driver.applyCnt.Store(0)
		if retry, err := fleet.svc.SyncPlatformEgressInstance(ctx, convInst.TenantID, convInst.InstanceID, fleet.now, true); err != nil || retry != 0 {
			t.Fatalf("force=true SyncPlatformEgressInstance: retry=%v err=%v", retry, err)
		}
		if fleet.driver.applyCnt.Load() != 1 {
			t.Fatalf("force=true on converged instance applyCnt=%d, want 1", fleet.driver.applyCnt.Load())
		}

		var edited atomic.Bool
		fleet.driver.applyCnt.Store(0)
		fleet.driver.mu.Lock()
		fleet.driver.onApply = func(inst provider.Instance, _ provider.NativeEgress) error {
			if inst.ID == convInst.InstanceID && edited.CompareAndSwap(false, true) {
				return fleet.rawDB.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `INSERT INTO egress_rules (id, tenant_id, project_id, domain, cidr, ports, action, description, source, created_by)
						VALUES ($1, $2, $3, 'mid-apply-drift.example.test', '', '{443}', 'allow', 'drift', 'manual', $4)`,
						ids.New(ids.EgressRule), convInst.TenantID, fleet.projects[1], fleet.adminID)
					return err
				})
			}
			return nil
		}
		fleet.driver.mu.Unlock()
		if retry, err := fleet.svc.SyncPlatformEgressInstance(ctx, convInst.TenantID, convInst.InstanceID, fleet.now, true); err != nil || retry != 0 {
			t.Fatalf("post-apply drift SyncPlatformEgressInstance: retry=%v err=%v", retry, err)
		}
		if fleet.driver.applyCnt.Load() != 2 {
			t.Fatalf("post-apply drift re-check applyCnt=%d, want 2 (initial apply + drift re-apply)", fleet.driver.applyCnt.Load())
		}
		fleet.driver.mu.Lock()
		appliedList := append([]provider.NativeEgress(nil), fleet.driver.byInst[convInst.InstanceID]...)
		fleet.driver.onApply = nil
		fleet.driver.mu.Unlock()
		last := appliedList[len(appliedList)-1]
		if !slices.Contains(last.AllowDomains, "mid-apply-drift.example.test") {
			t.Fatalf("last applied policy missing mid-apply rule: %+v", last.AllowDomains)
		}
	})
}
