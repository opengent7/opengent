package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	phaseRebuildKeepDelete      = "rebuild_keep_delete"
	phaseAwaitRebuildKeepDelete = "await_rebuild_keep_delete"
)

const ReasonDataNotProtected = "DATA_NOT_PROTECTED"

const ReasonSnapshotFallbackNotConfirmed = "SNAPSHOT_FALLBACK_NOT_CONFIRMED"

const (
	WarningRebuildDataNotProtected    = "rebuild_data_not_protected"
	WarningRebuildFromEarlierSnapshot = "rebuild_from_earlier_snapshot"
)

type dataKeeper interface {
	KeepsData(ctx context.Context, inst provider.Instance) bool
}

func (c *Controller) keepsData(ctx context.Context, inst sqlc.AgentInstance) bool {
	k, ok := c.providerFor(ctx, inst).(dataKeeper)
	return ok && k.KeepsData(ctx, instanceRef(inst))
}

func (c *Controller) rebuildMustKeepData(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (bool, error) {
	if op.SnapshotID.Valid || !c.keepsData(ctx, inst) {
		return false, nil
	}
	var keep bool
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		recovery, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			keep = true
			return nil
		}
		if err != nil {
			return err
		}
		keep = !recovery.BackupSnapshotID.Valid
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("load recovery of %s: %w", inst.ID, err)
	}
	return keep, nil
}

func (c *Controller) rebuildCaptureFailed(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, code, msg string) (next, error) {
	in := domain.RebuildCaptureInput{From: domain.InstanceState(op.ResumeState), RequireConfirmation: !op.RebuildFallbackAllowed}
	var fallback sqlc.Snapshot
	if in.From == domain.StateFailed {
		in.KeepsData = c.keepsData(ctx, inst)
	}
	if in.KeepsData {
		err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			if op.RestoreSnapshotID.Valid {
				fallback, err = q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: op.RestoreSnapshotID.String})
			} else {
				fallback, err = q.LatestAvailableSnapshot(ctx, sqlc.LatestAvailableSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			}
			if errors.Is(err, pgx.ErrNoRows) {
				fallback = sqlc.Snapshot{}
				return nil
			}
			return err
		})
		if err != nil {
			return next{}, fmt.Errorf("find a snapshot to rebuild %s from: %w", inst.ID, err)
		}
		in.HasSnapshot = fallback.ID != "" && fallback.ID != op.SnapshotID.String && fallback.Status == "available"
	}
	switch domain.DecideRebuildCapture(in) {
	case domain.RebuildCaptureFail:
		return c.failWith(ctx, op, inst, code, msg, nil)
	case domain.RebuildCaptureRefuse:
		c.o.Logger.WarnContext(ctx, "rebuild refused: the current data cannot be captured and no snapshot exists",
			"instance_id", inst.ID, "operation_id", op.ID, "reason", code, "message", msg)
		return c.failWith(ctx, op, inst, ReasonDataNotProtected,
			"the instance data could not be backed up and there is no available snapshot; the sandbox and its volumes were left untouched ("+code+": "+msg+")",
			func(q *sqlc.Queries) error {
				return warnRebuildNotProtected(ctx, q, inst, op, domain.RebuildWarningNoSnapshot, code+": "+msg, sqlc.Snapshot{})
			})
	case domain.RebuildCaptureNeedsConfirmation:
		c.o.Logger.WarnContext(ctx, "rebuild stopped: falling back to an earlier snapshot needs confirmation",
			"instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", fallback.ID, "reason", code, "message", msg)
		return c.failWith(ctx, op, inst, ReasonSnapshotFallbackNotConfirmed,
			"the instance data could not be backed up; rebuild again with confirm_snapshot_fallback to restore snapshot "+fallback.ID+
				" into fresh volumes (nothing was deleted; "+code+": "+msg+")",
			func(q *sqlc.Queries) error {
				return warnRebuildNotProtected(ctx, q, inst, op, domain.RebuildWarningConfirmationRequired, code+": "+msg, fallback)
			})
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if op.SnapshotID.Valid {
			if _, err := q.FailSnapshotCAS(ctx, sqlc.FailSnapshotCASParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: code + ": " + msg}); err != nil {
				return err
			}
		}
		if _, err := q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, SnapshotID: pgtype.Text{}, RestoreSnapshotID: text(fallback.ID),
			ResumeState: op.ResumeState, RebuildTargetID: op.RebuildTargetID,
		}); err != nil {
			return err
		}
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseRebuildDelete})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("fall back to snapshot %s for %s: %w", fallback.ID, inst.ID, err)
	}
	c.o.Logger.WarnContext(ctx, "the current data could not be captured; rebuilding from an earlier snapshot into fresh volumes",
		"instance_id", inst.ID, "operation_id", op.ID, "snapshot_id", fallback.ID, "reason", code, "message", msg)
	return proceed, nil
}

func (c *Controller) awaitRebuildKeepDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.NodeResult != "error" || nodeErrorCode(op.NodeError) != provider.CodeDataNotProtected {
		return c.awaitNode(ctx, op, inst, c.o.StopTimeout, phaseRebuildKeepDelete, c.rebuildKeptDeleted)
	}
	c.o.Logger.WarnContext(ctx, "rebuild refused by the provider: deleting the sandbox would delete uncaptured data",
		"instance_id", inst.ID, "operation_id", op.ID, "error", op.NodeError)
	return c.failWith(ctx, op, inst, ReasonDataNotProtected,
		"deleting the sandbox would also delete data that was not backed up; the sandbox and its volumes were left untouched ("+op.NodeError+")",
		func(q *sqlc.Queries) error {
			if _, err := q.CompleteInstanceRecovery(ctx, sqlc.CompleteInstanceRecoveryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, SnapshotID: text(restoreSnapshotID(op)),
			}); err != nil {
				return err
			}
			return warnRebuildNotProtected(ctx, q, inst, op, domain.RebuildWarningVolumesNotRetained, op.NodeError, sqlc.Snapshot{})
		})
}

func warnRebuildNotProtected(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, op sqlc.Operation, reason, message string,
	snap sqlc.Snapshot,
) error {
	data := map[string]any{"code": WarningRebuildDataNotProtected, "reason": reason, "message": message}
	saved := domain.InstanceRebuildWarning{
		Code: WarningRebuildDataNotProtected, Reason: reason, OperationID: op.ID, OccurredAt: timeNow(),
	}
	if snap.ID != "" {
		data["snapshot_id"], saved.SnapshotID = snap.ID, snap.ID
		if snap.CompletedAt.Valid {
			at := snap.CompletedAt.Time.UTC()
			data["snapshot_completed_at"], saved.SnapshotCompletedAt = at.Format(time.RFC3339), &at
		}
	}
	if err := q.SetInstanceRebuildWarning(ctx, sqlc.SetInstanceRebuildWarningParams{
		TenantID: inst.TenantID, ID: inst.ID, RebuildWarning: domain.MarshalRebuildWarning(saved),
	}); err != nil {
		return fmt.Errorf("save rebuild warning: %w", err)
	}
	if err := EmitInstanceWarning(ctx, q, inst, data); err != nil {
		return err
	}
	return nil
}

func (c *Controller) rebuildKeptDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	var snapAt time.Time
	if snap, err := c.loadSnapshot(ctx, op.TenantID, restoreSnapshotID(op)); err == nil && snap.CompletedAt.Valid {
		snapAt = snap.CompletedAt.Time.UTC()
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := transitionRecoveryData(ctx, q, op, inst, true)
		if err != nil {
			return err
		}
		if err := q.ClearInstancePlacement(ctx, sqlc.ClearInstancePlacementParams{
			TenantID: inst.TenantID, ID: inst.ID, TargetID: op.RebuildTargetID,
		}); err != nil {
			return err
		}
		data := map[string]any{
			"code": WarningRebuildFromEarlierSnapshot, "snapshot_id": restoreSnapshotID(op),
			"data_generation": cur.DataGeneration, "previous_data_generation": inst.DataGeneration,
		}
		if !snapAt.IsZero() {
			data["snapshot_completed_at"] = snapAt.Format(time.RFC3339)
		}
		if err := EmitInstanceWarning(ctx, q, cur, data); err != nil {
			return err
		}
		if _, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSchedule}); err != nil {
			return err
		}
		attemptID := ""
		if op.Attempts > 0 {
			attemptID = nodeOpID(op, op.Attempts)
		}
		return c.recordOpCloudLifecycleAction(
			ctx, q, op, inst, audit.CloudActionDeleteCompute, audit.OutcomeSucceeded,
			audit.BillingStateStoppedStorageOnly, audit.BoolPtr(false), optionalDiskBytesPtr(inst.DiskBytes),
			attemptID, 0, "", "",
		)
	})
	if errors.Is(err, errStaleRecoveryTransition) {
		return finished, nil
	}
	if err != nil {
		return next{}, fmt.Errorf("switch %s to fresh volumes: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "rebuilding into fresh volumes; the previous volumes are retained", "instance_id", inst.ID,
		"operation_id", op.ID, "previous_data_generation", inst.DataGeneration)
	return proceed, nil
}
