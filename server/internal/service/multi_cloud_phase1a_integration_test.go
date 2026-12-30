//go:build integration

package service

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestMultiCloudServiceRolloutMigrationAndReclaimPG(t *testing.T) {
	ctx := t.Context()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 5, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)
	rec := audit.NewRecorder(clock.Real{})
	svc := NewMultiCloudService(st, rec)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	dstTgtID := ids.New(ids.Target)
	byocTgtID := ids.New(ids.Target)
	instID := ids.New(ids.Instance)
	platformCtx := auth.WithIdentity(ctx, auth.Identity{UserID: userID, IsSuperAdmin: true})

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "mc@example.com", Name: "MC"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'mc', 'mc', 'pln_default', 'en-US', 'UTC')`, tenantID); err != nil {
			return err
		}
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tenantID, UserID: userID, Role: "tenant_admin"}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-mc', 'example.com/rt@sha256:' || repeat('b', 64), '0.1.0')`, rtID)
		return err
	}))
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, 'p-mc', 'MC')`, projectID, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'src', 'sandbox'), ($3, $2, 'dst', 'sandbox'), ($4, $2, 'byoc-aws', 'sandbox')`,
			srcTgtID, tenantID, dstTgtID, byocTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options) VALUES
			($1, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, 'us-east', 'E2B', '{}'::jsonb),
			($3, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, 'us-east', 'E2B', '{}'::jsonb),
			($4, $2, 'aws-ec2', 'saas', 'https://ec2.amazonaws.com', 'https://ec2.amazonaws.com', 'sandbox', 10, 'us-east-1', 'AWS', '{}'::jsonb)`,
			srcTgtID, tenantID, dstTgtID, byocTgtID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, 'inst-mc', 'running', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:mc')`,
			instID, tenantID, projectID, userID, srcTgtID, rtID)
		return err
	}))

	_, err = svc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID, DestinationTargetID: dstTgtID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack1,
	})
	require.Error(t, err)

	rolloutUpgrading := domain.MultiCloudRolloutUpgrading
	rolloutEnabled := domain.MultiCloudRolloutEnabled
	rolloutDraining := domain.MultiCloudRolloutDraining
	rolloutDisabled := domain.MultiCloudRolloutDisabled

	_, err = svc.UpdateMultiCloudRolloutFromAPI(platformCtx, UpdateMultiCloudRolloutAPIInput{
		Rollout: &rolloutUpgrading, Reason: "begin upgrade",
	})
	require.NoError(t, err)
	status, err := svc.UpdateMultiCloudRolloutFromAPI(platformCtx, UpdateMultiCloudRolloutAPIInput{
		Rollout: &rolloutEnabled, Reason: "enable v1",
	})
	require.NoError(t, err)
	require.Equal(t, domain.MultiCloudRolloutEnabled, status.State.Rollout)

	_, err = svc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID, DestinationTargetID: dstTgtID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack2B,
	})
	require.ErrorContains(t, err, "TRACK2B_MIGRATION_DESTINATION_FORBIDDEN")

	_, err = svc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID, DestinationTargetID: dstTgtID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack1,
		VerifyHostDisjoint:    true,
		SourceMachineIDs:      []string{"0123456789abcdef0123456789abcdef"},
		DestinationMachineIDs: []string{"0123456789abcdef0123456789abcdef"},
	})
	require.ErrorContains(t, err, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")

	started, err := svc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID, DestinationTargetID: dstTgtID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack1,
		VerifyHostDisjoint:    true,
		SourceMachineIDs:      []string{"0123456789abcdef0123456789abcdef"},
		DestinationMachineIDs: []string{"fedcba9876543210fedcba9876543210"},
	})
	require.NoError(t, err)
	require.Equal(t, string(domain.MigrationPhaseFreezeAndCapture), started.Migration.Phase)

	_, err = svc.UpdateMultiCloudRolloutFromAPI(platformCtx, UpdateMultiCloudRolloutAPIInput{
		Rollout: &rolloutDraining, Reason: "start drain",
	})
	require.NoError(t, err)
	_, err = svc.UpdateMultiCloudRolloutFromAPI(platformCtx, UpdateMultiCloudRolloutAPIInput{
		Rollout: &rolloutDisabled, Reason: "try downgrade while migration open",
	})
	require.ErrorContains(t, err, "MULTI_CLOUD_V1_RESOURCES_NOT_DRAINED")

	plmID := ids.New(ids.Placement)
	byocAbandonedPlmID := ids.New(ids.Placement)
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: plmID, TenantID: tenantID, OriginalProjectID: projectID,
			ProjectID: pgtype.Text{String: projectID, Valid: true}, InstanceID: instID, TargetID: srcTgtID,
			Role: "retired_byoc_pending_confirm", CleanupState: "pending_confirm", CreateOutcomeState: "created_verified",
			DataClass: "durable", DataGeneration: 1, ProviderHandle: "vm-1", DestinationFingerprint: "fp-1",
			QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
		}); err != nil {
			return err
		}
		_, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: byocAbandonedPlmID, TenantID: tenantID, OriginalProjectID: projectID,
			ProjectID: pgtype.Text{String: projectID, Valid: true}, InstanceID: instID, TargetID: byocTgtID,
			Role: "abandoned_pending_reconcile", CleanupState: "pending_confirm", CreateOutcomeState: "dispatched_unknown",
			DataClass: "durable", DataGeneration: 2, ProviderHandle: "i-aws-byoc-1", DestinationFingerprint: "fp-aws-1",
			FenceSeq: 1,
		})
		return err
	}))

	err = svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: srcTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: plmID,
		ActorIsPlatformAdmin: true, ActorUserID: userID,
		VerificationNote: "super admin attempt",
	})
	var appErr *errs.Error
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, errs.CodePermissionDenied, appErr.Code)

	require.NoError(t, svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: srcTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: plmID,
		ActorIsPlatformAdmin: false, ActorUserID: userID,
		RequestedReclaimKind: domain.ReclaimKindBYOCVM, VerificationNote: "tenant admin confirmed",
	}))

	err = svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: byocTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: byocAbandonedPlmID,
		ActorIsPlatformAdmin: false, ActorUserID: userID,
		RequestedReclaimKind: domain.ReclaimKindOrphanCleanup, VerificationNote: "wrong kind for aws-ec2 BYOC VM",
	})
	require.Error(t, err)

	err = svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: byocTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: byocAbandonedPlmID,
		ActorIsPlatformAdmin: true, ActorUserID: userID,
		RequestedReclaimKind: domain.ReclaimKindBYOCVM, VerificationNote: "platform admin blocked on tenant BYOC VM",
	})
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, errs.CodePermissionDenied, appErr.Code)

	require.NoError(t, svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: byocTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: byocAbandonedPlmID,
		ActorIsPlatformAdmin: false, ActorUserID: userID,
		RequestedReclaimKind: domain.ReclaimKindBYOCVM, VerificationNote: "tenant admin confirmed aws-ec2 BYOC VM",
	}))

	ghostPlmID := ids.New(ids.Placement)
	ghostTgtID := ids.New(ids.Target)
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: ghostPlmID, TenantID: tenantID, OriginalProjectID: projectID,
			ProjectID: pgtype.Text{String: projectID, Valid: true}, InstanceID: instID, TargetID: ghostTgtID,
			Role: "abandoned_pending_reconcile", CleanupState: "pending_confirm", CreateOutcomeState: "dispatched_unknown",
			DataClass: "durable", DataGeneration: 1, ProviderHandle: "vm-ghost", DestinationFingerprint: "fp-ghost",
			FenceSeq: 1,
		})
		return err
	}))
	err = svc.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID: tenantID, TargetID: ghostTgtID, ResourceKind: domain.ReclaimResourcePlacement, ResourceID: ghostPlmID,
		ActorIsPlatformAdmin: true, ActorUserID: userID,
		RequestedReclaimKind: domain.ReclaimKindOrphanCleanup, VerificationNote: "should fail closed when target missing",
	})
	require.ErrorContains(t, err, "RECLAIM_TARGET_OWNERSHIP_UNVERIFIED")

	_, err = svc.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID: tenantID, ActorUserID: userID, InstanceID: instID,
		ExpectedSourceTargetID: ghostTgtID, DestinationTargetID: dstTgtID,
		SourceTrack: domain.RuntimeTrack1, DestinationTrack: domain.RuntimeTrack1,
	})
	require.Error(t, err)

	var d149Count int
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, `
			SELECT tenant_id, resource_type, resource_id, params_digest
			FROM audit_logs
			WHERE action = $1
			ORDER BY created_at ASC, id ASC`, audit.ActionCloudResourceLifecycle)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var tid, rtype, rid string
			var raw []byte
			if serr := rows.Scan(&tid, &rtype, &rid, &raw); serr != nil {
				return serr
			}
			require.Equal(t, tenantID, tid)
			require.Equal(t, audit.ResourceTypeTarget, rtype)
			require.NotEmpty(t, rid)
			var params map[string]any
			require.NoError(t, json.Unmarshal(raw, &params))
			require.Equal(t, "delete_compute", params["action_kind"])
			require.Equal(t, "dispatched", params["outcome"])
			require.Equal(t, rid, params["target_id"])
			d149Count++
		}
		return rows.Err()
	}))
	require.Equal(t, 2, d149Count)

	otherTenantID := ids.New(ids.Tenant)
	var crossTenantCount int
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{TenantID: otherTenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE action = $1`, audit.ActionCloudResourceLifecycle).Scan(&crossTenantCount)
	}))
	require.Equal(t, 0, crossTenantCount)
}
