package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 修改沙箱目标的平台入口后已有实例的处理（D-080；产品负责人 2026-10-24，确认事项 54）：目标的 platform_entry_migration 为
// rebuild_on_next_wake 时，沙箱记录了另一个入口的实例在下一次启动或唤醒时改为重建——先做重建前快照，再删除沙箱、按目标当前的
// 入口新建并从快照恢复（与手动 :rebuild 相同，D-079 的数据保护同样适用）。默认 keep_until_rebuild 不做任何事。

// WarningPlatformEntryRebuildSkipped 是"应当重建到新入口、但本次按原入口启动"的实例警告代码（data.reason 见下）。
const WarningPlatformEntryRebuildSkipped = "platform_entry_rebuild_skipped"

// 跳过自动重建的原因。
const (
	entryRebuildNoSnapshots = "snapshots_unavailable"
	entryRebuildRecovery    = "unfinished_recovery"
	entryRebuildQuota       = "snapshot_quota_exceeded"
)

// beginEntryRebuild 在启动 / 唤醒的事务中检查是否应改为重建到目标当前的入口；应当且可以时开始重建并返回 ok=true。不能安全重建
// （没有快照存储、有未完成的恢复、快照配额已满）时记实例警告，返回 ok=false，调用方按原入口照常启动。
func (s *InstanceService) beginEntryRebuild(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, project sqlc.Project,
	actor lifecycle.Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
	if !inst.TargetID.Valid {
		return sqlc.Operation{}, inst, false, nil
	}
	row, err := q.GetInstanceEntryMigration(ctx, sqlc.GetInstanceEntryMigrationParams{TenantID: inst.TenantID, ID: inst.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, inst, false, nil
	}
	if err != nil {
		return sqlc.Operation{}, inst, false, fmt.Errorf("load platform entry migration of %s: %w", inst.ID, err)
	}
	if !domain.PlatformEntryRebuildDue(row.PlatformEntryMigration, row.TargetEntry, row.InstanceEntry) {
		return sqlc.Operation{}, inst, false, nil
	}
	skip := func(reason string) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
		return sqlc.Operation{}, inst, false, lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{
			"code": WarningPlatformEntryRebuildSkipped, "reason": reason, "platform_entry": row.InstanceEntry, "target_platform_entry": row.TargetEntry,
		})
	}
	if s.requireSnapshots() != nil {
		return skip(entryRebuildNoSnapshots)
	}
	if _, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err == nil {
		return skip(entryRebuildRecovery)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return sqlc.Operation{}, inst, false, err
	}
	if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
		if errs.From(err).Code == errs.CodeQuotaExceeded {
			return skip(entryRebuildQuota)
		}
		return sqlc.Operation{}, inst, false, err
	}
	if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	resume := inst.State
	op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRebuild, domain.StateRebuilding, actor, idempotencyKey)
	if err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	snap, err := newSnapshot(ctx, q, inst, SnapshotPreRebuild, op.ID, actor.UserID)
	if err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
		TenantID: op.TenantID, ID: op.ID, SnapshotID: text(snap.ID), ResumeState: resume,
	}); err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	entry := audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorUser, ActorID: actor.UserID,
		Action: "rebuildInstance", ResourceType: "instance", ResourceID: inst.ID,
		Params: map[string]any{
			"operation_id": op.ID, "snapshot_id": snap.ID, "from_state": resume, "reason": "platform_entry_changed",
			"from_platform_entry": row.InstanceEntry, "platform_entry": row.TargetEntry,
		},
	}
	if actor.System || actor.UserID == "" {
		entry.ActorType, entry.ActorID = audit.ActorSystem, "system"
	}
	if err := s.audit.Record(ctx, q, entry); err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	return op, inst, true, nil
}
