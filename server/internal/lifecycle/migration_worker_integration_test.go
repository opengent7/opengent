//go:build integration

package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeMigrationDriver struct {
	db                   *store.Store
	skipRestoreProof     bool
	captureSnapID        string
	captureCleanInvalid  bool
	destPlacementID      string
	destNodeID           string
	destNodeLeaseID      string
	verifyDeadline       *time.Time
	verifyDigestOverride *string
	sourceModifiedPost   bool
	failActivate         bool
	parkWatermark        domain.CleanBootWatermark
	restoreSourceCalls   atomic.Int32
	cleanupCandidateCall atomic.Int32
}

func (f *fakeMigrationDriver) FreezeAndCaptureSource(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
	return MigrationCaptureResult{SnapshotID: f.captureSnapID, CleanProofValid: !f.captureCleanInvalid}, nil
}

func (f *fakeMigrationDriver) ProvisionCandidate(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error) {
	return MigrationCandidateProvisionResult{
		DestinationPlacementID: f.destPlacementID,
		DestinationNodeID:      f.destNodeID,
		DestinationNodeLeaseID: f.destNodeLeaseID,
	}, nil
}

func (f *fakeMigrationDriver) RestoreCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if f.skipRestoreProof || f.db == nil {
		return nil
	}
	return f.db.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: mig.TenantID,
			ID:       mig.ID,
		})
		if err != nil {
			return err
		}
		refID, handle := "", ""
		if lockedMig.CandidatePlacementID.Valid && lockedMig.CandidatePlacementID.String != "" {
			refID = lockedMig.CandidatePlacementID.String
			plm, perr := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       refID,
			})
			if perr != nil {
				return perr
			}
			handle = plm.ProviderHandle
		} else if lockedMig.CandidateNodeLeaseID.Valid && lockedMig.CandidateNodeLeaseID.String != "" {
			refID = lockedMig.CandidateNodeLeaseID.String
		}
		if refID == "" {
			return nil
		}
		proof := formatBoundRestoreProof("fake_rjob_"+mig.ID, lockedMig.SourceCleanSnapshotID.String, refID, handle, lockedMig.DestinationGeneration)
		_, err = tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET verified_restore_job_id = $3,
			    candidate_restore_seq = candidate_restore_seq + 1,
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			mig.TenantID, mig.ID, proof)
		return err
	})
}

func (f *fakeMigrationDriver) VerifyCandidateAndSourceSeal(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationVerifyResult, error) {
	deadline := time.Now().UTC().Add(30 * time.Second)
	if f.verifyDeadline != nil {
		deadline = *f.verifyDeadline
	}
	digest := "sha256:seal-ok"
	if f.verifyDigestOverride != nil {
		digest = *f.verifyDigestOverride
	}
	return MigrationVerifyResult{
		SourceSealDigest:       digest,
		SourceModifiedPostSeal: f.sourceModifiedPost,
		VerifyDeadline:         deadline,
	}, nil
}

func (f *fakeMigrationDriver) ActivateDestination(_ context.Context, _ sqlc.InstanceTargetMigration) error {
	if f.failActivate {
		return errors.New("destination runtime unhealthy")
	}
	return nil
}

func (f *fakeMigrationDriver) ParkDestinationOffline(_ context.Context, _ sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error) {
	return f.parkWatermark, nil
}

func (f *fakeMigrationDriver) CleanupCandidate(_ context.Context, _ sqlc.InstanceTargetMigration) error {
	f.cleanupCandidateCall.Add(1)
	return nil
}

func (f *fakeMigrationDriver) RestoreSourceAfterRollback(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationRollbackResult, error) {
	f.restoreSourceCalls.Add(1)
	return MigrationRollbackResult{}, nil
}

type migFixture struct {
	tenantID string
	projID   string
	userID   string
	srcTgtID string
	dstTgtID string
	instID   string
	snapID   string
	opID     string
	migID    string
	srcPlmID string
	dstPlmID string
	tokID    string
}

func seedMigrationFixture(t *testing.T, db *store.Store, activationMode domain.MigrationActivationMode, withSourceNodeLease bool) migFixture {
	t.Helper()
	ctx := context.Background()
	f := migFixture{
		tenantID: ids.New(ids.Tenant),
		projID:   ids.New(ids.Project),
		userID:   ids.New(ids.User),
		srcTgtID: ids.New(ids.Target),
		dstTgtID: ids.New(ids.Target),
		instID:   ids.New(ids.Instance),
		snapID:   ids.New(ids.Snapshot),
		opID:     ids.New(ids.Operation),
		migID:    ids.New(ids.TargetMigration),
		srcPlmID: ids.New(ids.Placement),
		dstPlmID: ids.New(ids.Placement),
		tokID:    ids.New(ids.InstanceTunnelToken),
	}
	err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		rtID := ids.New(ids.RuntimeVersion)
		if _, err := tx.Exec(ctx, `UPDATE platform_settings SET multi_cloud_v1_rollout = 'enabled' WHERE id = 'default'`); err != nil {
			return err
		}
		slugT := strings.ToLower("mig-" + strings.ReplaceAll(f.tenantID, "_", ""))
		slugP := strings.ToLower("p-" + strings.ReplaceAll(f.projID, "_", ""))
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, slug, name, plan_id, default_locale, default_timezone, status) VALUES ($1, $2, 'Mig Tenant', 'pln_default', 'en-US', 'UTC', 'active')`, f.tenantID, slugT); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, sqlc.CreateUserParams{ID: f.userID, Email: f.userID + "@example.com", Name: "U"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version) VALUES ($1, $2, 'example.com/rt@sha256:' || repeat('c', 64), '0.1.0')`, rtID, "0.1.0-"+f.tenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, slug, name, status) VALUES ($1, $2, $3, 'P', 'active')`, f.projID, f.tenantID, slugP); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO execution_targets (id, tenant_id, name, type) VALUES ($1, $2, 'src', 'docker'), ($3, $2, 'dst', 'docker')`,
			f.srcTgtID, f.tenantID, f.dstTgtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_generation, last_allocated_data_generation, active_migration_id, tunnel_cert_serial, tunnel_cert_v1_serial)
			VALUES ($1, $2, $3, $4, 'inst', 'rebuilding', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:mig', 1, 1, $7, 'old-src-serial', 'old-src-serial')`,
			f.instID, f.tenantID, f.projID, f.userID, f.srcTgtID, rtID, f.migID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, runtime_version_id, completed_at)
			VALUES ($1, $2, $3, $4, $5, 'manual', 'available', 'k', $6, now())`,
			f.snapID, f.tenantID, f.projID, f.instID, f.userID, rtID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by, migration_id, migration_cancellable)
			VALUES ($1, $2, $3, $4, 'rebuild', 'running', 'migration', 'user', $5, $6, true)`,
			f.opID, f.tenantID, f.projID, f.instID, f.userID, f.migID); err != nil {
			return err
		}
		if _, err := q.CreateInstanceTargetMigration(ctx, sqlc.CreateInstanceTargetMigrationParams{
			ID:                    f.migID,
			TenantID:              f.tenantID,
			OriginalProjectID:     f.projID,
			ProjectID:             pgtype.Text{String: f.projID, Valid: true},
			InstanceID:            f.instID,
			OperationID:           f.opID,
			SourceTargetID:        f.srcTgtID,
			SourceGeneration:      1,
			SourcePriorState:      string(domain.StateStopped),
			DestinationTargetID:   f.dstTgtID,
			DestinationGeneration: 2,
			ActivationMode:        string(activationMode),
			RpoMode:               string(domain.MigrationRPOFreshCapture),
			Phase:                 string(domain.MigrationPhaseFreezeAndCapture),
		}); err != nil {
			return err
		}
		if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID:                     f.srcPlmID,
			TenantID:               f.tenantID,
			OriginalProjectID:      f.projID,
			ProjectID:              pgtype.Text{String: f.projID, Valid: true},
			InstanceID:             f.instID,
			TargetID:               f.srcTgtID,
			Role:                   "active",
			CleanupState:           "none",
			CreateOutcomeState:     "created_verified",
			DataClass:              "durable",
			DataGeneration:         1,
			ProviderHandle:         "h-src",
			DestinationFingerprint: "fp-src",
			FenceSeq:               1,
		}); err != nil {
			return err
		}
		if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
			ID:                     f.dstPlmID,
			TenantID:               f.tenantID,
			OriginalProjectID:      f.projID,
			ProjectID:              pgtype.Text{String: f.projID, Valid: true},
			InstanceID:             f.instID,
			TargetID:               f.dstTgtID,
			Role:                   "migration_candidate",
			CleanupState:           "none",
			CreateOutcomeState:     "created_verified",
			DataClass:              "durable",
			DataGeneration:         2,
			ProviderHandle:         "h-dst",
			DestinationFingerprint: "fp-dst",
			FenceSeq:               1,
		}); err != nil {
			return err
		}
		if _, err := q.CreateBoundInstanceTunnelToken(ctx, sqlc.CreateBoundInstanceTunnelTokenParams{
			ID:             f.tokID,
			TenantID:       f.tenantID,
			InstanceID:     f.instID,
			TokenHash:      "tok-" + f.tokID,
			ExpiresAt:      pgtype.Timestamptz{Time: time.Now().UTC().Add(time.Hour), Valid: true},
			TokenRole:      "instance_active",
			TargetID:       pgtype.Text{String: f.srcTgtID, Valid: true},
			DataGeneration: pgtype.Int4{Int32: 1, Valid: true},
		}); err != nil {
			return err
		}
		if withSourceNodeLease {
			nodeID := ids.New(ids.Node)
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n1')`, nodeID, f.tenantID, f.srcTgtID); err != nil {
				return err
			}
			if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID:                ids.New(ids.NodeMigrationLease),
				TenantID:          f.tenantID,
				OriginalProjectID: f.projID,
				ProjectID:         pgtype.Text{String: f.projID, Valid: true},
				InstanceID:        f.instID,
				MigrationID:       f.migID,
				TargetID:          f.srcTgtID,
				NodeID:            nodeID,
				Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
				State:             "sealed_with_digest",
				FenceSeq:          1,
				ComputeReleased:   false,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed migration fixture: %v", err)
	}
	return f
}

func TestTargetMigrationWorkerEndToEndPG(t *testing.T) {
	t.Parallel()
	db, logger := startQueueDB(t)
	ctx := context.Background()

	t.Run("online migration cutover activates destination and revokes source tokens", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f.snapID, destPlacementID: f.dstPlmID})

		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration: %v", err)
		}

		err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			mig, err := q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			if err != nil {
				return err
			}
			if mig.Phase != string(domain.MigrationPhaseSucceeded) || !mig.CompletedAt.Valid || mig.SourceSealedVolumeDigest != "sha256:seal-ok" {
				t.Fatalf("migration state = %q completed=%v digest=%q", mig.Phase, mig.CompletedAt.Valid, mig.SourceSealedVolumeDigest)
			}
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantID, ID: f.instID})
			if err != nil {
				return err
			}
			if inst.State != string(domain.StateRunning) || inst.TargetID.String != f.dstTgtID || inst.DataGeneration != 2 || inst.ActiveMigrationID.Valid {
				t.Fatalf("instance after cutover: state=%s target=%s gen=%d activeMig=%v", inst.State, inst.TargetID.String, inst.DataGeneration, inst.ActiveMigrationID)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var tokExpires time.Time
		var srcRole, dstRole, certSerial, certV1Serial string
		err = db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT expires_at FROM instance_tunnel_tokens WHERE id = $1`, f.tokID).Scan(&tokExpires); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT role FROM sandbox_instance_placements WHERE id = $1`, f.srcPlmID).Scan(&srcRole); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT tunnel_cert_serial, tunnel_cert_v1_serial FROM agent_instances WHERE id = $1`, f.instID).Scan(&certSerial, &certV1Serial); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT role FROM sandbox_instance_placements WHERE id = $1`, f.dstPlmID).Scan(&dstRole)
		})
		if err != nil {
			t.Fatal(err)
		}
		if certSerial != "" || certV1Serial != "" {
			t.Fatalf("stale source cert serial must be cleared at cutover, got serial=%q v1=%q", certSerial, certV1Serial)
		}
		if tokExpires.After(time.Unix(1, 0).UTC()) {
			t.Fatalf("stale source token expires_at = %v, want <= 1970-01-01", tokExpires)
		}
		if srcRole != "retired_awaiting_recovery_release" || dstRole != "active" {
			t.Fatalf("placement roles src=%q dst=%q", srcRole, dstRole)
		}
		var d149Kinds []string
		err = db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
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
				if tid != f.tenantID || rtype != audit.ResourceTypeTarget || rid == "" {
					return fmt.Errorf("invalid D-149 audit header: tenant=%q type=%q id=%q", tid, rtype, rid)
				}
				var params map[string]any
				if uerr := json.Unmarshal(raw, &params); uerr != nil {
					return uerr
				}
				d149Kinds = append(d149Kinds, fmt.Sprint(params["action_kind"])+":"+fmt.Sprint(params["outcome"]))
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(d149Kinds) < 3 {
			t.Fatalf("expected provision/retire/start D-149 audits on online migration, got %v", d149Kinds)
		}
	})

	t.Run("offline_park writes 3-anchor clean proof and parks stopped", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOfflinePark, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		wm := domain.CleanBootWatermark{ComputeObjectID: "ctr-park-1", MonotonicBootSeq: 1, LastStartedAt: time.Now().UTC().Truncate(time.Millisecond)}
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f.snapID, destPlacementID: f.dstPlmID, parkWatermark: wm})

		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration offline_park: %v", err)
		}
		err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantID, ID: f.instID})
			if err != nil {
				return err
			}
			if inst.State != string(domain.StateStopped) || inst.DirtySinceVerifiedSnapshot || inst.VerifiedCleanSnapshotID.String != f.snapID || inst.VerifiedCleanBootMarker.String != wm.Canonical() {
				t.Fatalf("offline_park instance proof mismatch: state=%s dirty=%v snap=%q marker=%q",
					inst.State, inst.DirtySinceVerifiedSnapshot, inst.VerifiedCleanSnapshotID.String, inst.VerifiedCleanBootMarker.String)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("activation_failed supports retry and abandon_failed_migration_activation", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		drv := &fakeMigrationDriver{db: db, captureSnapID: f.snapID, destPlacementID: f.dstPlmID, failActivate: true}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(drv)

		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration failActivate: %v", err)
		}
		if _, err := c.RetryFailedMigrationActivation(ctx, f.tenantID, f.instID); err != nil {
			t.Fatalf("RetryFailedMigrationActivation: %v", err)
		}
		drv.failActivate = false
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration after retry: %v", err)
		}

		f2 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f2.snapID, destPlacementID: f2.dstPlmID, failActivate: true})
		if err := c.DriveTargetMigration(ctx, f2.tenantID, f2.migID); err != nil {
			t.Fatalf("DriveTargetMigration f2: %v", err)
		}
		if err := c.AbandonFailedMigrationActivation(ctx, f2.tenantID, f2.instID, f2.userID, "manual rebuild"); err != nil {
			t.Fatalf("AbandonFailedMigrationActivation: %v", err)
		}
		err := db.WithScope(ctx, store.Scope{TenantID: f2.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			mig, err := q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f2.tenantID, ID: f2.migID})
			if err != nil {
				return err
			}
			if mig.Phase != string(domain.MigrationPhaseAbandonedToRebuild) || !mig.CompletedAt.Valid {
				t.Fatalf("abandoned migration phase=%q completed=%v", mig.Phase, mig.CompletedAt.Valid)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("quarantined source lease blocks rollback source contact (0-Q)", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, true)
		drv := &fakeMigrationDriver{db: db, captureSnapID: f.snapID, destPlacementID: f.dstPlmID, sourceModifiedPost: true}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(drv)

		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration quarantined: %v", err)
		}
		if drv.restoreSourceCalls.Load() != 0 {
			t.Fatalf("expected 0 source rollback contacts under 0-Q quarantine, got %d", drv.restoreSourceCalls.Load())
		}
		if drv.cleanupCandidateCall.Load() != 1 {
			t.Fatalf("expected candidate cleanup once, got %d", drv.cleanupCandidateCall.Load())
		}
		err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			mig, err := q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			if err != nil {
				return err
			}
			if mig.Phase != string(domain.MigrationPhaseFailed) {
				t.Fatalf("quarantined migration phase=%q, want failed", mig.Phase)
			}
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: f.tenantID, ID: f.instID})
			if err != nil {
				return err
			}
			if inst.State != string(domain.StateFailed) {
				t.Fatalf("quarantined instance state=%q, want failed", inst.State)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("node_to_node_migration_with_verified_candidate_and_source_seal_succeeds", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNodeID := ids.New(ids.Node)
		dstNodeID := ids.New(ids.Node)
		srcLeaseID := ids.New(ids.NodeMigrationLease)
		candLeaseID := ids.New(ids.NodeMigrationLease)
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id IN ($1, $2)`, f.srcPlmID, f.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-src'), ($4, $2, $5, 'n-dst')`,
				srcNodeID, f.tenantID, f.srcTgtID, dstNodeID, f.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_node_id = $2 WHERE id = $1`, f.migID, srcNodeID); err != nil {
				return err
			}
			if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: srcLeaseID, TenantID: f.tenantID, OriginalProjectID: f.projID, ProjectID: pgtype.Text{String: f.projID, Valid: true},
				InstanceID: f.instID, MigrationID: f.migID, TargetID: f.srcTgtID, NodeID: srcNodeID,
				Role: "SOURCE_CUTOVER_SEAL_VERIFY", State: "sealed_with_digest", FenceSeq: 1,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE node_migration_leases SET expected_volume_digest = 'sha256:seal-ok' WHERE id = $1`, srcLeaseID); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: candLeaseID, TenantID: f.tenantID, OriginalProjectID: f.projID, ProjectID: pgtype.Text{String: f.projID, Valid: true},
				InstanceID: f.instID, MigrationID: f.migID, TargetID: f.dstTgtID, NodeID: dstNodeID,
				Role: "CANDIDATE_RESTORE_ONLY", State: "active_restore", FenceSeq: 1,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		drv := &fakeMigrationDriver{db: db, captureSnapID: f.snapID, destNodeID: dstNodeID, destNodeLeaseID: candLeaseID}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(drv)
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration node-to-node: %v", err)
		}
		var phase, candRole, srcRole string
		err = db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&phase); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT role FROM node_migration_leases WHERE id = $1`, candLeaseID).Scan(&candRole); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT role FROM node_migration_leases WHERE id = $1`, srcLeaseID).Scan(&srcRole)
		})
		if err != nil {
			t.Fatal(err)
		}
		if phase != string(domain.MigrationPhaseSucceeded) || candRole != "CANDIDATE_ACTIVATE" || srcRole != "RETIRED_SOURCE_CLEANUP" {
			t.Fatalf("node-to-node cutover mismatch: phase=%q candRole=%q srcRole=%q", phase, candRole, srcRole)
		}
	})

	t.Run("cutover_rejects_provisioning_candidate_node_lease_independently", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		dstNodeID := ids.New(ids.Node)
		candLeaseID := ids.New(ids.NodeMigrationLease)
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id = $1`, f.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-dst2')`, dstNodeID, f.tenantID, f.dstTgtID); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: candLeaseID, TenantID: f.tenantID, OriginalProjectID: f.projID, ProjectID: pgtype.Text{String: f.projID, Valid: true},
				InstanceID: f.instID, MigrationID: f.migID, TargetID: f.dstTgtID, NodeID: dstNodeID,
				Role: "CANDIDATE_RESTORE_ONLY", State: "provisioning", FenceSeq: 1,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f.snapID, destNodeID: dstNodeID, destNodeLeaseID: candLeaseID})
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration: %v", err)
		}
		var phase, errCode string
		err = db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT phase, last_error_code FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&phase, &errCode)
		})
		if err != nil {
			t.Fatal(err)
		}
		if phase != string(domain.MigrationPhaseFailed) || errCode != "CUTOVER_CANDIDATE_MISSING" {
			t.Fatalf("provisioning candidate lease got phase=%q code=%q, want failed/CUTOVER_CANDIDATE_MISSING", phase, errCode)
		}
	})

	t.Run("cutover_rejects_null_candidate_node_lease_id_and_missing_node_source_seal", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		dstNodeID := ids.New(ids.Node)
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id = $1`, f.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-dst3')`, dstNodeID, f.tenantID, f.dstTgtID); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: ids.New(ids.NodeMigrationLease), TenantID: f.tenantID, OriginalProjectID: f.projID, ProjectID: pgtype.Text{String: f.projID, Valid: true},
				InstanceID: f.instID, MigrationID: f.migID, TargetID: f.dstTgtID, NodeID: dstNodeID,
				Role: "CANDIDATE_RESTORE_ONLY", State: "active_restore", FenceSeq: 1,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f.snapID, destNodeID: dstNodeID})
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration null lease id: %v", err)
		}
		var code1 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error_code FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&code1)
		}); err != nil {
			t.Fatal(err)
		}
		if code1 != "CUTOVER_CANDIDATE_INVALID" {
			t.Fatalf("null candidate_node_lease_id got code=%q, want CUTOVER_CANDIDATE_INVALID", code1)
		}

		f2 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNodeID := ids.New(ids.Node)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-src-missing-seal')`, srcNodeID, f2.tenantID, f2.srcTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_node_id = $2 WHERE id = $1`, f2.migID, srcNodeID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f2.snapID, destPlacementID: f2.dstPlmID})
		if err := c.DriveTargetMigration(ctx, f2.tenantID, f2.migID); err != nil {
			t.Fatalf("DriveTargetMigration missing source seal: %v", err)
		}
		var code2 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f2.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error_code FROM instance_target_migrations WHERE id = $1`, f2.migID).Scan(&code2)
		}); err != nil {
			t.Fatal(err)
		}
		if code2 != "CUTOVER_SOURCE_SEAL_MISSING" {
			t.Fatalf("missing node source seal got code=%q, want CUTOVER_SOURCE_SEAL_MISSING", code2)
		}
	})

	t.Run("fresh_capture_invalid_clean_proof_and_expired_verify_deadline_blocked", func(t *testing.T) {
		f1 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f1.snapID, captureCleanInvalid: true, destPlacementID: f1.dstPlmID})
		if err := c.DriveTargetMigration(ctx, f1.tenantID, f1.migID); err != nil {
			t.Fatalf("DriveTargetMigration invalid clean proof: %v", err)
		}
		var code1 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f1.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error_code FROM instance_target_migrations WHERE id = $1`, f1.migID).Scan(&code1)
		}); err != nil {
			t.Fatal(err)
		}
		if code1 != "CAPTURE_CLEAN_PROOF_INVALID" {
			t.Fatalf("invalid clean proof code=%q, want CAPTURE_CLEAN_PROOF_INVALID", code1)
		}

		f2 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		past := time.Now().UTC().Add(-5 * time.Second)
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, captureSnapID: f2.snapID, destPlacementID: f2.dstPlmID, verifyDeadline: &past})
		if err := c.DriveTargetMigration(ctx, f2.tenantID, f2.migID); err != nil {
			t.Fatalf("DriveTargetMigration expired deadline: %v", err)
		}
		var code2 string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f2.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error_code FROM instance_target_migrations WHERE id = $1`, f2.migID).Scan(&code2)
		}); err != nil {
			t.Fatal(err)
		}
		if code2 != "VERIFY_DEADLINE_EXPIRED" {
			t.Fatalf("expired verify deadline code=%q, want VERIFY_DEADLINE_EXPIRED", code2)
		}
	})

	t.Run("explicit_snapshot_preserves_sandbox_and_node_sources_under_manual_protection", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET rpo_mode = 'explicit_snapshot', source_clean_snapshot_id = $2 WHERE id = $1`, f.migID, f.snapID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		empty := ""
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, destPlacementID: f.dstPlmID, verifyDigestOverride: &empty})
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration explicit_snapshot sandbox: %v", err)
		}
		var retained bool
		var reason, cleanState string
		var supSnap pgtype.Text
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				SELECT retained_for_manual_recovery, retirement_reason, cleanup_state, superseded_backup_snapshot_id
				FROM sandbox_instance_placements WHERE id = $1`, f.srcPlmID).Scan(&retained, &reason, &cleanState, &supSnap)
		}); err != nil {
			t.Fatal(err)
		}
		if !retained || reason != "d079_explicit_snapshot_migration_source" || cleanState != "pending_confirm" || supSnap.Valid {
			t.Fatalf("explicit_snapshot sandbox source mismatch: retained=%v reason=%q clean=%q supSnap=%v", retained, reason, cleanState, supSnap)
		}

		f2 := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNodeID := ids.New(ids.Node)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id = $1`, f2.srcPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-explicit-src')`, srcNodeID, f2.tenantID, f2.srcTgtID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET rpo_mode = 'explicit_snapshot', source_clean_snapshot_id = $2, source_node_id = $3 WHERE id = $1`, f2.migID, f2.snapID, srcNodeID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, destPlacementID: f2.dstPlmID, verifyDigestOverride: &empty})
		if err := c.DriveTargetMigration(ctx, f2.tenantID, f2.migID); err != nil {
			t.Fatalf("DriveTargetMigration explicit_snapshot node: %v", err)
		}
		var leaseRole, leaseState string
		var compRel bool
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f2.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
				SELECT role, state, compute_released
				FROM node_migration_leases WHERE migration_id = $1 AND node_id = $2`, f2.migID, srcNodeID).Scan(&leaseRole, &leaseState, &compRel)
		}); err != nil {
			t.Fatal(err)
		}
		if leaseRole != "RETIRED_SOURCE_CLEANUP" || leaseState != "quarantined_post_cutover_modified" || compRel {
			t.Fatalf("explicit_snapshot node source mismatch: role=%q state=%q compRel=%v", leaseRole, leaseState, compRel)
		}
	})

	t.Run("expired_cutover_clears_stale_digest_blocks_empty_reverify_and_clamps_24h_deadline", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		farFuture := time.Now().UTC().Add(24 * time.Hour)
		drv := &fakeMigrationDriver{captureSnapID: f.snapID, destPlacementID: f.dstPlmID, verifyDeadline: &farFuture}
		var mig sqlc.InstanceTargetMigration
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET phase = 'verify_candidate', source_clean_snapshot_id = $2, source_clean_proof_valid = true, candidate_placement_id = $3
				WHERE id = $1`, f.migID, f.snapID, f.dstPlmID); err != nil {
				return err
			}
			var err error
			mig, err = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.stepMigrationVerifyCandidate(ctx, drv, mig); err != nil {
			t.Fatalf("stepMigrationVerifyCandidate 24h clamp: %v", err)
		}
		var storedDeadline time.Time
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT verify_deadline_at FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&storedDeadline)
		}); err != nil {
			t.Fatal(err)
		}
		if time.Until(storedDeadline) > MigrationVerifyMaxWindow+5*time.Second {
			t.Fatalf("24h deadline was not clamped to max window: remaining=%v", time.Until(storedDeadline))
		}

		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verify_deadline_at = clock_timestamp() + interval '500 milliseconds'
				WHERE id = $1`, f.migID); err != nil {
				return err
			}
			var err error
			mig, err = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.stepMigrationAtomicCutover(ctx, mig); err != nil {
			t.Fatalf("stepMigrationAtomicCutover within safety margin: %v", err)
		}
		var phase, digest string
		var instTarget string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT phase, source_sealed_volume_digest FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&phase, &digest); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT target_id FROM agent_instances WHERE id = $1`, f.instID).Scan(&instTarget)
		}); err != nil {
			t.Fatal(err)
		}
		if phase != string(domain.MigrationPhaseVerifyCandidate) || digest != "" || instTarget != f.srcTgtID {
			t.Fatalf("expired cutover must rollback and clear stale digest: phase=%q digest=%q instTarget=%q", phase, digest, instTarget)
		}

		empty := ""
		drv.verifyDigestOverride = &empty
		if err := db.WithScope(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			mig, err = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := c.stepMigrationVerifyCandidate(ctx, drv, mig); err != nil {
			t.Fatalf("stepMigrationVerifyCandidate empty digest reverify: %v", err)
		}
		var reverifyCode string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT last_error_code FROM instance_target_migrations WHERE id = $1`, f.migID).Scan(&reverifyCode)
		}); err != nil {
			t.Fatal(err)
		}
		if reverifyCode != "VERIFY_SEAL_DIGEST_MISSING" {
			t.Fatalf("empty reverify digest code=%q, want VERIFY_SEAL_DIGEST_MISSING", reverifyCode)
		}
	})

	t.Run("cutover_unconditionally_rejects_empty_restore_proof_and_zero_seq", func(t *testing.T) {
		fSbx := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, skipRestoreProof: true, captureSnapID: fSbx.snapID, destPlacementID: fSbx.dstPlmID})
		if err := c.DriveTargetMigration(ctx, fSbx.tenantID, fSbx.migID); err != nil {
			t.Fatalf("DriveTargetMigration sandbox empty proof: %v", err)
		}
		var phaseSbx, codeSbx string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fSbx.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT phase, last_error_code FROM instance_target_migrations WHERE id = $1`, fSbx.migID).Scan(&phaseSbx, &codeSbx)
		}); err != nil {
			t.Fatal(err)
		}
		if phaseSbx != string(domain.MigrationPhaseFailed) || codeSbx != "CUTOVER_RESTORE_PROOF_MISMATCH" {
			t.Fatalf("sandbox empty restore proof got phase=%q code=%q, want failed/CUTOVER_RESTORE_PROOF_MISMATCH", phaseSbx, codeSbx)
		}

		fNode := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		srcNodeID := ids.New(ids.Node)
		dstNodeID := ids.New(ids.Node)
		srcLeaseID := ids.New(ids.NodeMigrationLease)
		candLeaseID := ids.New(ids.NodeMigrationLease)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id IN ($1, $2)`, fNode.srcPlmID, fNode.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-src-ep'), ($4, $2, $5, 'n-dst-ep')`,
				srcNodeID, fNode.tenantID, fNode.srcTgtID, dstNodeID, fNode.dstTgtID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET source_node_id = $2 WHERE id = $1`, fNode.migID, srcNodeID); err != nil {
				return err
			}
			if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: srcLeaseID, TenantID: fNode.tenantID, OriginalProjectID: fNode.projID, ProjectID: pgtype.Text{String: fNode.projID, Valid: true},
				InstanceID: fNode.instID, MigrationID: fNode.migID, TargetID: fNode.srcTgtID, NodeID: srcNodeID,
				Role: "SOURCE_CUTOVER_SEAL_VERIFY", State: "sealed_with_digest", FenceSeq: 1,
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE node_migration_leases SET expected_volume_digest = 'sha256:seal-ok' WHERE id = $1`, srcLeaseID); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID: candLeaseID, TenantID: fNode.tenantID, OriginalProjectID: fNode.projID, ProjectID: pgtype.Text{String: fNode.projID, Valid: true},
				InstanceID: fNode.instID, MigrationID: fNode.migID, TargetID: fNode.dstTgtID, NodeID: dstNodeID,
				Role: "CANDIDATE_RESTORE_ONLY", State: "active_restore", FenceSeq: 1,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		c.SetMigrationDriver(&fakeMigrationDriver{db: db, skipRestoreProof: true, captureSnapID: fNode.snapID, destNodeID: dstNodeID, destNodeLeaseID: candLeaseID})
		if err := c.DriveTargetMigration(ctx, fNode.tenantID, fNode.migID); err != nil {
			t.Fatalf("DriveTargetMigration node empty proof: %v", err)
		}
		var phaseNode, codeNode string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: fNode.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT phase, last_error_code FROM instance_target_migrations WHERE id = $1`, fNode.migID).Scan(&phaseNode, &codeNode)
		}); err != nil {
			t.Fatal(err)
		}
		if phaseNode != string(domain.MigrationPhaseFailed) || codeNode != "CUTOVER_RESTORE_PROOF_MISMATCH" {
			t.Fatalf("node empty restore proof got phase=%q code=%q, want failed/CUTOVER_RESTORE_PROOF_MISMATCH", phaseNode, codeNode)
		}
	})

	t.Run("byoc_cloudvm_source_retires_pending_confirm_and_pins_copy_proof_while_non_byoc_does_not", func(t *testing.T) {
		cases := []struct {
			name            string
			driver          string
			explicit        bool
			wantRole        string
			wantCleanup     string
			wantPinSnap     bool
			wantRetainedRec bool
		}{
			{
				name:        "aliyun_ecs_fresh",
				driver:      domain.CloudVMDriverAliyunECS,
				wantRole:    "retired_byoc_pending_confirm",
				wantCleanup: "pending_confirm",
				wantPinSnap: true,
			},
			{
				name:        "aws_ec2_fresh",
				driver:      domain.CloudVMDriverAWSEC2,
				wantRole:    "retired_byoc_pending_confirm",
				wantCleanup: "pending_confirm",
				wantPinSnap: true,
			},
			{
				name:        "gcp_gce_fresh",
				driver:      domain.CloudVMDriverGCPGCE,
				wantRole:    "retired_byoc_pending_confirm",
				wantCleanup: "pending_confirm",
				wantPinSnap: true,
			},
			{
				name:        "azure_vm_fresh",
				driver:      domain.CloudVMDriverAzureVM,
				wantRole:    "retired_byoc_pending_confirm",
				wantCleanup: "pending_confirm",
				wantPinSnap: true,
			},
			{
				name:            "aws_ec2_explicit_snapshot",
				driver:          domain.CloudVMDriverAWSEC2,
				explicit:        true,
				wantRole:        "retired_byoc_pending_confirm",
				wantCleanup:     "pending_confirm",
				wantRetainedRec: true,
			},
			{
				name:        "e2b_non_byoc_fresh",
				driver:      domain.SandboxDriverE2B,
				wantRole:    "retired_awaiting_recovery_release",
				wantCleanup: "none",
				wantPinSnap: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
				if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `UPDATE execution_targets SET type = 'sandbox' WHERE id = $1`, f.srcTgtID); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `
						INSERT INTO target_sandbox_configs (target_id, tenant_id, driver, hosting, endpoint, sandbox_url, egress_policy, max_concurrency, region, data_processor, extra_options)
						VALUES ($1, $2, $3, 'saas', 'https://api.example.com', 'https://api.example.com', 'sandbox', 10, 'us-east', 'Test', '{}'::jsonb)`,
						f.srcTgtID, f.tenantID, tc.driver); err != nil {
						return err
					}
					if tc.explicit {
						if _, err := tx.Exec(ctx, `UPDATE instance_target_migrations SET rpo_mode = 'explicit_snapshot', source_clean_snapshot_id = $2 WHERE id = $1`, f.migID, f.snapID); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}

				c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
				drv := &fakeMigrationDriver{db: db, captureSnapID: f.snapID, destPlacementID: f.dstPlmID}
				if tc.explicit {
					empty := ""
					drv.verifyDigestOverride = &empty
				}
				c.SetMigrationDriver(drv)
				if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
					t.Fatalf("DriveTargetMigration(%s): %v", tc.driver, err)
				}

				var role, cleanupState string
				var retained bool
				var pinSnap, supSnap pgtype.Text
				if err := db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
					return tx.QueryRow(ctx, `
						SELECT role, cleanup_state, retained_for_manual_recovery, copy_proof_pin_snapshot_id, superseded_backup_snapshot_id
						FROM sandbox_instance_placements WHERE id = $1`, f.srcPlmID).Scan(&role, &cleanupState, &retained, &pinSnap, &supSnap)
				}); err != nil {
					t.Fatal(err)
				}
				if role != tc.wantRole || cleanupState != tc.wantCleanup || retained != tc.wantRetainedRec {
					t.Fatalf("driver=%s retirement mismatch: role=%q cleanup=%q retained=%v, want role=%q cleanup=%q retained=%v",
						tc.driver, role, cleanupState, retained, tc.wantRole, tc.wantCleanup, tc.wantRetainedRec)
				}
				if tc.wantPinSnap {
					if !pinSnap.Valid || pinSnap.String != f.snapID || !supSnap.Valid || supSnap.String != f.snapID {
						t.Fatalf("driver=%s expected pinned snapshot %q, got pin=%+v sup=%+v", tc.driver, f.snapID, pinSnap, supSnap)
					}
				} else if pinSnap.Valid {
					t.Fatalf("driver=%s unexpected copy_proof_pin_snapshot_id=%q", tc.driver, pinSnap.String)
				}
			})
		}
	})
}
