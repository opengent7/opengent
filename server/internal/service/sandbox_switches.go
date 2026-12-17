package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 沙箱镜像创建时固化：on_rebuild 待重建生效，auto_rebuild 下次启动/唤醒/重启转为受保护重建。

const WarningSandboxUpgradeRebuildSkipped = "sandbox_upgrade_rebuild_skipped"

func applySandboxSwitches(upgradeApply *string, cur domain.SandboxSwitches, params map[string]any) (domain.SandboxSwitches, error) {
	out := cur
	if upgradeApply != nil {
		if err := domain.ValidateSandboxUpgradeApply(*upgradeApply); err != nil {
			return cur, invalidArgument("sandbox_upgrade_apply", err)
		}
		out.SandboxUpgradeApply = *upgradeApply
		if out.SandboxUpgradeApply == "" {
			out.SandboxUpgradeApply = domain.SandboxUpgradeOnRebuild
		}
	}
	params["sandbox_upgrade_apply"] = out.SandboxUpgradeApply
	return out, nil
}

func sandboxImageOf(inst sqlc.AgentInstance) domain.SandboxImage {
	return domain.SandboxImage{
		Image: inst.Image, RuntimeVersionID: inst.RuntimeVersionID,
		SandboxImage: inst.SandboxImage.String, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String,
		PendingRuntime: inst.PendingRuntimeVersionID.Valid, PendingImage: len(inst.PendingImage) > 0,
	}
}

func tenantSandboxUpgradeApply(ctx context.Context, q *sqlc.Queries, tenantID string) (string, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return "", err
	}
	p, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return "", err
	}
	return p.SandboxUpgradeApply, nil
}

func sandboxUpgradeRebuildDue(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	img := sandboxImageOf(inst)
	if !img.UpgradePending() {
		return false, nil
	}
	apply, err := tenantSandboxUpgradeApply(ctx, q, inst.TenantID)
	if err != nil || apply != domain.SandboxUpgradeAutoRebuild {
		return false, err
	}
	if img.Stale() {
		return true, nil
	}
	return pendingChangeApplies(ctx, q, inst)
}

func pendingChangeApplies(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	pending, err := domain.ParsePendingImage(inst.PendingImage)
	if err != nil {
		return false, err
	}
	if pending != nil {
		return pendingImageReady(ctx, q, inst, pending)
	}
	if !inst.PendingRuntimeVersionID.Valid || inst.PendingRuntimeVersionID.String == inst.RuntimeVersionID {
		return false, nil
	}
	rv, err := q.GetRuntimeVersion(ctx, inst.PendingRuntimeVersionID.String)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return rv.Status == domain.RuntimePublished || rv.Status == domain.RuntimeDeprecated, nil
}

// 平台入口迁移仅在启动与唤醒时触发，重启路径不检查。
func (s *InstanceService) restartAsRebuild(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, actor lifecycle.Actor,
	idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, bool, error) {
	if inst.State != string(domain.StateRunning) || !inst.SandboxImage.Valid {
		return sqlc.Operation{}, inst, false, nil
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
	if err != nil {
		return sqlc.Operation{}, inst, false, err
	}
	return s.beginAutoRebuild(ctx, q, tx, inst, project, actor, idempotencyKey, false)
}

type SandboxUpgradeView struct {
	Apply                   string
	SandboxRuntimeVersionID string
}

func sandboxInstanceSettings(ctx context.Context, q *sqlc.Queries) (domain.SandboxInstanceSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.SandboxInstanceSettings{}, err
	}
	return domain.ParseSandboxInstanceSettings(ps.SandboxInstance)
}

func (s *PlatformService) GetSandboxInstanceSettings(ctx context.Context) (domain.SandboxInstanceSettings, error) {
	var out domain.SandboxInstanceSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = sandboxInstanceSettings(ctx, q)
		return err
	})
	if err != nil {
		return out, fmt.Errorf("get sandbox instance settings: %w", err)
	}
	return out, nil
}

type SandboxInstanceSettingsInput struct {
	SessionRestartNotifyTenantAdmins *bool
	SessionRestartWarningMinutes     *int
	EgressReapplyOnStartup           *bool
}

func (s *PlatformService) UpdateSandboxInstanceSettings(ctx context.Context, in SandboxInstanceSettingsInput) (domain.SandboxInstanceSettings, error) {
	var out domain.SandboxInstanceSettings
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		if err := q.LockPlatformSettings(ctx); err != nil {
			return err
		}
		cur, err := sandboxInstanceSettings(ctx, q)
		if err != nil {
			return err
		}
		next := cur
		if in.SessionRestartNotifyTenantAdmins != nil {
			next.SessionRestartNotifyTenantAdmins = *in.SessionRestartNotifyTenantAdmins
		}
		if in.SessionRestartWarningMinutes != nil {
			next.SessionRestartWarningMinutes = *in.SessionRestartWarningMinutes
		}
		if in.EgressReapplyOnStartup != nil {
			next.EgressReapplyOnStartup = *in.EgressReapplyOnStartup
		}
		if err := next.Validate(); err != nil {
			return invalidArgument("session_restart_warning_minutes", err)
		}
		row, err := q.SetSandboxInstanceSettings(ctx, next.JSON())
		if err != nil {
			return err
		}
		if out, err = domain.ParseSandboxInstanceSettings(row.SandboxInstance); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateSandboxInstanceSettings", ResourceType: "platform_settings", ResourceID: "sandbox_instance",
			Params: map[string]any{
				"session_restart_notify_tenant_admins": next.SessionRestartNotifyTenantAdmins,
				"session_restart_warning_minutes":      next.SessionRestartWarningMinutes,
				"egress_reapply_on_startup":            next.EgressReapplyOnStartup,
				"previous": map[string]any{
					"session_restart_notify_tenant_admins": cur.SessionRestartNotifyTenantAdmins,
					"session_restart_warning_minutes":      cur.SessionRestartWarningMinutes,
					"egress_reapply_on_startup":            cur.EgressReapplyOnStartup,
				},
			},
		})
	})
	if err != nil {
		return domain.SandboxInstanceSettings{}, fmt.Errorf("update sandbox instance settings: %w", err)
	}
	return out, nil
}
