package service

import (
	"cmp"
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
	return domain.StoredSandboxDriverSettings(raw), nil
}

func checkDriverOffered(ctx context.Context, q *sqlc.Queries, driver string) error {
	settings, err := sandboxDriverSettings(ctx, q)
	if err != nil {
		return err
	}
	if settings.Invalid {
		return corruptDriverSettings()
	}
	if settings.Offered(driver) {
		return nil
	}
	return errs.New(errs.CodeInvalidArgument, "driver "+driver+" is not offered on this platform").
		WithDetails(map[string]any{"field": "sandbox.driver", "reason": "driver_not_offered"})
}

func (s *TargetService) effectiveCheckFor(driver string, settings []byte, c provider.SandboxCheck) provider.SandboxCheck {
	d, _ := s.sandboxDriver(driver)
	return sandbox.StrictCheck(d, sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(settings)), c)
}

func (s *TargetService) effectiveCheck(cfg sqlc.TargetSandboxConfig, c provider.SandboxCheck) provider.SandboxCheck {
	return s.effectiveCheckFor(cfg.Driver, cfg.Settings, c)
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
	desc, ok := s.driverDescriptor(cfg.Driver)
	if !ok {
		return domain.ErrInvalidSandboxDriver
	}
	after, err := before.ApplyWithDescriptor(desc, p)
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
	Registered       []string
	ExtensionDrivers []SandboxExtensionDriver
	Revision         int64
}

type SandboxExtensionDriver struct {
	Key        string
	Registered bool
	Hidden     bool
}

func corruptDriverSettings() error {
	return errs.New(errs.CodeInvalidState, "sandbox driver settings are invalid and require repair").WithDetails(map[string]any{"reason": "invalid_sandbox_driver_settings"})
}

func (s *PlatformService) sandboxDriverView(v domain.SandboxDriverSettings, revision int64) SandboxDriverSettingsView {
	out := SandboxDriverSettingsView{SandboxDriverSettings: domain.SandboxDriverSettings{Hidden: []string{}}, Registered: []string{}, Revision: revision}
	extensions := make(map[string]SandboxExtensionDriver)
	for _, key := range s.deploy.SandboxDrivers {
		if _, builtin := domain.LookupSandboxDriverDescriptor(key); builtin {
			out.Registered = append(out.Registered, key)
			continue
		}
		extensions[key] = SandboxExtensionDriver{Key: key, Registered: true}
	}
	for _, key := range v.Hidden {
		if _, builtin := domain.LookupSandboxDriverDescriptor(key); builtin {
			out.Hidden = append(out.Hidden, key)
			continue
		}
		driver := extensions[key]
		driver.Key, driver.Hidden = key, true
		extensions[key] = driver
	}
	for _, driver := range extensions {
		out.ExtensionDrivers = append(out.ExtensionDrivers, driver)
	}
	slices.Sort(out.Registered)
	slices.Sort(out.Hidden)
	slices.SortFunc(out.ExtensionDrivers, func(a, b SandboxExtensionDriver) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

func (s *PlatformService) GetSandboxDriverSettings(ctx context.Context) (SandboxDriverSettingsView, error) {
	var out SandboxDriverSettingsView
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		row, err := q.GetSandboxDriverSettingsRevision(ctx)
		if err != nil {
			return err
		}
		v := domain.StoredSandboxDriverSettings(row.SandboxDrivers)
		if v.Invalid {
			return corruptDriverSettings()
		}
		out = s.sandboxDriverView(v, row.SandboxDriversRevision)
		return nil
	})
	return out, err
}

func (s *PlatformService) mergeSandboxDriverSettings(before, in domain.SandboxDriverSettings, revision int64) (domain.SandboxDriverSettings, error) {
	if before.Invalid {
		return before, corruptDriverSettings()
	}
	if err := in.Validate(); err != nil {
		return before, invalidArgument("hidden_drivers", err)
	}
	if (in.ExtensionChanges != nil && in.IfRevision == nil) || (in.IfRevision != nil && *in.IfRevision < 0) {
		return before, invalidArgument("if_revision", fmt.Errorf("extension changes require a nonnegative settings revision"))
	}
	for key := range in.ExtensionChanges {
		_, builtin := domain.LookupSandboxDriverDescriptor(key)
		if builtin || !domain.ValidSandboxDriverKey(key) || !slices.Contains(s.deploy.SandboxDrivers, key) {
			return before, invalidArgument("extension_changes", fmt.Errorf("expected a registered extension driver"))
		}
	}
	if in.IfRevision != nil && *in.IfRevision != revision {
		return before, errs.New(errs.CodeConflict, "sandbox driver settings changed; please refresh and retry").WithDetails(map[string]any{"revision": revision})
	}
	merged := domain.SandboxDriverSettings{Hidden: append([]string{}, in.Hidden...)}
	for _, key := range before.Hidden {
		_, builtin := domain.LookupSandboxDriverDescriptor(key)
		if _, replaced := in.ExtensionChanges[key]; !builtin && !replaced {
			merged.Hidden = append(merged.Hidden, key)
		}
	}
	for key, hidden := range in.ExtensionChanges {
		if hidden {
			merged.Hidden = append(merged.Hidden, key)
		}
	}
	slices.Sort(merged.Hidden)
	return merged, nil
}

func (s *PlatformService) UpdateSandboxDriverSettings(ctx context.Context, in domain.SandboxDriverSettings) (SandboxDriverSettingsView, error) {
	var out SandboxDriverSettingsView
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		locked, err := q.LockSandboxDriverSettings(ctx)
		if err != nil {
			return err
		}
		before := domain.StoredSandboxDriverSettings(locked.SandboxDrivers)
		merged, err := s.mergeSandboxDriverSettings(before, in, locked.SandboxDriversRevision)
		if err != nil {
			return err
		}
		body, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		if _, err := q.SetSandboxDriverSettings(ctx, body); err != nil {
			return err
		}
		out = s.sandboxDriverView(merged, locked.SandboxDriversRevision+1)
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateSandboxDriverSettings", ResourceType: "platform_settings", ResourceID: "sandbox_drivers",
			Params: map[string]any{"hidden_drivers": out.Hidden, "extension_changes": in.ExtensionChanges, "previous_hidden_drivers": before.Hidden, "revision": out.Revision},
		})
	})
	return out, err
}
