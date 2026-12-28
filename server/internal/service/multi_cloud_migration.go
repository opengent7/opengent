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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var validLinuxMachineIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

type MultiCloudService struct {
	store *store.Store
	audit *audit.Recorder
}

func NewMultiCloudService(st *store.Store, rec *audit.Recorder) *MultiCloudService {
	return &MultiCloudService{store: st, audit: rec}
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

type MultiCloudRolloutState struct {
	Rollout                   domain.MultiCloudRollout
	QuarantinedDrivers        []string
	TransitionLedgerInstalled time.Time
}

func (s *MultiCloudService) TransitionMultiCloudRollout(ctx context.Context, nextRollout domain.MultiCloudRollout, reason string) (MultiCloudRolloutState, error) {
	if !domain.ValidMultiCloudRollout(nextRollout) {
		return MultiCloudRolloutState{}, errs.New(errs.CodeInvalidArgument, "invalid multi_cloud_v1_rollout value")
	}
	var out MultiCloudRolloutState
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockPlatformSettingsForRollout(ctx)
		if err != nil {
			return err
		}
		from := domain.MultiCloudRollout(cur.MultiCloudV1Rollout)
		if from == nextRollout {
			out = rolloutStateFromRow(cur.MultiCloudV1Rollout, cur.QuarantinedDrivers, cur.TransitionLedgerInstalledAt.Time)
			return nil
		}
		if !domain.CanTransitionMultiCloudRollout(from, nextRollout) {
			return errs.New(errs.CodeConflict, fmt.Sprintf("cannot transition multi_cloud_v1_rollout from %s to %s", from, nextRollout))
		}
		blockers, err := q.CountMultiCloudRolloutBlockers(ctx)
		if err != nil {
			return err
		}
		switch nextRollout {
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
		updated, err := q.UpdateMultiCloudRollout(ctx, string(nextRollout))
		if err != nil {
			return err
		}
		out = rolloutStateFromRow(updated.MultiCloudV1Rollout, updated.QuarantinedDrivers, updated.TransitionLedgerInstalledAt.Time)
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "updateQuarantinedSandboxDrivers",
				ResourceType: "platform_settings",
				ResourceID:   "default",
				Params: map[string]any{
					"action_subtype": "rollout_transition",
					"rollout_mode":   string(nextRollout),
					"reason":         strings.TrimSpace(reason),
				},
			})
		}
		return nil
	})
	return out, err
}

func (s *MultiCloudService) UpdateQuarantinedDrivers(ctx context.Context, drivers []string, reason string) (MultiCloudRolloutState, error) {
	cleaned := make([]string, 0, len(drivers))
	for _, d := range drivers {
		k := strings.TrimSpace(d)
		if k == "" {
			continue
		}
		if !domain.ValidSandboxDriverKey(k) {
			return MultiCloudRolloutState{}, errs.New(errs.CodeInvalidArgument, "invalid driver key: "+k)
		}
		if !slices.Contains(cleaned, k) {
			cleaned = append(cleaned, k)
		}
	}
	slices.Sort(cleaned)
	raw, err := json.Marshal(cleaned)
	if err != nil {
		return MultiCloudRolloutState{}, err
	}
	var out MultiCloudRolloutState
	err = s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockPlatformSettingsForRollout(ctx); err != nil {
			return err
		}
		updated, err := q.UpdateQuarantinedSandboxDrivers(ctx, raw)
		if err != nil {
			return err
		}
		out = rolloutStateFromRow(updated.MultiCloudV1Rollout, updated.QuarantinedDrivers, updated.TransitionLedgerInstalledAt.Time)
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "updateQuarantinedSandboxDrivers",
				ResourceType: "platform_settings",
				ResourceID:   "default",
				Params: map[string]any{
					"action_subtype":      "quarantine_drivers",
					"quarantined_drivers": cleaned,
					"reason":              strings.TrimSpace(reason),
				},
			})
		}
		return nil
	})
	return out, err
}

type StartTargetMigrationInput struct {
	TenantID              string
	ActorUserID           string
	InstanceID            string
	DestinationTargetID   string
	ActivationMode        domain.MigrationActivationMode
	SourceSnapshotID      string
	AllowPointInTimeSnap  bool
	SourceTrack           domain.RuntimeTrack
	DestinationTrack      domain.RuntimeTrack
	SourceMachineIDs      []string
	DestinationMachineIDs []string
	VerifyHostDisjoint    bool
}

type StartTargetMigrationResult struct {
	Migration sqlc.InstanceTargetMigration
	Operation sqlc.Operation
}

func (s *MultiCloudService) StartTargetMigration(ctx context.Context, in StartTargetMigrationInput) (StartTargetMigrationResult, error) {
	if in.DestinationTrack == domain.RuntimeTrack2B {
		return StartTargetMigrationResult{}, errs.New(errs.CodeConflict, "TRACK2B_MIGRATION_DESTINATION_FORBIDDEN")
	}
	if in.VerifyHostDisjoint {
		if err := ValidatePhysicalHostDisjointness(in.SourceMachineIDs, in.DestinationMachineIDs); err != nil {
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
		if inst.TargetID.String == in.DestinationTargetID {
			return errs.New(errs.CodeConflict, "SAME_TARGET_USE_REBUILD")
		}
		rpoMode := domain.MigrationRPOFreshCapture
		var cleanSnapID pgtype.Text
		cleanProofValid := false
		if in.SourceSnapshotID != "" && in.AllowPointInTimeSnap {
			rpoMode = domain.MigrationRPOExplicitSnapshot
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
	TargetIsBYOCVM           bool
	TargetIsPlatformOwned    bool
	ExpectedDispatchRevision int64
}

func (s *MultiCloudService) ResolveReclaimableResource(ctx context.Context, in ResolveReclaimableResourceInput) error {
	sc := store.Scope{TenantID: in.TenantID, UserID: in.ActorUserID}
	if in.ActorIsPlatformAdmin {
		sc = store.Scope{Platform: true, UserID: in.ActorUserID}
	}
	return s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		switch in.ResourceKind {
		case domain.ReclaimResourcePlacement:
			plm, err := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{TenantID: in.TenantID, ID: in.ResourceID})
			if err != nil {
				return err
			}
			if plm.FinishedAt.Valid {
				return errs.New(errs.CodeConflict, "PLACEMENT_ALREADY_TERMINAL")
			}
			var instState domain.InstanceState
			hasInst := false
			if inst, ierr := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{TenantID: in.TenantID, ID: plm.InstanceID}); ierr == nil {
				instState = domain.InstanceState(inst.State)
				hasInst = true
			}
			actualKind := domain.DeriveAuthoritativeReclaimKind(domain.ReclaimClassificationInput{
				ResourceKind:              domain.ReclaimResourcePlacement,
				InstanceState:             instState,
				HasInstance:               hasInst,
				TargetIsBYOCVM:            in.TargetIsBYOCVM,
				RetainedForManualRecovery: plm.RetainedForManualRecovery,
				RetirementReason:          plm.RetirementReason,
			})
			note, isPhysicalDestroy, err := domain.ValidateReclaimResolution(domain.ReclaimResolutionRequest{
				ActorIsPlatformAdmin:     in.ActorIsPlatformAdmin,
				TargetIsPlatformOwned:    in.TargetIsPlatformOwned,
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
				if in.TargetIsPlatformOwned {
					actorRole = "platform_admin"
					actorTenant = ""
					ownerTenant = ids.PoolTenant
					scopeStr = "platform_owned"
				}
				if _, err := tx.Exec(ctx, `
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
					WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL`,
					in.TenantID, plm.ID, in.ActorUserID, actorRole, actorTenant, ownerTenant, scopeStr, auditID, strings.TrimSpace(in.VerificationConclusion)); err != nil {
					return err
				}
			} else {
				now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
				if _, err := q.CloseSandboxPlacementTerminal(ctx, sqlc.CloseSandboxPlacementTerminalParams{
					TenantID:              in.TenantID,
					ID:                    plm.ID,
					OobAbsentReconciledAt: now,
				}); err != nil {
					return err
				}
			}
			if s.audit != nil {
				action := "destroyTargetReclaimablePlacement"
				resType := "target"
				resID := plm.TargetID
				if in.ActorIsPlatformAdmin {
					action = "updateQuarantinedSandboxDrivers"
					resType = "platform_settings"
					resID = "default"
				}
				return s.audit.Record(ctx, q, audit.Entry{
					Action:       action,
					ResourceType: resType,
					ResourceID:   resID,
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
				})
			}
			return nil
		default:
			return errs.New(errs.CodeInvalidArgument, "unsupported resource_kind")
		}
	})
}

func (s *MultiCloudService) RecordCloudResourceLifecycleAction(ctx context.Context, q *sqlc.Queries, targetID string, params map[string]any) error {
	if s.audit == nil {
		return nil
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action:       "recordCloudResourceLifecycleAction",
		ResourceType: "target",
		ResourceID:   targetID,
		Params:       params,
	})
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
