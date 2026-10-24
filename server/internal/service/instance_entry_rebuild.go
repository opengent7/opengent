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

// autoRebuild 是一次启动 / 唤醒改为受保护重建的原因：目标的平台入口已改（确认事项 54）或沙箱运行的镜像落后于实例记录
// （第 145 项，租户策略 sandbox_upgrade_apply=auto_rebuild）。两者同时成立时一次重建一并处理。
type autoRebuild struct {
	// reason 是审计参数 reason（platform_entry_changed / sandbox_image_changed）。
	reason string
	// warning 是不能安全重建、按原样启动时的实例警告代码；warningData 是警告的其他字段。
	warning     string
	warningData map[string]any
	// params 是写入审计的其他参数。
	params map[string]any
}

// autoRebuildDue 返回这次启动是否应改为重建（nil 表示不需要）。entry 为 false 时不检查平台入口（入口迁移只在启动与唤醒时
// 生效，确认事项 54）。
func (s *InstanceService) autoRebuildDue(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, entry bool) (*autoRebuild, error) {
	if !inst.TargetID.Valid {
		return nil, nil
	}
	var out *autoRebuild
	if entry {
		row, err := q.GetInstanceEntryMigration(ctx, sqlc.GetInstanceEntryMigrationParams{TenantID: inst.TenantID, ID: inst.ID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, fmt.Errorf("load platform entry migration of %s: %w", inst.ID, err)
		case domain.PlatformEntryRebuildDue(row.PlatformEntryMigration, row.TargetEntry, row.InstanceEntry):
			out = &autoRebuild{
				reason: "platform_entry_changed", warning: WarningPlatformEntryRebuildSkipped,
				warningData: map[string]any{"platform_entry": row.InstanceEntry, "target_platform_entry": row.TargetEntry},
				params:      map[string]any{"from_platform_entry": row.InstanceEntry, "platform_entry": row.TargetEntry},
			}
		}
	}
	upgrade, err := sandboxUpgradeRebuildDue(ctx, q, inst)
	if err != nil || !upgrade {
		return out, err
	}
	if out != nil {
		out.params["sandbox_image_changed"] = true
		return out, nil
	}
	return &autoRebuild{
		reason: "sandbox_image_changed", warning: WarningSandboxUpgradeRebuildSkipped,
		warningData: map[string]any{
			"runtime_version_id": inst.RuntimeVersionID, "sandbox_runtime_version_id": inst.SandboxRuntimeVersionID.String,
		},
		params: map[string]any{
			"runtime_version_id": inst.RuntimeVersionID, "sandbox_runtime_version_id": inst.SandboxRuntimeVersionID.String,
			"pending_runtime_version_id": inst.PendingRuntimeVersionID.String,
		},
	}, nil
}

// beginAutoRebuild 在启动 / 唤醒（entry 为 true）或重启的事务中检查是否应改为受保护的重建；应当且可以时开始重建并返回
// ok=true。不能安全重建（没有快照存储、有未完成的恢复、快照配额已满）时记实例警告，返回 ok=false，调用方照常启动。
// 重建前快照、数据保护与手动 :rebuild 相同（D-079）；租户要求确认后才从历史快照恢复（rebuild_snapshot_fallback）时，
// 自动发起的重建同样不自动回退。
func (s *InstanceService) beginAutoRebuild(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, project sqlc.Project,
	actor lifecycle.Actor, idempotencyKey string, entry bool,
) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
	due, err := s.autoRebuildDue(ctx, q, inst, entry)
	if err != nil || due == nil {
		return sqlc.Operation{}, inst, false, err
	}
	skip := func(reason string) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
		data := map[string]any{"code": due.warning, "reason": reason}
		for k, v := range due.warningData {
			data[k] = v
		}
		return sqlc.Operation{}, inst, false, lifecycle.EmitInstanceWarning(ctx, q, inst, data)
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
	fallback, err := rebuildFallbackAllowed(ctx, q, inst.TenantID, false)
	if err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	if !fallback {
		if err := q.SetOperationRebuildFallbackAllowed(ctx, sqlc.SetOperationRebuildFallbackAllowedParams{
			TenantID: op.TenantID, ID: op.ID, Allowed: false,
		}); err != nil {
			return sqlc.Operation{}, inst, false, err
		}
		op.RebuildFallbackAllowed = false
	}
	params := map[string]any{"operation_id": op.ID, "snapshot_id": snap.ID, "from_state": resume, "reason": due.reason}
	for k, v := range due.params {
		params[k] = v
	}
	e := audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorUser, ActorID: actor.UserID,
		Action: "rebuildInstance", ResourceType: "instance", ResourceID: inst.ID, Params: params,
	}
	if actor.System || actor.UserID == "" {
		e.ActorType, e.ActorID = audit.ActorSystem, "system"
	}
	if err := s.audit.Record(ctx, q, e); err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	return op, inst, true, nil
}
