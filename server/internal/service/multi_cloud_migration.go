package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var validLinuxMachineIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

type MultiCloudService struct {
	store            Store
	audit            *audit.Recorder
	enqueueMigration func(ctx context.Context, tenantID, migrationID string) error
	productionMode   bool
}

func NewMultiCloudService(st Store, rec *audit.Recorder) *MultiCloudService {
	return &MultiCloudService{store: st, audit: rec}
}

func (s *MultiCloudService) SetProductionMode(production bool) { s.productionMode = production }

func (s *MultiCloudService) SetMigrationEnqueuer(fn func(ctx context.Context, tenantID, migrationID string) error) {
	s.enqueueMigration = fn
}

func ValidatePhysicalHostDisjointness(sourceMachineIDs, destMachineIDs []string) error {
	if len(sourceMachineIDs) == 0 || len(destMachineIDs) == 0 {
		return errs.New(errs.CodeConflict, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")
	}
	srcSet := make(map[string]bool, len(sourceMachineIDs))
	for _, id := range sourceMachineIDs {
		if !validLinuxMachineIDRE.MatchString(id) {
			return errs.New(errs.CodeConflict, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")
		}
		srcSet[id] = true
	}
	for _, id := range destMachineIDs {
		if !validLinuxMachineIDRE.MatchString(id) || srcSet[id] {
			return errs.New(errs.CodeConflict, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")
		}
	}
	return nil
}

func ValidateStorageDomainDisjointness(sourceDomains, destDomains []string) error {
	srcSet := make(map[string]bool, len(sourceDomains))
	for _, d := range sourceDomains {
		if v := strings.TrimSpace(d); v != "" {
			srcSet[v] = true
		}
	}
	for _, d := range destDomains {
		if v := strings.TrimSpace(d); v != "" && srcSet[v] {
			return errs.New(errs.CodeConflict, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")
		}
	}
	return nil
}

type MultiCloudRolloutState struct {
	Rollout                   domain.MultiCloudRollout
	QuarantinedDrivers        []string
	TransitionLedgerInstalled time.Time
}

type StartTargetMigrationInput struct {
	TenantID               string
	ActorUserID            string
	InstanceID             string
	ExpectedSourceTargetID string
	DestinationTargetID    string
	ActivationMode         domain.MigrationActivationMode
	SourceSnapshotID       string
	AllowPointInTimeSnap   bool
	SourceTrack            domain.RuntimeTrack
	DestinationTrack       domain.RuntimeTrack
	SourceMachineIDs       []string
	DestinationMachineIDs  []string
	SourceStorageDomains   []string
	DestStorageDomains     []string
	VerifyHostDisjoint     bool
}

type StartTargetMigrationResult struct {
	Migration sqlc.InstanceTargetMigration
	Operation sqlc.Operation
}

func (s *MultiCloudService) checkDestinationSandboxAdmission(
	ctx context.Context,
	q *sqlc.Queries,
	dstTarget sqlc.GetExecutionTargetWithSandboxConfigRow,
	quarantinedRaw []byte,
) error {
	if dstTarget.Type != "sandbox" {
		return nil
	}
	if strings.TrimSpace(dstTarget.SandboxDriver) == "" {
		return errs.New(errs.CodeConflict, "SANDBOX_CONFIG_MISSING")
	}
	var quarantined []string
	if len(quarantinedRaw) > 0 {
		if uerr := json.Unmarshal(quarantinedRaw, &quarantined); uerr != nil {
			return fmt.Errorf("decode quarantined_drivers: %w", uerr)
		}
	}
	if serr := domain.CheckTargetDriverAdmission(dstTarget.SandboxDriver, s.productionMode, quarantined, !s.productionMode); serr != nil {
		return errs.New(errs.CodeConflict, serr.Error())
	}
	if dstTarget.SandboxDriver == domain.SandboxDriverComputeSDK {
		cfg, cerr := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
			TargetID: dstTarget.ID,
			TenantID: dstTarget.TenantID,
		})
		if cerr != nil {
			return cerr
		}
		var extra map[string]string
		if len(cfg.ExtraOptions) > 0 {
			if uerr := json.Unmarshal(cfg.ExtraOptions, &extra); uerr != nil {
				return errs.New(errs.CodeConflict, "invalid computesdk extra_options")
			}
		}
		if serr := domain.ValidateComputeSDKSubProvider(extra["sub_provider"], s.productionMode, quarantined); serr != nil {
			return errs.New(errs.CodeConflict, serr.Error())
		}
	}
	return nil
}

func (s *MultiCloudService) StartTargetMigration(ctx context.Context, in StartTargetMigrationInput) (StartTargetMigrationResult, error) {
	if in.DestinationTrack == domain.RuntimeTrack2B {
		return StartTargetMigrationResult{}, errs.New(errs.CodeConflict, "TRACK2B_MIGRATION_DESTINATION_FORBIDDEN")
	}
	if in.SourceSnapshotID != "" && !in.AllowPointInTimeSnap {
		return StartTargetMigrationResult{}, errs.New(errs.CodeInvalidArgument, "allow_point_in_time_snapshot must be true when source_snapshot_id is specified")
	}
	if in.VerifyHostDisjoint {
		if err := ValidatePhysicalHostDisjointness(in.SourceMachineIDs, in.DestinationMachineIDs); err != nil {
			return StartTargetMigrationResult{}, err
		}
		if err := ValidateStorageDomainDisjointness(in.SourceStorageDomains, in.DestStorageDomains); err != nil {
			return StartTargetMigrationResult{}, err
		}
	}
	if in.ActivationMode == "" {
		in.ActivationMode = domain.MigrationActivationOnline
	}
	var res StartTargetMigrationResult
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: in.TenantID, UserID: in.ActorUserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		if domain.MultiCloudRollout(ps.MultiCloudV1Rollout) != domain.MultiCloudRolloutEnabled {
			return errs.New(errs.CodeConflict, "MULTI_CLOUD_V1_NOT_ENABLED")
		}
		dstTarget, derr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: in.TenantID,
			TargetID: in.DestinationTargetID,
		})
		if derr != nil {
			if errors.Is(derr, pgx.ErrNoRows) {
				return errs.NotFound("destination target")
			}
			return derr
		}
		if dstTarget.Type == "sandbox" {
			if err := s.checkDestinationSandboxAdmission(ctx, q, dstTarget, ps.QuarantinedDrivers); err != nil {
				return err
			}
		}
		if err := q.LockTenantInstances(ctx, in.TenantID); err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: in.TenantID, ID: in.InstanceID})
		if err != nil {
			return err
		}
		if inst.ActiveMigrationID.Valid && inst.ActiveMigrationID.String != "" {
			return errs.New(errs.CodeConflict, "INSTANCE_MIGRATION_IN_PROGRESS")
		}
		if !inst.TargetID.Valid || inst.TargetID.String == "" {
			return errs.New(errs.CodeConflict, "INSTANCE_NOT_PLACED")
		}
		if in.ExpectedSourceTargetID != "" && inst.TargetID.String != in.ExpectedSourceTargetID {
			return errs.New(errs.CodeConflict, "SOURCE_TARGET_CHANGED_CONCURRENTLY")
		}
		if inst.TargetID.String == in.DestinationTargetID {
			return errs.New(errs.CodeConflict, "SAME_TARGET_USE_REBUILD")
		}
		rpoMode := domain.MigrationRPOFreshCapture
		var cleanSnapID pgtype.Text
		cleanProofValid := false
		if in.SourceSnapshotID != "" && in.AllowPointInTimeSnap {
			snap, serr := q.LockSnapshot(ctx, sqlc.LockSnapshotParams{
				TenantID:   inst.TenantID,
				InstanceID: inst.ID,
				ID:         in.SourceSnapshotID,
			})
			if serr != nil {
				if errors.Is(serr, pgx.ErrNoRows) {
					return errs.NotFound("snapshot")
				}
				return serr
			}
			if snap.Status != SnapshotAvailable {
				return errs.New(errs.CodeConflict, "EXPLICIT_SNAPSHOT_NOT_AVAILABLE")
			}
			rpoMode = domain.MigrationRPOExplicitSnapshot
			cleanSnapID = pgtype.Text{String: snap.ID, Valid: true}
		} else if !inst.DirtySinceVerifiedSnapshot && inst.VerifiedCleanSnapshotID.Valid && inst.VerifiedCleanSnapshotID.String != "" {
			rpoMode = domain.MigrationRPOVerifiedExistingClean
			cleanSnapID = inst.VerifiedCleanSnapshotID
			cleanProofValid = true
		} else if in.SourceTrack == domain.RuntimeTrack2B {
			return errs.New(errs.CodeConflict, "TRACK2B_ZERO_RPO_CAPTURE_UNSUPPORTED")
		}
		if err := q.LockTenantEvents(ctx, in.TenantID); err != nil {
			return err
		}
		opID := ids.New(ids.Operation)
		migID := ids.New(ids.TargetMigration)
		if _, err := tx.Exec(ctx, `
			INSERT INTO operations (id, tenant_id, project_id, instance_id, type, status, phase, actor_type, requested_by, migration_id, migration_cancellable)
			VALUES ($1, $2, $3, $4, 'rebuild', 'running', 'migration', 'user', $5, $6, true)`,
			opID, inst.TenantID, inst.ProjectID, inst.ID, in.ActorUserID, migID); err != nil {
			return err
		}
		mig, err := q.CreateInstanceTargetMigration(ctx, sqlc.CreateInstanceTargetMigrationParams{
			ID:                    migID,
			TenantID:              inst.TenantID,
			OriginalProjectID:     inst.ProjectID,
			ProjectID:             pgtype.Text{String: inst.ProjectID, Valid: true},
			InstanceID:            inst.ID,
			OperationID:           opID,
			SourceTargetID:        inst.TargetID.String,
			SourceNodeID:          inst.NodeID,
			SourceGeneration:      inst.DataGeneration,
			SourcePriorState:      inst.State,
			DestinationTargetID:   in.DestinationTargetID,
			DestinationGeneration: max(inst.LastAllocatedDataGeneration, inst.DataGeneration) + 1,
			ActivationMode:        string(in.ActivationMode),
			RpoMode:               string(rpoMode),
			Phase:                 string(domain.MigrationPhaseFreezeAndCapture),
			SourceCleanSnapshotID: cleanSnapID,
			SourceCleanProofValid: cleanProofValid,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE agent_instances
			SET active_migration_id = $3, state = 'rebuilding', state_changed_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2`, inst.TenantID, inst.ID, migID); err != nil {
			return err
		}
		op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: inst.TenantID, ID: opID})
		if err != nil {
			return err
		}
		res = StartTargetMigrationResult{Migration: mig, Operation: op}
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				TenantID:     inst.TenantID,
				Action:       "migrateInstanceTarget",
				ResourceType: "instance",
				ResourceID:   inst.ID,
				Params: map[string]any{
					"operation_id":          opID,
					"migration_id":          migID,
					"source_target_id":      inst.TargetID.String,
					"destination_target_id": in.DestinationTargetID,
					"activation_mode":       string(in.ActivationMode),
					"rpo_mode":              string(rpoMode),
				},
			})
		}
		return nil
	})
	return res, err
}

type ResolveReclaimableResourceInput struct {
	TenantID                 string
	TargetID                 string
	ResourceKind             domain.ReclaimResourceKind
	ResourceID               string
	RequestedReclaimKind     domain.ReclaimKind
	VerificationConclusion   string
	VerificationNote         string
	Reason                   string
	ActorIsPlatformAdmin     bool
	ActorUserID              string
	ExpectedDispatchRevision int64
}

func resolveReclaimAuditActor(ctx context.Context, actorUserID string, isPlatformAdmin bool) (actorType, actorID, actorRole string) {
	if ident, ok := auth.FromContext(ctx); ok {
		actorType = audit.ActorUser
		if ident.IsServiceAccount() {
			actorType = audit.ActorServiceAccount
		}
		actorID = strings.TrimSpace(ident.UserID)
		if actorID == "" {
			actorID = strings.TrimSpace(actorUserID)
		}
		if isPlatformAdmin {
			actorRole = "super_admin"
		}
		return actorType, actorID, actorRole
	}
	if id := strings.TrimSpace(actorUserID); id != "" {
		if isPlatformAdmin {
			actorRole = "super_admin"
		}
		return audit.ActorUser, id, actorRole
	}
	return audit.ActorSystem, "admin_reconcile", ""
}

func reclaimPhysicalDestroyActionKind(actualKind domain.ReclaimKind, isBYOC, computeAbsent bool) audit.CloudResourceActionKind {
	if isBYOC && computeAbsent {
		return audit.CloudActionDeleteDisk
	}
	switch actualKind {
	case domain.ReclaimKindBYOCVM:
		return audit.CloudActionDeleteCompute
	case domain.ReclaimKindRetainedSandboxVolumes:
		return audit.CloudActionPurgeVolumes
	default:
		if isBYOC {
			return audit.CloudActionDeleteCompute
		}
		return audit.CloudActionPurgeVolumes
	}
}

func reclaimTransitionLifecycleAudit(conclusion string) (
	actionKind audit.CloudResourceActionKind,
	outcome audit.CloudResourceActionOutcome,
	billingState audit.CloudResourceBillingState,
	reservedCompute *bool,
	reservedDiskBytes *int64,
) {
	switch conclusion {
	case "all_resources_absent":
		return audit.CloudActionReconcileUnknown, audit.OutcomeReconciledAbsent, audit.BillingStateDeletedVerified, audit.BoolPtr(false), audit.Int64Ptr(0)
	case "retained_volumes_present":
		return audit.CloudActionReconcileUnknown, audit.OutcomeOOBReconciled, audit.BillingStateStoppedStorageOnly, audit.BoolPtr(false), nil
	default:
		return audit.CloudActionOOBReconcile, audit.OutcomeOOBReconciled, "", nil, nil
	}
}

func isReclaimablePlacementRole(role string) bool {
	switch role {
	case "retired_awaiting_rebuild_verify", "retired_awaiting_recovery_release",
		"retired_byoc_pending_confirm", "abandoned_pending_reconcile":
		return true
	}
	return false
}

func resolveReclaimTargetMeta(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (isBYOC, isPlatformOwned bool, err error) {
	tgt, err := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
		TenantID: tenantID,
		TargetID: targetID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, errs.New(errs.CodeConflict, "RECLAIM_TARGET_OWNERSHIP_UNVERIFIED")
		}
		return false, false, err
	}
	return domain.IsBYOCVMDriver(tgt.SandboxDriver), tgt.TenantID == ids.PoolTenant, nil
}

func (s *MultiCloudService) ResolveReclaimableResource(ctx context.Context, in ResolveReclaimableResourceInput) error {
	sc := store.Scope{TenantID: in.TenantID, UserID: in.ActorUserID}
	if in.ActorIsPlatformAdmin {
		sc = store.Scope{Platform: true, UserID: in.ActorUserID}
	}
	return s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		switch in.ResourceKind {
		case domain.ReclaimResourcePlacement:
			var preInstID string
			if err := tx.QueryRow(ctx, `SELECT instance_id FROM sandbox_instance_placements WHERE tenant_id = $1 AND id = $2`, in.TenantID, in.ResourceID).Scan(&preInstID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("placement")
				}
				return err
			}
			var instState domain.InstanceState
			hasInst := false
			if inst, ierr := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{TenantID: in.TenantID, ID: preInstID}); ierr == nil {
				instState = domain.InstanceState(inst.State)
				hasInst = true
			} else if !errors.Is(ierr, pgx.ErrNoRows) {
				return ierr
			}
			plm, err := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{TenantID: in.TenantID, ID: in.ResourceID})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("placement")
				}
				return err
			}
			if plm.InstanceID != preInstID {
				return errs.New(errs.CodeConflict, "PLACEMENT_INSTANCE_CHANGED")
			}
			if in.TargetID != "" && plm.TargetID != in.TargetID {
				return errs.NotFound("placement")
			}
			if plm.FinishedAt.Valid {
				return errs.New(errs.CodeConflict, "PLACEMENT_ALREADY_TERMINAL")
			}
			if !isReclaimablePlacementRole(plm.Role) {
				return errs.New(errs.CodeConflict, "PLACEMENT_NOT_RECLAIMABLE")
			}
			isBYOC, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, q, in.TenantID, plm.TargetID)
			if err != nil {
				return err
			}
			if plm.Role == "retired_byoc_pending_confirm" {
				isBYOC = true
			}
			actualKind := domain.DeriveAuthoritativeReclaimKind(domain.ReclaimClassificationInput{
				ResourceKind:              domain.ReclaimResourcePlacement,
				InstanceState:             instState,
				HasInstance:               hasInst,
				TargetIsBYOCVM:            isBYOC,
				RetainedForManualRecovery: plm.RetainedForManualRecovery,
				RetirementReason:          plm.RetirementReason,
			})
			note, isPhysicalDestroy, err := domain.ValidateReclaimResolution(domain.ReclaimResolutionRequest{
				ActorIsPlatformAdmin:     in.ActorIsPlatformAdmin,
				TargetIsPlatformOwned:    isPlatformOwned,
				ActualReclaimKind:        actualKind,
				RequestedReclaimKind:     in.RequestedReclaimKind,
				VerificationConclusion:   in.VerificationConclusion,
				VerificationNote:         in.VerificationNote,
				Reason:                   in.Reason,
				ExpectedDispatchRevision: in.ExpectedDispatchRevision,
			})
			if err != nil {
				if errors.Is(err, domain.ErrTenantCloudAccountAdminRequired) {
					return errs.New(errs.CodePermissionDenied, "TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED")
				}
				return errs.New(errs.CodeInvalidArgument, err.Error())
			}

			if plm.CleanupState == "destroying" || plm.CleanupState == "deleted_verified" || plm.CleanupState == "aborted_post_retirement_modified" {
				return errs.New(errs.CodeConflict, "PLACEMENT_NOT_RECLAIMABLE")
			}
			auditID := ids.New(ids.AuditLog)
			if isPhysicalDestroy {
				actorRole := "tenant_admin"
				actorTenant := in.TenantID
				ownerTenant := in.TenantID
				scopeStr := "tenant_owned"
				if isPlatformOwned {
					actorRole = "platform_admin"
					actorTenant = ""
					ownerTenant = ids.PoolTenant
					scopeStr = "platform_owned"
				}
				tag, err := tx.Exec(ctx, `
					UPDATE sandbox_instance_placements
					SET cleanup_state = 'destroying',
					    p6_auth_category = 'admin_explicit_destroy',
					    p6_authorized_by = $3,
					    p6_authorized_actor_role = $4,
					    p6_authorized_actor_tenant_id = $5,
					    p6_target_owner_tenant_id = $6,
					    p6_target_ownership_scope = $7,
					    p6_audit_event_id = $8,
					    p6_disposal_conclusion = $9,
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
					  AND cleanup_state NOT IN ('destroying', 'deleted_verified', 'aborted_post_retirement_modified')
					  AND role IN ('retired_awaiting_rebuild_verify', 'retired_awaiting_recovery_release', 'retired_byoc_pending_confirm', 'abandoned_pending_reconcile')`,
					in.TenantID, plm.ID, in.ActorUserID, actorRole, actorTenant, ownerTenant, scopeStr, auditID, strings.TrimSpace(in.VerificationConclusion))
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return errs.New(errs.CodeConflict, "PLACEMENT_NOT_RECLAIMABLE")
				}
			} else {
				now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
				n, err := q.CloseSandboxPlacementTerminal(ctx, sqlc.CloseSandboxPlacementTerminalParams{
					TenantID:              in.TenantID,
					ID:                    plm.ID,
					OobAbsentReconciledAt: now,
				})
				if err != nil {
					return err
				}
				if n != 1 {
					return errs.New(errs.CodeConflict, "PLACEMENT_NOT_RECLAIMABLE")
				}
			}
			if s.audit != nil {
				if err := s.audit.Record(ctx, q, audit.Entry{
					ID:           auditID,
					TenantID:     in.TenantID,
					Action:       "destroyTargetReclaimablePlacement",
					ResourceType: "target",
					ResourceID:   plm.TargetID,
					Params: map[string]any{
						"resource_kind":           string(in.ResourceKind),
						"resource_id":             plm.ID,
						"placement_id":            plm.ID,
						"instance_id":             plm.InstanceID,
						"target_id":               plm.TargetID,
						"original_project_id":     plm.OriginalProjectID,
						"data_generation":         plm.DataGeneration,
						"reclaim_kind":            string(actualKind),
						"verification_conclusion": strings.TrimSpace(in.VerificationConclusion),
						"verification_note":       note,
						"reason":                  note,
						"outcome":                 map[bool]string{true: "destroying", false: "oob_reconciled"}[isPhysicalDestroy],
					},
				}); err != nil {
					return err
				}
				actorType, actorID, actorRole := resolveReclaimAuditActor(ctx, in.ActorUserID, in.ActorIsPlatformAdmin)
				action := audit.CloudResourceLifecycleAction{
					TenantID:       in.TenantID,
					ActorType:      actorType,
					ActorID:        actorID,
					ActorRole:      actorRole,
					TargetID:       plm.TargetID,
					InstanceID:     plm.InstanceID,
					PlacementID:    plm.ID,
					FenceSeq:       plm.FenceSeq,
					ProviderHandle: strings.TrimSpace(plm.ProviderHandle),
				}
				if isPhysicalDestroy {
					computeAbsent := plm.ByocComputeAbsentVerified || plm.ComputeAbsentVerifiedAt.Valid
					action.ActionKind = reclaimPhysicalDestroyActionKind(actualKind, isBYOC, computeAbsent)
					action.TriggerSource = audit.TriggerUserAPI
					if in.ActorIsPlatformAdmin {
						action.TriggerSource = audit.TriggerAdminReconcile
					}
					if computeAbsent {
						action.BillingState = audit.BillingStateStoppedStorageOnly
					} else {
						action.BillingState = audit.BillingStateRetiredPendingStop
					}
					action.ReservedCompute = audit.BoolPtr(plm.ReservedCompute)
					action.ReservedDiskBytes = audit.Int64Ptr(plm.ReservedDiskBytes)
					action.Outcome = audit.OutcomeDispatched
				} else {
					action.ActionKind = audit.CloudActionOOBReconcile
					action.TriggerSource = audit.TriggerAdminReconcile
					action.BillingState = audit.BillingStateDeletedVerified
					action.ReservedCompute = audit.BoolPtr(false)
					action.ReservedDiskBytes = audit.Int64Ptr(0)
					action.Outcome = audit.OutcomeOOBReconciled
				}
				return s.RecordCloudResourceLifecycleAction(ctx, q, action)
			}
			return nil
		case domain.ReclaimResourceOrphanCleanup:
			var preInstID string
			if err := tx.QueryRow(ctx, `SELECT instance_id FROM sandbox_orphan_cleanups WHERE tenant_id = $1 AND id = $2`, in.TenantID, in.ResourceID).Scan(&preInstID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("orphan_cleanup")
				}
				return err
			}
			var instState domain.InstanceState
			hasInst := false
			if inst, ierr := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{TenantID: in.TenantID, ID: preInstID}); ierr == nil {
				instState = domain.InstanceState(inst.State)
				hasInst = true
			} else if !errors.Is(ierr, pgx.ErrNoRows) {
				return ierr
			}
			oc, err := q.LockSandboxOrphanCleanupByID(ctx, sqlc.LockSandboxOrphanCleanupByIDParams{TenantID: in.TenantID, ID: in.ResourceID})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("orphan_cleanup")
				}
				return err
			}
			if oc.InstanceID != preInstID {
				return errs.New(errs.CodeConflict, "ORPHAN_CLEANUP_INSTANCE_CHANGED")
			}
			if in.TargetID != "" && oc.TargetID != in.TargetID {
				return errs.NotFound("orphan_cleanup")
			}
			if oc.FinishedAt.Valid {
				return errs.New(errs.CodeConflict, "ORPHAN_CLEANUP_ALREADY_TERMINAL")
			}
			switch oc.CleanupState {
			case "pending_delete", "pending_stop", "pending_confirm":
			default:
				return errs.New(errs.CodeConflict, "ORPHAN_CLEANUP_NOT_RECLAIMABLE")
			}
			isBYOC, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, q, in.TenantID, oc.TargetID)
			if err != nil {
				return err
			}
			actualKind := domain.DeriveAuthoritativeReclaimKind(domain.ReclaimClassificationInput{
				ResourceKind:              domain.ReclaimResourceOrphanCleanup,
				InstanceState:             instState,
				HasInstance:               hasInst,
				TargetIsBYOCVM:            isBYOC,
				RetainedForManualRecovery: oc.RetainedForManualRecovery,
				RetirementReason:          oc.RetirementReason,
			})
			note, isPhysicalDestroy, err := domain.ValidateReclaimResolution(domain.ReclaimResolutionRequest{
				ActorIsPlatformAdmin:     in.ActorIsPlatformAdmin,
				TargetIsPlatformOwned:    isPlatformOwned,
				ActualReclaimKind:        actualKind,
				RequestedReclaimKind:     in.RequestedReclaimKind,
				VerificationConclusion:   in.VerificationConclusion,
				VerificationNote:         in.VerificationNote,
				Reason:                   in.Reason,
				ExpectedDispatchRevision: in.ExpectedDispatchRevision,
			})
			if err != nil {
				if errors.Is(err, domain.ErrTenantCloudAccountAdminRequired) {
					return errs.New(errs.CodePermissionDenied, "TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED")
				}
				return errs.New(errs.CodeInvalidArgument, err.Error())
			}
			auditID := ids.New(ids.AuditLog)
			if isPhysicalDestroy {
				actorRole := "tenant_admin"
				actorTenant := in.TenantID
				ownerTenant := in.TenantID
				scopeStr := "tenant_owned"
				if isPlatformOwned {
					actorRole = "platform_admin"
					actorTenant = ""
					ownerTenant = ids.PoolTenant
					scopeStr = "platform_owned"
				}
				tag, err := tx.Exec(ctx, `
					UPDATE sandbox_orphan_cleanups
					SET cleanup_state = 'destroying',
					    p6_auth_category = 'admin_explicit_destroy',
					    p6_authorized_by = $3,
					    p6_authorized_actor_role = $4,
					    p6_authorized_actor_tenant_id = $5,
					    p6_target_owner_tenant_id = $6,
					    p6_target_ownership_scope = $7,
					    p6_audit_event_id = $8,
					    p6_disposal_conclusion = $9,
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
					  AND cleanup_state IN ('pending_delete', 'pending_stop', 'pending_confirm')`,
					in.TenantID, oc.ID, in.ActorUserID, actorRole, actorTenant, ownerTenant, scopeStr, auditID, strings.TrimSpace(in.VerificationConclusion))
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return errs.New(errs.CodeConflict, "ORPHAN_CLEANUP_NOT_RECLAIMABLE")
				}
			} else {
				now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
				n, err := q.CloseSandboxOrphanCleanupTerminal(ctx, sqlc.CloseSandboxOrphanCleanupTerminalParams{
					TenantID:              in.TenantID,
					ID:                    oc.ID,
					OobAbsentReconciledAt: now,
				})
				if err != nil {
					return err
				}
				if n != 1 {
					return errs.New(errs.CodeConflict, "ORPHAN_CLEANUP_ALREADY_TERMINAL")
				}
			}
			if s.audit != nil {
				if err := s.audit.Record(ctx, q, audit.Entry{
					ID:           auditID,
					TenantID:     in.TenantID,
					Action:       "destroyTargetReclaimablePlacement",
					ResourceType: "target",
					ResourceID:   oc.TargetID,
					Params: map[string]any{
						"resource_kind":           string(in.ResourceKind),
						"resource_id":             oc.ID,
						"instance_id":             oc.InstanceID,
						"target_id":               oc.TargetID,
						"original_project_id":     oc.OriginalProjectID,
						"data_generation":         oc.DataGeneration,
						"reclaim_kind":            string(actualKind),
						"verification_conclusion": strings.TrimSpace(in.VerificationConclusion),
						"verification_note":       note,
						"outcome":                 map[bool]string{true: "destroying", false: "oob_reconciled"}[isPhysicalDestroy],
					},
				}); err != nil {
					return err
				}
				actorType, actorID, actorRole := resolveReclaimAuditActor(ctx, in.ActorUserID, in.ActorIsPlatformAdmin)
				action := audit.CloudResourceLifecycleAction{
					TenantID:        in.TenantID,
					ActorType:       actorType,
					ActorID:         actorID,
					ActorRole:       actorRole,
					TargetID:        oc.TargetID,
					InstanceID:      oc.InstanceID,
					OrphanCleanupID: oc.ID,
					FenceSeq:        oc.FenceSeq,
					ProviderHandle:  strings.TrimSpace(oc.ProviderHandle),
				}
				if isPhysicalDestroy {
					computeAbsent := oc.ComputeAbsentVerifiedAt.Valid
					action.ActionKind = reclaimPhysicalDestroyActionKind(actualKind, isBYOC, computeAbsent)
					action.TriggerSource = audit.TriggerUserAPI
					if in.ActorIsPlatformAdmin {
						action.TriggerSource = audit.TriggerAdminReconcile
					}
					if computeAbsent {
						action.BillingState = audit.BillingStateStoppedStorageOnly
					} else {
						action.BillingState = audit.BillingStateRetiredPendingStop
					}
					action.ReservedCompute = audit.BoolPtr(oc.ReservedCompute)
					action.ReservedDiskBytes = audit.Int64Ptr(oc.ReservedDiskBytes)
					action.Outcome = audit.OutcomeDispatched
				} else {
					action.ActionKind = audit.CloudActionOOBReconcile
					action.TriggerSource = audit.TriggerAdminReconcile
					action.BillingState = audit.BillingStateDeletedVerified
					action.ReservedCompute = audit.BoolPtr(false)
					action.ReservedDiskBytes = audit.Int64Ptr(0)
					action.Outcome = audit.OutcomeOOBReconciled
				}
				return s.RecordCloudResourceLifecycleAction(ctx, q, action)
			}
			return nil
		case domain.ReclaimResourceTransition:
			var preInstID string
			if err := tx.QueryRow(ctx, `SELECT instance_id FROM instance_placement_transitions WHERE tenant_id = $1 AND id = $2`, in.TenantID, in.ResourceID).Scan(&preInstID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("transition")
				}
				return err
			}
			if _, ierr := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{TenantID: in.TenantID, ID: preInstID}); ierr != nil && !errors.Is(ierr, pgx.ErrNoRows) {
				return ierr
			}
			tr, err := q.LockInstancePlacementTransitionByID(ctx, sqlc.LockInstancePlacementTransitionByIDParams{TenantID: in.TenantID, ID: in.ResourceID})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("transition")
				}
				return err
			}
			if tr.InstanceID != preInstID {
				return errs.New(errs.CodeConflict, "TRANSITION_INSTANCE_CHANGED")
			}
			if in.TargetID != "" && tr.TargetID != in.TargetID {
				return errs.NotFound("transition")
			}
			if in.ExpectedDispatchRevision <= 0 || tr.DispatchRevision != in.ExpectedDispatchRevision {
				return errs.New(errs.CodeConflict, "TRANSITION_DISPATCH_REVISION_MISMATCH")
			}
			_, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, q, in.TenantID, tr.TargetID)
			if err != nil {
				return err
			}
			note, _, err := domain.ValidateReclaimResolution(domain.ReclaimResolutionRequest{
				ActorIsPlatformAdmin:     in.ActorIsPlatformAdmin,
				TargetIsPlatformOwned:    isPlatformOwned,
				ActualReclaimKind:        domain.ReclaimKindOrphanTransition,
				RequestedReclaimKind:     domain.ReclaimKindOrphanTransition,
				VerificationConclusion:   in.VerificationConclusion,
				VerificationNote:         in.VerificationNote,
				Reason:                   in.Reason,
				ExpectedDispatchRevision: in.ExpectedDispatchRevision,
			})
			if err != nil {
				return errs.New(errs.CodeInvalidArgument, err.Error())
			}
			n, err := q.ReconcileInstancePlacementTransitionCAS(ctx, sqlc.ReconcileInstancePlacementTransitionCASParams{
				TenantID:                 in.TenantID,
				ID:                       tr.ID,
				ExpectedDispatchRevision: in.ExpectedDispatchRevision,
				ReconcileOutcome:         strings.TrimSpace(in.VerificationConclusion),
			})
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.New(errs.CodeConflict, "TRANSITION_ALREADY_RECONCILED_OR_STALE")
			}
			if s.audit != nil {
				action := "destroyTargetReclaimablePlacement"
				resType := "target"
				resID := tr.TargetID
				if in.ActorIsPlatformAdmin && in.TargetID == "" {
					action = "resolveMultiCloudTransition"
					resType = "platform_settings"
					resID = "default"
				}
				conclusion := strings.TrimSpace(in.VerificationConclusion)
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID:     in.TenantID,
					Action:       action,
					ResourceType: resType,
					ResourceID:   resID,
					Params: map[string]any{
						"resource_kind":              string(in.ResourceKind),
						"resource_id":                tr.ID,
						"instance_id":                tr.InstanceID,
						"target_id":                  tr.TargetID,
						"data_generation":            tr.DataGeneration,
						"expected_dispatch_revision": in.ExpectedDispatchRevision,
						"verification_conclusion":    conclusion,
						"verification_note":          note,
					},
				}); err != nil {
					return err
				}
				actorType, actorID, actorRole := resolveReclaimAuditActor(ctx, in.ActorUserID, in.ActorIsPlatformAdmin)
				actionKind, outcome, billingState, reservedCompute, reservedDiskBytes := reclaimTransitionLifecycleAudit(conclusion)
				return s.RecordCloudResourceLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:          in.TenantID,
					ActionKind:        actionKind,
					TriggerSource:     audit.TriggerAdminReconcile,
					ActorType:         actorType,
					ActorID:           actorID,
					ActorRole:         actorRole,
					TargetID:          tr.TargetID,
					InstanceID:        tr.InstanceID,
					BillingState:      billingState,
					ReservedCompute:   reservedCompute,
					ReservedDiskBytes: reservedDiskBytes,
					Outcome:           outcome,
				})
			}
			return nil
		case domain.ReclaimResourceNodeMigrationLease:
			var preInstID string
			if err := tx.QueryRow(ctx, `SELECT instance_id FROM node_migration_leases WHERE tenant_id = $1 AND id = $2`, in.TenantID, in.ResourceID).Scan(&preInstID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("node_migration_lease")
				}
				return err
			}
			if _, ierr := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{TenantID: in.TenantID, ID: preInstID}); ierr != nil && !errors.Is(ierr, pgx.ErrNoRows) {
				return ierr
			}
			lease, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{TenantID: in.TenantID, ID: in.ResourceID})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("node_migration_lease")
				}
				return err
			}
			if lease.InstanceID != preInstID {
				return errs.New(errs.CodeConflict, "NODE_LEASE_INSTANCE_CHANGED")
			}
			if in.TargetID != "" && lease.TargetID != in.TargetID {
				return errs.NotFound("node_migration_lease")
			}
			if lease.FinishedAt.Valid {
				return errs.New(errs.CodeConflict, "NODE_LEASE_ALREADY_TERMINAL")
			}
			if lease.State != "quarantined_post_cutover_modified" {
				return errs.New(errs.CodeConflict, "NODE_LEASE_NOT_QUARANTINED")
			}
			_, isPlatformOwned, err := resolveReclaimTargetMeta(ctx, q, in.TenantID, lease.TargetID)
			if err != nil {
				return err
			}
			note, _, err := domain.ValidateReclaimResolution(domain.ReclaimResolutionRequest{
				ActorIsPlatformAdmin:     in.ActorIsPlatformAdmin,
				TargetIsPlatformOwned:    isPlatformOwned,
				ActualReclaimKind:        domain.ReclaimKindQuarantinedNodeLease,
				RequestedReclaimKind:     in.RequestedReclaimKind,
				VerificationConclusion:   in.VerificationConclusion,
				VerificationNote:         in.VerificationNote,
				Reason:                   in.Reason,
				ExpectedDispatchRevision: in.ExpectedDispatchRevision,
			})
			if err != nil {
				if errors.Is(err, domain.ErrTenantCloudAccountAdminRequired) {
					return errs.New(errs.CodePermissionDenied, "TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED")
				}
				return errs.New(errs.CodeInvalidArgument, err.Error())
			}
			n, err := q.CloseNodeMigrationLeaseTerminal(ctx, sqlc.CloseNodeMigrationLeaseTerminalParams{
				TenantID:       in.TenantID,
				ID:             lease.ID,
				State:          "quarantined_resolved_terminal",
				ResolutionNote: note,
			})
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.New(errs.CodeConflict, "NODE_LEASE_NOT_QUARANTINED")
			}
			if s.audit != nil {
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID:     in.TenantID,
					Action:       "destroyTargetReclaimablePlacement",
					ResourceType: "target",
					ResourceID:   lease.TargetID,
					Params: map[string]any{
						"resource_kind":       string(in.ResourceKind),
						"resource_id":         lease.ID,
						"instance_id":         lease.InstanceID,
						"target_id":           lease.TargetID,
						"node_id":             lease.NodeID,
						"original_project_id": lease.OriginalProjectID,
						"verification_note":   note,
						"outcome":             "quarantined_resolved_terminal",
					},
				}); err != nil {
					return err
				}
				actorType, actorID, actorRole := resolveReclaimAuditActor(ctx, in.ActorUserID, in.ActorIsPlatformAdmin)
				billingState := audit.BillingStateDeletedVerified
				if strings.TrimSpace(in.VerificationConclusion) == "quarantined_source_restored_offline" {
					billingState = audit.BillingStateStoppedStorageOnly
				}
				return s.RecordCloudResourceLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:        in.TenantID,
					ActionKind:      audit.CloudActionOOBReconcile,
					TriggerSource:   audit.TriggerAdminReconcile,
					ActorType:       actorType,
					ActorID:         actorID,
					ActorRole:       actorRole,
					TargetID:        lease.TargetID,
					InstanceID:      lease.InstanceID,
					MigrationID:     lease.MigrationID,
					FenceSeq:        lease.FenceSeq,
					BillingState:    billingState,
					ReservedCompute: audit.BoolPtr(false),
					Outcome:         audit.OutcomeOOBReconciled,
				})
			}
			return nil
		default:
			return errs.New(errs.CodeInvalidArgument, "unsupported resource_kind")
		}
	})
}

type MultiCloudRolloutBlockersView struct {
	OpenIntents               int64
	OpenPlacements            int64
	OpenOrphanCleanups        int64
	OpenMigrations            int64
	OpenNodeLeases            int64
	UnreconciledTransitions   int64
	PendingSnapshotCleanups   int64
	OpenUnboundN1Tokens       int64
	OpenBoundOrRevokedNTokens int64
}

func rolloutBlockersFromRow(r sqlc.CountMultiCloudRolloutBlockersRow) MultiCloudRolloutBlockersView {
	return MultiCloudRolloutBlockersView{
		OpenIntents:               r.OpenIntents,
		OpenPlacements:            r.OpenPlacements,
		OpenOrphanCleanups:        r.OpenOrphanCleanups,
		OpenMigrations:            r.OpenMigrations,
		OpenNodeLeases:            r.OpenNodeLeases,
		UnreconciledTransitions:   r.UnreconciledTransitions,
		PendingSnapshotCleanups:   r.PendingSnapshotCleanups,
		OpenUnboundN1Tokens:       r.OpenUnboundN1Tokens,
		OpenBoundOrRevokedNTokens: r.OpenBoundOrRevokedNTokens,
	}
}

type MultiCloudRolloutStatusView struct {
	State    MultiCloudRolloutState
	Blockers MultiCloudRolloutBlockersView
}

type TargetMigrationSummaryView struct {
	MigrationID         string
	OperationID         string
	InstanceID          string
	SourceTargetID      string
	DestinationTargetID string
	ActivationMode      domain.MigrationActivationMode
	RPOMode             domain.MigrationRPOMode
	Phase               domain.MigrationPhase
}

func requirePlatformAction(ctx context.Context, a authz.PlatformAction) (auth.Identity, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return auth.Identity{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a); err != nil {
		return auth.Identity{}, err
	}
	return id, nil
}

func (s *MultiCloudService) GetMultiCloudRolloutStatus(ctx context.Context) (MultiCloudRolloutStatusView, error) {
	id, err := requirePlatformAction(ctx, authz.PlatformManageSettings)
	if err != nil {
		return MultiCloudRolloutStatusView{}, err
	}
	var (
		cur      sqlc.GetMultiCloudRolloutSettingsRow
		blockers sqlc.CountMultiCloudRolloutBlockersRow
	)
	err = withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, UserID: id.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			cur, qerr = q.GetMultiCloudRolloutSettings(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			blockers, qerr = q.CountMultiCloudRolloutBlockers(ctx)
			return qerr
		},
	)
	if err != nil {
		return MultiCloudRolloutStatusView{}, err
	}
	return MultiCloudRolloutStatusView{
		State:    rolloutStateFromRow(cur.MultiCloudV1Rollout, cur.QuarantinedDrivers, cur.TransitionLedgerInstalledAt.Time),
		Blockers: rolloutBlockersFromRow(blockers),
	}, nil
}

type UpdateMultiCloudRolloutAPIInput struct {
	Rollout            *domain.MultiCloudRollout
	QuarantinedDrivers *[]string
	Reason             string
}

func (s *MultiCloudService) UpdateMultiCloudRolloutFromAPI(ctx context.Context, in UpdateMultiCloudRolloutAPIInput) (MultiCloudRolloutStatusView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return MultiCloudRolloutStatusView{}, err
	}
	id, err := requirePlatformAction(ctx, authz.PlatformManageSettings)
	if err != nil {
		return MultiCloudRolloutStatusView{}, err
	}
	if in.Rollout == nil && in.QuarantinedDrivers == nil {
		return MultiCloudRolloutStatusView{}, errs.New(errs.CodeInvalidArgument, "rollout or quarantined_drivers is required")
	}
	var cleanedDrivers []string
	var rawDrivers []byte
	if in.QuarantinedDrivers != nil {
		cleanedDrivers = make([]string, 0, len(*in.QuarantinedDrivers))
		for _, d := range *in.QuarantinedDrivers {
			k := strings.TrimSpace(d)
			if k == "" {
				continue
			}
			if !domain.ValidSandboxDriverKey(k) {
				return MultiCloudRolloutStatusView{}, errs.New(errs.CodeInvalidArgument, "invalid driver key: "+k)
			}
			if !slices.Contains(cleanedDrivers, k) {
				cleanedDrivers = append(cleanedDrivers, k)
			}
		}
		slices.Sort(cleanedDrivers)
		var err error
		if rawDrivers, err = json.Marshal(cleanedDrivers); err != nil {
			return MultiCloudRolloutStatusView{}, err
		}
	}
	if in.Rollout != nil && !domain.ValidMultiCloudRollout(*in.Rollout) {
		return MultiCloudRolloutStatusView{}, errs.New(errs.CodeInvalidArgument, "invalid multi_cloud_v1_rollout value")
	}
	var out MultiCloudRolloutStatusView
	err = s.store.WithScopeTx(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockPlatformSettingsForRollout(ctx)
		if err != nil {
			return err
		}
		rolloutStr := cur.MultiCloudV1Rollout
		quarantinedRaw := cur.QuarantinedDrivers
		installedAt := cur.TransitionLedgerInstalledAt.Time
		blockers, err := q.CountMultiCloudRolloutBlockers(ctx)
		if err != nil {
			return err
		}
		if in.Rollout != nil {
			from := domain.MultiCloudRollout(cur.MultiCloudV1Rollout)
			next := *in.Rollout
			if from != next {
				if !domain.CanTransitionMultiCloudRollout(from, next) {
					return errs.New(errs.CodeConflict, fmt.Sprintf("cannot transition multi_cloud_v1_rollout from %s to %s", from, next))
				}
				switch next {
				case domain.MultiCloudRolloutEnabled:
					if blockers.UnreconciledTransitions > 0 {
						return errs.New(errs.CodeConflict, "RECONCILIATION_PENDING")
					}
					if blockers.OpenUnboundN1Tokens > 0 {
						return errs.New(errs.CodeConflict, "UNBOUND_N1_TOKENS_DRAINING")
					}
				case domain.MultiCloudRolloutDisabled:
					if blockers.OpenIntents > 0 || blockers.OpenPlacements > 0 || blockers.OpenOrphanCleanups > 0 ||
						blockers.OpenMigrations > 0 || blockers.OpenNodeLeases > 0 ||
						blockers.UnreconciledTransitions > 0 || blockers.PendingSnapshotCleanups > 0 {
						return errs.New(errs.CodeConflict, "MULTI_CLOUD_V1_RESOURCES_NOT_DRAINED")
					}
					if blockers.OpenBoundOrRevokedNTokens > 0 {
						return errs.New(errs.CodeConflict, "BOUND_N_TOKENS_DRAINING")
					}
				}
				updated, err := q.UpdateMultiCloudRollout(ctx, string(next))
				if err != nil {
					return err
				}
				rolloutStr = updated.MultiCloudV1Rollout
				installedAt = updated.TransitionLedgerInstalledAt.Time
			}
		}
		if in.QuarantinedDrivers != nil {
			updated, err := q.UpdateQuarantinedSandboxDrivers(ctx, rawDrivers)
			if err != nil {
				return err
			}
			quarantinedRaw = updated.QuarantinedDrivers
		}
		out = MultiCloudRolloutStatusView{
			State:    rolloutStateFromRow(rolloutStr, quarantinedRaw, installedAt),
			Blockers: rolloutBlockersFromRow(blockers),
		}
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "updateMultiCloudRollout",
				ResourceType: "platform_settings",
				ResourceID:   "default",
				Params: map[string]any{
					"rollout_mode":        rolloutStr,
					"quarantined_drivers": out.State.QuarantinedDrivers,
					"reason":              strings.TrimSpace(in.Reason),
				},
			})
		}
		return nil
	})
	return out, err
}

type ResolveTransitionAPIInput struct {
	TenantID                 string
	TransitionID             string
	ExpectedDispatchRevision int64
	VerificationConclusion   string
	VerificationNote         string
}

func (s *MultiCloudService) ResolveTransitionFromAPI(ctx context.Context, in ResolveTransitionAPIInput) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	id, err := requirePlatformAction(ctx, authz.PlatformManageSettings)
	if err != nil {
		return err
	}
	return s.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID:                 strings.TrimSpace(in.TenantID),
		ResourceKind:             domain.ReclaimResourceTransition,
		ResourceID:               strings.TrimSpace(in.TransitionID),
		RequestedReclaimKind:     domain.ReclaimKindOrphanTransition,
		VerificationConclusion:   in.VerificationConclusion,
		VerificationNote:         in.VerificationNote,
		ActorIsPlatformAdmin:     true,
		ActorUserID:              id.UserID,
		ExpectedDispatchRevision: in.ExpectedDispatchRevision,
	})
}

type ClearFreshCreateGrantAPIInput struct {
	TenantID           string
	InstanceID         string
	ExpectedGeneration int32
	Reason             string
}

func (s *MultiCloudService) ClearFreshCreateGrantFromAPI(ctx context.Context, in ClearFreshCreateGrantAPIInput) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	id, err := requirePlatformAction(ctx, authz.PlatformManageSettings)
	if err != nil {
		return err
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return errs.New(errs.CodeInvalidArgument, "reason is required")
	}
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{
			TenantID: strings.TrimSpace(in.TenantID),
			ID:       strings.TrimSpace(in.InstanceID),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("instance")
			}
			return err
		}
		n, err := q.ClearInstanceFreshCreateGrantCAS(ctx, sqlc.ClearInstanceFreshCreateGrantCASParams{
			TenantID:           inst.TenantID,
			ID:                 inst.ID,
			ExpectedGeneration: pgtype.Int4{Int32: in.ExpectedGeneration, Valid: true},
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.New(errs.CodeConflict, "FRESH_CREATE_GRANT_NOT_MATCHING")
		}
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "clearMultiCloudFreshCreateGrant",
				ResourceType: "platform_settings",
				ResourceID:   "default",
				Params: map[string]any{
					"tenant_id":           inst.TenantID,
					"instance_id":         inst.ID,
					"expected_generation": in.ExpectedGeneration,
					"reason":              reason,
				},
			})
		}
		return nil
	})
}

type MigrateInstanceTargetAPIInput struct {
	DestinationTargetID  string
	ActivationMode       domain.MigrationActivationMode
	SourceSnapshotID     string
	AllowPointInTimeSnap bool
}

func (s *MultiCloudService) MigrateInstanceTargetFromAPI(ctx context.Context, instanceID string, in MigrateInstanceTargetAPIInput) (TargetMigrationSummaryView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return TargetMigrationSummaryView{}, err
	}
	destID := strings.TrimSpace(in.DestinationTargetID)
	if destID == "" {
		return TargetMigrationSummaryView{}, errs.New(errs.CodeInvalidArgument, "destination_target_id is required")
	}
	var srcTrack, dstTrack domain.RuntimeTrack
	var verifiedSourceTargetID string
	var srcMachineIDs, dstMachineIDs []string
	var srcStorageDomains, dstStorageDomains []string
	verifyDisjoint := false
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("instance")
			}
			return err
		}
		projRole := ""
		if r, perr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: sc.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
		}); perr == nil {
			projRole = r
		}
		if _, err := authz.CanInstance(p, projRole, inst.OwnerID == p.UserID); err != nil {
			return err
		}
		if !inst.TargetID.Valid || inst.TargetID.String == "" {
			return errs.New(errs.CodeConflict, "INSTANCE_NOT_PLACED")
		}
		dstTarget, err := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: sc.TenantID,
			TargetID: destID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("target")
			}
			return err
		}
		if dstTarget.Type == "sandbox" {
			dstTrack = domain.RuntimeTrack2A
			ps, perr := q.GetMultiCloudRolloutSettings(ctx)
			if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
				return perr
			}
			var qRaw []byte
			if perr == nil {
				qRaw = ps.QuarantinedDrivers
			}
			if err := s.checkDestinationSandboxAdmission(ctx, q, dstTarget, qRaw); err != nil {
				return err
			}
		} else {
			dstTrack = domain.RuntimeTrack1
		}
		srcTarget, serr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: sc.TenantID,
			TargetID: inst.TargetID.String,
		})
		if serr != nil {
			if errors.Is(serr, pgx.ErrNoRows) {
				return errs.New(errs.CodeConflict, "SOURCE_TARGET_NOT_FOUND")
			}
			return serr
		}
		verifiedSourceTargetID = srcTarget.ID
		if srcTarget.Type == "sandbox" {
			srcTrack = domain.RuntimeTrack2A
		} else {
			srcTrack = domain.RuntimeTrack1
		}
		if srcTarget.Type == "sandbox" && dstTarget.Type == "sandbox" &&
			srcTarget.SandboxHosting == "self-hosted" && dstTarget.SandboxHosting == "self-hosted" {
			srcEP := strings.TrimRight(strings.TrimSpace(srcTarget.SandboxEndpoint), "/")
			dstEP := strings.TrimRight(strings.TrimSpace(dstTarget.SandboxEndpoint), "/")
			if srcEP == "" || dstEP == "" || strings.EqualFold(srcEP, dstEP) {
				return errs.New(errs.CodeConflict, "SAME_OR_UNPROVEN_PHYSICAL_HOST_USE_REBUILD")
			}
		}
		if srcTarget.Type != "sandbox" && dstTarget.Type != "sandbox" {
			verifyDisjoint = true
			srcNodes, nerr := q.ListTargetNodeMachineIDs(ctx, sqlc.ListTargetNodeMachineIDsParams{TenantID: sc.TenantID, TargetID: srcTarget.ID})
			if nerr != nil {
				return nerr
			}
			dstNodes, nerr := q.ListTargetNodeMachineIDs(ctx, sqlc.ListTargetNodeMachineIDsParams{TenantID: sc.TenantID, TargetID: dstTarget.ID})
			if nerr != nil {
				return nerr
			}
			for _, n := range srcNodes {
				srcMachineIDs = append(srcMachineIDs, n.LinuxMachineID)
				srcStorageDomains = append(srcStorageDomains, n.StorageDomainID)
			}
			for _, n := range dstNodes {
				dstMachineIDs = append(dstMachineIDs, n.LinuxMachineID)
				dstStorageDomains = append(dstStorageDomains, n.StorageDomainID)
			}
		}
		return nil
	})
	if err != nil {
		return TargetMigrationSummaryView{}, err
	}
	res, err := s.StartTargetMigration(ctx, StartTargetMigrationInput{
		TenantID:               sc.TenantID,
		ActorUserID:            p.UserID,
		InstanceID:             instanceID,
		ExpectedSourceTargetID: verifiedSourceTargetID,
		DestinationTargetID:    destID,
		ActivationMode:         in.ActivationMode,
		SourceSnapshotID:       strings.TrimSpace(in.SourceSnapshotID),
		AllowPointInTimeSnap:   in.AllowPointInTimeSnap,
		SourceTrack:            srcTrack,
		DestinationTrack:       dstTrack,
		SourceMachineIDs:       srcMachineIDs,
		DestinationMachineIDs:  dstMachineIDs,
		SourceStorageDomains:   srcStorageDomains,
		DestStorageDomains:     dstStorageDomains,
		VerifyHostDisjoint:     verifyDisjoint,
	})
	if err != nil {
		return TargetMigrationSummaryView{}, err
	}
	if s.enqueueMigration != nil {
		_ = s.enqueueMigration(ctx, res.Migration.TenantID, res.Migration.ID)
	}
	return TargetMigrationSummaryView{
		MigrationID:         res.Migration.ID,
		OperationID:         res.Operation.ID,
		InstanceID:          res.Migration.InstanceID,
		SourceTargetID:      res.Migration.SourceTargetID,
		DestinationTargetID: res.Migration.DestinationTargetID,
		ActivationMode:      domain.MigrationActivationMode(res.Migration.ActivationMode),
		RPOMode:             domain.MigrationRPOMode(res.Migration.RpoMode),
		Phase:               domain.MigrationPhase(res.Migration.Phase),
	}, nil
}

type ReclaimableResourceItem struct {
	ResourceKind      domain.ReclaimResourceKind
	ResourceID        string
	InstanceID        string
	TargetID          string
	OriginalProjectID string
	ReclaimKind       domain.ReclaimKind
	State             string
	DataGeneration    int32
	ProviderHandle    string
	DispatchRevision  int64
	CreatedAt         time.Time
}

func (s *MultiCloudService) ListReclaimableResourcesFromAPI(ctx context.Context, targetID string) ([]ReclaimableResourceItem, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TargetManage); err != nil {
		return nil, err
	}
	var (
		tgt         sqlc.GetExecutionTargetWithSandboxConfigRow
		placements  []sqlc.SandboxInstancePlacement
		orphans     []sqlc.SandboxOrphanCleanup
		transitions []sqlc.InstancePlacementTransition
		leases      []sqlc.NodeMigrationLease
	)
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			tgt, qerr = q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
				TenantID: sc.TenantID,
				TargetID: targetID,
			})
			return notFoundOr(qerr, "target")
		},
		func(q *sqlc.Queries) error {
			var qerr error
			placements, qerr = q.ListReclaimableSandboxPlacementsForTarget(ctx, sqlc.ListReclaimableSandboxPlacementsForTargetParams{
				TenantID: sc.TenantID,
				TargetID: targetID,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			orphans, qerr = q.ListSandboxOrphanCleanupsForTarget(ctx, sqlc.ListSandboxOrphanCleanupsForTargetParams{
				TenantID: sc.TenantID,
				TargetID: targetID,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			transitions, qerr = q.ListUnreconciledTransitionsForTarget(ctx, sqlc.ListUnreconciledTransitionsForTargetParams{
				TenantID: sc.TenantID,
				TargetID: targetID,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			leases, qerr = q.ListQuarantinedNodeLeasesForTarget(ctx, sqlc.ListQuarantinedNodeLeasesForTargetParams{
				TenantID: sc.TenantID,
				TargetID: targetID,
			})
			return qerr
		},
	)
	if err != nil {
		return nil, err
	}
	isBYOC := domain.IsBYOCVMDriver(tgt.SandboxDriver)
	var items []ReclaimableResourceItem
	for _, plm := range placements {
		rk := domain.DeriveAuthoritativeReclaimKind(domain.ReclaimClassificationInput{
			ResourceKind:              domain.ReclaimResourcePlacement,
			TargetIsBYOCVM:            isBYOC,
			RetainedForManualRecovery: plm.RetainedForManualRecovery,
			RetirementReason:          plm.RetirementReason,
		})
		items = append(items, ReclaimableResourceItem{
			ResourceKind:      domain.ReclaimResourcePlacement,
			ResourceID:        plm.ID,
			InstanceID:        plm.InstanceID,
			TargetID:          plm.TargetID,
			OriginalProjectID: plm.OriginalProjectID,
			ReclaimKind:       rk,
			State:             plm.Role,
			DataGeneration:    plm.DataGeneration,
			ProviderHandle:    plm.ProviderHandle,
			CreatedAt:         plm.CreatedAt.Time,
		})
	}
	for _, oc := range orphans {
		rk := domain.DeriveAuthoritativeReclaimKind(domain.ReclaimClassificationInput{
			ResourceKind:              domain.ReclaimResourceOrphanCleanup,
			TargetIsBYOCVM:            isBYOC,
			RetainedForManualRecovery: oc.RetainedForManualRecovery,
			RetirementReason:          oc.RetirementReason,
		})
		items = append(items, ReclaimableResourceItem{
			ResourceKind:      domain.ReclaimResourceOrphanCleanup,
			ResourceID:        oc.ID,
			InstanceID:        oc.InstanceID,
			TargetID:          oc.TargetID,
			OriginalProjectID: oc.OriginalProjectID,
			ReclaimKind:       rk,
			State:             oc.CleanupState,
			DataGeneration:    oc.DataGeneration,
			ProviderHandle:    oc.ProviderHandle,
			CreatedAt:         oc.CreatedAt.Time,
		})
	}
	for _, tr := range transitions {
		items = append(items, ReclaimableResourceItem{
			ResourceKind:      domain.ReclaimResourceTransition,
			ResourceID:        tr.ID,
			InstanceID:        tr.InstanceID,
			TargetID:          tr.TargetID,
			OriginalProjectID: tr.OriginalProjectID,
			ReclaimKind:       domain.ReclaimKindOrphanTransition,
			State:             tr.DestinationEvidenceState,
			DataGeneration:    tr.DataGeneration,
			DispatchRevision:  tr.DispatchRevision,
			CreatedAt:         tr.CreatedAt.Time,
		})
	}
	for _, l := range leases {
		items = append(items, ReclaimableResourceItem{
			ResourceKind:      domain.ReclaimResourceNodeMigrationLease,
			ResourceID:        l.ID,
			InstanceID:        l.InstanceID,
			TargetID:          l.TargetID,
			OriginalProjectID: l.OriginalProjectID,
			ReclaimKind:       domain.ReclaimKindQuarantinedNodeLease,
			State:             l.State,
			CreatedAt:         l.CreatedAt.Time,
		})
	}
	return items, nil
}

type DestroyReclaimableResourceAPIInput struct {
	ResourceKind             domain.ReclaimResourceKind
	RequestedReclaimKind     domain.ReclaimKind
	VerificationConclusion   string
	VerificationNote         string
	Reason                   string
	ExpectedDispatchRevision int64
}

func (s *MultiCloudService) DestroyReclaimableResourceFromAPI(ctx context.Context, targetID, resourceID string, in DestroyReclaimableResourceAPIInput) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TargetManage); err != nil {
		return err
	}
	var isPlatformOwned bool
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		tgt, err := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: sc.TenantID,
			TargetID: targetID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("target")
			}
			return err
		}
		isPlatformOwned = tgt.TenantID == ids.PoolTenant
		return nil
	})
	if err != nil {
		return err
	}
	return s.ResolveReclaimableResource(ctx, ResolveReclaimableResourceInput{
		TenantID:                 sc.TenantID,
		TargetID:                 targetID,
		ResourceKind:             in.ResourceKind,
		ResourceID:               resourceID,
		RequestedReclaimKind:     in.RequestedReclaimKind,
		VerificationConclusion:   in.VerificationConclusion,
		VerificationNote:         in.VerificationNote,
		Reason:                   in.Reason,
		ActorIsPlatformAdmin:     p.SuperAdmin && isPlatformOwned,
		ActorUserID:              p.UserID,
		ExpectedDispatchRevision: in.ExpectedDispatchRevision,
	})
}

func (s *MultiCloudService) RecordCloudResourceLifecycleAction(ctx context.Context, q *sqlc.Queries, action audit.CloudResourceLifecycleAction) error {
	return audit.RecordCloudResourceLifecycleAction(ctx, s.audit, q, action)
}

func rolloutStateFromRow(rollout string, quarantinedRaw []byte, installedAt time.Time) MultiCloudRolloutState {
	var drivers []string
	_ = json.Unmarshal(quarantinedRaw, &drivers)
	return MultiCloudRolloutState{
		Rollout:                   domain.MultiCloudRollout(rollout),
		QuarantinedDrivers:        drivers,
		TransitionLedgerInstalled: installedAt,
	}
}
