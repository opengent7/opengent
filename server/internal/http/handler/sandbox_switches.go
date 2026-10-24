package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// 沙箱实例的管理开关（D-084，确认事项 106、117、137、145）。

// GetSandboxInstanceSettings 返回平台的沙箱实例设置。
func (a *API) GetSandboxInstanceSettings(ctx context.Context, _ gen.GetSandboxInstanceSettingsRequestObject) (gen.GetSandboxInstanceSettingsResponseObject, error) {
	s, err := a.Platform.GetSandboxInstanceSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSandboxInstanceSettings200JSONResponse(sandboxInstanceSettingsDTO(s)), nil
}

// UpdateSandboxInstanceSettings 修改平台的沙箱实例设置（省略的字段保持当前值）。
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

// ReapplyTargetSandboxEgress 对沙箱目标上已有的沙箱重新下发 tunnel 方式的出站规则。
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

// withSandboxSwitches 填入实例上保存的出站策略警告（第 117 项）与"待重建后生效"（第 145 项）。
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

// egressWarningDTO 返回实例的出站策略警告（没有或无法解析时为 nil）。
func egressWarningDTO(raw []byte) *gen.InstanceEgressWarning {
	w, err := domain.ParseEgressWarning(raw)
	if err != nil || w == nil {
		return nil
	}
	out := &gen.InstanceEgressWarning{Code: gen.InstanceEgressWarningCode(w.Code), Reason: w.Reason, OccurredAt: w.OccurredAt.UTC()}
	if w.TargetID != "" {
		out.TargetId = &w.TargetID
	}
	return out
}
