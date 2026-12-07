package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func sandboxSettingsIn(s *gen.SandboxTargetSettings) domain.SandboxTargetSettingsPatch {
	if s == nil {
		return domain.SandboxTargetSettingsPatch{}
	}
	return domain.SandboxTargetSettingsPatch{
		StrictAccountChecks: s.StrictAccountChecks, CustomImages: s.CustomImages, SnapshotRetention: s.SnapshotRetention,
		SnapshotExpirationDays: s.SnapshotExpirationDays, ResourceShape: strPtr(s.ResourceShape),
	}
}

func sandboxSettingsDTO(driver string, s domain.SandboxTargetSettings) gen.SandboxTargetSettings {
	out := gen.SandboxTargetSettings{StrictAccountChecks: ptr(s.StrictAccountChecks), CustomImages: ptr(s.CustomImages)}
	if driver == domain.SandboxDriverVercel {
		out.SnapshotRetention, out.SnapshotExpirationDays = ptr(s.SnapshotRetention), ptr(s.SnapshotExpirationDays)
		out.ResourceShape = ptr(gen.SandboxTargetSettingsResourceShape(s.ResourceShape))
	}
	return out
}

func sandboxDriverSettingsDTO(v service.SandboxDriverSettingsView) gen.SandboxDriverSettings {
	return gen.SandboxDriverSettings{
		HiddenDrivers:     typed[gen.SandboxDriverSettingsHiddenDrivers](v.Hidden),
		RegisteredDrivers: ptr(v.Registered),
	}
}

func (a *API) GetSandboxDriverSettings(ctx context.Context, _ gen.GetSandboxDriverSettingsRequestObject) (gen.GetSandboxDriverSettingsResponseObject, error) {
	v, err := a.Platform.GetSandboxDriverSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSandboxDriverSettings200JSONResponse(sandboxDriverSettingsDTO(v)), nil
}

func (a *API) UpdateSandboxDriverSettings(ctx context.Context, req gen.UpdateSandboxDriverSettingsRequestObject) (gen.UpdateSandboxDriverSettingsResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateSandboxDriverSettingsJSONRequestBody) (service.SandboxDriverSettingsView, error) {
		return a.Platform.UpdateSandboxDriverSettings(ctx, domain.SandboxDriverSettings{Hidden: strs(b.HiddenDrivers)})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSandboxDriverSettings200JSONResponse(sandboxDriverSettingsDTO(v)), nil
}
