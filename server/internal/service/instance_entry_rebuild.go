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

const WarningPlatformEntryRebuildSkipped = "platform_entry_rebuild_skipped"

const (
	entryRebuildNoSnapshots = "snapshots_unavailable"
	entryRebuildRecovery    = "unfinished_recovery"
	entryRebuildQuota       = "snapshot_quota_exceeded"
)

type autoRebuild struct {
	reason      string
	warning     string
	warningData map[string]any
	params      map[string]any
}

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

// 无法安全做重建前快照时发警告并照常启动（ok=false），严守 rebuild_snapshot_fallback 不自动回退历史快照。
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
