package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const MaxCreationHops = 4

type SandboxHopIntentInput struct {
	TenantID               string
	ProjectID              string
	InstanceID             string
	OperationID            string
	TargetID               string
	DataClass              string
	DataGeneration         int32
	DestinationFingerprint string
	AccountScopeDigest     string
	CredentialVersionID    string
	SandboxRuntime         string
	ResolvedSandboxImage   string
	ResolvedRuntimeVerID   string
	ResolvedPlatformEntry  string
	ExpectedSSHHostPubKey  string
	ReservedDiskBytes      int64
}

func (c *Controller) CreateSandboxHopIntent(ctx context.Context, in SandboxHopIntentInput) (sqlc.SandboxCreationIntent, error) {
	var created sqlc.SandboxCreationIntent
	err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: in.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		if domain.MultiCloudRollout(ps.MultiCloudV1Rollout) != domain.MultiCloudRolloutEnabled {
			return errs.New(errs.CodeConflict, "MULTI_CLOUD_V1_NOT_ENABLED")
		}
		var quarantined []string
		if len(ps.QuarantinedDrivers) > 0 {
			if uerr := json.Unmarshal(ps.QuarantinedDrivers, &quarantined); uerr != nil {
				return fmt.Errorf("decode quarantined_drivers: %w", uerr)
			}
		}
		tgt, terr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: in.TenantID,
			TargetID: in.TargetID,
		})
		if terr != nil {
			if errors.Is(terr, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "TARGET_NOT_FOUND")
			}
			return terr
		}
		if tgt.Type == "sandbox" {
			if strings.TrimSpace(tgt.SandboxDriver) == "" {
				return errs.New(errs.CodeConflict, "SANDBOX_CONFIG_MISSING")
			}
			if serr := domain.CheckTargetDriverAdmission(tgt.SandboxDriver, c.productionMode, quarantined, !c.productionMode); serr != nil {
				return errs.New(errs.CodeConflict, serr.Error())
			}
			if tgt.SandboxDriver == domain.SandboxDriverComputeSDK {
				cfg, cerr := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
					TargetID: tgt.ID,
					TenantID: tgt.TenantID,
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
				if serr := domain.ValidateComputeSDKSubProvider(extra["sub_provider"], c.productionMode, quarantined); serr != nil {
					return errs.New(errs.CodeConflict, serr.Error())
				}
			}
		}
		if err := q.LockTenantInstances(ctx, in.TenantID); err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: in.TenantID, ID: in.InstanceID})
		if err != nil {
			return err
		}
		if inst.CreationClosed {
			return errs.New(errs.CodeConflict, "INSTANCE_CREATION_ALREADY_CLOSED")
		}
		op, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: in.TenantID, ID: in.OperationID})
		if err != nil {
			return err
		}
		nextAttempt := op.CreationAttemptSeq + 1
		if nextAttempt > MaxCreationHops {
			return errs.New(errs.CodeConflict, fmt.Sprintf("MAX_CREATION_HOPS_EXCEEDED (%d)", MaxCreationHops))
		}
		openIntents, err := q.LockSandboxCreationIntentsForInstance(ctx, sqlc.LockSandboxCreationIntentsForInstanceParams{
			TenantID:   in.TenantID,
			InstanceID: in.InstanceID,
		})
		if err != nil {
			return err
		}
		for _, prev := range openIntents {
			if prev.TargetID == in.TargetID {
				return errs.New(errs.CodeConflict, "DUPLICATE_FALLBACK_TARGET")
			}
			if prev.State == "reserved" || prev.State == "dispatched" {
				if _, aerr := q.AbandonSandboxCreationIntent(ctx, sqlc.AbandonSandboxCreationIntentParams{
					TenantID:         in.TenantID,
					ID:               prev.ID,
					RetirementReason: "fallback_hop_switched",
				}); aerr != nil {
					return aerr
				}
				actorType, actorID := opAuditActor(op)
				var billingState audit.CloudResourceBillingState
				if prev.State == "dispatched" || strings.TrimSpace(prev.ProviderHandle) != "" {
					billingState = audit.BillingStateRetiredPendingStop
				}
				if aerr := c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:          in.TenantID,
					ActionKind:        audit.CloudActionRetire,
					TriggerSource:     opTriggerSource(op),
					ActorType:         actorType,
					ActorID:           actorID,
					TargetID:          prev.TargetID,
					InstanceID:        in.InstanceID,
					IntentID:          prev.ID,
					OperationID:       in.OperationID,
					FenceSeq:          prev.FenceSeq,
					ProviderHandle:    strings.TrimSpace(prev.ProviderHandle),
					BillingState:      billingState,
					ReservedCompute:   audit.BoolPtr(prev.ReservedCompute),
					ReservedDiskBytes: audit.Int64Ptr(prev.ReservedDiskBytes),
					Outcome:           audit.OutcomeSucceeded,
				}); aerr != nil {
					return aerr
				}
			}
		}
		fenceSeq, err := q.BumpInstanceFenceSeq(ctx, sqlc.BumpInstanceFenceSeqParams{
			TenantID: in.TenantID,
			ID:       in.InstanceID,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE operations
			SET creation_attempt_seq = $3,
			    create_fallback_cancellable = true,
			    requires_v1_placement_ledger = true,
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2`,
			in.TenantID, in.OperationID, nextAttempt); err != nil {
			return err
		}
		dataClass := in.DataClass
		if dataClass == "" {
			dataClass = domain.DataClassDurable
		}
		var credVer pgtype.Text
		if in.CredentialVersionID != "" {
			credVer = pgtype.Text{String: in.CredentialVersionID, Valid: true}
		}
		var img, rtID, entry pgtype.Text
		if in.ResolvedSandboxImage != "" {
			img = pgtype.Text{String: in.ResolvedSandboxImage, Valid: true}
		}
		if in.ResolvedRuntimeVerID != "" {
			rtID = pgtype.Text{String: in.ResolvedRuntimeVerID, Valid: true}
		}
		if in.ResolvedPlatformEntry != "" {
			entry = pgtype.Text{String: in.ResolvedPlatformEntry, Valid: true}
		}
		created, err = q.CreateSandboxCreationIntent(ctx, sqlc.CreateSandboxCreationIntentParams{
			ID:                       ids.New(ids.Placement),
			TenantID:                 in.TenantID,
			OriginalProjectID:        in.ProjectID,
			ProjectID:                pgtype.Text{String: in.ProjectID, Valid: true},
			InstanceID:               in.InstanceID,
			OperationID:              in.OperationID,
			TargetID:                 in.TargetID,
			AttemptSeq:               nextAttempt,
			DataClass:                dataClass,
			DataGeneration:           in.DataGeneration,
			State:                    "reserved",
			CreateOutcomeState:       "not_dispatched",
			ExpectedSshHostPubkey:    in.ExpectedSSHHostPubKey,
			SandboxRuntime:           in.SandboxRuntime,
			ResolvedSandboxImage:     img,
			ResolvedRuntimeVersionID: rtID,
			ResolvedPlatformEntry:    entry,
			DataOwnerOpID:            in.OperationID,
			DestinationFingerprint:   in.DestinationFingerprint,
			AccountScopeDigest:       in.AccountScopeDigest,
			CredentialVersionID:      credVer,
			QuotaOwner:               true,
			ReservedCompute:          true,
			ReservedInstances:        1,
			ReservedDiskBytes:        in.ReservedDiskBytes,
			FenceSeq:                 max(int64(fenceSeq), 1),
		})
		if err != nil {
			return err
		}
		actorType, actorID := opAuditActor(op)
		return c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:          in.TenantID,
			ActionKind:        audit.CloudActionProvision,
			TriggerSource:     opTriggerSource(op),
			ActorType:         actorType,
			ActorID:           actorID,
			TargetID:          created.TargetID,
			InstanceID:        created.InstanceID,
			IntentID:          created.ID,
			OperationID:       created.OperationID,
			FenceSeq:          created.FenceSeq,
			BillingState:      audit.BillingStateRunningBilled,
			ReservedCompute:   audit.BoolPtr(created.ReservedCompute),
			ReservedDiskBytes: audit.Int64Ptr(created.ReservedDiskBytes),
			Outcome:           audit.OutcomeDispatched,
		})
	})
	return created, err
}

func (c *Controller) RecordSandboxHopProviderHandle(ctx context.Context, tenantID, intentID, providerHandle string) (sqlc.SandboxCreationIntent, error) {
	var updated sqlc.SandboxCreationIntent
	err := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.MarkSandboxCreationIntentDispatched(ctx, sqlc.MarkSandboxCreationIntentDispatchedParams{
			TenantID: tenantID,
			ID:       intentID,
		}); err != nil {
			return err
		}
		var rerr error
		updated, rerr = q.RecordSandboxCreationIntentHandle(ctx, sqlc.RecordSandboxCreationIntentHandleParams{
			TenantID:       tenantID,
			ID:             intentID,
			ProviderHandle: providerHandle,
		})
		if rerr != nil {
			return rerr
		}
		return c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:          tenantID,
			ActionKind:        audit.CloudActionProvision,
			TriggerSource:     audit.TriggerLifecycleWorker,
			ActorType:         audit.ActorSystem,
			ActorID:           "lifecycle",
			TargetID:          updated.TargetID,
			InstanceID:        updated.InstanceID,
			IntentID:          updated.ID,
			OperationID:       updated.OperationID,
			FenceSeq:          updated.FenceSeq,
			ProviderHandle:    strings.TrimSpace(updated.ProviderHandle),
			BillingState:      audit.BillingStateRunningBilled,
			ReservedCompute:   audit.BoolPtr(updated.ReservedCompute),
			ReservedDiskBytes: audit.Int64Ptr(updated.ReservedDiskBytes),
			Outcome:           audit.OutcomeSucceeded,
		})
	})
	return updated, err
}
