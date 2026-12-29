//go:build integration

package service

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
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
