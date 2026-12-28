//go:build integration

package store

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestMultiCloudPhase1AMigrationInvariants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, _ := startPostgres(t)
	tenant, tenantB, user := seed(t, s)
	project := ids.New(ids.Project)

	require.NoError(t, s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var fkCount int
		err := tx.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_constraint c
			JOIN pg_class t ON t.oid = c.conrelid
			WHERE t.relname = 'instance_placement_transitions' AND c.contype = 'f'`).Scan(&fkCount)
		require.NoError(t, err)
		require.Equal(t, 0, fkCount, "instance_placement_transitions must have zero foreign keys")

		expectedTriggers := []string{
			"trg_agent_instances_clean_snapshot_guard",
			"trg_agent_instances_monotonic_data_generation",
			"trg_instance_tunnel_renewals_issued_at",
			"trg_operations_record_sandbox_dispatch",
			"trg_snapshots_block_delete_while_cleanup_pending",
			"trg_snapshots_presign_state_guard",
			"trg_verify_p6_target_owner_scope",
		}
		for _, trig := range expectedTriggers {
			var exists bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal)`, trig).Scan(&exists)
			require.NoError(t, err)
			require.True(t, exists, "expected trigger %s to exist", trig)
		}
		return nil
	}))

	var (
		rtID       = ids.New(ids.RuntimeVersion)
		sbTargetID = ids.New(ids.Target)
		ndTargetID = ids.New(ids.Target)
		nodeID     = ids.New(ids.Node)
		instID     = ids.New(ids.Instance)
		nodeInstID = ids.New(ids.Instance)
		opID       = ids.New(ids.Operation)
		snapID     = ids.New(ids.Snapshot)
	)
	require.NoError(t, s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version) VALUES ($1, '0.1.0-test', 'example.com/rt@sha256:' || repeat('a', 64), '0.1.0')`, rtID)
		return err
	}))
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'p1', 'Project 1')`, project, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'sb-tgt', 'sandbox'), ($3, $2, 'nd-tgt', 'docker')`,
			sbTargetID, tenant, ndTargetID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, region, data_processor, max_concurrency)
			VALUES ($1, $2, 'opensandbox', 'self-hosted', 'https://sb.example', 'us', 'self', 4)`, sbTargetID, tenant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname, agent_version, arch, firewall_status, firewall_healthy)
			VALUES ($1, $2, $3, 'node-1', '0.1.0', 'amd64', 'healthy', true)`, nodeID, tenant, ndTargetID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, 'sb-inst', 'stopped', 'stopped', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:test')`,
			instID, tenant, project, user, sbTargetID, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, 'nd-inst', 'running', 'running', $5, $6, 'small', 2000, 4000000000, 10000000000, $7, 'example.com/rt:test')`,
			nodeInstID, tenant, project, user, ndTargetID, nodeID, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'schedule', 'user', $5)`, opID, tenant, project, instID, user); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, object_key)
			VALUES ($1, $2, $3, $4, $5, 'manual', 'uploading', 'snapshots/test/s1')`, snapID, tenant, project, instID, user)
		return err
	}))

	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE operations SET phase = 'ensure', ensure_dispatched = true WHERE tenant_id = $1 AND id = $2`, tenant, opID)
		require.NoError(t, err)
		trps, err := q.LockInstancePlacementTransitionsForInstance(ctx, sqlc.LockInstancePlacementTransitionsForInstanceParams{
			TenantID: tenant, InstanceID: instID,
		})
		require.NoError(t, err)
		require.Len(t, trps, 1)
		require.Equal(t, int64(1), trps[0].DispatchRevision)
		require.Equal(t, "captured_with_snapshot", trps[0].DestinationEvidenceState)
		require.Equal(t, opID, trps[0].FirstOperationID)
		return nil
	}))

	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		n, err := q.FailSnapshotCAS(ctx, sqlc.FailSnapshotCASParams{TenantID: tenant, ID: snapID, Error: "boom"})
		require.NoError(t, err)
		require.Equal(t, int64(1), n)

		_, err = tx.Exec(ctx, `SAVEPOINT del_guard`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `DELETE FROM snapshots WHERE tenant_id = $1 AND id = $2`, tenant, snapID)
		require.Error(t, err)
		require.ErrorContains(t, err, "SNAPSHOT_CLEANUP_PENDING")
		_, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT del_guard`)
		require.NoError(t, err)

		quiesced, err := q.MarkSnapshotObjectCleanupQuiesced(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedParams{TenantID: tenant, ID: snapID})
		require.NoError(t, err)
		require.Equal(t, int64(1), quiesced)
		deleted, err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: tenant, ID: snapID})
		require.NoError(t, err)
		require.Equal(t, int64(1), deleted)
		return nil
	}))

	require.NoError(t, s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances
			SET dirty_since_verified_snapshot = false,
			    verified_clean_snapshot_id = 'snp_clean1',
			    verified_clean_data_generation = 0,
			    verified_clean_at = now(),
			    verified_clean_boot_marker = 'v1:c1:1:100'
			WHERE tenant_id = $1 AND id = $2`, tenant, instID)
		require.NoError(t, err)
		var dirty bool
		require.NoError(t, tx.QueryRow(ctx, `SELECT dirty_since_verified_snapshot FROM agent_instances WHERE id = $1`, instID).Scan(&dirty))
		require.True(t, dirty, "clean proof must be auto-dirtied while multi_cloud_v1_rollout != enabled")

		_, err = tx.Exec(ctx, `UPDATE platform_settings SET multi_cloud_v1_rollout = 'enabled' WHERE id = 'default'`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE agent_instances
			SET dirty_since_verified_snapshot = false,
			    verified_clean_snapshot_id = 'snp_clean1',
			    verified_clean_data_generation = 0,
			    verified_clean_at = now(),
			    verified_clean_boot_marker = 'v1:c1:1:100'
			WHERE tenant_id = $1 AND id = $2`, tenant, instID)
		require.NoError(t, err)
		require.NoError(t, tx.QueryRow(ctx, `SELECT dirty_since_verified_snapshot FROM agent_instances WHERE id = $1`, instID).Scan(&dirty))
		require.False(t, dirty)

		_, err = tx.Exec(ctx, `UPDATE agent_instances SET desired_state = 'running' WHERE tenant_id = $1 AND id = $2`, tenant, instID)
		require.NoError(t, err)
		require.NoError(t, tx.QueryRow(ctx, `SELECT dirty_since_verified_snapshot FROM agent_instances WHERE id = $1`, instID).Scan(&dirty))
		require.True(t, dirty, "desired_state='running' must auto-dirty clean proof")
		return nil
	}))

	require.NoError(t, s.WithScopeTx(ctx, Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		err := q.SaveInstanceTunnelRenewal(ctx, sqlc.SaveInstanceTunnelRenewalParams{
			TenantID:       tenant,
			InstanceID:     instID,
			PreviousSerial: "01",
			IssuedSerial:   "02",
			CertificateDer: []byte{1, 2, 3},
			RecoverUntil:   pgtype.Timestamptz{Time: time.Now().Add(60 * time.Second), Valid: true},
		})
		require.NoError(t, err)
		row, err := q.GetInstanceTunnelRenewal(ctx, sqlc.GetInstanceTunnelRenewalParams{
			TenantID: tenant, InstanceID: instID, PreviousSerial: "01", IssuedSerial: "02",
		})
		require.NoError(t, err)
		require.True(t, row.IssuedAt.Valid)
		return nil
	}))

	plmID := ids.New(ids.Placement)
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID:                     plmID,
			TenantID:               tenant,
			OriginalProjectID:      project,
			ProjectID:              pgtype.Text{String: project, Valid: true},
			InstanceID:             instID,
			TargetID:               sbTargetID,
			Role:                   "retired_byoc_pending_confirm",
			CleanupState:           "pending_confirm",
			CreateOutcomeState:     "created_verified",
			DataClass:              "durable",
			DataGeneration:         1,
			ProviderHandle:         "h1",
			DestinationFingerprint: "fp1",
			QuotaOwner:             true,
			ReservedCompute:        true,
			ReservedInstances:      1,
			FenceSeq:               1,
		})
		require.NoError(t, err)

		_, err = tx.Exec(ctx, `SAVEPOINT p6_forge`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE sandbox_instance_placements
			SET p6_auth_category = 'admin_explicit_destroy',
			    p6_authorized_by = 'usr_super',
			    p6_authorized_actor_role = 'platform_admin',
			    p6_authorized_actor_tenant_id = '',
			    p6_target_owner_tenant_id = $1,
			    p6_target_ownership_scope = 'platform_owned',
			    p6_audit_event_id = 'aud_1'
			WHERE tenant_id = $2 AND id = $3`, ids.PoolTenant, tenant, plmID)
		require.Error(t, err)
		_, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT p6_forge`)
		require.NoError(t, err)

		_, err = tx.Exec(ctx, `UPDATE sandbox_instance_placements
			SET p6_auth_category = 'admin_explicit_destroy',
			    p6_authorized_by = $1,
			    p6_authorized_actor_role = 'tenant_admin',
			    p6_authorized_actor_tenant_id = $2,
			    p6_target_owner_tenant_id = $2,
			    p6_target_ownership_scope = 'tenant_owned',
			    p6_audit_event_id = 'aud_2'
			WHERE tenant_id = $2 AND id = $3`, user, tenant, plmID)
		require.NoError(t, err)

		closed, err := q.CloseSandboxPlacementTerminal(ctx, sqlc.CloseSandboxPlacementTerminalParams{TenantID: tenant, ID: plmID})
		require.NoError(t, err)
		require.Equal(t, int64(1), closed)

		_, err = tx.Exec(ctx, `SAVEPOINT reopen_guard`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = NULL WHERE tenant_id = $1 AND id = $2`, tenant, plmID)
		require.Error(t, err)
		require.ErrorContains(t, err, "terminal ledger row cannot be reopened")
		_, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT reopen_guard`)
		require.NoError(t, err)
		return nil
	}))

	migID := ids.New(ids.TargetMigration)
	leaseID := ids.New(ids.NodeMigrationLease)
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateInstanceTargetMigration(ctx, sqlc.CreateInstanceTargetMigrationParams{
			ID:                  migID,
			TenantID:            tenant,
			OriginalProjectID:   project,
			ProjectID:           pgtype.Text{String: project, Valid: true},
			InstanceID:          nodeInstID,
			OperationID:         opID,
			SourceTargetID:      ndTargetID,
			SourceNodeID:        pgtype.Text{String: nodeID, Valid: true},
			SourceGeneration:    0,
			SourcePriorState:    "running",
			DestinationTargetID: sbTargetID,
			ActivationMode:      "online",
			RpoMode:             "fresh_capture",
			Phase:               "freeze_and_capture",
		})
		require.NoError(t, err)
		_, err = q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID:                leaseID,
			TenantID:          tenant,
			OriginalProjectID: project,
			ProjectID:         pgtype.Text{String: project, Valid: true},
			InstanceID:        nodeInstID,
			MigrationID:       migID,
			TargetID:          ndTargetID,
			NodeID:            nodeID,
			Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
			State:             "sealed_active",
			FenceSeq:          1,
			ComputeReleased:   false,
		})
		require.NoError(t, err)

		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			TenantID:      tenant,
			TargetIds:     []string{ndTargetID},
			RunningStates: []string{"running", "starting", "provisioning"},
		})
		require.NoError(t, err)
		require.Len(t, nodes, 1)
		require.Equal(t, int64(2000), nodes[0].AllocatedCpuMillis)
		require.Equal(t, int64(4000000000), nodes[0].AllocatedMemoryBytes)
		return nil
	}))

	proj2 := ids.New(ids.Project)
	oclID := ids.New(ids.OrphanCleanup)
	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenant}, func(q *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'p2', 'Project 2')`, proj2, tenant)
		require.NoError(t, err)
		_, err = q.CreateSandboxOrphanCleanup(ctx, sqlc.CreateSandboxOrphanCleanupParams{
			ID:                     oclID,
			TenantID:               tenant,
			OriginalProjectID:      proj2,
			ProjectID:              pgtype.Text{String: proj2, Valid: true},
			InstanceID:             instID,
			TargetID:               sbTargetID,
			CleanupState:           "pending_delete",
			DataClass:              "durable",
			DataGeneration:         1,
			ProviderHandle:         "h-orphan",
			DestinationFingerprint: "fp1",
			QuotaOwner:             true,
			ReservedCompute:        true,
			ReservedInstances:      1,
			FenceSeq:               1,
		})
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `DELETE FROM projects WHERE tenant_id = $1 AND id = $2`, tenant, proj2)
		require.NoError(t, err)

		ocl, err := q.LockSandboxOrphanCleanupByID(ctx, sqlc.LockSandboxOrphanCleanupByIDParams{TenantID: tenant, ID: oclID})
		require.NoError(t, err)
		require.Equal(t, tenant, ocl.TenantID)
		require.Equal(t, proj2, ocl.OriginalProjectID)
		require.False(t, ocl.ProjectID.Valid, "project_id must be set to NULL while tenant_id and original_project_id remain intact")
		return nil
	}))

	require.NoError(t, s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, tbl := range []string{
			"target_sandbox_credential_versions",
			"sandbox_creation_intents",
			"sandbox_instance_placements",
			"sandbox_orphan_cleanups",
			"instance_target_migrations",
			"node_migration_leases",
			"instance_placement_transitions",
		} {
			var n int
			require.NoError(t, tx.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n))
			require.Equal(t, 0, n, "tenantB must see 0 rows in %s", tbl)
		}
		return nil
	}))
}
