//go:build integration

package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type pgWireTracer struct {
	sqlQueries atomic.Int64
	wireOps    atomic.Int64
	rtt        atomic.Int64
	onQuery    atomic.Pointer[func(sql string)]
}

func (tr *pgWireTracer) reset() {
	tr.sqlQueries.Store(0)
	tr.wireOps.Store(0)
}

func (tr *pgWireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.wireOps.Add(1)
	sqlText := strings.TrimSpace(data.SQL)
	switch {
	case strings.EqualFold(sqlText, "begin"),
		strings.EqualFold(sqlText, "commit"),
		strings.EqualFold(sqlText, "rollback"),
		strings.HasPrefix(sqlText, "SELECT set_config('app.tenant_id'"):
	default:
		tr.sqlQueries.Add(1)
	}
	if fn := tr.onQuery.Load(); fn != nil {
		(*fn)(sqlText)
	}
	if d := time.Duration(tr.rtt.Load()); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	return ctx
}

func (tr *pgWireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *pgWireTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	tr.wireOps.Add(1)
	if d := time.Duration(tr.rtt.Load()); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	return ctx
}

func (tr *pgWireTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	sqlText := strings.TrimSpace(data.SQL)
	switch {
	case strings.EqualFold(sqlText, "begin"),
		strings.EqualFold(sqlText, "commit"),
		strings.EqualFold(sqlText, "rollback"),
		strings.HasPrefix(sqlText, "SELECT set_config('app.tenant_id'"):
	default:
		tr.sqlQueries.Add(1)
	}
	if fn := tr.onQuery.Load(); fn != nil {
		(*fn)(sqlText)
	}
}

func (tr *pgWireTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type tracedPGStore struct {
	pool   *pgxpool.Pool
	tracer *pgWireTracer
	txs    atomic.Int64
}

func openTracedPGStore(t *testing.T) *tracedPGStore {
	t.Helper()
	ctx := t.Context()
	url := sharedPGPool.FreshMigratedDB(t)

	cfg, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	cfg.MaxConns = 10
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	tracer := &pgWireTracer{}
	cfg.ConnConfig.Tracer = tracer
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name:  "timestamptz",
			OID:   pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		_, err := conn.Exec(ctx, "SET ROLE opengent_app")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, pool.Ping(ctx))

	var role string
	require.NoError(t, pool.QueryRow(ctx, "SELECT current_user").Scan(&role))
	require.Equal(t, "opengent_app", role)

	return &tracedPGStore{pool: pool, tracer: tracer}
}

func (s *tracedPGStore) resetCounters() {
	s.txs.Store(0)
	s.tracer.reset()
}

func (s *tracedPGStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *tracedPGStore) WithScope(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	return s.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error { return fn(q) })
}

func (s *tracedPGStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) (err error) {
	s.txs.Add(1)
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	platform := ""
	if scope.Platform {
		platform = "on"
	}
	if _, err = tx.Exec(ctx,
		"SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)",
		scope.TenantID, scope.UserID, platform); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}
	if err = fn(sqlc.New(tx), tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	committed = true
	return nil
}

func (s *tracedPGStore) Queries() *sqlc.Queries { return sqlc.New(s.pool) }

type poolNodeFixture struct {
	poolTargetID   string
	poolNodeID     string
	otherNodeID    string
	tenantTargetID string
	tenantNodeID   string
	runtimeID      string
	tenants        []string
	projects       []string
	owners         []string
	poolInstances  []seededInst
	otherInstances []seededInst
	tenantInsts    []seededInst
	tunnelInsts    []seededInst
	poolBuilds     []seededInst
	otherBuilds    []seededInst
}

type seededInst struct {
	id        string
	tenantID  string
	projectID string
	ownerID   string
}

func seedPoolNodeFixture(t *testing.T, st *tracedPGStore, numTenants, instsPerTenant int) poolNodeFixture {
	t.Helper()
	ctx := t.Context()
	f := poolNodeFixture{
		poolTargetID:   ids.New(ids.Target),
		poolNodeID:     ids.New(ids.Node),
		otherNodeID:    ids.New(ids.Node),
		tenantTargetID: ids.New(ids.Target),
		tenantNodeID:   ids.New(ids.Node),
		runtimeID:      ids.New(ids.RuntimeVersion),
		tenants:        make([]string, numTenants),
		projects:       make([]string, numTenants),
		owners:         make([]string, numTenants),
	}
	const imageRef = "registry.example.com/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO runtime_versions (id, version, image_ref, t3_version, runtime_agent_version, status, is_default)
			VALUES ($1, 'v1.0.0', $2, '1.0.0', '1.0.0', 'published', true)`, f.runtimeID, imageRef); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO execution_targets (id, tenant_id, name, type)
			VALUES ($1, $2, 'pool-docker', 'docker')`, f.poolTargetID, ids.PoolTenant); err != nil {
			return err
		}
		for _, nid := range []string{f.poolNodeID, f.otherNodeID} {
			if _, err := tx.Exec(ctx, `
				INSERT INTO target_nodes (id, tenant_id, target_id, hostname, firewall_status, firewall_healthy)
				VALUES ($1, $2, $3, $1, 'healthy', true)`, nid, ids.PoolTenant, f.poolTargetID); err != nil {
				return err
			}
		}

		for ti := range numTenants {
			tid := ids.New(ids.Tenant)
			pid := ids.New(ids.Project)
			uid := ids.New(ids.User)
			f.tenants[ti] = tid
			f.projects[ti] = pid
			f.owners[ti] = uid
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name) VALUES ($1, $2, $3)`,
				uid, fmt.Sprintf("u%d@example.com", ti), fmt.Sprintf("User %d", ti)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id) VALUES ($1, $2, $3, 'pln_default')`,
				tid, fmt.Sprintf("Tenant %d", ti), fmt.Sprintf("tnt-%d-%s", ti, tid[len(tid)-6:])); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug, created_by) VALUES ($1, $2, 'default', 'default', $3)`,
				pid, tid, uid); err != nil {
				return err
			}
			for ii := range instsPerTenant {
				iid := ids.New(ids.Instance)
				if _, err := tx.Exec(ctx, `
					INSERT INTO agent_instances
						(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id,
						 instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
					VALUES ($1, $2, $3, $4, $5, 'running', 'running', $6, $7,
						 'standard-2c4g', 1000, 1073741824, 10737418240, $8, $9, 'standard', 'running')`,
					iid, tid, pid, uid, fmt.Sprintf("inst-%d", ii), f.poolTargetID, f.poolNodeID, f.runtimeID, imageRef); err != nil {
					return err
				}
				f.poolInstances = append(f.poolInstances, seededInst{id: iid, tenantID: tid, projectID: pid, ownerID: uid})
			}
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO execution_targets (id, tenant_id, name, type)
			VALUES ($1, $2, 'tenant-docker', 'docker')`, f.tenantTargetID, f.tenants[0]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO target_nodes (id, tenant_id, target_id, hostname, firewall_status, firewall_healthy)
			VALUES ($1, $2, $3, $1, 'healthy', true)`, f.tenantNodeID, f.tenants[0], f.tenantTargetID); err != nil {
			return err
		}
		for ii := range 5 {
			iid := ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id,
					 instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', $6, $7,
					 'standard-2c4g', 1000, 1073741824, 10737418240, $8, $9, 'standard', 'running')`,
				iid, f.tenants[0], f.projects[0], f.owners[0], fmt.Sprintf("tn-inst-%d", ii), f.tenantTargetID, f.tenantNodeID, f.runtimeID, imageRef); err != nil {
				return err
			}
			f.tenantInsts = append(f.tenantInsts, seededInst{id: iid, tenantID: f.tenants[0], projectID: f.projects[0], ownerID: f.owners[0]})
		}

		for ti := range min(5, numTenants) {
			iid := ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id,
					 instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', $6, $7,
					 'standard-2c4g', 1000, 1073741824, 10737418240, $8, $9, 'standard', 'running')`,
				iid, f.tenants[ti], f.projects[ti], f.owners[ti], "other-inst", f.poolTargetID, f.otherNodeID, f.runtimeID, imageRef); err != nil {
				return err
			}
			f.otherInstances = append(f.otherInstances, seededInst{id: iid, tenantID: f.tenants[ti], projectID: f.projects[ti], ownerID: f.owners[ti]})
		}

		for ti := range min(3, numTenants) {
			iid := ids.New(ids.Instance)
			if _, err := tx.Exec(ctx, `
				INSERT INTO agent_instances
					(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id,
					 instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
				VALUES ($1, $2, $3, $4, $5, 'running', 'running', NULL, NULL,
					 'standard-2c4g', 1000, 1073741824, 10737418240, $6, $7, 'standard', 'running')`,
				iid, f.tenants[ti], f.projects[ti], f.owners[ti], "tunnel-inst", f.runtimeID, imageRef); err != nil {
				return err
			}
			f.tunnelInsts = append(f.tunnelInsts, seededInst{id: iid, tenantID: f.tenants[ti], projectID: f.projects[ti], ownerID: f.owners[ti]})
		}

		for bi, nid := range []string{f.poolNodeID, f.poolNodeID, f.otherNodeID} {
			ti := bi % numTenants
			imgID := ids.New(ids.CustomImage)
			bldID := ids.New(ids.CustomImageBuild)
			if _, err := tx.Exec(ctx, `
				INSERT INTO custom_images (id, tenant_id, project_id, key, name, created_by)
				VALUES ($1, $2, $3, $4, $5, $6)`,
				imgID, f.tenants[ti], f.projects[ti], fmt.Sprintf("img-%d", bi), fmt.Sprintf("img-%d", bi), f.owners[ti]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO custom_image_revisions (custom_image_id, revision, tenant_id, project_id, spec, spec_hash, dockerfile, approval_status, created_by)
				VALUES ($1, 1, $2, $3, '{}'::jsonb, repeat('a', 64), 'FROM scratch', 'not_required', $4)`,
				imgID, f.tenants[ti], f.projects[ti], f.owners[ti]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO custom_image_builds
					(id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref,
					 platform, trigger, status, builder_target_id, builder_node_id, created_by)
				VALUES ($1, $2, $3, $4, 1, $5, $6, 'linux/amd64', 'manual', 'building', $7, $8, $9)`,
				bldID, f.tenants[ti], f.projects[ti], imgID, f.runtimeID, imageRef, f.poolTargetID, nid, f.owners[ti]); err != nil {
				return err
			}
			rec := seededInst{id: bldID, tenantID: f.tenants[ti], projectID: f.projects[ti], ownerID: f.owners[ti]}
			if nid == f.poolNodeID {
				f.poolBuilds = append(f.poolBuilds, rec)
			} else {
				f.otherBuilds = append(f.otherBuilds, rec)
			}
		}
		return nil
	}))
	return f
}

func TestNodeBatchBenchmarkLivePG18(t *testing.T) {
	st := openTracedPGStore(t)
	f := seedPoolNodeFixture(t, st, 100, 5)
	clk := clock.Real{}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, nil, discard)
	tunnelSvc := NewInstanceTunnelService(st, clk, InstallInfo{}, discard)
	ctx := t.Context()

	reconcileStatuses := make([]*tunnelv1.InstanceStatus, 0, len(f.poolInstances))
	for _, inst := range f.poolInstances {
		reconcileStatuses = append(reconcileStatuses, &tunnelv1.InstanceStatus{
			InstanceId: inst.id, State: "running", Detail: "",
		})
	}
	reconcileMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{Instances: reconcileStatuses},
	}}
	st.resetCounters()
	start := time.Now()
	require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, reconcileMsg))
	reconcileDur := time.Since(start)
	t.Logf("BENCH reconcile_pool_T100_I500_steady: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		reconcileDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	changedStatuses := make([]*tunnelv1.InstanceStatus, len(reconcileStatuses))
	for i, s := range reconcileStatuses {
		state := "running"
		if i%10 == 0 {
			state = "stopped"
		}
		changedStatuses[i] = &tunnelv1.InstanceStatus{InstanceId: s.InstanceId, State: state}
	}
	changedMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
		Reconcile: &tunnelv1.ReconcileReport{Instances: changedStatuses},
	}}
	st.resetCounters()
	start = time.Now()
	require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, changedMsg))
	reconcileChangedDur := time.Since(start)
	t.Logf("BENCH reconcile_pool_T100_I500_50changed: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		reconcileChangedDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	statusMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
		Status: &tunnelv1.InstanceStatus{InstanceId: f.poolInstances[0].id, State: "running"},
	}}
	st.resetCounters()
	start = time.Now()
	require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, statusMsg))
	statusDur := time.Since(start)
	t.Logf("BENCH status_pool_T100: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		statusDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	usageItems := make([]*tunnelv1.InstanceVolumeUsage, 0, maxUsagePerReport)
	for i := range maxUsagePerReport {
		inst := f.poolInstances[i%len(f.poolInstances)]
		usageItems = append(usageItems, &tunnelv1.InstanceVolumeUsage{
			TenantId: inst.tenantID, InstanceId: inst.id, Bytes: int64(1024 * (i + 1)),
		})
	}
	usageMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
		VolumeUsage: &tunnelv1.VolumeUsage{Instances: usageItems},
	}}
	st.resetCounters()
	start = time.Now()
	require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, usageMsg))
	usageDur := time.Since(start)
	t.Logf("BENCH volumeUsage_N2000: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		usageDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	nowUnix := time.Now().Unix()
	blockItems := make([]*tunnelv1.EgressBlock, 0, maxBlocksPerReport)
	for i := range maxBlocksPerReport - 2 {
		inst := f.poolInstances[i%len(f.poolInstances)]
		blockItems = append(blockItems, &tunnelv1.EgressBlock{
			TenantId: inst.tenantID, InstanceId: inst.id, Host: "blocked.example.com",
			Addr: "93.184.216.34", Port: 443, Reason: "domain_not_allowed", Count: 3,
			FirstAtUnix: nowUnix - 10, LastAtUnix: nowUnix,
		})
	}
	for _, bld := range f.poolBuilds {
		blockItems = append(blockItems, &tunnelv1.EgressBlock{
			TenantId: bld.tenantID, InstanceId: bld.id, Host: "registry.blocked.test",
			Addr: "198.51.100.1", Port: 443, Reason: "domain_not_allowed", Count: 1,
			FirstAtUnix: nowUnix - 5, LastAtUnix: nowUnix,
		})
	}
	blocksMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
		EgressBlocks: &tunnelv1.EgressBlocks{Blocks: blockItems},
	}}
	st.resetCounters()
	start = time.Now()
	require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, blocksMsg))
	blocksDur := time.Since(start)
	t.Logf("BENCH egressBlocks_N500: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		blocksDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	tunnelBlocks := make([]*tunnelv1.EgressBlock, 0, maxBlocksPerReport)
	for i := range maxBlocksPerReport {
		inst := f.tunnelInsts[i%len(f.tunnelInsts)]
		tunnelBlocks = append(tunnelBlocks, &tunnelv1.EgressBlock{
			TenantId: inst.tenantID, InstanceId: inst.id, Host: "tunnel-blocked.example.com",
			Addr: "93.184.216.34", Port: 443, Reason: "domain_not_allowed", Count: 2,
			FirstAtUnix: nowUnix - 10, LastAtUnix: nowUnix,
		})
	}
	tunnelBlocksMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
		EgressBlocks: &tunnelv1.EgressBlocks{Blocks: tunnelBlocks},
	}}
	st.resetCounters()
	start = time.Now()
	require.NoError(t, tunnelSvc.RecordEgressBlocks(ctx, tunnelBlocksMsg))
	tunnelBlocksDur := time.Since(start)
	t.Logf("BENCH tunnelEgressBlocks_N500: dur=%v txs=%d sql_queries=%d wire_ops=%d",
		tunnelBlocksDur, st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

	for _, rtt := range []time.Duration{1 * time.Millisecond, 5 * time.Millisecond} {
		st.tracer.rtt.Store(int64(rtt))

		st.resetCounters()
		start = time.Now()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, reconcileMsg))
		t.Logf("BENCH_RTT_%s reconcile_pool_T100_I500: dur=%v txs=%d sql_queries=%d wire_ops=%d",
			rtt, time.Since(start), st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

		st.resetCounters()
		start = time.Now()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, statusMsg))
		t.Logf("BENCH_RTT_%s status_pool_T100: dur=%v txs=%d sql_queries=%d wire_ops=%d",
			rtt, time.Since(start), st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

		st.resetCounters()
		start = time.Now()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, usageMsg))
		t.Logf("BENCH_RTT_%s volumeUsage_N2000: dur=%v txs=%d sql_queries=%d wire_ops=%d",
			rtt, time.Since(start), st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())

		st.resetCounters()
		start = time.Now()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, blocksMsg))
		t.Logf("BENCH_RTT_%s egressBlocks_N500: dur=%v txs=%d sql_queries=%d wire_ops=%d",
			rtt, time.Since(start), st.txs.Load(), st.tracer.sqlQueries.Load(), st.tracer.wireOps.Load())
	}
	st.tracer.rtt.Store(0)
}

func TestNodeBatchSecurityAndSemanticsIntegration(t *testing.T) {
	st := openTracedPGStore(t)
	f := seedPoolNodeFixture(t, st, 5, 2)
	clk := clock.Real{}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	queue, _, err := lifecycle.NewQueue(st.pool, lifecycle.NewController(lifecycle.Options{Logger: discard}), 0, discard)
	require.NoError(t, err)
	svc := NewNodeService(st, audit.NewRecorder(clk), clk, queue, nil, discard)
	tunnelSvc := NewInstanceTunnelService(st, clk, InstallInfo{}, discard)
	ctx := t.Context()

	t.Run("spoofed_and_mixed_volume_usage", func(t *testing.T) {
		validInst := f.poolInstances[0]
		otherNodeInst := f.otherInstances[0]
		wrongTenantInst := f.poolInstances[1]
		purgedInst := f.poolInstances[2]
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state='purged' WHERE id=$1`, purgedInst.id)
			return err
		}))

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{
				{TenantId: validInst.tenantID, InstanceId: validInst.id, Bytes: 4096},
				{TenantId: otherNodeInst.tenantID, InstanceId: otherNodeInst.id, Bytes: 9999},
				{TenantId: f.tenants[4], InstanceId: wrongTenantInst.id, Bytes: 8888},
				{TenantId: purgedInst.tenantID, InstanceId: purgedInst.id, Bytes: 7777},
				{TenantId: validInst.tenantID, InstanceId: ids.New(ids.Instance), Bytes: 6666},
				{TenantId: "bad-tenant", InstanceId: validInst.id, Bytes: 5555},
				{TenantId: validInst.tenantID, InstanceId: validInst.id, Bytes: -1},
				{TenantId: validInst.tenantID, InstanceId: validInst.id, Bytes: 0},
			}},
		}}
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, msg))

		var count int
		var sum float64
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(value), 0) FROM usage_events WHERE kind='storage'`).Scan(&count, &sum)
		}))
		require.Equal(t, 2, count)
		require.Equal(t, float64(4096), sum)

		require.NoError(t, svc.NodeMessage(ctx, f.tenantNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{
				{TenantId: validInst.tenantID, InstanceId: validInst.id, Bytes: 12345},
				{TenantId: f.tenantInsts[0].tenantID, InstanceId: f.tenantInsts[0].id, Bytes: 2048},
			}},
		}}))
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(value), 0) FROM usage_events WHERE kind='storage'`).Scan(&count, &sum)
		}))
		require.Equal(t, 3, count)
		require.Equal(t, float64(4096+2048), sum)
	})

	t.Run("spoofed_and_mixed_egress_blocks", func(t *testing.T) {
		nowUnix := time.Now().Unix()
		validInst := f.poolInstances[0]
		otherNodeInst := f.otherInstances[0]
		validBuild := f.poolBuilds[0]
		otherNodeBuild := f.otherBuilds[0]

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
				{
					TenantId: validInst.tenantID, InstanceId: validInst.id, Host: "ok.blocked",
					Addr: "1.2.3.4", Port: 70000, Reason: "domain_not_allowed", Count: 1 << 31,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix - 100,
				},
				{
					TenantId: validBuild.tenantID, InstanceId: validBuild.id, Host: "build.blocked",
					Addr: "5.6.7.8", Port: 443, Reason: "domain_not_allowed", Count: 2,
					FirstAtUnix: nowUnix - 10, LastAtUnix: nowUnix,
				},
				{TenantId: otherNodeInst.tenantID, InstanceId: otherNodeInst.id, Host: "spoof-node", Port: 443, Reason: "x", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
				{TenantId: otherNodeBuild.tenantID, InstanceId: otherNodeBuild.id, Host: "spoof-build", Port: 443, Reason: "x", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
				{TenantId: f.tenants[4], InstanceId: validInst.id, Host: "spoof-tenant", Port: 443, Reason: "x", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
				{TenantId: validInst.tenantID, InstanceId: ids.New(ids.Instance), Host: "unknown", Port: 443, Reason: "x", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
				{TenantId: "bad", InstanceId: validInst.id, Host: "bad-tid", Port: 443, Reason: "x", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
			}},
		}}
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, msg))

		type blockRow struct {
			instanceID string
			host       string
			port       int32
			count      int32
			first      time.Time
			last       time.Time
		}
		var rows []blockRow
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rs, err := tx.Query(ctx, `SELECT instance_id, host, port, count, first_seen_at, last_seen_at FROM egress_blocks ORDER BY host`)
			if err != nil {
				return err
			}
			defer rs.Close()
			for rs.Next() {
				var r blockRow
				if err := rs.Scan(&r.instanceID, &r.host, &r.port, &r.count, &r.first, &r.last); err != nil {
					return err
				}
				rows = append(rows, r)
			}
			return rs.Err()
		}))
		require.Len(t, rows, 2)
		require.Equal(t, validBuild.id, rows[0].instanceID)
		require.Equal(t, "build.blocked", rows[0].host)
		require.Equal(t, validInst.id, rows[1].instanceID)
		require.Equal(t, "ok.blocked", rows[1].host)
		require.Equal(t, int32(65535), rows[1].port)
		require.Equal(t, int32(1<<30), rows[1].count)
		require.True(t, rows[1].first.Equal(rows[1].last))

		require.NoError(t, tunnelSvc.RecordEgressBlocks(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
				{TenantId: f.tunnelInsts[0].tenantID, InstanceId: f.tunnelInsts[0].id, Host: "tun.ok", Port: 80, Reason: "r", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
				{TenantId: validInst.tenantID, InstanceId: validInst.id, Host: "tun.spoof", Port: 80, Reason: "r", Count: 1, FirstAtUnix: nowUnix, LastAtUnix: nowUnix},
			}},
		}}))
		var tunCount int
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM egress_blocks WHERE host LIKE 'tun.%'`).Scan(&tunCount)
		}))
		require.Equal(t, 1, tunCount)
	})

	t.Run("egress_blocks_nul_and_invalid_utf8_do_not_rollback_batch", func(t *testing.T) {
		nowUnix := time.Now().Unix()
		validInst := f.poolInstances[0]
		validBuild := f.poolBuilds[0]
		tunnelInst := f.tunnelInsts[0]

		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
				{
					TenantId: validInst.tenantID, InstanceId: validInst.id,
					Host: "s2.clean.inst", Addr: "203.0.113.10", Port: 443, Reason: "domain_not_allowed", Count: 1,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
				{
					TenantId: validInst.tenantID, InstanceId: validInst.id,
					Host: "s2.nul\x00.inst\xff", Addr: "203.0.\x00113.11\xfe", Port: 443, Reason: "bad\x00\xc3reason", Count: 2,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
				{
					TenantId: validBuild.tenantID, InstanceId: validBuild.id,
					Host: "s2.clean.build", Addr: "203.0.113.20", Port: 443, Reason: "domain_not_allowed", Count: 1,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
				{
					TenantId: validBuild.tenantID, InstanceId: validBuild.id,
					Host: "s2.nul\x00.build\xff", Addr: "203.0.\x00113.21", Port: 443, Reason: "bld\x00reason", Count: 2,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
			}},
		}}))

		require.NoError(t, tunnelSvc.RecordEgressBlocks(ctx, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
				{
					TenantId: tunnelInst.tenantID, InstanceId: tunnelInst.id,
					Host: "s2.clean.tun", Addr: "203.0.113.30", Port: 80, Reason: "domain_not_allowed", Count: 1,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
				{
					TenantId: tunnelInst.tenantID, InstanceId: tunnelInst.id,
					Host: "s2.nul\x00.tun\xff", Addr: "203.0.\x00113.31\xfe", Port: 80, Reason: "tun\x00\xc3reason", Count: 3,
					FirstAtUnix: nowUnix, LastAtUnix: nowUnix,
				},
			}},
		}}))

		type row struct {
			host   string
			addr   string
			reason string
		}
		var got []row
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rs, err := tx.Query(ctx, `SELECT host, addr, reason FROM egress_blocks WHERE host LIKE 's2.%' ORDER BY host`)
			if err != nil {
				return err
			}
			defer rs.Close()
			for rs.Next() {
				var r row
				if err := rs.Scan(&r.host, &r.addr, &r.reason); err != nil {
					return err
				}
				got = append(got, r)
			}
			return rs.Err()
		}))
		require.Equal(t, []row{
			{host: "s2.clean.build", addr: "203.0.113.20", reason: "domain_not_allowed"},
			{host: "s2.clean.inst", addr: "203.0.113.10", reason: "domain_not_allowed"},
			{host: "s2.clean.tun", addr: "203.0.113.30", reason: "domain_not_allowed"},
			{host: "s2.nul.build", addr: "203.0.113.21", reason: "bldreason"},
			{host: "s2.nul.inst", addr: "203.0.113.11", reason: "badreason"},
			{host: "s2.nul.tun", addr: "203.0.113.31", reason: "tunreason"},
		}, got)
	})

	t.Run("reconcile_isolation_duplicates_xmin_and_recovery", func(t *testing.T) {
		instStop := f.poolInstances[0]
		instMissing := f.poolInstances[1]
		instIdentity := f.poolInstances[4]
		otherInst := f.otherInstances[0]
		healthyInst := f.poolInstances[5]

		reported := make([]*tunnelv1.InstanceStatus, 0, len(f.poolInstances)+2)
		reported = append(reported, &tunnelv1.InstanceStatus{InstanceId: instStop.id, State: "running"})
		reported = append(reported, &tunnelv1.InstanceStatus{InstanceId: instStop.id, State: "stopped", Detail: "oom"})
		reported = append(reported, &tunnelv1.InstanceStatus{InstanceId: otherInst.id, State: "stopped", Detail: "spoof"})
		reported = append(reported, &tunnelv1.InstanceStatus{InstanceId: "not-a-valid-id", State: "stopped"})
		for _, inst := range f.poolInstances {
			if inst.id == instStop.id || inst.id == instMissing.id {
				continue
			}
			st := &tunnelv1.InstanceStatus{InstanceId: inst.id, State: "running"}
			if inst.id == instIdentity.id {
				st.Detail = "identity_missing"
			}
			reported = append(reported, st)
		}

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: reported},
		}}
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, msg))

		var otherActual string
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, otherInst.id).Scan(&otherActual)
		}))
		require.Equal(t, "running", otherActual)

		var stopState, stopDetail, missState, idDetail string
		var stopNotBefore, idNotBefore *time.Time
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT actual_state, actual_detail, node_recovery_not_before FROM agent_instances WHERE id=$1`, instStop.id).
				Scan(&stopState, &stopDetail, &stopNotBefore); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, instMissing.id).Scan(&missState); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT actual_detail, node_recovery_not_before FROM agent_instances WHERE id=$1`, instIdentity.id).
				Scan(&idDetail, &idNotBefore)
		}))
		require.Equal(t, "stopped", stopState)
		require.Equal(t, "oom", stopDetail)
		require.NotNil(t, stopNotBefore)
		require.Equal(t, "missing", missState)
		require.Equal(t, "identity_missing", idDetail)
		require.NotNil(t, idNotBefore)

		var xminBefore string
		var updatedBefore time.Time
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT xmin::text, updated_at FROM agent_instances WHERE id=$1`, healthyInst.id).Scan(&xminBefore, &updatedBefore)
		}))
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, msg))
		var xminAfter string
		var updatedAfter time.Time
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT xmin::text, updated_at FROM agent_instances WHERE id=$1`, healthyInst.id).Scan(&xminAfter, &updatedAfter)
		}))
		require.Equal(t, xminBefore, xminAfter)
		require.True(t, updatedBefore.Equal(updatedAfter))

		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET node_recovery_not_before = now() - interval '1 second' WHERE id IN ($1, $2)`,
				instStop.id, instIdentity.id)
			return err
		}))
		st.resetCounters()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, msg))
		require.Equal(t, int64(3), st.txs.Load())

		var restartOps, identityOps int
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id=$1 AND type='restart'`, instStop.id).Scan(&restartOps); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id=$1 AND type='start'`, instIdentity.id).Scan(&identityOps)
		}))
		require.Equal(t, 1, restartOps)
		require.Equal(t, 1, identityOps)

		instFire := f.poolInstances[6]
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE target_nodes SET firewall_status='unhealthy', firewall_healthy=false WHERE id=$1`, f.poolNodeID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state='stopped', node_recovery_not_before=now()-interval '1 second' WHERE id=$1`, instFire.id)
			return err
		}))
		st.resetCounters()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{{InstanceId: instFire.id, State: "stopped"}}},
		}}))
		require.Equal(t, int64(1), st.txs.Load())
		var fireOps int
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id=$1`, instFire.id).Scan(&fireOps)
		}))
		require.Equal(t, 0, fireOps)

		st.resetCounters()
		require.NoError(t, svc.NodeMessage(ctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: otherInst.id, State: "stopped", Detail: "spoof-status"},
		}}))
		require.Equal(t, int64(1), st.tracer.sqlQueries.Load())
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, otherInst.id).Scan(&otherActual)
		}))
		require.Equal(t, "running", otherActual)

		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET actual_state='running' WHERE id=$1`, f.poolInstances[0].id)
			return err
		}))
		tnStop := f.tenantInsts[0]
		tnMiss := f.tenantInsts[1]
		tnReport := []*tunnelv1.InstanceStatus{
			{InstanceId: tnStop.id, State: "stopped"},
			{InstanceId: f.poolInstances[0].id, State: "stopped", Detail: "spoof-from-tenant-node"},
		}
		for _, inst := range f.tenantInsts[2:] {
			tnReport = append(tnReport, &tunnelv1.InstanceStatus{InstanceId: inst.id, State: "running"})
		}
		tnMsg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: tnReport},
		}}
		st.resetCounters()
		require.NoError(t, svc.NodeMessage(ctx, f.tenantNodeID, tnMsg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(4), st.tracer.sqlQueries.Load())

		var tnStopActual, tnMissActual, poolZeroActual string
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, tnStop.id).Scan(&tnStopActual); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, tnMiss.id).Scan(&tnMissActual); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT actual_state FROM agent_instances WHERE id=$1`, f.poolInstances[0].id).Scan(&poolZeroActual)
		}))
		require.Equal(t, "stopped", tnStopActual)
		require.Equal(t, "missing", tnMissActual)
		require.Equal(t, "running", poolZeroActual)

		removedNodeID := ids.New(ids.Node)
		require.ErrorIs(t, svc.NodeMessage(ctx, removedNodeID, msg), tunnel.ErrNodeRemoved)
		require.ErrorIs(t, svc.NodeMessage(ctx, removedNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: healthyInst.id, State: "stopped"},
		}}), tunnel.ErrNodeRemoved)
	})

	t.Run("reconcile_clock_advance_across_not_before_triggers_recovery_same_tick", func(t *testing.T) {
		t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
		fakeClk := clocktest.New(t0)
		fakeSvc := NewNodeService(st, audit.NewRecorder(fakeClk), fakeClk, queue, nil, discard)

		poolInst := f.poolInstances[7]
		tenantInst := f.tenantInsts[2]
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE target_nodes SET firewall_status='healthy', firewall_healthy=true WHERE id IN ($1, $2)`,
				f.poolNodeID, f.tenantNodeID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				UPDATE agent_instances
				SET actual_state = 'stopped', node_recovery_not_before = $1
				WHERE id IN ($2, $3)`, t0, poolInst.id, tenantInst.id)
			return err
		}))

		require.NoError(t, fakeSvc.NodeMessage(ctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{
				{InstanceId: poolInst.id, State: "stopped", Detail: "oom\x00\xff"},
			}},
		}}))

		fakeClk = clocktest.New(t0)
		fakeSvc = NewNodeService(st, audit.NewRecorder(fakeClk), fakeClk, queue, nil, discard)

		require.NoError(t, fakeSvc.NodeMessage(ctx, f.tenantNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{
				{InstanceId: tenantInst.id, State: "stopped", Detail: "oom\x00\xff"},
			}},
		}}))

		var poolOps, tenantOps int
		var poolDetail, tenantDetail string
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id=$1 AND type='restart'`, poolInst.id).Scan(&poolOps); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id=$1 AND type='restart'`, tenantInst.id).Scan(&tenantOps); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT actual_detail FROM agent_instances WHERE id=$1`, poolInst.id).Scan(&poolDetail); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT actual_detail FROM agent_instances WHERE id=$1`, tenantInst.id).Scan(&tenantDetail)
		}))
		require.Equal(t, 1, poolOps)
		require.Equal(t, 1, tenantOps)
		require.Equal(t, "oom", poolDetail)
		require.Equal(t, "oom", tenantDetail)
	})

	t.Run("mid_stream_context_cancellation_no_corruption_or_leak", func(t *testing.T) {
		baseGoroutines := runtime.NumGoroutine()
		cctx, cancel := context.WithCancel(ctx)
		cancel()

		err := svc.NodeMessage(cctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{
				{TenantId: f.poolInstances[0].tenantID, InstanceId: f.poolInstances[0].id, Bytes: 111},
			}},
		}})
		require.Error(t, err)
		err = svc.NodeMessage(cctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_EgressBlocks{
			EgressBlocks: &tunnelv1.EgressBlocks{Blocks: []*tunnelv1.EgressBlock{
				{TenantId: f.poolInstances[0].tenantID, InstanceId: f.poolInstances[0].id, Host: "cancel.test", Port: 443, Reason: "r", Count: 1},
			}},
		}})
		require.Error(t, err)
		err = svc.NodeMessage(cctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{
			Reconcile: &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{{InstanceId: f.poolInstances[0].id, State: "running"}}},
		}})
		require.Error(t, err)
		err = svc.NodeMessage(cctx, f.poolNodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: f.poolInstances[0].id, State: "running"},
		}})
		require.Error(t, err)

		var leaked int
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM egress_blocks WHERE host='cancel.test'`).Scan(&leaked)
		}))
		require.Equal(t, 0, leaked)
		time.Sleep(50 * time.Millisecond)
		require.LessOrEqual(t, runtime.NumGoroutine(), baseGoroutines+4)
	})
}
