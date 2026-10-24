package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// GetModelGatewaySettings 返回模型网关的平台设置（超级管理员，D-084）。
func (a *API) GetModelGatewaySettings(ctx context.Context, _ gen.GetModelGatewaySettingsRequestObject) (gen.GetModelGatewaySettingsResponseObject, error) {
	s, err := a.Platform.GetModelGatewaySettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewaySettings200JSONResponse(modelGatewaySettingsDTO(s)), nil
}

// UpdateModelGatewaySettings 修改模型网关的平台设置（省略的项保持当前值）。
func (a *API) UpdateModelGatewaySettings(ctx context.Context, req gen.UpdateModelGatewaySettingsRequestObject) (gen.UpdateModelGatewaySettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	s, err := a.Platform.UpdateModelGatewaySettings(ctx, service.ModelGatewaySettingsUpdate{
		NewTenantAllowModelVirtualKeys: b.NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys: b.PersonalTokensManageModelKeys,
		AuditVirtualKeyRequests: b.AuditVirtualKeyRequests, EffortRounding: strPtr(b.EffortRounding),
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewaySettings200JSONResponse(modelGatewaySettingsDTO(s)), nil
}

func modelGatewaySettingsDTO(s domain.ModelGatewaySettings) gen.ModelGatewaySettings {
	return gen.ModelGatewaySettings{
		NewTenantAllowModelVirtualKeys: s.NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys: s.PersonalTokensManageModelKeys,
		AuditVirtualKeyRequests: s.AuditVirtualKeyRequests, EffortRounding: gen.ModelGatewaySettingsEffortRounding(s.EffortRounding),
	}
}
