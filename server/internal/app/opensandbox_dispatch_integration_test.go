//go:build integration

package app

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func TestVerifyOpenSandboxDispatchMigrationMatrixPG(t *testing.T) {
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := storetest.NewPostgresPool(func(mctx context.Context, dbURL string) error {
		return store.Migrate(mctx, dbURL, discard)
	})
	t.Cleanup(func() { _ = pool.Close() })
	dbURL := pool.FreshMigratedDB(t)
	db, err := store.Open(ctx, dbURL, 8, "opengent_app")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(db.Close)

	tenantID := ids.New(ids.Tenant)
	projID := ids.New(ids.Project)
	userID := ids.New(ids.User)
	rtID := ids.New(ids.RuntimeVersion)
	srcTgtID := ids.New(ids.Target)
	dstTgtID := ids.New(ids.Target)
	instID := ids.New(ids.Instance)
	opID := ids.New(ids.Operation)
	migID := ids.New(ids.TargetMigration)
	srcPlmID := ids.New(ids.Placement)
	dstPlmID := ids.New(ids.Placement)

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id, default_locale, default_timezone, status)
			VALUES ($1, $2, 'osb-mat', 'pln_default', 'en-US', 'UTC', 'active')`, tenantID, "osbmat-"+tenantID[len(tenantID)-6:]); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: userID, Email: userID + "@example.com", Name: "owner"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name) VALUES ($1, $2, $3, 'p1')`, projID, tenantID, "p1-"+projID[len(projID)-6:]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version)
			VALUES ($1, '0.1.0-osb', 'example.com/rt@sha256:' || repeat('a', 64), '0.1.0')`, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type, visibility)
			VALUES ($1, $2, 'src-osb', 'sandbox', 'tenant'), ($3, $2, 'dst-osb', 'sandbox', 'tenant')`,
			srcTgtID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options, configuration_revision)
			VALUES ($1, $2, 'opensandbox', 'self-hosted', 'https://src.osb.local', 'https://src.osb.local', 'sandbox', 10, 'us', 'OpenSandbox', '{}'::jsonb, 1),
			       ($3, $2, 'opensandbox', 'self-hosted', 'https://dst.osb.local', 'https://dst.osb.local', 'sandbox', 10, 'us', 'OpenSandbox', '{}'::jsonb, 1)`,
			srcTgtID, tenantID, dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, runtime_version_id, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, image, data_generation, active_migration_id)
			VALUES ($1, $2, $3, $4, 'inst-osb', 'rebuilding', 'running', $5, $6, 'small', 2000, 4000000000, 10000000000, 'example.com/rt:1', 1, $7)`,
			instID, tenantID, projID, userID, rtID, srcTgtID, migID); err != nil {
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
			destination_target_id, destination_generation, activation_mode, rpo_mode, phase
		) VALUES ($1, $2, $3, $3, $4, $5, $6, 1, 'running', $7, 2, 'online', 'fresh_capture', 'provision_candidate')`,
			migID, tenantID, projID, instID, opID, srcTgtID, dstTgtID); err != nil {
			return err
		}
		if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: srcPlmID, TenantID: tenantID, OriginalProjectID: projID,
			ProjectID: pgtype.Text{String: projID, Valid: true}, InstanceID: instID,
			TargetID: srcTgtID, Role: "active", CleanupState: "none",
			CreateOutcomeState: "created_verified", DataClass: domain.DataClassDurable,
			DataGeneration: 1, ProviderHandle: "osbx_src", DestinationFingerprint: "fp_src",
			QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
		}); err != nil {
			return err
		}
		_, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID: dstPlmID, TenantID: tenantID, OriginalProjectID: projID,
			ProjectID: pgtype.Text{String: projID, Valid: true}, InstanceID: instID,
			TargetID: dstTgtID, Role: "migration_candidate", CleanupState: "none",
			CreateOutcomeState: "dispatched_unknown", DataClass: domain.DataClassDurable,
			DataGeneration: 2, ProviderHandle: "osbx_dst", DestinationFingerprint: "fp_dst",
			QuotaOwner: true, ReservedCompute: true, ReservedInstances: 1, FenceSeq: 1,
		})
		return err
	}); err != nil {
		t.Fatalf("seed opensandbox dispatch matrix: %v", err)
	}

	setState := func(tb testing.TB, phase, dstRole string, cancelReq, quarantine bool) {
		tb.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET phase = $3 WHERE tenant_id = $1 AND id = $2`,
				tenantID, migID, phase); err != nil {
				return err
			}
			if dstRole == "active" {
				if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'retired_terminal' WHERE tenant_id = $1 AND id = $2`,
					tenantID, srcPlmID); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'active' WHERE tenant_id = $1 AND id = $2`,
					tenantID, dstPlmID); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = $3 WHERE tenant_id = $1 AND id = $2`,
					tenantID, dstPlmID, dstRole); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET role = 'active' WHERE tenant_id = $1 AND id = $2`,
					tenantID, srcPlmID); err != nil {
					return err
				}
			}
			if cancelReq {
				if _, err := tx.Exec(ctx, `UPDATE operations SET cancel_requested_at = now() WHERE tenant_id = $1 AND id = $2`, tenantID, opID); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, `UPDATE operations SET cancel_requested_at = NULL WHERE tenant_id = $1 AND id = $2`, tenantID, opID); err != nil {
					return err
				}
			}
			qJSON := `[]`
			if quarantine {
				qJSON = `["opensandbox"]`
			}
			_, err := tx.Exec(ctx, `UPDATE platform_settings SET quarantined_drivers = $1::jsonb`, qJSON)
			return err
		}); err != nil {
			tb.Fatalf("setState: %v", err)
		}
	}

	srcTgt := sandbox.Target{ID: srcTgtID, TenantID: tenantID, Driver: domain.SandboxDriverOpenSandbox, ConfigurationRevision: 1}
	dstTgt := sandbox.Target{ID: dstTgtID, TenantID: tenantID, Driver: domain.SandboxDriverOpenSandbox, ConfigurationRevision: 1}
	srcInst := provider.Instance{ID: instID, TenantID: tenantID, ProjectID: projID, TargetID: srcTgtID}
	dstInst := provider.Instance{ID: instID, TenantID: tenantID, ProjectID: projID, TargetID: dstTgtID}

	cases := []struct {
		name       string
		phase      string
		dstRole    string
		cancelReq  bool
		quarantine bool
		target     sandbox.Target
		inst       provider.Instance
		attempt    string
		fence      uint64
		wantErr    bool
	}{
		{"cand_valid", "provision_candidate", "migration_candidate", false, false, dstTgt, dstInst, opID + ".cand.1", 1, false},
		{"cand_wrong_phase_rollback_source", "rollback_source", "migration_candidate", false, false, dstTgt, dstInst, opID + ".cand.1", 1, true},
		{"cand_wrong_target_source", "provision_candidate", "migration_candidate", false, false, srcTgt, srcInst, opID + ".cand.1", 1, true},
		{"cand_wrong_fence", "provision_candidate", "migration_candidate", false, false, dstTgt, dstInst, opID + ".cand.1", 2, true},
		{"cand_cancelled", "provision_candidate", "migration_candidate", true, false, dstTgt, dstInst, opID + ".cand.1", 1, true},
		{"cand_quarantined", "provision_candidate", "migration_candidate", false, true, dstTgt, dstInst, opID + ".cand.1", 1, true},
		{"act_valid", "activating_destination", "active", false, false, dstTgt, dstInst, opID + ".act.1", 1, false},
		{"act_wrong_role_candidate", "activating_destination", "migration_candidate", false, false, dstTgt, dstInst, opID + ".act.1", 1, true},
		{"act_quarantined", "activating_destination", "active", false, true, dstTgt, dstInst, opID + ".act.1", 1, true},
		{"freeze_valid", "freeze_and_capture", "migration_candidate", false, false, srcTgt, srcInst, opID + ".freeze.1", 1, false},
		{"freeze_quarantined_teardown_allowed", "freeze_and_capture", "migration_candidate", false, true, srcTgt, srcInst, opID + ".freeze.1", 1, false},
		{"freeze_wrong_phase", "provision_candidate", "migration_candidate", false, false, srcTgt, srcInst, opID + ".freeze.1", 1, true},
		{"park_valid", "parking_destination", "active", false, false, dstTgt, dstInst, opID + ".park.1", 1, false},
		{"park_quarantined_teardown_allowed", "parking_destination", "active", false, true, dstTgt, dstInst, opID + ".park.1", 1, false},
		{"cleanup_valid_when_cancelled_and_quarantined", "rollback_source", "migration_candidate", true, true, dstTgt, dstInst, opID + ".cleanup.1", 1, false},
		{"cleanup_wrong_phase", "provision_candidate", "migration_candidate", false, false, dstTgt, dstInst, opID + ".cleanup.1", 1, true},
		{"restore_valid_when_cancelled", "rollback_source", "migration_candidate", true, false, srcTgt, srcInst, opID + ".restore.1", 1, false},
		{"restore_blocked_when_quarantined", "rollback_source", "migration_candidate", true, true, srcTgt, srcInst, opID + ".restore.1", 1, true},
		{"malformed_suffix", "provision_candidate", "migration_candidate", false, false, dstTgt, dstInst, opID + ".cleanup.extra.1", 1, true},
		{"unknown_action_suffix", "provision_candidate", "migration_candidate", false, false, dstTgt, dstInst, opID + ".evil.1", 1, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setState(t, tc.phase, tc.dstRole, tc.cancelReq, tc.quarantine)
			err := verifyOpenSandboxDispatch(ctx, db, true, tc.target, tc.inst, tc.attempt, tc.fence)
			if (err != nil) != tc.wantErr {
				t.Fatalf("verifyOpenSandboxDispatch(%s) err=%v, wantErr=%v", tc.name, err, tc.wantErr)
			}
		})
	}
}
