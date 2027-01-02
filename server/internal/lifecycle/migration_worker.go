package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const QueueTargetMigrationV1 = "target_migration_v1"

const targetMigrationWorkers = 8

const (
	TargetMigrationSweepInterval = time.Minute
	MigrationVerifyMaxWindow     = 30 * time.Second
	MigrationCutoverSafetyMargin = 2 * time.Second
)

var errCutoverVerifyDeadlineExpired = errors.New("cutover verify deadline expired")

type TargetMigrationArgs struct {
	TenantID    string `json:"tenant_id"`
	MigrationID string `json:"migration_id"`
}

func (TargetMigrationArgs) Kind() string { return "target_migration" }

func (TargetMigrationArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueueTargetMigrationV1,
		MaxAttempts: 25,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByQueue: true, ByState: liveOperationJobStates},
	}
}

type TargetMigrationSweepArgs struct{}

func (TargetMigrationSweepArgs) Kind() string { return "target_migration_sweep" }

func (TargetMigrationSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueuePeriodicFast,
		MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: liveOperationJobStates,
		},
	}
}

func (q *Queue) EnqueueTargetMigration(ctx context.Context, tenantID, migrationID string) error {
	if q == nil || q.client == nil {
		return nil
	}
	_, err := q.client.Insert(ctx, TargetMigrationArgs{TenantID: tenantID, MigrationID: migrationID}, nil)
	return err
}

type targetMigrationWorker struct {
	river.WorkerDefaults[TargetMigrationArgs]
	c *Controller
}

func (w *targetMigrationWorker) Work(ctx context.Context, job *river.Job[TargetMigrationArgs]) error {
	return w.c.DriveTargetMigration(ctx, job.Args.TenantID, job.Args.MigrationID)
}

type targetMigrationSweepWorker struct {
	river.WorkerDefaults[TargetMigrationSweepArgs]
	c *Controller
}

func (w *targetMigrationSweepWorker) Work(ctx context.Context, _ *river.Job[TargetMigrationSweepArgs]) error {
	return w.c.SweepOpenTargetMigrations(ctx)
}

type MigrationCaptureResult struct {
	SnapshotID      string
	CleanProofValid bool
}

type MigrationCandidateProvisionResult struct {
	DestinationPlacementID string
	DestinationNodeID      string
	DestinationNodeLeaseID string
}

type MigrationVerifyResult struct {
	SourceSealDigest       string
	SourceModifiedPostSeal bool
	SourceIdentityMismatch bool
	VerifyDeadline         time.Time
}

type MigrationRollbackResult struct {
	VerifiedState domain.InstanceState
}

type MigrationDriver interface {
	FreezeAndCaptureSource(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error)
	ProvisionCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error)
	RestoreCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error
	VerifyCandidateAndSourceSeal(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationVerifyResult, error)
	ActivateDestination(ctx context.Context, mig sqlc.InstanceTargetMigration) error
	ParkDestinationOffline(ctx context.Context, mig sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error)
	CleanupCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error
	RestoreSourceAfterRollback(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationRollbackResult, error)
}

var ErrMigrationDriverNotConfigured = errors.New("target migration driver is not configured")

func (c *Controller) SetMigrationDriver(d MigrationDriver) { c.migrationDriver = d }

func (c *Controller) SweepOpenTargetMigrations(ctx context.Context) error {
	if c == nil || c.o.Store == nil || c.queue == nil {
		return nil
	}
	afterID := ""
	for {
		var batch []sqlc.InstanceTargetMigration
		err := c.o.Store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var qerr error
			batch, qerr = q.ListOpenTargetMigrations(ctx, sqlc.ListOpenTargetMigrationsParams{
				AfterID:   afterID,
				PageLimit: 100,
			})
			return qerr
		})
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		items := make([]TargetMigrationArgs, 0, len(batch))
		for _, m := range batch {
			afterID = m.ID
			phase := domain.MigrationPhase(m.Phase)
			if phase.IsTerminal() || phase == domain.MigrationPhaseActivationFailed {
				continue
			}
			items = append(items, TargetMigrationArgs{TenantID: m.TenantID, MigrationID: m.ID})
		}
		if len(items) > 0 {
			_ = c.queue.EnqueueTargetMigrations(ctx, items)
		}
		if len(batch) < 100 {
			return nil
		}
	}
}

func (c *Controller) DriveTargetMigration(ctx context.Context, tenantID, migrationID string) error {
	if c == nil || c.o.Store == nil {
		return ErrMigrationDriverNotConfigured
	}
	for range 16 {
		done, err := c.stepTargetMigration(ctx, tenantID, migrationID)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
	return nil
}

func (c *Controller) stepTargetMigration(ctx context.Context, tenantID, migrationID string) (bool, error) {
	var mig sqlc.InstanceTargetMigration
	var cancelRequested bool
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		mig, qerr = q.GetInstanceTargetMigration(ctx, sqlc.GetInstanceTargetMigrationParams{
			TenantID: tenantID,
			ID:       migrationID,
		})
		if qerr != nil {
			return qerr
		}
		if op, oerr := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tenantID, ID: mig.OperationID}); oerr == nil {
			cancelRequested = op.CancelRequestedAt.Valid
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return true, nil
		}
		return false, err
	}
	phase := domain.MigrationPhase(mig.Phase)
	if mig.CompletedAt.Valid || phase.IsTerminal() || phase == domain.MigrationPhaseActivationFailed {
		return true, nil
	}
	if cancelRequested && phase.IsPreCutover() && phase != domain.MigrationPhaseRollbackSource {
		if err := c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "CANCELLED", "migration cancelled before cutover"); err != nil {
			return false, err
		}
		return false, nil
	}
	drv := c.migrationDriver
	if drv == nil {
		return true, ErrMigrationDriverNotConfigured
	}

	switch phase {
	case domain.MigrationPhasePending, domain.MigrationPhaseFreezeAndCapture:
		return false, c.stepMigrationFreezeAndCapture(ctx, drv, mig)
	case domain.MigrationPhaseProvisionCandidate:
		return false, c.stepMigrationProvisionCandidate(ctx, drv, mig)
	case domain.MigrationPhaseRestoreCandidate:
		return false, c.stepMigrationRestoreCandidate(ctx, drv, mig)
	case domain.MigrationPhaseVerifyCandidate:
		return false, c.stepMigrationVerifyCandidate(ctx, drv, mig)
	case domain.MigrationPhaseAtomicCutover:
		return false, c.stepMigrationAtomicCutover(ctx, mig)
	case domain.MigrationPhaseActivatingDestination:
		return true, c.stepMigrationActivateDestination(ctx, drv, mig)
	case domain.MigrationPhaseParkingDestination:
		return true, c.stepMigrationParkDestination(ctx, drv, mig)
	case domain.MigrationPhaseRollbackSource:
		return true, c.stepMigrationRollbackSource(ctx, drv, mig, cancelRequested)
	default:
		return true, fmt.Errorf("unknown migration phase %q", mig.Phase)
	}
}

func (c *Controller) stepMigrationFreezeAndCapture(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	rpo := domain.MigrationRPOMode(mig.RpoMode)
	switch rpo {
	case domain.MigrationRPOVerifiedExistingClean:
		if !mig.SourceCleanProofValid || !mig.SourceCleanSnapshotID.Valid || mig.SourceCleanSnapshotID.String == "" {
			return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "CLEAN_PROOF_INVALID", "verified clean snapshot proof missing")
		}
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseProvisionCandidate, "", "")
	case domain.MigrationRPOExplicitSnapshot:
		if !mig.SourceCleanSnapshotID.Valid || mig.SourceCleanSnapshotID.String == "" {
			return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "EXPLICIT_SNAPSHOT_MISSING", "explicit snapshot id is required and must not re-capture")
		}
		var snapAvailable bool
		err := c.o.Store.WithScope(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			snap, serr := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: mig.TenantID, ID: mig.SourceCleanSnapshotID.String})
			if serr != nil {
				return serr
			}
			snapAvailable = snap.InstanceID == mig.InstanceID && snap.Status == "available"
			return nil
		})
		if err != nil || !snapAvailable {
			return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "EXPLICIT_SNAPSHOT_UNAVAILABLE", "explicit snapshot is unavailable or belongs to another instance")
		}
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseProvisionCandidate, "", "")
	default:
		res, err := drv.FreezeAndCaptureSource(ctx, mig)
		if err != nil {
			return c.transitionMigrationPhaseWithAudit(ctx, mig, domain.MigrationPhaseRollbackSource, "CAPTURE_FAILED", err.Error(), func(_ sqlc.InstanceTargetMigration) *audit.CloudResourceLifecycleAction {
				return &audit.CloudResourceLifecycleAction{
					TenantID:      mig.TenantID,
					ActionKind:    audit.CloudActionStop,
					TriggerSource: audit.TriggerMigrationWorker,
					ActorType:     audit.ActorSystem,
					ActorID:       "migration_worker",
					TargetID:      mig.SourceTargetID,
					InstanceID:    mig.InstanceID,
					OperationID:   mig.OperationID,
					MigrationID:   mig.ID,
					Outcome:       audit.OutcomeFailed,
					ErrorCode:     "CAPTURE_FAILED",
				}
			})
		}
		if res.SnapshotID == "" {
			return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "CAPTURE_EMPTY_SNAPSHOT", "capture returned empty snapshot id")
		}
		if !res.CleanProofValid {
			return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "CAPTURE_CLEAN_PROOF_INVALID", "fresh capture did not produce a valid clean proof")
		}
		return c.recordMigrationCaptureAndAdvance(ctx, mig, res)
	}
}

func (c *Controller) recordMigrationCaptureAndAdvance(ctx context.Context, mig sqlc.InstanceTargetMigration, res MigrationCaptureResult) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		locked, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if locked.CompletedAt.Valid || locked.Phase != mig.Phase {
			return nil
		}
		_, err = tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET source_clean_snapshot_id = $3,
			    source_clean_proof_valid = $4,
			    phase = $5,
			    last_error_code = '',
			    last_error_message = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			mig.TenantID, mig.ID, res.SnapshotID, res.CleanProofValid, string(domain.MigrationPhaseProvisionCandidate))
		return err
	})
}

func (c *Controller) stepMigrationProvisionCandidate(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	res, err := drv.ProvisionCandidate(ctx, mig)
	if err != nil {
		return c.transitionMigrationPhaseWithAudit(ctx, mig, domain.MigrationPhaseRollbackSource, "CANDIDATE_PROVISION_FAILED", err.Error(), func(locked sqlc.InstanceTargetMigration) *audit.CloudResourceLifecycleAction {
			outcome := audit.OutcomeFailed
			placementID := ""
			if locked.CandidatePlacementID.Valid && strings.TrimSpace(locked.CandidatePlacementID.String) != "" {
				outcome = audit.OutcomeUnknownPendingReconcile
				placementID = strings.TrimSpace(locked.CandidatePlacementID.String)
			}
			return &audit.CloudResourceLifecycleAction{
				TenantID:      locked.TenantID,
				ActionKind:    audit.CloudActionProvision,
				TriggerSource: audit.TriggerMigrationWorker,
				ActorType:     audit.ActorSystem,
				ActorID:       "migration_worker",
				TargetID:      locked.DestinationTargetID,
				InstanceID:    locked.InstanceID,
				PlacementID:   placementID,
				OperationID:   locked.OperationID,
				MigrationID:   locked.ID,
				Outcome:       outcome,
				ErrorCode:     "CANDIDATE_PROVISION_FAILED",
			}
		})
	}
	_, isDefaultDriver := drv.(*DefaultMigrationDriver)
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		locked, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if locked.CompletedAt.Valid || locked.Phase != string(domain.MigrationPhaseProvisionCandidate) {
			return nil
		}
		var destPlm, destNode, destLease pgtype.Text
		if res.DestinationPlacementID != "" {
			destPlm = pgtype.Text{String: res.DestinationPlacementID, Valid: true}
		}
		if res.DestinationNodeID != "" {
			destNode = pgtype.Text{String: res.DestinationNodeID, Valid: true}
		}
		if res.DestinationNodeLeaseID != "" {
			destLease = pgtype.Text{String: res.DestinationNodeLeaseID, Valid: true}
		}
		if _, err = tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET candidate_placement_id = coalesce($3, candidate_placement_id),
			    destination_node_id = coalesce($4, destination_node_id),
			    candidate_node_lease_id = coalesce($5, candidate_node_lease_id),
			    phase = $6,
			    last_error_code = '',
			    last_error_message = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			mig.TenantID, mig.ID, destPlm, destNode, destLease, string(domain.MigrationPhaseRestoreCandidate)); err != nil {
			return err
		}
		if res.DestinationNodeLeaseID != "" || (!isDefaultDriver && res.DestinationPlacementID != "") {
			return c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:        locked.TenantID,
				ActionKind:      audit.CloudActionProvision,
				TriggerSource:   audit.TriggerMigrationWorker,
				ActorType:       audit.ActorSystem,
				ActorID:         "migration_worker",
				TargetID:        locked.DestinationTargetID,
				InstanceID:      locked.InstanceID,
				PlacementID:     res.DestinationPlacementID,
				OperationID:     locked.OperationID,
				MigrationID:     locked.ID,
				BillingState:    audit.BillingStateRunningBilled,
				ReservedCompute: audit.BoolPtr(true),
				Outcome:         audit.OutcomeSucceeded,
			})
		}
		return nil
	})
}

func (c *Controller) stepMigrationRestoreCandidate(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	if err := drv.RestoreCandidate(ctx, mig); err != nil {
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "CANDIDATE_RESTORE_FAILED", err.Error())
	}
	return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseVerifyCandidate, "", "")
}

func (c *Controller) stepMigrationVerifyCandidate(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	var dispatchDBNow time.Time
	if err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dispatchDBNow)
	}); err != nil {
		return err
	}
	maxDeadline := dispatchDBNow.Add(MigrationVerifyMaxWindow)

	res, err := drv.VerifyCandidateAndSourceSeal(ctx, mig)
	if err != nil {
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "VERIFY_CANDIDATE_FAILED", err.Error())
	}
	if res.SourceModifiedPostSeal || res.SourceIdentityMismatch {
		code := "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
		if res.SourceIdentityMismatch {
			code = "SOURCE_IDENTITY_MISMATCH"
		}
		if qerr := c.quarantineSourceMigrationLeases(ctx, mig, code); qerr != nil {
			return qerr
		}
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, code, "source seal integrity violation detected; source lease quarantined")
	}
	rpoMode := domain.MigrationRPOMode(mig.RpoMode)
	sealDigest := strings.TrimSpace(res.SourceSealDigest)
	if rpoMode == domain.MigrationRPOFreshCapture && sealDigest == "" {
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "VERIFY_SEAL_DIGEST_MISSING", "fresh capture verification must return a non-empty source seal digest")
	}
	if res.VerifyDeadline.IsZero() {
		return c.transitionMigrationPhase(ctx, mig, domain.MigrationPhaseRollbackSource, "VERIFY_DEADLINE_MISSING", "candidate verification did not supply a verify deadline")
	}
	effectiveDeadline := res.VerifyDeadline.UTC()
	if effectiveDeadline.After(maxDeadline) {
		effectiveDeadline = maxDeadline
	}
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		locked, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if locked.CompletedAt.Valid || locked.Phase != string(domain.MigrationPhaseVerifyCandidate) {
			return nil
		}
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
			return err
		}
		if !effectiveDeadline.After(dbNow.Add(MigrationCutoverSafetyMargin)) {
			return markMigrationRollbackInTx(ctx, tx, locked, "VERIFY_DEADLINE_EXPIRED", "candidate verification deadline already expired or within cutover safety margin")
		}
		_, err = tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET source_sealed_volume_digest = $3,
			    verify_deadline_at = $4,
			    phase = $5,
			    last_error_code = '',
			    last_error_message = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			mig.TenantID, mig.ID, sealDigest, effectiveDeadline, string(domain.MigrationPhaseAtomicCutover))
		return err
	})
}

func (c *Controller) quarantineSourceMigrationLeases(ctx context.Context, mig sqlc.InstanceTargetMigration, reason string) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		leases, err := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		if err != nil {
			return err
		}
		for _, l := range leases {
			if l.FinishedAt.Valid {
				continue
			}
			if l.Role == "SOURCE_TEMP_CAPTURE" || l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" {
				if _, err := tx.Exec(ctx, `
					UPDATE node_migration_leases
					SET state = 'quarantined_post_cutover_modified',
					    last_error = $3,
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL`,
					mig.TenantID, l.ID, reason); err != nil {
					return err
				}
				if aerr := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:      mig.TenantID,
					ActionKind:    audit.CloudActionRetire,
					TriggerSource: audit.TriggerMigrationWorker,
					ActorType:     audit.ActorSystem,
					ActorID:       "migration_worker",
					TargetID:      l.TargetID,
					InstanceID:    mig.InstanceID,
					OperationID:   mig.OperationID,
					MigrationID:   mig.ID,
					FenceSeq:      l.FenceSeq,
					BillingState:  audit.BillingStateRetiredPendingStop,
					Outcome:       audit.OutcomeAbortedPostRetirementModified,
					ErrorCode:     reason,
				}); aerr != nil {
					return aerr
				}
			}
		}
		return nil
	})
}

type sourcePlacementRetirementPlan struct {
	role                      string
	cleanupState              string
	retainedForManualRecovery bool
	retirementReason          string
	pinCopyProofSnapshot      bool
}

func planSourcePlacementRetirement(sandboxDriver string, isExplicitSnapshot bool) sourcePlacementRetirementPlan {
	srcIsBYOC := domain.IsBYOCVMDriver(sandboxDriver)
	if isExplicitSnapshot {
		role := "retired_awaiting_recovery_release"
		if srcIsBYOC {
			role = "retired_byoc_pending_confirm"
		}
		return sourcePlacementRetirementPlan{
			role:                      role,
			cleanupState:              "pending_confirm",
			retainedForManualRecovery: true,
			retirementReason:          "d079_explicit_snapshot_migration_source",
		}
	}
	if srcIsBYOC {
		return sourcePlacementRetirementPlan{
			role:                 "retired_byoc_pending_confirm",
			cleanupState:         "pending_confirm",
			retirementReason:     "post_cutover_retired_source",
			pinCopyProofSnapshot: true,
		}
	}
	return sourcePlacementRetirementPlan{
		role:             "retired_awaiting_recovery_release",
		retirementReason: "post_cutover_retired_source",
	}
}

func (c *Controller) stepMigrationAtomicCutover(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	nextPhase := domain.MigrationPhaseActivatingDestination
	if domain.MigrationActivationMode(mig.ActivationMode) == domain.MigrationActivationOfflinePark {
		nextPhase = domain.MigrationPhaseParkingDestination
	}
	err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		rollout := domain.MultiCloudRollout(ps.MultiCloudV1Rollout)
		if rollout != domain.MultiCloudRolloutEnabled && rollout != domain.MultiCloudRolloutDraining {
			return errs.New(errs.CodeConflict, "MULTI_CLOUD_V1_NOT_ENABLED")
		}
		if err := q.LockTenantInstances(ctx, mig.TenantID); err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: mig.TenantID, ID: mig.InstanceID})
		if err != nil {
			return err
		}
		if err := q.LockTenantEvents(ctx, mig.TenantID); err != nil {
			return err
		}
		op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: mig.TenantID, ID: mig.OperationID})
		if err != nil {
			return err
		}
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		placements, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}
		leases, err := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		if err != nil {
			return err
		}
		tokens, err := q.LockInstanceUnconsumedTunnelTokensForUpdate(ctx, sqlc.LockInstanceUnconsumedTunnelTokensForUpdateParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}

		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseAtomicCutover) {
			return nil
		}
		if op.CancelRequestedAt.Valid || op.Status != "running" {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CANCELLED", "operation cancelled before cutover commit")
		}
		if !inst.ActiveMigrationID.Valid || inst.ActiveMigrationID.String != lockedMig.ID ||
			inst.State != string(domain.StateRebuilding) ||
			!inst.TargetID.Valid || inst.TargetID.String != lockedMig.SourceTargetID ||
			inst.DataGeneration != lockedMig.SourceGeneration ||
			lockedMig.DestinationGeneration <= lockedMig.SourceGeneration ||
			!lockedMig.SourceCleanSnapshotID.Valid || lockedMig.SourceCleanSnapshotID.String == "" {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_PREDICATE_MISMATCH", "instance state, generation, or snapshot proof diverged prior to cutover")
		}
		rpoMode := domain.MigrationRPOMode(lockedMig.RpoMode)
		isExplicitSnapshot := rpoMode == domain.MigrationRPOExplicitSnapshot
		requiresSealVerification := rpoMode == domain.MigrationRPOFreshCapture
		if !isExplicitSnapshot && !lockedMig.SourceCleanProofValid {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CLEAN_PROOF_INVALID", "source clean proof is invalid prior to cutover")
		}
		if requiresSealVerification && strings.TrimSpace(lockedMig.SourceSealedVolumeDigest) == "" {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_SEAL_MISSING", "fresh capture cutover requires a non-empty source seal digest")
		}
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
			return err
		}
		if !lockedMig.VerifyDeadlineAt.Valid || !lockedMig.VerifyDeadlineAt.Time.After(dbNow.Add(MigrationCutoverSafetyMargin)) {
			return errCutoverVerifyDeadlineExpired
		}
		hasCandidatePlmRef := lockedMig.CandidatePlacementID.Valid && lockedMig.CandidatePlacementID.String != ""
		hasCandidateLeaseRef := lockedMig.CandidateNodeLeaseID.Valid && lockedMig.CandidateNodeLeaseID.String != ""
		if hasCandidatePlmRef == hasCandidateLeaseRef {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CANDIDATE_INVALID", "cutover requires exactly one persisted destination candidate reference")
		}
		var candidatePlm *sqlc.SandboxInstancePlacement
		if hasCandidatePlmRef {
			for idx := range placements {
				plm := &placements[idx]
				if !plm.FinishedAt.Valid &&
					plm.ID == lockedMig.CandidatePlacementID.String &&
					plm.Role == "migration_candidate" &&
					plm.TargetID == lockedMig.DestinationTargetID &&
					plm.DataGeneration == lockedMig.DestinationGeneration {
					candidatePlm = plm
					break
				}
			}
			if candidatePlm == nil {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CANDIDATE_MISSING", "verified destination candidate placement not found or generation mismatch")
			}
			if lockedMig.CandidateRestoreSeq <= 0 ||
				!verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, lockedMig.SourceCleanSnapshotID.String, candidatePlm.ID, candidatePlm.ProviderHandle, lockedMig.DestinationGeneration) {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_RESTORE_PROOF_MISMATCH", "candidate sandbox placement missing or diverged from verified restore proof")
			}
		}
		var candidateLease *sqlc.NodeMigrationLease
		var sourceSealLeases []*sqlc.NodeMigrationLease
		for idx := range leases {
			l := &leases[idx]
			if l.FinishedAt.Valid {
				continue
			}
			if l.State == "quarantined_post_cutover_modified" {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "SOURCE_LEASE_QUARANTINED", "quarantined source lease blocks cutover")
			}
			switch l.Role {
			case "CANDIDATE_RESTORE_ONLY":
				if !hasCandidateLeaseRef || l.ID != lockedMig.CandidateNodeLeaseID.String {
					continue
				}
				if l.InstanceID != lockedMig.InstanceID || l.TargetID != lockedMig.DestinationTargetID {
					continue
				}
				if !lockedMig.DestinationNodeID.Valid || lockedMig.DestinationNodeID.String == "" || l.NodeID != lockedMig.DestinationNodeID.String {
					continue
				}
				if l.State != "active_restore" {
					continue
				}
				candidateLease = l
			case "SOURCE_CUTOVER_SEAL_VERIFY":
				if l.InstanceID != lockedMig.InstanceID || l.TargetID != lockedMig.SourceTargetID {
					return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_LEASE_MISMATCH", "source seal lease does not match migration instance or source target")
				}
				if lockedMig.SourceNodeID.Valid && lockedMig.SourceNodeID.String != "" && l.NodeID != lockedMig.SourceNodeID.String {
					return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_LEASE_MISMATCH", "source seal lease node_id does not match migration source_node_id")
				}
				if requiresSealVerification {
					if l.State != "sealed_with_digest" || l.ExpectedVolumeDigest == "" || lockedMig.SourceSealedVolumeDigest == "" || l.ExpectedVolumeDigest != lockedMig.SourceSealedVolumeDigest {
						return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_SEAL_MISSING", "source lease seal state or volume digest baseline mismatch prior to cutover")
					}
				}
				sourceSealLeases = append(sourceSealLeases, l)
			}
		}
		if hasCandidateLeaseRef && candidateLease == nil {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CANDIDATE_MISSING", "verified destination candidate node lease not found")
		}
		if hasCandidateLeaseRef {
			if lockedMig.CandidateRestoreSeq <= 0 ||
				!verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, lockedMig.SourceCleanSnapshotID.String, candidateLease.ID, "", lockedMig.DestinationGeneration) {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_RESTORE_PROOF_MISMATCH", "candidate node lease missing or diverged from verified restore proof")
			}
		}
		hasNodeSource := lockedMig.SourceNodeID.Valid && lockedMig.SourceNodeID.String != ""
		if requiresSealVerification && hasNodeSource && len(sourceSealLeases) != 1 {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_SEAL_MISSING", "node source migration requires exactly one verified source seal lease")
		}

		srcSandboxDriver := ""
		if srcTgt, serr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: lockedMig.TenantID,
			TargetID: lockedMig.SourceTargetID,
		}); serr == nil {
			srcSandboxDriver = srcTgt.SandboxDriver
		} else if !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		}
		retirePlan := planSourcePlacementRetirement(srcSandboxDriver, isExplicitSnapshot)

		staleTokenIDs := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			if tok.TargetID.Valid && tok.TargetID.String == lockedMig.DestinationTargetID &&
				tok.DataGeneration.Valid && tok.DataGeneration.Int32 == lockedMig.DestinationGeneration {
				continue
			}
			staleTokenIDs = append(staleTokenIDs, tok.ID)
		}
		if len(staleTokenIDs) > 0 {
			if _, err := q.RevokeInstanceTunnelTokensByIDs(ctx, sqlc.RevokeInstanceTunnelTokensByIDsParams{
				TenantID: lockedMig.TenantID,
				Ids:      staleTokenIDs,
			}); err != nil {
				return err
			}
		}

		var retiredPlacements []sqlc.SandboxInstancePlacement
		for _, plm := range placements {
			if plm.FinishedAt.Valid {
				continue
			}
			if plm.Role == "active" && plm.TargetID == lockedMig.SourceTargetID {
				var tag pgconn.CommandTag
				var err error
				if retirePlan.retainedForManualRecovery {
					tag, err = tx.Exec(ctx, `
						UPDATE sandbox_instance_placements
						SET role = $3,
						    cleanup_state = $7,
						    retained_for_manual_recovery = true,
						    retirement_reason = $8,
						    origin_resource_kind = 'placement',
						    origin_migration_id = $4,
						    origin_source_target_id = $5,
						    origin_source_generation = $6,
						    superseded_backup_snapshot_id = NULL,
						    p6_auth_category = NULL,
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND role = 'active' AND finished_at IS NULL`,
						lockedMig.TenantID, plm.ID, retirePlan.role, lockedMig.ID, lockedMig.SourceTargetID, lockedMig.SourceGeneration, retirePlan.cleanupState, retirePlan.retirementReason)
				} else if retirePlan.pinCopyProofSnapshot {
					tag, err = tx.Exec(ctx, `
						UPDATE sandbox_instance_placements
						SET role = $7,
						    cleanup_state = $8,
						    retained_for_manual_recovery = false,
						    retirement_reason = $9,
						    origin_resource_kind = 'placement',
						    origin_migration_id = $3,
						    origin_source_target_id = $4,
						    origin_source_generation = $5,
						    superseded_backup_snapshot_id = $6,
						    copy_proof_pin_snapshot_id = $6,
						    p6_auth_category = NULL,
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND role = 'active' AND finished_at IS NULL`,
						lockedMig.TenantID, plm.ID, lockedMig.ID, lockedMig.SourceTargetID, lockedMig.SourceGeneration, lockedMig.SourceCleanSnapshotID, retirePlan.role, retirePlan.cleanupState, retirePlan.retirementReason)
				} else {
					tag, err = tx.Exec(ctx, `
						UPDATE sandbox_instance_placements
						SET role = $7,
						    retained_for_manual_recovery = false,
						    retirement_reason = $8,
						    origin_resource_kind = 'placement',
						    origin_migration_id = $3,
						    origin_source_target_id = $4,
						    origin_source_generation = $5,
						    superseded_backup_snapshot_id = $6,
						    p6_auth_category = NULL,
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND role = 'active' AND finished_at IS NULL`,
						lockedMig.TenantID, plm.ID, lockedMig.ID, lockedMig.SourceTargetID, lockedMig.SourceGeneration, lockedMig.SourceCleanSnapshotID, retirePlan.role, retirePlan.retirementReason)
				}
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_RETIRE_CONFLICT", "active source placement changed concurrently")
				}
				retiredPlacements = append(retiredPlacements, plm)
			}
		}
		promotedCount := 0
		if candidatePlm != nil {
			tag, err := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET role = 'active',
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate' AND target_id = $3 AND data_generation = $4 AND finished_at IS NULL`,
				lockedMig.TenantID, candidatePlm.ID, lockedMig.DestinationTargetID, lockedMig.DestinationGeneration)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_CANDIDATE_PROMOTE_CONFLICT", "candidate placement promotion CAS failed")
			}
			promotedCount++
		}
		if candidateLease != nil {
			tag, err := tx.Exec(ctx, `
				UPDATE node_migration_leases
				SET role = 'CANDIDATE_ACTIVATE',
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND instance_id = $3 AND target_id = $4 AND node_id = $5
				  AND role = 'CANDIDATE_RESTORE_ONLY' AND state = 'active_restore' AND finished_at IS NULL`,
				lockedMig.TenantID, candidateLease.ID, lockedMig.InstanceID, lockedMig.DestinationTargetID, lockedMig.DestinationNodeID.String)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_LEASE_PROMOTE_CONFLICT", "candidate lease promotion CAS failed")
			}
			promotedCount++
		}
		var retiredSourceLeaseFences []int64
		if isExplicitSnapshot {
			if len(sourceSealLeases) > 0 {
				for _, l := range sourceSealLeases {
					tag, err := tx.Exec(ctx, `
						UPDATE node_migration_leases
						SET role = 'RETIRED_SOURCE_CLEANUP',
						    state = 'quarantined_post_cutover_modified',
						    compute_released = false,
						    last_error = 'd079_explicit_snapshot_migration_source',
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND node_id = $3 AND role = 'SOURCE_CUTOVER_SEAL_VERIFY' AND finished_at IS NULL`,
						lockedMig.TenantID, l.ID, l.NodeID)
					if err != nil {
						return err
					}
					if tag.RowsAffected() != 1 {
						return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_LEASE_CONFLICT", "source seal lease changed concurrently")
					}
					retiredSourceLeaseFences = append(retiredSourceLeaseFences, l.FenceSeq)
				}
			} else if hasNodeSource {
				if _, err := q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
					ID:                ids.New(ids.NodeMigrationLease),
					TenantID:          lockedMig.TenantID,
					OriginalProjectID: lockedMig.OriginalProjectID,
					ProjectID:         lockedMig.ProjectID,
					InstanceID:        lockedMig.InstanceID,
					MigrationID:       lockedMig.ID,
					TargetID:          lockedMig.SourceTargetID,
					NodeID:            lockedMig.SourceNodeID.String,
					Role:              "RETIRED_SOURCE_CLEANUP",
					State:             "quarantined_post_cutover_modified",
					FenceSeq:          1,
					ComputeReleased:   false,
				}); err != nil {
					return err
				}
				retiredSourceLeaseFences = append(retiredSourceLeaseFences, 1)
			}
		} else {
			for _, l := range sourceSealLeases {
				tag, err := tx.Exec(ctx, `
					UPDATE node_migration_leases
					SET role = 'RETIRED_SOURCE_CLEANUP',
					    state = 'deleting',
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND node_id = $4 AND role = 'SOURCE_CUTOVER_SEAL_VERIFY'
					  AND state = 'sealed_with_digest' AND expected_volume_digest = $3 AND finished_at IS NULL`,
					lockedMig.TenantID, l.ID, lockedMig.SourceSealedVolumeDigest, l.NodeID)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_SOURCE_LEASE_CONFLICT", "source seal lease changed concurrently")
				}
				retiredSourceLeaseFences = append(retiredSourceLeaseFences, l.FenceSeq)
			}
		}
		if promotedCount != 1 {
			return markMigrationRollbackInTx(ctx, tx, lockedMig, "CUTOVER_ZERO_PROMOTED", "cutover did not promote exactly one destination candidate")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET target_id = $3,
			    node_id = $4,
			    data_generation = $5,
			    last_allocated_data_generation = GREATEST(last_allocated_data_generation, $5),
			    tunnel_cert_serial = '',
			    tunnel_cert_v1_serial = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			lockedMig.TenantID, lockedMig.InstanceID, lockedMig.DestinationTargetID,
			lockedMig.DestinationNodeID, lockedMig.DestinationGeneration); err != nil {
			return err
		}
		if err := q.ClearInstanceTunnelRenewal(ctx, sqlc.ClearInstanceTunnelRenewalParams{
			TenantID:   lockedMig.TenantID,
			InstanceID: lockedMig.InstanceID,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET migration_cancellable = false,
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			lockedMig.TenantID, lockedMig.OperationID); err != nil {
			return err
		}
		cutoverTag, err := tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET phase = $3,
			    last_error_code = '',
			    last_error_message = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2
			  AND phase = 'atomic_cutover'
			  AND verify_deadline_at IS NOT NULL
			  AND verify_deadline_at > clock_timestamp() + interval '2 seconds'`,
			lockedMig.TenantID, lockedMig.ID, string(nextPhase))
		if err != nil {
			return err
		}
		if cutoverTag.RowsAffected() != 1 {
			return errCutoverVerifyDeadlineExpired
		}
		if c.o.Audit != nil {
			if err := c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID:     lockedMig.TenantID,
				Action:       "completeInstanceTargetMigration",
				ResourceType: "instance",
				ResourceID:   lockedMig.InstanceID,
				Params: map[string]any{
					"migration_id":           lockedMig.ID,
					"operation_id":           lockedMig.OperationID,
					"source_target_id":       lockedMig.SourceTargetID,
					"destination_target_id":  lockedMig.DestinationTargetID,
					"source_generation":      lockedMig.SourceGeneration,
					"destination_generation": lockedMig.DestinationGeneration,
					"activation_mode":        lockedMig.ActivationMode,
				},
			}); err != nil {
				return err
			}
			for _, plm := range retiredPlacements {
				if err := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:          lockedMig.TenantID,
					ActionKind:        audit.CloudActionRetire,
					TriggerSource:     audit.TriggerMigrationWorker,
					ActorType:         audit.ActorSystem,
					ActorID:           "migration_worker",
					TargetID:          plm.TargetID,
					InstanceID:        lockedMig.InstanceID,
					PlacementID:       plm.ID,
					OperationID:       lockedMig.OperationID,
					MigrationID:       lockedMig.ID,
					FenceSeq:          plm.FenceSeq,
					ProviderHandle:    strings.TrimSpace(plm.ProviderHandle),
					BillingState:      audit.BillingStateRetiredPendingStop,
					ReservedCompute:   audit.BoolPtr(plm.ReservedCompute),
					ReservedDiskBytes: audit.Int64Ptr(plm.ReservedDiskBytes),
					Outcome:           audit.OutcomeSucceeded,
				}); err != nil {
					return err
				}
			}
			for _, fenceSeq := range retiredSourceLeaseFences {
				if err := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:      lockedMig.TenantID,
					ActionKind:    audit.CloudActionRetire,
					TriggerSource: audit.TriggerMigrationWorker,
					ActorType:     audit.ActorSystem,
					ActorID:       "migration_worker",
					TargetID:      lockedMig.SourceTargetID,
					InstanceID:    lockedMig.InstanceID,
					OperationID:   lockedMig.OperationID,
					MigrationID:   lockedMig.ID,
					FenceSeq:      fenceSeq,
					BillingState:  audit.BillingStateRetiredPendingStop,
					Outcome:       audit.OutcomeSucceeded,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if errors.Is(err, errCutoverVerifyDeadlineExpired) {
		return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			locked, lerr := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
			if lerr != nil || locked.CompletedAt.Valid || locked.Phase != string(domain.MigrationPhaseAtomicCutover) {
				return lerr
			}
			_, uerr := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET phase = $3,
				    verify_deadline_at = NULL,
				    source_sealed_volume_digest = '',
				    last_error_code = 'VERIFY_DEADLINE_EXPIRED',
				    last_error_message = 'source seal verification deadline expired before cutover commit; re-verification required',
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2`,
				locked.TenantID, locked.ID, string(domain.MigrationPhaseVerifyCandidate))
			return uerr
		})
	}
	return err
}

func markMigrationRollbackInTx(ctx context.Context, tx pgx.Tx, mig sqlc.InstanceTargetMigration, code, msg string) error {
	_, err := tx.Exec(ctx, `
		UPDATE instance_target_migrations
		SET phase = $3,
		    last_error_code = $4,
		    last_error_message = $5,
		    updated_at = now()
		WHERE tenant_id = $1 AND id = $2`,
		mig.TenantID, mig.ID, string(domain.MigrationPhaseRollbackSource), code, msg)
	return err
}

func (c *Controller) stepMigrationActivateDestination(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	if err := drv.ActivateDestination(ctx, mig); err != nil {
		return c.markMigrationActivationFailed(ctx, mig, "ACTIVATION_FAILED", err.Error())
	}
	return c.completeMigrationSuccess(ctx, mig, domain.StateRunning, domain.CleanBootWatermark{})
}

func (c *Controller) stepMigrationParkDestination(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration) error {
	wm, err := drv.ParkDestinationOffline(ctx, mig)
	if err != nil {
		return c.markMigrationActivationFailed(ctx, mig, "OFFLINE_PARK_FAILED", err.Error())
	}
	return c.completeMigrationSuccess(ctx, mig, domain.StateStopped, wm)
}

func (c *Controller) markMigrationActivationFailed(ctx context.Context, mig sqlc.InstanceTargetMigration, code, msg string) error {
	expectedPhase := domain.MigrationPhaseActivatingDestination
	if code == "OFFLINE_PARK_FAILED" {
		expectedPhase = domain.MigrationPhaseParkingDestination
	}
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: mig.TenantID, ID: mig.InstanceID}); err != nil {
			return err
		}
		if err := q.LockTenantEvents(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: mig.TenantID, ID: mig.OperationID}); err != nil {
			return err
		}
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(expectedPhase) {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'failed', state_changed_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, lockedMig.TenantID, lockedMig.InstanceID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET status = 'failed', error_code = $3, error_message = $4, finished_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, lockedMig.TenantID, lockedMig.OperationID, code, msg); err != nil {
			return err
		}
		if _, uerr := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID:         lockedMig.TenantID,
			ID:               lockedMig.ID,
			Phase:            string(domain.MigrationPhaseActivationFailed),
			LastErrorCode:    code,
			LastErrorMessage: msg,
		}); uerr != nil {
			return uerr
		}
		actionKind := audit.CloudActionStart
		if code == "OFFLINE_PARK_FAILED" {
			actionKind = audit.CloudActionStop
		}
		return c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:      lockedMig.TenantID,
			ActionKind:    actionKind,
			TriggerSource: audit.TriggerMigrationWorker,
			ActorType:     audit.ActorSystem,
			ActorID:       "migration_worker",
			TargetID:      lockedMig.DestinationTargetID,
			InstanceID:    lockedMig.InstanceID,
			PlacementID:   strings.TrimSpace(lockedMig.CandidatePlacementID.String),
			OperationID:   lockedMig.OperationID,
			MigrationID:   lockedMig.ID,
			Outcome:       audit.OutcomeFailed,
			ErrorCode:     code,
		})
	})
}

func (c *Controller) completeMigrationSuccess(ctx context.Context, mig sqlc.InstanceTargetMigration, finalState domain.InstanceState, wm domain.CleanBootWatermark) error {
	if finalState == domain.StateStopped && !domain.CanTransitionOnMigrationPark(domain.StateRebuilding, finalState) {
		return errs.New(errs.CodeConflict, "invalid offline park state transition")
	}
	expectedPhase := domain.MigrationPhaseActivatingDestination
	if finalState == domain.StateStopped {
		expectedPhase = domain.MigrationPhaseParkingDestination
	}
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: mig.TenantID, ID: mig.InstanceID}); err != nil {
			return err
		}
		if err := q.LockTenantEvents(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: mig.TenantID, ID: mig.OperationID}); err != nil {
			return err
		}
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(expectedPhase) {
			return nil
		}
		now := timeNow()
		if finalState == domain.StateStopped && wm.Valid() && lockedMig.SourceCleanSnapshotID.Valid && lockedMig.SourceCleanSnapshotID.String != "" {
			if _, err := tx.Exec(ctx, `
				UPDATE agent_instances
				SET active_migration_id = NULL,
				    state = $3,
				    desired_state = 'stopped',
				    state_changed_at = now(),
				    dirty_since_verified_snapshot = false,
				    verified_clean_snapshot_id = $4,
				    verified_clean_data_generation = $5,
				    verified_clean_at = $6,
				    verified_clean_boot_marker = $7,
				    verified_clean_origin_migration_id = $8,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2`,
				lockedMig.TenantID, lockedMig.InstanceID, string(finalState),
				lockedMig.SourceCleanSnapshotID.String, lockedMig.DestinationGeneration,
				now, wm.Canonical(), lockedMig.ID); err != nil {
				return err
			}
		} else {
			desired := "running"
			if finalState == domain.StateStopped {
				desired = "stopped"
			}
			if _, err := tx.Exec(ctx, `
				UPDATE agent_instances
				SET active_migration_id = NULL,
				    state = $3,
				    desired_state = $4,
				    state_changed_at = now(),
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2`,
				lockedMig.TenantID, lockedMig.InstanceID, string(finalState), desired); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET status = 'succeeded', finished_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, lockedMig.TenantID, lockedMig.OperationID); err != nil {
			return err
		}
		if _, err := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID:    lockedMig.TenantID,
			ID:          lockedMig.ID,
			Phase:       string(domain.MigrationPhaseSucceeded),
			CompletedAt: pgtype.Timestamptz{Time: now, Valid: true},
		}); err != nil {
			return err
		}
		action := audit.CloudResourceLifecycleAction{
			TenantID:      lockedMig.TenantID,
			TriggerSource: audit.TriggerMigrationWorker,
			ActorType:     audit.ActorSystem,
			ActorID:       "migration_worker",
			TargetID:      lockedMig.DestinationTargetID,
			InstanceID:    lockedMig.InstanceID,
			PlacementID:   strings.TrimSpace(lockedMig.CandidatePlacementID.String),
			OperationID:   lockedMig.OperationID,
			MigrationID:   lockedMig.ID,
			Outcome:       audit.OutcomeSucceeded,
		}
		if finalState == domain.StateRunning {
			action.ActionKind = audit.CloudActionStart
			action.BillingState = audit.BillingStateRunningBilled
			action.ReservedCompute = audit.BoolPtr(true)
		} else {
			isNode := lockedMig.DestinationNodeID.Valid && strings.TrimSpace(lockedMig.DestinationNodeID.String) != ""
			billingState, reservedCompute := resolveStoppedBillingState(ctx, q, lockedMig.TenantID, lockedMig.DestinationTargetID, isNode)
			action.ActionKind = audit.CloudActionStop
			action.BillingState = billingState
			action.ReservedCompute = audit.BoolPtr(reservedCompute)
		}
		return c.recordCloudLifecycleAction(ctx, q, action)
	})
}

func (c *Controller) stepMigrationRollbackSource(ctx context.Context, drv MigrationDriver, mig sqlc.InstanceTargetMigration, cancelRequested bool) error {
	if err := drv.CleanupCandidate(ctx, mig); err != nil {
		return err
	}
	var quarantined bool
	err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		leases, lerr := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		if lerr != nil {
			return lerr
		}
		for _, l := range leases {
			if l.FinishedAt.Valid {
				continue
			}
			if (l.Role == "SOURCE_TEMP_CAPTURE" || l.Role == "SOURCE_CUTOVER_SEAL_VERIFY") &&
				l.State == "quarantined_post_cutover_modified" {
				quarantined = true
				return nil
			}
		}
		for _, l := range leases {
			if l.FinishedAt.Valid {
				continue
			}
			if l.Role == "SOURCE_TEMP_CAPTURE" || l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" {
				if _, uerr := tx.Exec(ctx, `
					UPDATE node_migration_leases
					SET fence_seq = fence_seq + 1, updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND state <> 'quarantined_post_cutover_modified' AND finished_at IS NULL`,
					mig.TenantID, l.ID); uerr != nil {
					return uerr
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var rollbackRes MigrationRollbackResult
	if !quarantined {
		var rerr error
		rollbackRes, rerr = drv.RestoreSourceAfterRollback(ctx, mig)
		if rerr != nil {
			return rerr
		}
	}
	targetState := domain.InstanceState(mig.SourcePriorState)
	if rollbackRes.VerifiedState != "" {
		targetState = rollbackRes.VerifiedState
	}
	if !domain.CanTransitionOnMigrationRollback(domain.StateRebuilding, targetState, rollbackRes.VerifiedState == domain.StateRunning) {
		targetState = domain.StateStopped
	}
	if quarantined {
		targetState = domain.StateFailed
	}
	finalPhase := domain.MigrationPhaseFailed
	opStatus := "failed"
	if cancelRequested && !quarantined {
		finalPhase = domain.MigrationPhaseCancelled
		opStatus = "cancelled"
	}
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: mig.TenantID, ID: mig.InstanceID}); err != nil {
			return err
		}
		if err := q.LockTenantEvents(ctx, mig.TenantID); err != nil {
			return err
		}
		if _, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: mig.TenantID, ID: mig.OperationID}); err != nil {
			return err
		}
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseRollbackSource) {
			return nil
		}
		if lateQuarantined, qerr := q.HasQuarantinedSourceLease(ctx, sqlc.HasQuarantinedSourceLeaseParams{
			TenantID:    lockedMig.TenantID,
			MigrationID: lockedMig.ID,
		}); qerr != nil {
			return qerr
		} else if lateQuarantined {
			targetState = domain.StateFailed
			finalPhase = domain.MigrationPhaseFailed
			opStatus = "failed"
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET active_migration_id = NULL,
			    state = $3,
			    state_changed_at = now(),
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			lockedMig.TenantID, lockedMig.InstanceID, string(targetState)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET status = $3, migration_cancellable = false, finished_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			lockedMig.TenantID, lockedMig.OperationID, opStatus); err != nil {
			return err
		}
		now := pgtype.Timestamptz{Time: timeNow(), Valid: true}
		if _, err := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID:         lockedMig.TenantID,
			ID:               lockedMig.ID,
			Phase:            string(finalPhase),
			LastErrorCode:    lockedMig.LastErrorCode,
			LastErrorMessage: lockedMig.LastErrorMessage,
			CompletedAt:      now,
		}); err != nil {
			return err
		}
		_, isDefaultDriver := drv.(*DefaultMigrationDriver)
		hasCandidate := (lockedMig.CandidatePlacementID.Valid && strings.TrimSpace(lockedMig.CandidatePlacementID.String) != "") ||
			(lockedMig.CandidateNodeLeaseID.Valid && strings.TrimSpace(lockedMig.CandidateNodeLeaseID.String) != "")
		if !isDefaultDriver && hasCandidate {
			if aerr := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          lockedMig.TenantID,
				ActionKind:        audit.CloudActionPurgeVolumes,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          lockedMig.DestinationTargetID,
				InstanceID:        lockedMig.InstanceID,
				PlacementID:       strings.TrimSpace(lockedMig.CandidatePlacementID.String),
				OperationID:       lockedMig.OperationID,
				MigrationID:       lockedMig.ID,
				BillingState:      audit.BillingStateDeletedVerified,
				ReservedCompute:   audit.BoolPtr(false),
				ReservedDiskBytes: audit.Int64Ptr(0),
				Outcome:           audit.OutcomeSucceeded,
			}); aerr != nil {
				return aerr
			}
		}
		sourceWasFrozen := lockedMig.SourceTempCaptureState != "none" || lockedMig.SourcePostCaptureStoppedAt.Valid
		if sourceWasFrozen && targetState == domain.StateRunning {
			if aerr := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:        lockedMig.TenantID,
				ActionKind:      audit.CloudActionStart,
				TriggerSource:   audit.TriggerMigrationWorker,
				ActorType:       audit.ActorSystem,
				ActorID:         "migration_worker",
				TargetID:        lockedMig.SourceTargetID,
				InstanceID:      lockedMig.InstanceID,
				OperationID:     lockedMig.OperationID,
				MigrationID:     lockedMig.ID,
				BillingState:    audit.BillingStateRunningBilled,
				ReservedCompute: audit.BoolPtr(true),
				Outcome:         audit.OutcomeSucceeded,
			}); aerr != nil {
				return aerr
			}
		}
		return nil
	})
}

func (c *Controller) transitionMigrationPhase(ctx context.Context, mig sqlc.InstanceTargetMigration, next domain.MigrationPhase, errCode, errMsg string) error {
	return c.transitionMigrationPhaseWithAudit(ctx, mig, next, errCode, errMsg, nil)
}

func (c *Controller) transitionMigrationPhaseWithAudit(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	next domain.MigrationPhase,
	errCode, errMsg string,
	buildAudit func(locked sqlc.InstanceTargetMigration) *audit.CloudResourceLifecycleAction,
) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		locked, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{TenantID: mig.TenantID, ID: mig.ID})
		if err != nil {
			return err
		}
		if locked.CompletedAt.Valid || locked.Phase != mig.Phase {
			return nil
		}
		if _, err := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID:         mig.TenantID,
			ID:               mig.ID,
			Phase:            string(next),
			LastErrorCode:    errCode,
			LastErrorMessage: errMsg,
		}); err != nil {
			return err
		}
		if buildAudit != nil {
			if action := buildAudit(locked); action != nil {
				return c.recordCloudLifecycleAction(ctx, q, *action)
			}
		}
		return nil
	})
}

func (c *Controller) RetryFailedMigrationActivation(ctx context.Context, tenantID, instanceID string) (string, error) {
	var migID string
	err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, tenantID); err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		if !inst.ActiveMigrationID.Valid || inst.ActiveMigrationID.String == "" {
			return errs.New(errs.CodeConflict, "NO_ACTIVE_MIGRATION_TO_RETRY")
		}
		mig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: tenantID,
			ID:       inst.ActiveMigrationID.String,
		})
		if err != nil {
			return err
		}
		if domain.MigrationPhase(mig.Phase) != domain.MigrationPhaseActivationFailed {
			return errs.New(errs.CodeConflict, "MIGRATION_NOT_IN_ACTIVATION_FAILED")
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET state = 'rebuilding', state_changed_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, instanceID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET status = 'running', error_code = '', error_message = '', finished_at = NULL, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, mig.OperationID); err != nil {
			return err
		}
		resumePhase := domain.MigrationPhaseActivatingDestination
		if domain.MigrationActivationMode(mig.ActivationMode) == domain.MigrationActivationOfflinePark {
			resumePhase = domain.MigrationPhaseParkingDestination
		}
		if _, err := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID: tenantID,
			ID:       mig.ID,
			Phase:    string(resumePhase),
		}); err != nil {
			return err
		}
		migID = mig.ID
		return nil
	})
	if err != nil {
		return "", err
	}
	if c.queue != nil {
		_ = c.queue.EnqueueTargetMigration(ctx, tenantID, migID)
	}
	return migID, nil
}

func (c *Controller) AbandonFailedMigrationActivation(ctx context.Context, tenantID, instanceID, actorUserID, reason string) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: actorUserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, tenantID); err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		if !inst.ActiveMigrationID.Valid || inst.ActiveMigrationID.String == "" {
			return errs.New(errs.CodeConflict, "NO_ACTIVE_MIGRATION_TO_ABANDON")
		}
		mig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: tenantID,
			ID:       inst.ActiveMigrationID.String,
		})
		if err != nil {
			return err
		}
		if domain.MigrationPhase(mig.Phase) != domain.MigrationPhaseActivationFailed {
			return errs.New(errs.CodeConflict, "MIGRATION_NOT_IN_ACTIVATION_FAILED")
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET active_migration_id = NULL, updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, tenantID, instanceID); err != nil {
			return err
		}
		now := pgtype.Timestamptz{Time: timeNow(), Valid: true}
		if _, err := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
			TenantID:         tenantID,
			ID:               mig.ID,
			Phase:            string(domain.MigrationPhaseAbandonedToRebuild),
			LastErrorCode:    "ABANDONED_TO_REBUILD",
			LastErrorMessage: strings.TrimSpace(reason),
			CompletedAt:      now,
		}); err != nil {
			return err
		}
		if c.o.Audit != nil {
			return c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID:     tenantID,
				Action:       "abandonInstanceMigrationActivation",
				ResourceType: "instance",
				ResourceID:   instanceID,
				Params: map[string]any{
					"migration_id": mig.ID,
					"operation_id": mig.OperationID,
					"reason":       strings.TrimSpace(reason),
				},
			})
		}
		return nil
	})
}
