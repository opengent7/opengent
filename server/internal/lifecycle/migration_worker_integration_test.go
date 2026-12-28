//go:build integration

package lifecycle

import (
	"context"
	"errors"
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
	captureSnapID        string
	destPlacementID      string
	sourceModifiedPost   bool
	failActivate         bool
	parkWatermark        domain.CleanBootWatermark
	restoreSourceCalls   atomic.Int32
	cleanupCandidateCall atomic.Int32
}

func (f *fakeMigrationDriver) FreezeAndCaptureSource(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
	return MigrationCaptureResult{SnapshotID: f.captureSnapID, CleanProofValid: true}, nil
}

func (f *fakeMigrationDriver) ProvisionCandidate(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error) {
	return MigrationCandidateProvisionResult{DestinationPlacementID: f.destPlacementID}, nil
}

func (f *fakeMigrationDriver) RestoreCandidate(_ context.Context, _ sqlc.InstanceTargetMigration) error {
	return nil
}

func (f *fakeMigrationDriver) VerifyCandidateAndSourceSeal(_ context.Context, _ sqlc.InstanceTargetMigration) (MigrationVerifyResult, error) {
	return MigrationVerifyResult{
		SourceSealDigest:       "sha256:seal-ok",
		SourceModifiedPostSeal: f.sourceModifiedPost,
		VerifyDeadline:         time.Now().UTC().Add(30 * time.Second),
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

func (f *fakeMigrationDriver) RestoreSourceAfterRollback(_ context.Context, _ sqlc.InstanceTargetMigration) error {
	f.restoreSourceCalls.Add(1)
	return nil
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
			INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, data_generation, last_allocated_data_generation, active_migration_id)
			VALUES ($1, $2, $3, $4, 'inst', 'rebuilding', 'running', $5, 'small', 2000, 4000000000, 10000000000, $6, 'example.com/rt:mig', 1, 1, $7)`,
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
	db, logger := startQueueDB(t)
	ctx := context.Background()

	t.Run("online migration cutover activates destination and revokes source tokens", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(&fakeMigrationDriver{captureSnapID: f.snapID, destPlacementID: f.dstPlmID})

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
		var srcRole, dstRole string
		err = db.WithScopeTx(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT expires_at FROM instance_tunnel_tokens WHERE id = $1`, f.tokID).Scan(&tokExpires); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT role FROM sandbox_instance_placements WHERE id = $1`, f.srcPlmID).Scan(&srcRole); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT role FROM sandbox_instance_placements WHERE id = $1`, f.dstPlmID).Scan(&dstRole)
		})
		if err != nil {
			t.Fatal(err)
		}
		if tokExpires.After(time.Unix(1, 0).UTC()) {
			t.Fatalf("stale source token expires_at = %v, want <= 1970-01-01", tokExpires)
		}
		if srcRole != "retired_awaiting_recovery_release" || dstRole != "active" {
			t.Fatalf("placement roles src=%q dst=%q", srcRole, dstRole)
		}
	})

	t.Run("offline_park writes 3-anchor clean proof and parks stopped", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOfflinePark, false)
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		wm := domain.CleanBootWatermark{ComputeObjectID: "ctr-park-1", MonotonicBootSeq: 1, LastStartedAt: time.Now().UTC().Truncate(time.Millisecond)}
		c.SetMigrationDriver(&fakeMigrationDriver{captureSnapID: f.snapID, destPlacementID: f.dstPlmID, parkWatermark: wm})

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
		drv := &fakeMigrationDriver{captureSnapID: f.snapID, destPlacementID: f.dstPlmID, failActivate: true}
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
		c.SetMigrationDriver(&fakeMigrationDriver{captureSnapID: f2.snapID, destPlacementID: f2.dstPlmID, failActivate: true})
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
		drv := &fakeMigrationDriver{captureSnapID: f.snapID, destPlacementID: f.dstPlmID, sourceModifiedPost: true}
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

	t.Run("cutover rejects unverified provisioning candidate node lease and mismatched seal digest", func(t *testing.T) {
		f := seedMigrationFixture(t, db, domain.MigrationActivationOnline, true)
		dstNodeID := ids.New(ids.Node)
		candLeaseID := ids.New(ids.NodeMigrationLease)
		err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sandbox_instance_placements SET finished_at = now(), role = 'retired_terminal' WHERE id = $1`, f.dstPlmID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO target_nodes (id, tenant_id, target_id, hostname) VALUES ($1, $2, $3, 'n-dst')`, dstNodeID, f.tenantID, f.dstTgtID); err != nil {
				return err
			}
			_, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID:                candLeaseID,
				TenantID:          f.tenantID,
				OriginalProjectID: f.projID,
				ProjectID:         pgtype.Text{String: f.projID, Valid: true},
				InstanceID:        f.instID,
				MigrationID:       f.migID,
				TargetID:          f.dstTgtID,
				NodeID:            dstNodeID,
				Role:              "CANDIDATE_RESTORE_ONLY",
				State:             "provisioning",
				FenceSeq:          1,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		drv := &fakeMigrationDriver{captureSnapID: f.snapID}
		c := NewController(Options{Logger: logger, Store: db, Audit: audit.NewRecorder(clock.Real{})})
		c.SetMigrationDriver(drv)
		if err := c.DriveTargetMigration(ctx, f.tenantID, f.migID); err != nil {
			t.Fatalf("DriveTargetMigration unverified lease: %v", err)
		}
		err = db.WithScope(ctx, store.Scope{TenantID: f.tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			mig, err := q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{TenantID: f.tenantID, ID: f.migID})
			if err != nil {
				return err
			}
			if mig.Phase != string(domain.MigrationPhaseFailed) {
				t.Fatalf("unverified candidate lease phase=%q, want failed", mig.Phase)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
