package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) t3Policies() (*service.T3PolicyService, error) {
	if a.T3Policies == nil {
		return nil, errs.New(errs.CodeUnavailable, "T3 policy service is not configured")
	}
	return a.T3Policies, nil
}

func (a *API) GetPlatformT3Policy(ctx context.Context, _ gen.GetPlatformT3PolicyRequestObject) (gen.GetPlatformT3PolicyResponseObject, error) {
	svc, err := a.t3Policies()
	if err != nil {
		return nil, err
	}
	v, err := svc.GetPlatformPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetPlatformT3Policy200JSONResponse(platformT3PolicyDTO(v)), nil
}

func (a *API) UpdatePlatformT3Policy(ctx context.Context, req gen.UpdatePlatformT3PolicyRequestObject) (gen.UpdatePlatformT3PolicyResponseObject, error) {
	svc, err := a.t3Policies()
	if err != nil {
		return nil, err
	}
	v, err := requireBody(req.Body, func(b *gen.UpdatePlatformT3PolicyRequest) (service.PlatformT3PolicyView, error) {
		return svc.UpdatePlatformPolicy(ctx, updatePlatformT3PolicyInput(b))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdatePlatformT3Policy200JSONResponse(platformT3PolicyDTO(v)), nil
}

func (a *API) GetTenantT3Policy(ctx context.Context, _ gen.GetTenantT3PolicyRequestObject) (gen.GetTenantT3PolicyResponseObject, error) {
	svc, err := a.t3Policies()
	if err != nil {
		return nil, err
	}
	v, err := svc.GetTenantPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantT3Policy200JSONResponse(tenantT3PolicyDTO(v)), nil
}

func (a *API) UpdateTenantT3Policy(ctx context.Context, req gen.UpdateTenantT3PolicyRequestObject) (gen.UpdateTenantT3PolicyResponseObject, error) {
	svc, err := a.t3Policies()
	if err != nil {
		return nil, err
	}
	v, err := requireBody(req.Body, func(b *gen.UpdateTenantT3PolicyRequest) (service.TenantT3PolicyView, error) {
		return svc.UpdateTenantPolicy(ctx, updateTenantT3PolicyInput(b))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantT3Policy200JSONResponse(tenantT3PolicyDTO(v)), nil
}

func (a *API) PreviewTenantT3Policy(ctx context.Context, req gen.PreviewTenantT3PolicyRequestObject) (gen.PreviewTenantT3PolicyResponseObject, error) {
	svc, err := a.t3Policies()
	if err != nil {
		return nil, err
	}
	v, err := requireBody(req.Body, func(b *gen.PreviewTenantT3PolicyRequest) (service.TenantT3PolicyPreviewView, error) {
		in := service.PreviewTenantT3PolicyInput{InstanceID: deref(b.InstanceId)}
		if b.DraftPolicy != nil {
			draft := updateTenantT3PolicyInput(b.DraftPolicy)
			in.DraftPolicy = &draft
		}
		return svc.PreviewTenantPolicy(ctx, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.PreviewTenantT3Policy200JSONResponse(tenantT3PolicyPreviewDTO(v)), nil
}

func updatePlatformT3PolicyInput(b *gen.UpdatePlatformT3PolicyRequest) service.UpdatePlatformT3PolicyInput {
	in := service.UpdatePlatformT3PolicyInput{
		Organization:                b.Organization,
		SupportURL:                  b.SupportUrl,
		AllowWebhookTasks:           b.AllowWebhookTasks,
		AllowPreviewTunnel:          b.AllowPreviewTunnel,
		AllowWorktreeLayoutCommands: b.AllowWorktreeLayoutCommands,
		AllowLinkedEnvironments:     b.AllowLinkedEnvironments,
	}
	if b.MaxRuntimeModeCeiling != nil {
		s := string(*b.MaxRuntimeModeCeiling)
		in.MaxRuntimeModeCeiling = &s
	}
	if b.AllowedClients != nil {
		clients := mapSlice(*b.AllowedClients, func(c gen.T3PolicyClient) string { return string(c) })
		in.AllowedClients = &clients
	}
	if b.ManagedSettings != nil {
		ms := managedSettingsInput(*b.ManagedSettings)
		in.ManagedSettings = &ms
	}
	return in
}

func updateTenantT3PolicyInput(b *gen.UpdateTenantT3PolicyRequest) service.UpdateTenantT3PolicyInput {
	in := service.UpdateTenantT3PolicyInput{
		Organization: b.Organization,
		SupportURL:   b.SupportUrl,
	}
	if b.MaxRuntimeMode != nil {
		s := string(*b.MaxRuntimeMode)
		in.MaxRuntimeMode = &s
	}
	if b.AllowedClients != nil {
		clients := mapSlice(*b.AllowedClients, func(c gen.T3PolicyClient) string { return string(c) })
		in.AllowedClients = &clients
	}
	if b.AllowWebhookTasks != nil {
		s := string(*b.AllowWebhookTasks)
		in.AllowWebhookTasks = &s
	}
	if b.AllowPreviewTunnel != nil {
		s := string(*b.AllowPreviewTunnel)
		in.AllowPreviewTunnel = &s
	}
	if b.AllowWorktreeLayoutCommands != nil {
		s := string(*b.AllowWorktreeLayoutCommands)
		in.AllowWorktreeLayoutCommands = &s
	}
	if b.AllowLinkedEnvironments != nil {
		s := string(*b.AllowLinkedEnvironments)
		in.AllowLinkedEnvironments = &s
	}
	if b.ManagedSettings != nil {
		ms := managedSettingsInput(*b.ManagedSettings)
		in.ManagedSettings = &ms
	}
	return in
}

func managedSettingsInput(in map[string]gen.T3ManagedSettingRule) map[string]service.T3ManagedSettingRuleView {
	out := make(map[string]service.T3ManagedSettingRuleView, len(in))
	for k, v := range in {
		out[k] = service.T3ManagedSettingRuleView{Value: v.Value, Locked: v.Locked}
	}
	return out
}

func managedSettingsDTO(in map[string]service.T3ManagedSettingRuleView) map[string]gen.T3ManagedSettingRule {
	out := make(map[string]gen.T3ManagedSettingRule, len(in))
	for k, v := range in {
		out[k] = gen.T3ManagedSettingRule{Value: v.Value, Locked: v.Locked}
	}
	return out
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func platformT3PolicyDTO(v service.PlatformT3PolicyView) gen.PlatformT3Policy {
	keys := nonNilStrings(v.AllowedSettingKeys)
	runnable := v.Runnable
	conflicts := policyConflictsDTO(v.Conflicts)
	return gen.PlatformT3Policy{
		Organization:                v.Organization,
		SupportUrl:                  v.SupportURL,
		MaxRuntimeModeCeiling:       gen.T3RuntimeMode(v.MaxRuntimeModeCeiling),
		AllowedClients:              mapSlice(v.AllowedClients, func(c string) gen.T3PolicyClient { return gen.T3PolicyClient(c) }),
		AllowWebhookTasks:           v.AllowWebhookTasks,
		AllowPreviewTunnel:          v.AllowPreviewTunnel,
		AllowWorktreeLayoutCommands: v.AllowWorktreeLayoutCommands,
		AllowLinkedEnvironments:     v.AllowLinkedEnvironments,
		ManagedSettings:             managedSettingsDTO(v.ManagedSettings),
		AllowedSettingKeys:          &keys,
		Runnable:                    &runnable,
		Conflicts:                   &conflicts,
	}
}

func tenantT3PolicyDTO(v service.TenantT3PolicyView) gen.TenantT3Policy {
	keys := nonNilStrings(v.AllowedSettingKeys)
	effectiveClients := mapSlice(v.EffectiveClients, func(c string) gen.T3PolicyClient { return gen.T3PolicyClient(c) })
	platformClients := mapSlice(v.PlatformAllowedClients, func(c string) gen.T3PolicyClient { return gen.T3PolicyClient(c) })
	runnable := v.Runnable
	conflicts := policyConflictsDTO(v.Conflicts)
	platformManaged := managedSettingsDTO(v.PlatformManagedSettings)
	return gen.TenantT3Policy{
		Organization:                        v.Organization,
		SupportUrl:                          v.SupportURL,
		MaxRuntimeMode:                      gen.T3TenantRuntimeMode(v.MaxRuntimeMode),
		AllowedClients:                      mapSlice(v.AllowedClients, func(c string) gen.T3PolicyClient { return gen.T3PolicyClient(c) }),
		AllowWebhookTasks:                   gen.T3PolicyToggle(v.AllowWebhookTasks),
		AllowPreviewTunnel:                  gen.T3PolicyToggle(v.AllowPreviewTunnel),
		AllowWorktreeLayoutCommands:         gen.T3PolicyToggle(v.AllowWorktreeLayoutCommands),
		AllowLinkedEnvironments:             gen.T3PolicyToggle(v.AllowLinkedEnvironments),
		ManagedSettings:                     managedSettingsDTO(v.ManagedSettings),
		AllowedSettingKeys:                  &keys,
		EffectiveOrganization:               ptr(v.EffectiveOrganization),
		EffectiveSupportUrl:                 ptr(v.EffectiveSupportURL),
		EffectiveMaxRuntimeMode:             gen.T3RuntimeMode(v.EffectiveMaxRuntimeMode),
		EffectiveClients:                    &effectiveClients,
		EffectiveWebhookTasks:               ptr(v.EffectiveWebhookTasks),
		EffectivePreviewTunnel:              ptr(v.EffectivePreviewTunnel),
		EffectiveWorktreeLayoutCommands:     ptr(v.EffectiveWorktreeLayoutCommands),
		EffectiveLinkedEnvironments:         ptr(v.EffectiveLinkedEnvironments),
		PlatformMaxRuntimeModeCeiling:       gen.T3RuntimeMode(v.PlatformMaxRuntimeModeCeiling),
		PlatformAllowedClients:              &platformClients,
		PlatformAllowWebhookTasks:           ptr(v.PlatformAllowWebhookTasks),
		PlatformAllowPreviewTunnel:          ptr(v.PlatformAllowPreviewTunnel),
		PlatformAllowWorktreeLayoutCommands: ptr(v.PlatformAllowWorktreeLayoutCommands),
		PlatformAllowLinkedEnvironments:     ptr(v.PlatformAllowLinkedEnvironments),
		PlatformManagedSettings:             &platformManaged,
		Runnable:                            &runnable,
		Conflicts:                           &conflicts,
	}
}

func policyConflictsDTO(in []domain.T3PolicyConflict) []gen.T3PolicyConflict {
	out := make([]gen.T3PolicyConflict, 0, len(in))
	for _, item := range in {
		out = append(out, gen.T3PolicyConflict{Field: item.Field, Reason: item.Reason, Key: optStr(item.Key)})
	}
	return out
}

func tenantT3PolicyPreviewDTO(v service.TenantT3PolicyPreviewView) gen.TenantT3PolicyPreview {
	return gen.TenantT3PolicyPreview{
		DesiredMcpLimitations: mcpLimitationsDTO(v.DesiredMCPLimitations),
		PolicyApplication:     policyApplicationDTO(v.PolicyApplication),
		Scope:                 gen.TenantT3PolicyPreviewScope(v.Scope),
		InstanceId:            optStr(v.InstanceID),
		PolicyJson:            v.PolicyJSON,
		EffectiveDigest:       v.EffectiveDigest,
		DesiredDigest:         optStr(v.DesiredDigest),
		AppliedDigest:         optStr(v.AppliedDigest),
		RestartRequired:       v.RestartRequired,
		LockedSettings:        nonNilStrings(v.LockedSettings),
	}
}

func mcpLimitationsDTO(items []domain.MCPLimitation) *[]gen.T3McpLimitation {
	var out []gen.T3McpLimitation
	for _, item := range items {
		if item.Valid() {
			out = append(out, gen.T3McpLimitation{Name: item.Name, Driver: optStr(item.Driver), Reason: item.Reason})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return &out
}

func policyApplicationDTO(v *service.PolicyApplicationView) *gen.T3PolicyApplication {
	if v == nil {
		return nil
	}
	out := &gen.T3PolicyApplication{State: v.State, McpLimitations: mcpLimitationsDTO(v.MCPLimitations)}
	if v.ProjectionVersion > 0 {
		out.ProjectionVersion = ptr(v.ProjectionVersion)
		out.ConfigSeq = ptr(v.ConfigSeq)
		out.CapabilityRevision = ptr(v.CapabilityRevision)
		out.NormalizedDigest = optStr(v.NormalizedDigest)
		out.Retryable = ptr(v.Retryable)
		out.Failures = ptr(nonNilStrings(v.Failures))
	}
	return out
}
