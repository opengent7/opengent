package lifecycle

import (
	"context"
	"math"
	"strings"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func opTriggerSource(op sqlc.Operation) audit.CloudResourceTriggerSource {
	if op.Type == OpReclaim {
		return audit.TriggerReclaimSweep
	}
	if op.MigrationID.Valid && strings.TrimSpace(op.MigrationID.String) != "" {
		return audit.TriggerMigrationWorker
	}
	return audit.TriggerLifecycleWorker
}

func opAuditActor(op sqlc.Operation) (actorType, actorID string) {
	reqBy := strings.TrimSpace(op.RequestedBy.String)
	if op.RequestedBy.Valid && reqBy != "" {
		switch op.ActorType {
		case audit.ActorUser:
			return audit.ActorUser, reqBy
		case audit.ActorServiceAccount:
			return audit.ActorServiceAccount, reqBy
		}
	}
	if op.Type == OpReclaim {
		return audit.ActorSystem, "reclaim_sweep"
	}
	if op.MigrationID.Valid && strings.TrimSpace(op.MigrationID.String) != "" {
		return audit.ActorSystem, "migration_worker"
	}
	return audit.ActorSystem, "lifecycle"
}

func opPhaseCloudActionKind(op sqlc.Operation, inst sqlc.AgentInstance, phase string, ensure *provider.EnsureRequest) (audit.CloudResourceActionKind, bool) {
	switch phase {
	case phaseEnsure, phaseAwaitEnsure:
		switch op.Type {
		case OpCreate, OpRebuild, OpRestore:
			return audit.CloudActionProvision, true
		case OpRetry:
			if (ensure != nil && ensure.AllowCreateData) || (!inst.SandboxImage.Valid && inst.ActualState == "") {
				return audit.CloudActionProvision, true
			}
			return audit.CloudActionStart, true
		case OpStart, OpWake, OpRestart:
			return audit.CloudActionStart, true
		}
	case phaseSnapshotEnsure, phaseAwaitSnapshotEnsure:
		return audit.CloudActionStart, true
	case phaseStop, phaseAwaitStop, phaseStopWithPendingRevoke, phaseAwaitStopPendingRevoke:
		return audit.CloudActionStop, true
	case phaseDelete, phaseAwaitDelete, phaseReclaimDelete, phaseAwaitReclaimDelete, phaseRebuildDelete, phaseAwaitRebuildDelete:
		return audit.CloudActionPurgeVolumes, true
	case phaseRebuildKeepDelete, phaseAwaitRebuildKeepDelete:
		return audit.CloudActionDeleteCompute, true
	}
	return "", false
}

func stoppedBillingStateForDriver(sandboxDriver string) (audit.CloudResourceBillingState, bool) {
	if entry, ok := domain.LookupDriverCatalogEntry(sandboxDriver); ok && entry.BillingStopMode == domain.BillingStopPoweredOffFullRate {
		return audit.BillingStateStoppedFullRate, true
	}
	return audit.BillingStateStoppedStorageOnly, false
}

func resolveStoppedBillingState(ctx context.Context, q *sqlc.Queries, tenantID, targetID string, isNode bool) (audit.CloudResourceBillingState, bool) {
	if isNode || q == nil || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(targetID) == "" {
		return audit.BillingStateStoppedStorageOnly, false
	}
	tgt, err := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
		TenantID: tenantID,
		TargetID: targetID,
	})
	if err != nil {
		return audit.BillingStateStoppedStorageOnly, false
	}
	return stoppedBillingStateForDriver(tgt.SandboxDriver)
}

func uint64FenceToInt64(seq uint64) int64 {
	if seq == 0 {
		return 0
	}
	if seq > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(seq)
}

func optionalDiskBytesPtr(diskBytes int64) *int64 {
	if diskBytes <= 0 {
		return nil
	}
	return audit.Int64Ptr(diskBytes)
}

func reconcileNodeStopErrorCode(detail string) string {
	code := nodeErrorCode(detail)
	if code == "" {
		return ""
	}
	switch code {
	case ReasonNoCapacity,
		ReasonCancelled,
		ReasonNodeUnavailable,
		ReasonNodeFailed,
		ReasonNodeTimeout,
		ReasonRuntimeNotReady,
		ReasonSessionRevokeFailed,
		ReasonNodeRemoved,
		ReasonInstanceNotFound,
		ReasonHostFirewallUnhealthy,
		ReasonInstanceClassDeleted,
		ReasonPoolGrantRevoked,
		ReasonRegistrySecretForbidden,
		ReasonImagePrepareFailed,
		ReasonSnapshotFailed,
		ReasonRestoreFailed,
		ReasonDataNotProtected,
		provider.CodeUnschedulable,
		provider.CodeUnschedulableWithdrawFailed,
		provider.CodeStopNotDispatched,
		provider.CodeStaleStop,
		provider.CodeDataAuthorization,
		provider.CodeDataProtectionUnsupported:
		return code
	default:
		return ReasonNodeFailed
	}
}

func (c *Controller) recordCloudLifecycleAction(ctx context.Context, q *sqlc.Queries, action audit.CloudResourceLifecycleAction) error {
	if c == nil || c.o.Audit == nil {
		return nil
	}
	if strings.TrimSpace(action.TenantID) == "" || strings.TrimSpace(action.TargetID) == "" {
		return nil
	}
	return audit.RecordCloudResourceLifecycleAction(ctx, c.o.Audit, q, action)
}

func (c *Controller) recordOpCloudLifecycleAction(
	ctx context.Context,
	q *sqlc.Queries,
	op sqlc.Operation,
	inst sqlc.AgentInstance,
	actionKind audit.CloudResourceActionKind,
	outcome audit.CloudResourceActionOutcome,
	billingState audit.CloudResourceBillingState,
	reservedCompute *bool,
	reservedDiskBytes *int64,
	attemptID string,
	fenceSeq int64,
	providerHandle string,
	errorCode string,
) error {
	if c == nil || c.o.Audit == nil {
		return nil
	}
	targetID := strings.TrimSpace(inst.TargetID.String)
	if !inst.TargetID.Valid || targetID == "" {
		return nil
	}
	tenantID := strings.TrimSpace(inst.TenantID)
	if tenantID == "" {
		tenantID = strings.TrimSpace(op.TenantID)
	}
	if tenantID == "" {
		return nil
	}
	actorType, actorID := opAuditActor(op)
	migrationID := ""
	if op.MigrationID.Valid {
		migrationID = strings.TrimSpace(op.MigrationID.String)
	}
	return audit.RecordCloudResourceLifecycleAction(ctx, c.o.Audit, q, audit.CloudResourceLifecycleAction{
		TenantID:          tenantID,
		ActionKind:        actionKind,
		TriggerSource:     opTriggerSource(op),
		ActorType:         actorType,
		ActorID:           actorID,
		TargetID:          targetID,
		InstanceID:        inst.ID,
		OperationID:       op.ID,
		MigrationID:       migrationID,
		AttemptID:         attemptID,
		FenceSeq:          fenceSeq,
		ProviderHandle:    providerHandle,
		BillingState:      billingState,
		ReservedCompute:   reservedCompute,
		ReservedDiskBytes: reservedDiskBytes,
		Outcome:           outcome,
		ErrorCode:         errorCode,
	})
}
