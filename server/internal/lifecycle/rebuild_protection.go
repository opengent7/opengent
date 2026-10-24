package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 重建的数据保护（D-079）：当前数据未保全时，重建只能删除计算资源、保留原卷，并恢复到新的一组卷。
//
// rebuild_keep_delete → await_rebuild_keep_delete：Delete 带 KeepData。Provider 只删除计算资源（卷独立保留），做不到时
// 回报 DATA_NOT_PROTECTED 且不做任何改动；成功后实例换用下一组卷（data_generation + 1）再调度、恢复。
const (
	phaseRebuildKeepDelete      = "rebuild_keep_delete"
	phaseAwaitRebuildKeepDelete = "await_rebuild_keep_delete"
)

// ReasonDataNotProtected 表示重建会删除未保全的数据而被拒绝：没有删除任何数据，原资源与卷保持不动。
const ReasonDataNotProtected = "DATA_NOT_PROTECTED"

// ReasonSnapshotFallbackNotConfirmed 表示做不出重建前快照、可以从历史快照恢复，但租户要求确认（rebuild_snapshot_fallback=
// require_confirmation，待确认第 30 项）而这次重建没有确认：没有删除任何数据，再次发起并带 confirm_snapshot_fallback 后回退。
const ReasonSnapshotFallbackNotConfirmed = "SNAPSHOT_FALLBACK_NOT_CONFIRMED"

// 重建数据保护的实例警告代码（instance.warning 的 data.code）。
const (
	// WarningRebuildDataNotProtected：重建被拒绝，原沙箱与卷保持不动；需要管理员人工导出或修复（data.reason、data.message）。
	WarningRebuildDataNotProtected = "rebuild_data_not_protected"
	// WarningRebuildFromEarlierSnapshot：无法读取当前数据，重建从更早的快照（data.snapshot_id、data.snapshot_completed_at）
	// 恢复到新的一组卷（data.data_generation）；快照之后的写入保留在原卷（data.previous_data_generation）中，可人工找回。
	WarningRebuildFromEarlierSnapshot = "rebuild_from_earlier_snapshot"
)

// dataKeeper 由能在删除计算资源时保留持久卷的 Provider 实现（sandbox.Router 按目标的驱动回答）。
type dataKeeper interface {
	KeepsData(ctx context.Context, inst provider.Instance) bool
}

func (c *Controller) keepsData(ctx context.Context, inst sqlc.AgentInstance) bool {
	k, ok := c.providerFor(ctx, inst).(dataKeeper)
	return ok && k.KeepsData(ctx, instanceRef(inst))
}

// rebuildMustKeepData 报告这次删除是否必须保留原卷：本次没有重建前快照，受保护的恢复也没有备份当前卷的数据（来源是
// 更早的快照）。只对能保留卷的 Provider 生效；其他 Provider 在这种情况下本来就不会走到删除（重建前快照失败即结束）。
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

// rebuildCaptureFailed 处理重建前快照未完成（打包、上传、启动或 Runtime Agent 不可达）。此时没有删除任何数据。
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
	if op.SnapshotID.Valid {
		if snap, err := c.loadSnapshot(ctx, op.TenantID, op.SnapshotID.String); err == nil && snap.Status != "available" {
			c.cleanupSnapshotObjects(ctx, inst, snap)
		}
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if op.SnapshotID.Valid {
			if err := q.FailSnapshot(ctx, sqlc.FailSnapshotParams{TenantID: op.TenantID, ID: op.SnapshotID.String, Error: code + ": " + msg}); err != nil {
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

// awaitRebuildKeepDelete 等待只删除计算资源的结果。Provider 拒绝（DATA_NOT_PROTECTED）时什么也没有改动：解除本次固定的
// 恢复来源（它没有保护任何已删除的数据），操作失败，原沙箱与卷保持不动。
func (c *Controller) awaitRebuildKeepDelete(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if op.NodeResult != "error" || nodeErrorCode(op.NodeError) != provider.CodeDataNotProtected {
		return c.awaitNode(ctx, op, inst, c.o.StopTimeout, phaseRebuildKeepDelete, c.rebuildKeptDeleted)
	}
	c.o.Logger.WarnContext(ctx, "rebuild refused by the provider: deleting the sandbox would delete uncaptured data",
		"instance_id", inst.ID, "operation_id", op.ID, "error", op.NodeError)
	return c.failWith(ctx, op, inst, ReasonDataNotProtected,
		"deleting the sandbox would also delete data that was not backed up; the sandbox and its volumes were left untouched ("+op.NodeError+")",
		func(q *sqlc.Queries) error {
			// 拒绝意味着原沙箱仍在、Provider 从未删除它（只删计算资源的路径不会删除这类沙箱），也就没有开始恢复。
			if _, err := q.CompleteInstanceRecovery(ctx, sqlc.CompleteInstanceRecoveryParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, SnapshotID: text(restoreSnapshotID(op)),
			}); err != nil {
				return err
			}
			return warnRebuildNotProtected(ctx, q, inst, op, domain.RebuildWarningVolumesNotRetained, op.NodeError, sqlc.Snapshot{})
		})
}

// warnRebuildNotProtected 在重建被拒绝的同一事务中发出 rebuild_data_not_protected 警告，并保存在实例的 rebuild_warning 上
// （t3code#57）：离线的客户端也能拿到可恢复的快照（snap，没有时为零值）与原因。发起新的重建或重建成功时清除。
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
	if err := EmitInstanceWarning(ctx, q, inst, data); err != nil {
		return err
	}
	if err := q.SetInstanceRebuildWarning(ctx, sqlc.SetInstanceRebuildWarningParams{
		TenantID: inst.TenantID, ID: inst.ID, RebuildWarning: domain.MarshalRebuildWarning(saved),
	}); err != nil {
		return fmt.Errorf("save rebuild warning: %w", err)
	}
	return nil
}

// rebuildKeptDeleted 在计算资源删除、原卷保留后换用下一组卷，再重新调度。与进入调度阶段在同一事务中提交，重试不会重复
// 递增。
func (c *Controller) rebuildKeptDeleted(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	var snapAt time.Time
	if snap, err := c.loadSnapshot(ctx, op.TenantID, restoreSnapshotID(op)); err == nil && snap.CompletedAt.Valid {
		snapAt = snap.CompletedAt.Time.UTC()
	}
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.AdvanceInstanceDataGeneration(ctx, sqlc.AdvanceInstanceDataGenerationParams{TenantID: inst.TenantID, ID: inst.ID})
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
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseSchedule})
		return err
	})
	if err != nil {
		return next{}, fmt.Errorf("switch %s to fresh volumes: %w", inst.ID, err)
	}
	c.o.Logger.InfoContext(ctx, "rebuilding into fresh volumes; the previous volumes are retained", "instance_id", inst.ID,
		"operation_id", op.ID, "previous_data_generation", inst.DataGeneration)
	return proceed, nil
}
