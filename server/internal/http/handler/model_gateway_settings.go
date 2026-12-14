package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetModelGatewaySettings(ctx context.Context, _ gen.GetModelGatewaySettingsRequestObject) (gen.GetModelGatewaySettingsResponseObject, error) {
	s, err := a.Platform.GetModelGatewaySettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewaySettings200JSONResponse(modelGatewaySettingsDTO(s)), nil
}

func (a *API) UpdateModelGatewaySettings(ctx context.Context, req gen.UpdateModelGatewaySettingsRequestObject) (gen.UpdateModelGatewaySettingsResponseObject, error) {
	s, err := requireBody(req.Body, func(b *gen.UpdateModelGatewaySettingsJSONRequestBody) (domain.ModelGatewaySettings, error) {
		return a.Platform.UpdateModelGatewaySettings(ctx, service.ModelGatewaySettingsUpdate{
			NewTenantAllowModelVirtualKeys: b.NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys: b.PersonalTokensManageModelKeys,
			AuditVirtualKeyRequests: b.AuditVirtualKeyRequests, EffortRounding: strPtr(b.EffortRounding),
			AllowBodyCapture: b.AllowBodyCapture, AllowOTLPBodyExport: b.AllowOtlpBodyExport,
			AllowPIIAuditRecords:   b.AllowPiiAuditRecords,
			AllowUpstreamErrorEcho: b.AllowUpstreamErrorEcho, AllowPolicySystemPrompt: b.AllowPolicySystemPrompt,
			AllowPolicyRegex: b.AllowPolicyRegex, AllowProviderPlugins: b.AllowProviderPlugins,
			AllowSubscriptionProviders:            b.AllowSubscriptionProviders,
			AllowTenantSubscriptionPluginApproval: b.AllowTenantSubscriptionPluginApproval,
			ProviderPluginAllowedSpecs:            b.ProviderPluginAllowedSpecs,
			BodyCaptureMaxBytes:                   b.BodyCaptureMaxBytes,
			BodyCaptureRetentionDays:              b.BodyCaptureRetentionDays,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewaySettings200JSONResponse(modelGatewaySettingsDTO(s)), nil
}

func modelGatewaySettingsDTO(s domain.ModelGatewaySettings) gen.ModelGatewaySettings {
	maxBytes := s.EffectiveBodyCaptureMaxBytes()
	retention := s.EffectiveBodyCaptureRetentionDays()
	allowedSpecs := nonNil(s.ProviderPluginAllowedSpecs)
	return gen.ModelGatewaySettings{
		NewTenantAllowModelVirtualKeys: s.NewTenantAllowModelVirtualKeys, PersonalTokensManageModelKeys: s.PersonalTokensManageModelKeys,
		AuditVirtualKeyRequests: s.AuditVirtualKeyRequests, EffortRounding: gen.ModelGatewaySettingsEffortRounding(s.EffortRounding),
		AllowBodyCapture: &s.AllowBodyCapture, AllowOtlpBodyExport: &s.AllowOTLPBodyExport,
		AllowPiiAuditRecords:   &s.AllowPIIAuditRecords,
		AllowUpstreamErrorEcho: &s.AllowUpstreamErrorEcho, AllowPolicySystemPrompt: &s.AllowPolicySystemPrompt,
		AllowPolicyRegex: &s.AllowPolicyRegex, AllowProviderPlugins: &s.AllowProviderPlugins,
		AllowSubscriptionProviders:            &s.AllowSubscriptionProviders,
		AllowTenantSubscriptionPluginApproval: &s.AllowTenantSubscriptionPluginApproval,
		ProviderPluginAllowedSpecs:            &allowedSpecs,
		BodyCaptureMaxBytes:                   &maxBytes,
		BodyCaptureRetentionDays:              &retention,
	}
}
