//go:build integration

package service

import (
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestPlacementEnrollmentPathAAndNodeMigrationResultPG(t *testing.T) {
	ctx := context.Background()
	dbURL := sharedPGPool.FreshMigratedDB(t)
	st, err := store.Open(ctx, dbURL, 5, "opengent_app")
	require.NoError(t, err)
	t.Cleanup(st.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.Real{}
	ca, _, _, err := pki.GenerateCA("opengent-test-ca", clk)
	require.NoError(t, err)
	rec := audit.NewRecorder(clk)

	tenantID := ids.New(ids.Tenant)
	projectID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	tgt1 := ids.New(ids.Target)
	tgt2 := ids.New(ids.Target)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	nodeID := ids.New(ids.Node)
	migID := ids.New(ids.TargetMigration)
	leaseID := ids.New(ids.NodeMigrationLease)

	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE platform_settings SET multi_cloud_v1_rollout = 'enabled' WHERE id = 'default'`); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: "enroll-p1a@example.com", Name: "P1A"}); err != nil {
			return err
		}
		slugT := strings.ToLower("p1a-" + strings.ReplaceAll(tenantID, "_", ""))
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
			VALUES ($1, 'p1a', $2, 'pln_default', 'en-US', 'UTC')`, tenantID, slugT); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-p1a', 'example.com/rt@sha256:' || repeat('d', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		slugP := strings.ToLower("pp-" + strings.ReplaceAll(projectID, "_", ""))
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'P1A')`, projectID, tenantID, slugP); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'sb1', 'sandbox'), ($3, $2, 'sb2', 'sandbox')`, tgt1, tenantID, tgt2); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options) VALUES
			($1, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, 'us-east', 'E2B', '{}'::jsonb),
			($3, $2, 'e2b', 'saas', 'https://api.e2b.dev', 'https://api.e2b.dev', 'sandbox', 10, 'us-east', 'E2B', '{}'::jsonb)`, tgt1, tenantID, tgt2); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'node-mig')`, nodeID, tenantID, tgt1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_generation)
			VALUES ($1, $2, $3, $4, 'inst-p1a', 'provisioning', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:p1a', 1)`,
			instID, tenantID, projectID, userID, tgt1, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by)
			VALUES ($1, $2, $3, $4, 'create', 'running', 'ensure', 'user', $5)`, opID, tenantID, projectID, instID, userID); err != nil {
			return err
		}
		if _, err := q.CreateInstanceTargetMigration(ctx, sqlc.CreateInstanceTargetMigrationParams{
			ID:                    migID,
			TenantID:              tenantID,
			OriginalProjectID:     projectID,
			ProjectID:             pgtype.Text{String: projectID, Valid: true},
			InstanceID:            instID,
			OperationID:           opID,
			SourceTargetID:        tgt1,
			SourceGeneration:      1,
			SourcePriorState:      string(domain.StateRunning),
			DestinationTargetID:   tgt2,
			DestinationGeneration: 2,
			ActivationMode:        string(domain.MigrationActivationOnline),
			RpoMode:               string(domain.MigrationRPOFreshCapture),
			Phase:                 string(domain.MigrationPhaseVerifyCandidate),
		}); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID:                leaseID,
			TenantID:          tenantID,
			OriginalProjectID: projectID,
			ProjectID:         pgtype.Text{String: projectID, Valid: true},
			InstanceID:        instID,
			MigrationID:       migID,
			TargetID:          tgt1,
			NodeID:            nodeID,
			Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
			State:             "sealed_with_digest",
			FenceSeq:          3,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET stop_attempt_id = $2, expected_volume_digest = 'sha256:seal-base'
			WHERE id = $1`, leaseID, opID+".1")
		return err
	}))

	ctrl := lifecycle.NewController(lifecycle.Options{Logger: logger, Store: st, Audit: rec})
	hop1, err := ctrl.CreateSandboxHopIntent(ctx, lifecycle.SandboxHopIntentInput{
		TenantID:               tenantID,
		ProjectID:              projectID,
		InstanceID:             instID,
		OperationID:            opID,
		TargetID:               tgt1,
		DataGeneration:         1,
		DestinationFingerprint: "fp-1",
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), hop1.AttemptSeq)

	hop2, err := ctrl.CreateSandboxHopIntent(ctx, lifecycle.SandboxHopIntentInput{
		TenantID:               tenantID,
		ProjectID:              projectID,
		InstanceID:             instID,
		OperationID:            opID,
		TargetID:               tgt2,
		DataGeneration:         1,
		DestinationFingerprint: "fp-2",
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), hop2.AttemptSeq)

	rawTok1, hashTok1, err := auth.NewOpaqueToken(tunnel.InstanceTokenPrefix)
	require.NoError(t, err)
	rawTok2, hashTok2, err := auth.NewOpaqueToken(tunnel.InstanceTokenPrefix)
	require.NoError(t, err)
	tok1ID := ids.New(ids.InstanceTunnelToken)
	tok2ID := ids.New(ids.InstanceTunnelToken)
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateBoundInstanceTunnelToken(ctx, sqlc.CreateBoundInstanceTunnelTokenParams{
			ID: tok1ID, TenantID: tenantID, InstanceID: instID, TokenHash: hashTok1,
			ExpiresAt: ts(time.Now().UTC().Add(time.Hour)), TokenRole: "instance_create_hop",
			TargetID: text(tgt1), DataGeneration: pgtype.Int4{Int32: 1, Valid: true},
			CreateAttemptSeq: pgtype.Int4{Int32: 1, Valid: true}, IntentID: text(hop1.ID),
		}); err != nil {
			return err
		}
		_, err := q.CreateBoundInstanceTunnelToken(ctx, sqlc.CreateBoundInstanceTunnelTokenParams{
			ID: tok2ID, TenantID: tenantID, InstanceID: instID, TokenHash: hashTok2,
			ExpiresAt: ts(time.Now().UTC().Add(time.Hour)), TokenRole: "instance_create_hop",
			TargetID: text(tgt2), DataGeneration: pgtype.Int4{Int32: 1, Valid: true},
			CreateAttemptSeq: pgtype.Int4{Int32: 2, Valid: true}, IntentID: text(hop2.ID),
		})
		return err
	}))

	_, csrDER, err := pki.NewKeyAndCSR(instID)
	require.NoError(t, err)
	tunSvc := NewInstanceTunnelService(st, clk, InstallInfo{}, logger).WithAudit(rec)

	_, _, _, err = tunSvc.RedeemPlacement(ctx, rawTok1, func(id, claim string, isCand bool) (*x509.Certificate, error) {
		if isCand {
			return ca.SignPlacement(csrDER, id, claim, time.Hour)
		}
		return ca.SignInstanceWithPlacement(csrDER, id, claim, time.Hour)
	})
	require.ErrorIs(t, err, tunnel.ErrInvalidToken)

	_, _, _, err = tunSvc.RedeemPlacement(ctx, rawTok2, func(id, claim string, isCand bool) (*x509.Certificate, error) {
		if isCand {
			return ca.SignPlacement(csrDER, id, claim, time.Hour)
		}
		return ca.SignInstanceWithPlacement(csrDER, id, claim, time.Hour)
	})
	require.ErrorIs(t, err, tunnel.ErrHandlePersistPending)

	_, err = ctrl.RecordSandboxHopProviderHandle(ctx, tenantID, hop2.ID, "sb-handle-2")
	require.NoError(t, err)

	gotInst, gotTgt, cert, err := tunSvc.RedeemPlacement(ctx, rawTok2, func(id, claim string, isCand bool) (*x509.Certificate, error) {
		require.False(t, isCand)
		return ca.SignInstanceWithPlacement(csrDER, id, claim, time.Hour)
	})
	require.NoError(t, err)
	require.Equal(t, instID, gotInst)
	require.Equal(t, tgt2, gotTgt)

	ident, err := pki.InstanceIdentityFromCertificate(cert)
	require.NoError(t, err)
	require.Equal(t, instID, ident.InstanceID)
	require.Equal(t, "plm:"+hop2.ID, ident.BindingClaim)

	var tok1Expires time.Time
	var v1Serial string
	var activePlmID string
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT expires_at FROM instance_tunnel_tokens WHERE id = $1`, tok1ID).Scan(&tok1Expires); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT tunnel_cert_v1_serial FROM agent_instances WHERE id = $1`, instID).Scan(&v1Serial); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT id FROM sandbox_instance_placements WHERE instance_id = $1 AND role = 'active'`, instID).Scan(&activePlmID)
	}))
	require.False(t, tok1Expires.After(time.Unix(1, 0).UTC()))
	require.Equal(t, cert.SerialNumber.Text(16), v1Serial)
	require.Equal(t, hop2.ID, activePlmID)

	batchChecks := []tunnel.InstanceTunnelCheck{
		{ID: instID, Serial: v1Serial, BindingClaim: "plm:" + hop2.ID},
		{ID: instID, Serial: v1Serial, BindingClaim: ""},
		{ID: instID, Serial: v1Serial, BindingClaim: "plm:" + hop1.ID},
		{ID: instID, Serial: v1Serial, BindingClaim: "node:" + tgt2 + ":" + nodeID + ":1"},
		{ID: instID, Serial: "deadbeef", BindingClaim: "plm:" + hop2.ID},
	}
	batchRes, err := tunSvc.ValidateInstanceTunnels(ctx, batchChecks)
	require.NoError(t, err)
	require.True(t, batchRes[batchChecks[0]])
	require.False(t, batchRes[batchChecks[1]])
	require.False(t, batchRes[batchChecks[2]])
	require.False(t, batchRes[batchChecks[3]])
	require.False(t, batchRes[batchChecks[4]])

	credSvc := NewCredentialService(st, nil)
	callerRes, err := credSvc.ResolveCallers(ctx, []gateway.CredentialCaller{
		{InstanceID: instID, CertSerial: v1Serial},
		{InstanceID: instID, CertSerial: "deadbeef"},
	})
	require.NoError(t, err)
	require.False(t, callerRes[gateway.CredentialCaller{InstanceID: instID, CertSerial: v1Serial}])
	require.False(t, callerRes[gateway.CredentialCaller{InstanceID: instID, CertSerial: "deadbeef"}])

	_, _, _, err = tunSvc.RedeemPlacement(ctx, rawTok1, func(id, claim string, _ bool) (*x509.Certificate, error) {
		return ca.SignInstanceWithPlacement(csrDER, id, claim, time.Hour)
	})
	require.ErrorIs(t, err, tunnel.ErrInvalidToken)

	nodeSvc := NewNodeService(st, rec, clk, nil, nil, logger)
	require.NoError(t, nodeSvc.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:                opID + ".wrong",
				Ok:                         true,
				SourceVolumeReadOnlySealed: true,
				MigrationId:                migID,
				MigrationLeaseRole:         tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:          3,
			},
		},
	}))
	require.NoError(t, nodeSvc.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:                opID + ".1",
				Ok:                         true,
				SourceVolumeReadOnlySealed: true,
				MigrationId:                migID,
				MigrationLeaseRole:         tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:          3,
			},
		},
	}))
	var leaseState string
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM node_migration_leases WHERE id = $1`, leaseID).Scan(&leaseState)
	}))
	require.Equal(t, "sealed_with_digest", leaseState)

	require.NoError(t, nodeSvc.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:        opID + ".1",
				Ok:                 false,
				ErrorCode:          "SOURCE_VOLUME_MODIFIED_POST_CUTOVER",
				Message:            "volume hash diverged",
				MigrationId:        migID,
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:  3,
			},
		},
	}))
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM node_migration_leases WHERE id = $1`, leaseID).Scan(&leaseState)
	}))
	require.Equal(t, "quarantined_post_cutover_modified", leaseState)

	k8sTgt := ids.New(ids.Target)
	k8sNode := ids.New(ids.Node)
	k8sLease := ids.New(ids.NodeMigrationLease)
	delCandLease := ids.New(ids.NodeMigrationLease)
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'k8s-src', 'kubernetes')`, k8sTgt, tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'k8s-op')`, k8sNode, tenantID, k8sTgt); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID: k8sLease, TenantID: tenantID, OriginalProjectID: projectID, ProjectID: pgtype.Text{String: projectID, Valid: true},
			InstanceID: instID, MigrationID: migID, TargetID: k8sTgt, NodeID: k8sNode,
			Role: "SOURCE_CUTOVER_SEAL_VERIFY", State: "provisioning", FenceSeq: 1,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE node_migration_leases SET stop_attempt_id = 'seal.1' WHERE id = $1`, k8sLease); err != nil {
			return err
		}
		if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
			ID: delCandLease, TenantID: tenantID, OriginalProjectID: projectID, ProjectID: pgtype.Text{String: projectID, Valid: true},
			InstanceID: instID, MigrationID: migID, TargetID: tgt2, NodeID: nodeID,
			Role: "CANDIDATE_RESTORE_ONLY", State: "deleting", FenceSeq: 2,
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE node_migration_leases SET ensure_run_op_id = 'ens.2' WHERE id = $1`, delCandLease)
		return err
	}))

	require.NoError(t, nodeSvc.NodeMessage(ctx, k8sNode, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:                "seal.1",
				Ok:                         true,
				VolumeTreeDigest:           "sha256:bad-unsealed",
				SourceVolumeReadOnlySealed: false,
				MigrationId:                migID,
				MigrationLeaseRole:         tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:          1,
			},
		},
	}))
	require.NoError(t, nodeSvc.NodeMessage(ctx, k8sNode, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:                "seal.1",
				Ok:                         false,
				ErrorCode:                  "TRANSIENT",
				VolumeTreeDigest:           "sha256:failed-baseline",
				SealedCrUid:                "cr-failed",
				SourceVolumeReadOnlySealed: true,
				MigrationId:                migID,
				MigrationLeaseRole:         tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY,
				MigrationFenceSeq:          1,
			},
		},
	}))
	require.NoError(t, nodeSvc.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{
			Result: &tunnelv1.OperationResult{
				OperationId:        "ens.2",
				Ok:                 true,
				MigrationId:        migID,
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_RESTORE_ONLY,
				MigrationFenceSeq:  2,
			},
		},
	}))
	var k8sState, k8sDigest, k8sCR, delState string
	require.NoError(t, st.WithScopeTx(ctx, store.Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT state, expected_volume_digest, expected_source_cr_uid FROM node_migration_leases WHERE id = $1`, k8sLease).Scan(&k8sState, &k8sDigest, &k8sCR); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT state FROM node_migration_leases WHERE id = $1`, delCandLease).Scan(&delState)
	}))
	require.Equal(t, "provisioning", k8sState)
	require.Empty(t, k8sDigest)
	require.Empty(t, k8sCR)
	require.Equal(t, "deleting", delState)
}
