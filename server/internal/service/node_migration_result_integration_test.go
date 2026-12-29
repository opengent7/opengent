//go:build integration

package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestNodeMigrationK8sReleaseReceiptIdentityProofPG(t *testing.T) {
	ctx := t.Context()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 8, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)

	tenantID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	dstTgtID := ids.New(ids.Target)
	nodeID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	migID := ids.New(ids.TargetMigration)
	leaseID := ids.New(ids.NodeMigrationLease)
	stopAttemptID := opID + ".release.1"

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id, default_locale, default_timezone, status)
			VALUES ($1, $2, 'k8s-rel', 'pln_default', 'en-US', 'UTC', 'active')`, tenantID, "k8srel-"+tenantID[len(tenantID)-6:]); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: userID + "@example.com", Name: "owner"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'p1')`, projID, tenantID, "p1-"+projID[len(projID)-6:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-k8srel', 'example.com/rt@sha256:' || repeat('e', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility) VALUES ($1, $2, 'k8s-src', 'kubernetes', 'tenant'), ($3, $2, 'docker-dst', 'docker', 'tenant')`,
			srcTgtID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'k8s-node')`,
			nodeID, tenantID, srcTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, target_id, node_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image)
			VALUES ($1, $2, $3, $4, 'inst-k8s', 'rebuilding', 'running', $5, $6, $7, 'small', 2000, 4000000000, 10000000000, 'example.com/rt:k8s')`,
			instID, tenantID, projID, userID, rtID, srcTgtID, nodeID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'migration', 'user', $5)`,
			opID, tenantID, projID, instID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations (
			id, tenant_id, original_project_id, project_id, instance_id, operation_id,
			source_target_id, source_node_id, source_generation, source_prior_state,
			destination_target_id, destination_generation, activation_mode, rpo_mode, phase
		) VALUES ($1, $2, $3, $3, $4, $5, $6, $7, 1, 'running', $8, 2, 'online', 'fresh_capture', 'rollback_source')`,
			migID, tenantID, projID, instID, opID, srcTgtID, nodeID, dstTgtID); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID:                leaseID,
			TenantID:          tenantID,
			OriginalProjectID: projID,
			ProjectID:         pgtype.Text{String: projID, Valid: true},
			InstanceID:        instID,
			MigrationID:       migID,
			TargetID:          srcTgtID,
			NodeID:            nodeID,
			Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
			State:             "stopping_reconcile",
			FenceSeq:          3,
			ComputeReleased:   false,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET expected_source_cr_uid = 'cr-uid-live-1', stop_attempt_id = $3 WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseID, stopAttemptID)
		return err
	}))

	nodeSvc := &NodeService{store: st, clock: clock.Real{}}

	readLease := func() (state string, computeReleased, finished bool) {
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state, compute_released, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
				tenantID, leaseID).Scan(&state, &computeReleased, &finished)
		}))
		return state, computeReleased, finished
	}

	require.NoError(t, nodeSvc.migrationResult(ctx, nodeID, &tunnelv1.OperationResult{
		OperationId:        stopAttemptID,
		Ok:                 true,
		MigrationId:        migID,
		MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:  3,
		SealedCrUid:        "",
	}))
	state, released, finished := readLease()
	require.Equal(t, "stopping_reconcile", state)
	require.False(t, released)
	require.False(t, finished)

	require.NoError(t, nodeSvc.migrationResult(ctx, nodeID, &tunnelv1.OperationResult{
		OperationId:        stopAttemptID,
		Ok:                 true,
		MigrationId:        migID,
		MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:  3,
		SealedCrUid:        "cr-uid-live-1",
	}))
	state, released, finished = readLease()
	require.Equal(t, "seal_released_terminal", state)
	require.True(t, released)
	require.True(t, finished)

	leaseID2 := ids.New(ids.NodeMigrationLease)
	stopAttemptID2 := opID + ".release.2"
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID:                leaseID2,
			TenantID:          tenantID,
			OriginalProjectID: projID,
			ProjectID:         pgtype.Text{String: projID, Valid: true},
			InstanceID:        instID,
			MigrationID:       migID,
			TargetID:          srcTgtID,
			NodeID:            nodeID,
			Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
			State:             "stopping_reconcile",
			FenceSeq:          4,
			ComputeReleased:   false,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET expected_source_cr_uid = 'cr-uid-live-1', stop_attempt_id = $3 WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseID2, stopAttemptID2)
		return err
	}))
	require.NoError(t, nodeSvc.migrationResult(ctx, nodeID, &tunnelv1.OperationResult{
		OperationId:        stopAttemptID2,
		Ok:                 true,
		MigrationId:        migID,
		MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
		MigrationFenceSeq:  4,
		SealedCrUid:        "cr-uid-tampered",
	}))
	var state2 string
	var finished2 bool
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseID2).Scan(&state2, &finished2)
	}))
	require.Equal(t, "quarantined_post_cutover_modified", state2)
	require.False(t, finished2)
}

type fakeE2EDockerProvider struct {
	mu      sync.Mutex
	present map[string]bool
	deleted []string
}

func (f *fakeE2EDockerProvider) Ensure(context.Context, docker.Spec) error { return nil }
func (f *fakeE2EDockerProvider) Stop(context.Context, string, time.Duration) error {
	return nil
}

func (f *fakeE2EDockerProvider) Delete(_ context.Context, id string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	delete(f.present, id)
	return nil
}

func (f *fakeE2EDockerProvider) VerifyStorageAbsent(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.present[id], nil
}

func (f *fakeE2EDockerProvider) Status(_ context.Context, id string) (docker.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.present[id] {
		return docker.Status{InstanceID: id, State: docker.StateRunning}, nil
	}
	return docker.Status{InstanceID: id, State: docker.StateMissing}, nil
}
func (f *fakeE2EDockerProvider) List(context.Context) ([]docker.Status, error) { return nil, nil }
func (f *fakeE2EDockerProvider) Dial(context.Context, string, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeE2EDockerProvider) Info(context.Context) (docker.Capacity, error) {
	return docker.Capacity{}, nil
}

func (f *fakeE2EDockerProvider) RunningUsage(context.Context) (int64, int64, int, error) {
	return 0, 0, 0, nil
}

func (f *fakeE2EDockerProvider) ExternalUsage(context.Context) (int64, int64, error) {
	return 0, 0, nil
}

type nodeServiceBridgeSender struct {
	nodeID  string
	nodeSvc *NodeService
	dropAck atomic.Bool
}

func (s *nodeServiceBridgeSender) Send(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	if s.dropAck.Load() && msg.GetSyncMigrationLeaseResult() != nil {
		return nil
	}
	return s.nodeSvc.NodeMessage(ctx, s.nodeID, msg)
}

type agentControlTunnel struct {
	agent *nodeagent.Agent
}

func (t *agentControlTunnel) Send(ctx context.Context, _ string, msg *tunnelv1.ControlMessage) error {
	t.agent.HandleControl(ctx, msg)
	return nil
}

func (t *agentControlTunnel) OpenStream(context.Context, string, string, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}

func TestNodeMigrationRealAgentToNodeServiceEndToEndPG(t *testing.T) {
	ctx := t.Context()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 8, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)

	tenantID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	dstTgtID := ids.New(ids.Target)
	nodeID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	migID := ids.New(ids.TargetMigration)
	leaseNever := ids.New(ids.NodeMigrationLease)
	leaseDisp := ids.New(ids.NodeMigrationLease)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id, default_locale, default_timezone, status)
			VALUES ($1, $2, 'e2e-nod', 'pln_default', 'en-US', 'UTC', 'active')`, tenantID, "e2enod-"+tenantID[len(tenantID)-6:]); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: userID + "@example.com", Name: "owner"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'p1')`, projID, tenantID, "p1-"+projID[len(projID)-6:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-e2enod', 'example.com/rt@sha256:' || repeat('f', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility)
			VALUES ($1, $2, 'src', 'docker', 'tenant'), ($3, $2, 'dst', 'docker', 'tenant')`,
			srcTgtID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'dst-docker-node')`,
			nodeID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image)
			VALUES ($1, $2, $3, $4, 'inst-e2e', 'rebuilding', 'running', $5, $6, 'small', 2000, 4000000000, 10000000000, 'example.com/rt:e2e')`,
			instID, tenantID, projID, userID, rtID, srcTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'migration', 'user', $5)`,
			opID, tenantID, projID, instID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations (
			id, tenant_id, original_project_id, project_id, instance_id, operation_id,
			source_target_id, source_generation, source_prior_state,
			destination_target_id, destination_node_id, destination_generation, activation_mode, rpo_mode, phase
		) VALUES ($1, $2, $3, $3, $4, $5, $6, 1, 'stopped', $7, $8, 2, 'online', 'explicit_snapshot', 'rollback_source')`,
			migID, tenantID, projID, instID, opID, srcTgtID, dstTgtID, nodeID); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID: leaseNever, TenantID: tenantID, OriginalProjectID: projID,
			ProjectID: pgtype.Text{String: projID, Valid: true}, InstanceID: instID,
			MigrationID: migID, TargetID: dstTgtID, NodeID: nodeID,
			Role: "CANDIDATE_RESTORE_ONLY", State: "provisioning", FenceSeq: 1, ComputeReleased: false,
		}); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID: leaseDisp, TenantID: tenantID, OriginalProjectID: projID,
			ProjectID: pgtype.Text{String: projID, Valid: true}, InstanceID: instID,
			MigrationID: migID, TargetID: dstTgtID, NodeID: nodeID,
			Role: "CANDIDATE_RESTORE_ONLY", State: "active_restore", FenceSeq: 1, ComputeReleased: false,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET ensure_dispatched_at = now(), ensure_run_op_id = 'op_ens.1' WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseDisp)
		return err
	}))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	nodeSvc := &NodeService{store: st, clock: clock.Real{}}
	bridge := &nodeServiceBridgeSender{nodeID: nodeID, nodeSvc: nodeSvc}
	prov := &fakeE2EDockerProvider{present: map[string]bool{instID: true}}
	agent := nodeagent.New(prov, "", logger)
	stateDir := t.TempDir()
	agent.SetStateDir(stateDir)
	agent.SetSender(bridge)

	ctrlTunnel := &agentControlTunnel{agent: agent}
	ctrl := lifecycle.NewController(lifecycle.Options{
		Logger: logger,
		Store:  st,
		Nodes:  ctrlTunnel,
		Audit:  audit.NewRecorder(clock.Real{}),
	})
	nc := lifecycle.NewTunnelMigrationNodeControl(ctrl)
	drv := lifecycle.NewDefaultMigrationDriver(ctrl, nil, nc)

	var mig sqlc.InstanceTargetMigration
	var lNever, lDisp sqlc.NodeMigrationLease
	require.NoError(t, st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: tenantID, ID: migID})
		if qerr != nil {
			return qerr
		}
		lNever, qerr = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{TenantID: tenantID, ID: leaseNever})
		if qerr != nil {
			return qerr
		}
		lDisp, qerr = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{TenantID: tenantID, ID: leaseDisp})
		return qerr
	}))

	badDir := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(badDir, []byte("x"), 0o600))
	badAgent := nodeagent.New(prov, "", logger)
	badAgent.SetStateDir(badDir)
	badAgent.SetSender(bridge)
	ctrlTunnel.agent = badAgent
	err = nc.CleanupNodeCandidate(ctx, nodeID, mig, lNever)
	require.Error(t, err)
	require.Contains(t, err.Error(), "rejected migration lease sync")
	var neverState string
	var neverFin bool
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state, (finished_at IS NOT NULL) FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseNever).Scan(&neverState, &neverFin)
	}))
	require.Equal(t, "provisioning", neverState)
	require.False(t, neverFin)

	ctrlTunnel.agent = agent
	bridge.dropAck.Store(true)
	shortCtx, cancelShort := context.WithTimeout(ctx, 180*time.Millisecond)
	defer cancelShort()
	err = nc.CleanupNodeCandidate(shortCtx, nodeID, mig, lNever)
	require.Error(t, err)
	bridge.dropAck.Store(false)

	require.NoError(t, nc.CleanupNodeCandidate(ctx, nodeID, mig, lNever))
	var neverDrained bool
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state, (finished_at IS NOT NULL), provision_barrier_drained FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseNever).Scan(&neverState, &neverFin, &neverDrained)
	}))
	require.Equal(t, "aborted_terminal", neverState)
	require.True(t, neverFin)
	require.True(t, neverDrained)

	require.NoError(t, nc.CleanupNodeCandidate(ctx, nodeID, mig, lDisp))
	var dispState string
	var dispFin, dispDrained bool
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state, (finished_at IS NOT NULL), provision_barrier_drained FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseDisp).Scan(&dispState, &dispFin, &dispDrained)
	}))
	require.Equal(t, "deleted_verified", dispState)
	require.True(t, dispFin)
	require.True(t, dispDrained)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET provision_barrier_drained = false, resolution_note = '' WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseDisp)
		return err
	}))
	require.NoError(t, drv.CleanupCandidate(ctx, mig))
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT provision_barrier_drained FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`,
			tenantID, leaseDisp).Scan(&dispDrained)
	}))
	require.True(t, dispDrained)
}

func TestNodeMigrationSyncLeaseRequestIDPinningAndOutOfOrderPG(t *testing.T) {
	for _, bad := range []string{
		"",
		"sync|nml_1|0|true|n1",
		"sync|nml_1|-1|true|n1",
		"sync|nml_1|01|true|n1",
		"sync|nml_1|999999999999999999999|true|n1",
		"sync|nml_1|2|maybe|n1",
		"bad|nml_1|2|true|n1",
		"sync||2|true|n1",
		"sync|nml_1|2|true|",
	} {
		_, _, _, ok := parseSyncMigrationLeaseRequestID(bad)
		require.False(t, ok, "expected invalid reqID %q to fail", bad)
	}
	lid, fence, rev, ok := parseSyncMigrationLeaseRequestID("sync|nml_1|42|true|op1")
	require.True(t, ok)
	require.Equal(t, "nml_1", lid)
	require.Equal(t, int64(42), fence)
	require.True(t, rev)

	ctx := t.Context()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 8, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)

	tenantID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	dstTgtID := ids.New(ids.Target)
	nodeID := ids.New(ids.Node)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	migID := ids.New(ids.TargetMigration)
	leaseID := ids.New(ids.NodeMigrationLease)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id, default_locale, default_timezone, status)
			VALUES ($1, $2, 'pin-nod', 'pln_default', 'en-US', 'UTC', 'active')`, tenantID, "pinnod-"+tenantID[len(tenantID)-6:]); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: userID + "@example.com", Name: "owner"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'p1')`, projID, tenantID, "p1-"+projID[len(projID)-6:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-pin', 'example.com/rt@sha256:' || repeat('d', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility)
			VALUES ($1, $2, 'src', 'docker', 'tenant'), ($3, $2, 'dst', 'docker', 'tenant')`,
			srcTgtID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'pin-node')`,
			nodeID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image)
			VALUES ($1, $2, $3, $4, 'inst-pin', 'rebuilding', 'running', $5, $6, 'small', 2000, 4000000000, 10000000000, 'example.com/rt:pin')`,
			instID, tenantID, projID, userID, rtID, srcTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'migration', 'user', $5)`,
			opID, tenantID, projID, instID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO instance_target_migrations (
			id, tenant_id, original_project_id, project_id, instance_id, operation_id,
			source_target_id, source_generation, source_prior_state,
			destination_target_id, destination_node_id, destination_generation, activation_mode, rpo_mode, phase
		) VALUES ($1, $2, $3, $3, $4, $5, $6, 1, 'stopped', $7, $8, 2, 'online', 'explicit_snapshot', 'rollback_source')`,
			migID, tenantID, projID, instID, opID, srcTgtID, dstTgtID, nodeID); err != nil {
			return err
		}
		_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID: leaseID, TenantID: tenantID, OriginalProjectID: projID,
			ProjectID: pgtype.Text{String: projID, Valid: true}, InstanceID: instID,
			MigrationID: migID, TargetID: dstTgtID, NodeID: nodeID,
			Role: "CANDIDATE_RESTORE_ONLY", State: "provisioning", FenceSeq: 3, ComputeReleased: false,
		})
		return err
	}))

	nodeSvc := &NodeService{store: st, clock: clock.Real{}}
	readNote := func() (note string, drained bool) {
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT resolution_note, provision_barrier_drained FROM node_migration_leases WHERE id = $1`, leaseID).Scan(&note, &drained)
		}))
		return note, drained
	}
	setPending := func(reqID string) {
		require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET resolution_note = $2 WHERE id = $1`, leaseID, "sync_pending:"+reqID)
			return err
		}))
	}

	reqA := "sync|" + leaseID + "|3|true|reqA"
	reqB := "sync|" + leaseID + "|3|false|reqB"
	setPending(reqB)

	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqA, Ok: false, ErrorCode: "WAL_ERR", Message: "late failure",
	}))
	note, drained := readNote()
	require.Equal(t, "sync_pending:"+reqB, note)
	require.False(t, drained)

	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqA, Ok: true,
	}))
	note, drained = readNote()
	require.Equal(t, "sync_pending:"+reqB, note)
	require.False(t, drained)

	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqB, Ok: true,
	}))
	note, drained = readNote()
	require.Equal(t, "sync_ack:"+reqB, note)
	require.False(t, drained)

	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqB, Ok: false, ErrorCode: "DUP_ERR",
	}))
	note, drained = readNote()
	require.Equal(t, "sync_ack:"+reqB, note)
	require.False(t, drained)

	reqC := "sync|" + leaseID + "|3|true|reqC"
	setPending(reqC)
	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqC, Ok: true,
	}))
	note, drained = readNote()
	require.Equal(t, "sync_ack:"+reqC, note)
	require.True(t, drained)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET state = 'quarantined_resolved_terminal', resolution_note = 'admin-resolved', provision_barrier_drained = false WHERE id = $1`, leaseID)
		return err
	}))
	reqD := "sync|" + leaseID + "|3|true|reqD"
	require.NoError(t, nodeSvc.syncMigrationLeaseResult(ctx, nodeID, &tunnelv1.SyncMigrationLeaseResult{
		RequestId: reqD, Ok: true,
	}))
	note, drained = readNote()
	require.Equal(t, "admin-resolved", note)
	require.False(t, drained)
}
