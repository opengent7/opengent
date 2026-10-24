package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 沙箱目标的管理员开关（D-083；用户待确认第 99、119 / 126、121 / 130 / 143、129、140 项）：平台提供哪些驱动（超级管理员），
// 以及目标创建后可以修改的设置（租户管理员）。默认值都是确认时的行为。

// sandboxDriverSettings 宽松读取平台提供哪些驱动（platform_settings 不启用 RLS，任何作用域都能读取）。
func sandboxDriverSettings(ctx context.Context, q *sqlc.Queries) (domain.SandboxDriverSettings, error) {
	raw, err := q.GetSandboxDriverSettings(ctx)
	if err != nil {
		return domain.SandboxDriverSettings{}, fmt.Errorf("load sandbox driver settings: %w", err)
	}
	return domain.ParseSandboxDriverSettings(raw), nil
}

// checkDriverOffered 拒绝用超级管理员已隐藏的驱动新建目标（INVALID_ARGUMENT，details.reason=driver_not_offered）。
func checkDriverOffered(ctx context.Context, q *sqlc.Queries, driver string) error {
	settings, err := sandboxDriverSettings(ctx, q)
	if err != nil {
		return err
	}
	if settings.Offered(driver) {
		return nil
	}
	return errs.New(errs.CodeInvalidArgument, "driver "+driver+" is not offered on this platform").
		WithDetails(map[string]any{"field": "sandbox.driver", "reason": "driver_not_offered"})
}

// effectiveCheck 按目标当前的设置处理保存的校验结果（严格账号校验，sandbox.StrictCheck）。
func (s *TargetService) effectiveCheck(cfg sqlc.TargetSandboxConfig, c provider.SandboxCheck) provider.SandboxCheck {
	return sandbox.StrictCheck(s.sandboxDrivers[cfg.Driver], sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)), c)
}

// setSandboxSettings 在修改目标的事务中修改沙箱目标的设置（租户管理员）。严格账号校验改变时按新设置重新判断最近一次校验
// 结果（不重新访问平台），目标随即变为 ready / not_ready；其余设置只影响之后的调度与沙箱启动（Vercel 的快照保留在实例下一次
// 启动或唤醒时核对并改为新设置）。审计参数记录修改前后的值。
func (s *TargetService) setSandboxSettings(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, p domain.SandboxTargetSettingsPatch,
	changed map[string]any,
) error {
	if t.Type != "sandbox" {
		return errs.New(errs.CodeInvalidArgument, "sandbox_settings is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "sandbox_settings", "type": t.Type})
	}
	cfg, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return err
	}
	before := domain.ParseSandboxTargetSettings(cfg.Settings)
	after, err := before.Apply(cfg.Driver, p)
	if err != nil {
		return invalidArgument("sandbox_settings", err)
	}
	body, err := json.Marshal(after)
	if err != nil {
		return err
	}
	healthy := cfg.Healthy
	if cfg.CheckedAt.Valid && cfg.KeyLast4 != "" {
		var raw provider.SandboxCheck
		if json.Unmarshal(cfg.CheckResult, &raw) == nil {
			next := cfg
			next.Settings = body
			healthy = s.effectiveCheck(next, displayedCheck(raw, cfg.PlatformEntry)).OK()
		}
	}
	if _, err := q.SetTargetSandboxSettings(ctx, sqlc.SetTargetSandboxSettingsParams{
		TenantID: t.TenantID, TargetID: t.ID, Settings: body, Healthy: healthy,
	}); err != nil {
		return err
	}
	changed["sandbox_settings"] = after
	changed["previous_sandbox_settings"] = before
	if healthy != cfg.Healthy {
		changed["healthy"] = healthy
	}
	return nil
}

// SandboxDriverSettingsView 是平台提供哪些沙箱驱动，以及部署中已注册的驱动。
type SandboxDriverSettingsView struct {
	domain.SandboxDriverSettings
	Registered []string
}

func (s *PlatformService) sandboxDriverView(v domain.SandboxDriverSettings) SandboxDriverSettingsView {
	reg := slices.Clone(s.deploy.SandboxDrivers)
	slices.Sort(reg)
	if reg == nil {
		reg = []string{}
	}
	return SandboxDriverSettingsView{SandboxDriverSettings: v, Registered: reg}
}

// GetSandboxDriverSettings 返回平台提供哪些沙箱驱动（超级管理员）。
func (s *PlatformService) GetSandboxDriverSettings(ctx context.Context) (SandboxDriverSettingsView, error) {
	var out SandboxDriverSettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		v, err := sandboxDriverSettings(ctx, q)
		out = s.sandboxDriverView(v)
		return err
	})
	return out, err
}

// UpdateSandboxDriverSettings 整体替换平台隐藏的沙箱驱动（超级管理员），写审计。只约束之后新建的目标，已有目标照常工作。
func (s *PlatformService) UpdateSandboxDriverSettings(ctx context.Context, in domain.SandboxDriverSettings) (SandboxDriverSettingsView, error) {
	if in.Hidden == nil {
		in.Hidden = []string{}
	}
	if err := in.Validate(); err != nil {
		return SandboxDriverSettingsView{}, invalidArgument("hidden_drivers", err)
	}
	slices.Sort(in.Hidden)
	var out SandboxDriverSettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		before, err := sandboxDriverSettings(ctx, q)
		if err != nil {
			return err
		}
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		raw, err := q.SetSandboxDriverSettings(ctx, body)
		if err != nil {
			return err
		}
		out = s.sandboxDriverView(domain.ParseSandboxDriverSettings(raw))
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateSandboxDriverSettings", ResourceType: "platform_settings", ResourceID: "sandbox_drivers",
			Params: map[string]any{"hidden_drivers": in.Hidden, "previous_hidden_drivers": before.Hidden},
		})
	})
	return out, err
}
