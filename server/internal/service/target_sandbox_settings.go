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

func sandboxDriverSettings(ctx context.Context, q *sqlc.Queries) (domain.SandboxDriverSettings, error) {
	raw, err := q.GetSandboxDriverSettings(ctx)
	if err != nil {
		return domain.SandboxDriverSettings{}, fmt.Errorf("load sandbox driver settings: %w", err)
	}
	return domain.ParseSandboxDriverSettings(raw), nil
}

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

func (s *TargetService) effectiveCheck(cfg sqlc.TargetSandboxConfig, c provider.SandboxCheck) provider.SandboxCheck {
	return sandbox.StrictCheck(s.sandboxDrivers[cfg.Driver], sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)), c)
}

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

func (s *PlatformService) GetSandboxDriverSettings(ctx context.Context) (SandboxDriverSettingsView, error) {
	var out SandboxDriverSettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		v, err := sandboxDriverSettings(ctx, q)
		out = s.sandboxDriverView(v)
		return err
	})
	return out, err
}

func (s *PlatformService) UpdateSandboxDriverSettings(ctx context.Context, in domain.SandboxDriverSettings) (SandboxDriverSettingsView, error) {
	if in.Hidden == nil {
		in.Hidden = []string{}
	}
	if err := in.Validate(); err != nil {
		return SandboxDriverSettingsView{}, invalidArgument("hidden_drivers", err)
	}
	slices.Sort(in.Hidden)
	var out SandboxDriverSettingsView
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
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
