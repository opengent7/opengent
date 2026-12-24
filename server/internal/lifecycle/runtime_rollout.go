package lifecycle

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errRolloutBusy = errors.New("runtime rollout is being updated")

func rolloutPendingAllowed(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion, lock bool, result *PendingResult) (bool, error) {
	if inst.LastRuntimeRolloutID == "" || rv.ID != inst.PendingRuntimeVersionID.String {
		return false, nil
	}
	var r sqlc.RuntimeRollout
	var err error
	var skipped bool
	if lock {
		r, err = q.GetPendingRolloutForShare(ctx, sqlc.GetPendingRolloutForShareParams{
			RolloutID: inst.LastRuntimeRolloutID, TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		skipped = errors.Is(err, pgx.ErrNoRows)
	}
	if !lock || skipped {
		r, err = q.GetRuntimeRollout(ctx, inst.LastRuntimeRolloutID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tr, err := q.GetRuntimeRolloutInstance(ctx, sqlc.GetRuntimeRolloutInstanceParams{TenantID: inst.TenantID, RolloutID: r.ID, InstanceID: inst.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if skipped {
		return false, errRolloutBusy
	}
	if tr.AppliedMutationSeq != inst.RuntimeVersionMutationSeq {
		return false, nil
	}
	pending, err := domain.ParsePendingImage(inst.PendingImage)
	if err != nil {
		return false, err
	}
	if r.RollbackStatus == "" {
		if (r.Status != "active" && r.Status != "cancelled") || tr.RollbackState != "" || r.RuntimeVersionID != rv.ID ||
			r.MetadataRevision != rv.MetadataRevision || rv.Status != domain.RuntimePublished || !rv.IsDefault || pending != nil {
			return false, nil
		}
		if tr.Status == "pending" {
			return true, nil
		}
		if tr.Status != "upgrading" && (r.Status != "cancelled" || tr.Status != "failed") {
			return false, nil
		}
		op, err := RolloutRestartOperation(ctx, q, tr)
		if err != nil {
			return false, err
		}
		switch op.Status {
		case OpStatusPending, OpStatusRunning:
			return tr.Status == "upgrading", nil
		case OpStatusSucceeded:
			if tr.Status != "upgrading" {
				return false, nil
			}
		case OpStatusFailed:
			if r.Status != "cancelled" && op.ErrorCode != ReasonIdleRestartDeferred {
				return false, nil
			}
		default:
			return false, nil
		}
		if inst.RuntimeVersionID == rv.ID {
			return false, nil
		}
		result.retryRollout = &tr
		return true, nil
	}
	if r.RollbackStatus != domain.RuntimeRolloutRollbackRollingBack || tr.RollbackState != domain.RuntimeRolloutRollbackStateRollingBack ||
		!tr.PreviousRuntimeVersionID.Valid || tr.PreviousRuntimeVersionID.String != rv.ID ||
		(rv.Status != domain.RuntimePublished && rv.Status != domain.RuntimeDeprecated) {
		return false, nil
	}
	if tr.RollbackOperationID.Valid {
		op, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && op.ID != tr.RollbackOperationID.String) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if !tr.PreviousCustomImageID.Valid {
		return tr.PreviousImage == rv.ImageRef && !tr.PreviousCustomImageBuildID.Valid &&
			((pending == nil && !inst.CustomImageID.Valid) || (pending != nil && pending.CustomImageID == nil)), nil
	}
	if pending == nil || pending.CustomImageID == nil || *pending.CustomImageID != tr.PreviousCustomImageID.String ||
		!tr.PreviousCustomImageBuildID.Valid || pending.CustomImageBuildID != tr.PreviousCustomImageBuildID.String {
		return false, nil
	}
	build, err := q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: inst.TenantID, ID: pending.CustomImageBuildID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return build.Status == domain.BuildSucceeded && build.RuntimeVersionID == rv.ID && build.CustomImageID == *pending.CustomImageID && build.ImageRef == tr.PreviousImage, nil
}

func RolloutRestartOperation(ctx context.Context, q *sqlc.Queries, tr sqlc.RuntimeRolloutInstance) (sqlc.Operation, error) {
	if !tr.OperationID.Valid {
		return sqlc.Operation{}, nil
	}
	op, err := q.GetOperation(ctx, sqlc.GetOperationParams{TenantID: tr.TenantID, ID: tr.OperationID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, nil
	}
	if err != nil {
		return sqlc.Operation{}, err
	}
	if op.Type != OpRestart || op.ActorType != "system" || op.InstanceID != tr.InstanceID || op.CreatedAt.Time.Before(tr.CreatedAt.Time) {
		return sqlc.Operation{}, nil
	}
	return op, nil
}

func RecordRolloutTransition(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, tr sqlc.RuntimeRolloutInstance, phase, from, to, reason string, opID pgtype.Text) error {
	params := map[string]any{
		"rollout_id": tr.RolloutID, "phase": phase, "from_status": from, "to_status": to, "reason": reason,
	}
	if opID.Valid {
		params["operation_id"] = opID.String
	}
	return rec.Record(ctx, q, audit.Entry{
		TenantID: tr.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "reconcileRuntimeRolloutInstance",
		ResourceType: "instance", ResourceID: tr.InstanceID, Params: params,
	})
}

func UpdateForwardRolloutProgress(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, tr *sqlc.RuntimeRolloutInstance, next, reason string, opID, ensureID pgtype.Text) error {
	if err := q.UpdateRuntimeRolloutInstanceStateAndSeq(ctx, sqlc.UpdateRuntimeRolloutInstanceStateAndSeqParams{
		TenantID: tr.TenantID, RolloutID: tr.RolloutID, InstanceID: tr.InstanceID,
		Status: next, OperationID: opID, AppliedMutationSeq: tr.AppliedMutationSeq,
	}); err != nil {
		return err
	}
	if tr.Status != next {
		if !ensureID.Valid && (tr.Status == "upgrading" || tr.Status == "failed") {
			ensureID = tr.OperationID
		}
		if err := RecordRolloutTransition(ctx, q, rec, *tr, "forward", tr.Status, next, reason, ensureID); err != nil {
			return err
		}
	}
	tr.Status, tr.OperationID = next, opID
	return nil
}
