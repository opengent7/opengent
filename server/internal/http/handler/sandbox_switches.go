package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetSandboxInstanceSettings(ctx context.Context, _ gen.GetSandboxInstanceSettingsRequestObject) (gen.GetSandboxInstanceSettingsResponseObject, error) {
	s, err := a.Platform.GetSandboxInstanceSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSandboxInstanceSettings200JSONResponse(sandboxInstanceSettingsDTO(s)), nil
}

func (a *API) UpdateSandboxInstanceSettings(ctx context.Context, req gen.UpdateSandboxInstanceSettingsRequestObject) (gen.UpdateSandboxInstanceSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	s, err := a.Platform.UpdateSandboxInstanceSettings(ctx, service.SandboxInstanceSettingsInput{
		SessionRestartNotifyTenantAdmins: req.Body.SessionRestartNotifyTenantAdmins,
		SessionRestartWarningMinutes:     req.Body.SessionRestartWarningMinutes,
		EgressReapplyOnStartup:           req.Body.EgressReapplyOnStartup,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSandboxInstanceSettings200JSONResponse(sandboxInstanceSettingsDTO(s)), nil
}

func sandboxInstanceSettingsDTO(s domain.SandboxInstanceSettings) gen.SandboxInstanceSettings {
	return gen.SandboxInstanceSettings{
		SessionRestartNotifyTenantAdmins: s.SessionRestartNotifyTenantAdmins,
		SessionRestartWarningMinutes:     s.SessionRestartWarningMinutes,
		EgressReapplyOnStartup:           s.EgressReapplyOnStartup,
	}
}

func (a *API) ReapplyTargetSandboxEgress(ctx context.Context, req gen.ReapplyTargetSandboxEgressRequestObject) (gen.ReapplyTargetSandboxEgressResponseObject, error) {
	v, err := a.Targets.ReapplySandboxEgress(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	out := gen.EgressReapply{TargetId: v.TargetID, Driver: v.Driver, Supported: v.Supported, Items: []gen.EgressReapplyItem{}}
	for _, r := range v.Results {
		item := gen.EgressReapplyItem{InstanceId: r.InstanceID, Name: r.Name, State: r.State, Status: gen.EgressReapplyItemStatus(r.Status)}
		if r.Message != "" {
			item.Message = &r.Message
		}
		out.Items = append(out.Items, item)
	}
	return gen.ReapplyTargetSandboxEgress200JSONResponse(out), nil
}

func withSandboxSwitches(out gen.Instance, t service.InstanceTimes) gen.Instance {
	if t.SandboxUpgrade != nil && out.Sandbox != nil {
		u := &gen.InstanceSandboxUpgrade{Apply: gen.InstanceSandboxUpgradeApply(t.SandboxUpgrade.Apply)}
		if t.SandboxUpgrade.SandboxRuntimeVersionID != "" {
			u.SandboxRuntimeVersionId = &t.SandboxUpgrade.SandboxRuntimeVersionID
		}
		out.Sandbox.UpgradePending = u
	}
	return out
}

func egressWarningDTO(w *domain.InstanceEgressWarning) *gen.InstanceEgressWarning {
	if w == nil {
		return nil
	}
	out := &gen.InstanceEgressWarning{Code: gen.InstanceEgressWarningCode(w.Code), Reason: w.Reason, OccurredAt: w.OccurredAt.UTC()}
	if w.TargetID != "" {
		out.TargetId = &w.TargetID
	}
	return out
}
