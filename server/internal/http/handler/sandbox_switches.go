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
	s, err := requireBody(req.Body, func(b *gen.UpdateSandboxInstanceSettingsJSONRequestBody) (domain.SandboxInstanceSettings, error) {
		return a.Platform.UpdateSandboxInstanceSettings(ctx, service.SandboxInstanceSettingsInput{
			SessionRestartNotifyTenantAdmins: b.SessionRestartNotifyTenantAdmins,
			SessionRestartWarningMinutes:     b.SessionRestartWarningMinutes,
			EgressReapplyOnStartup:           b.EgressReapplyOnStartup,
		})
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
	v, err := a.Targets.ReapplySandboxEgress(requestContext(ctx), req.Target)
	if err != nil {
		return nil, err
	}
	return gen.ReapplyTargetSandboxEgress200JSONResponse{
		TargetId: v.TargetID, Driver: v.Driver, Supported: v.Supported,
		Items: mapSlice(v.Results, func(r service.EgressReapplyResult) gen.EgressReapplyItem {
			return gen.EgressReapplyItem{
				InstanceId: r.InstanceID, Name: r.Name, State: r.State,
				Status: gen.EgressReapplyItemStatus(r.Status), Message: optStr(r.Message),
			}
		}),
	}, nil
}

func withSandboxSwitches(out gen.Instance, t service.InstanceTimes) gen.Instance {
	if t.SandboxUpgrade != nil && out.Sandbox != nil {
		out.Sandbox.UpgradePending = &gen.InstanceSandboxUpgrade{
			Apply:                   gen.InstanceSandboxUpgradeApply(t.SandboxUpgrade.Apply),
			SandboxRuntimeVersionId: optStr(t.SandboxUpgrade.SandboxRuntimeVersionID),
		}
	}
	return out
}

func egressWarningDTO(w *domain.InstanceEgressWarning) *gen.InstanceEgressWarning {
	if w == nil {
		return nil
	}
	return &gen.InstanceEgressWarning{
		Code: gen.InstanceEgressWarningCode(w.Code), Reason: w.Reason, OccurredAt: w.OccurredAt.UTC(), TargetId: optStr(w.TargetID),
	}
}
