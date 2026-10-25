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

// 沙箱目标上 :upgrade 的生效方式（D-084，第 145 项；domain/sandbox_switches.go）。沙箱只在创建时确定镜像，之后的启动只
// 恢复它：:upgrade 换的 Runtime 版本或镜像在实例记录中生效，沙箱却仍运行原镜像。租户策略 sandbox_upgrade_apply 为
// on_rebuild（默认）时保持这一行为，实例接口给出"待重建后生效"（sandbox.upgrade_pending）；为 auto_rebuild 时，有待生效
// 变更的沙箱实例在下一次启动、唤醒或重启（含运行中实例的 :upgrade）时改为受保护的重建（beginAutoRebuild）。

// WarningSandboxUpgradeRebuildSkipped 是"应当重建以运行新的 Runtime 版本或镜像、但本次按原沙箱启动"的实例警告代码
// （data.reason 与 platform_entry_rebuild_skipped 相同：snapshots_unavailable / unfinished_recovery / snapshot_quota_exceeded）。
const WarningSandboxUpgradeRebuildSkipped = "sandbox_upgrade_rebuild_skipped"

// applySandboxSwitches 把设置了的项覆盖到当前值上并校验；参数写入审计。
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

// sandboxImageOf 返回实例的沙箱镜像状态。
func sandboxImageOf(inst sqlc.AgentInstance) domain.SandboxImage {
	return domain.SandboxImage{
		Image: inst.Image, RuntimeVersionID: inst.RuntimeVersionID,
		SandboxImage: inst.SandboxImage.String, SandboxRuntimeVersionID: inst.SandboxRuntimeVersionID.String,
		PendingRuntime: inst.PendingRuntimeVersionID.Valid, PendingImage: len(inst.PendingImage) > 0,
	}
}

// tenantSandboxUpgradeApply 返回租户策略 sandbox_upgrade_apply（读取时已规范化）。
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

// sandboxUpgradeRebuildDue 报告实例的下一次启动是否应因沙箱镜像落后而改为重建：实例已有沙箱（sandbox_image 只在沙箱目标上
// 记录），租户策略为 auto_rebuild，且沙箱运行的镜像与实例记录不同，或有这次启动会实际应用的待生效变更（自定义镜像在目标版本
// 上还没有可用构建时启动会保留当前镜像，不必重建；待生效的 Runtime 版本已不可用时同样只清除标记）。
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

// pendingChangeApplies 报告下一次启动（lifecycle.ApplyPending）是否会把待生效的 Runtime 版本或镜像写入实例。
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

// restartAsRebuild 在重启（成员 :restart、运行中实例的 :upgrade）的事务中检查沙箱上的升级是否要求改为受保护的重建
// （第 145 项）；应当且可以时开始重建并返回 rebuilt=true，否则调用方照常重启。平台入口的迁移只在启动与唤醒时生效，这里不检查。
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

// SandboxUpgradeView 是实例响应 sandbox.upgrade_pending（第 145 项）：沙箱仍运行原来的 Runtime 版本或镜像。Apply 是租户
// 策略（on_rebuild：重建后生效；auto_rebuild：下一次启动改为重建）。
type SandboxUpgradeView struct {
	Apply                   string
	SandboxRuntimeVersionID string
}

// ---------- 平台的沙箱实例设置（第 106、137 项） ----------

// sandboxInstanceSettings 读取平台的沙箱实例设置（platform_settings 没有租户 RLS，任何作用域都能读取）。
func sandboxInstanceSettings(ctx context.Context, q *sqlc.Queries) (domain.SandboxInstanceSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.SandboxInstanceSettings{}, err
	}
	return domain.ParseSandboxInstanceSettings(ps.SandboxInstance)
}

// GetSandboxInstanceSettings 返回平台的沙箱实例设置（超级管理员）。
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

// SandboxInstanceSettingsInput 是修改平台沙箱实例设置的输入，nil 的项保持当前值。
type SandboxInstanceSettingsInput struct {
	SessionRestartNotifyTenantAdmins *bool
	SessionRestartWarningMinutes     *int
	EgressReapplyOnStartup           *bool
}

// UpdateSandboxInstanceSettings 修改平台的沙箱实例设置（超级管理员），写审计（修改前后的取值）。
func (s *PlatformService) UpdateSandboxInstanceSettings(ctx context.Context, in SandboxInstanceSettingsInput) (domain.SandboxInstanceSettings, error) {
	var out domain.SandboxInstanceSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		// 省略的字段保持当前值：加行锁后读取（第 330 项）。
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
