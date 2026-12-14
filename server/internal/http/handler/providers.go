package handler

import (
	"context"
	"maps"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func gatewayProtocolsDTO(in []string) []gen.GatewayProtocol {
	out := make([]gen.GatewayProtocol, len(in))
	for i, p := range in {
		out[i] = gen.GatewayProtocol(p)
	}
	return out
}

func providerDefinitionDTO(d domain.ProviderDefinition) gen.ProviderDefinition {
	egressDomains := domain.ProviderPersonalLoginEgressDomains(d.Driver)
	return gen.ProviderDefinition{
		Driver:                     gen.ProviderDriverKind(d.Driver),
		DisplayName:                d.DisplayName,
		Category:                   gen.ProviderCategory(d.Category),
		AgentKey:                   optStr(d.AgentKey),
		SupportedProtocols:         gatewayProtocolsDTO(d.SupportedProtocols),
		DefaultProtocol:            optEnum[gen.GatewayProtocol](d.DefaultProtocol),
		PreinstalledByDefault:      d.PreinstalledByDefault,
		DefaultEnabled:             d.DefaultEnabled,
		WrapperPath:                optStr(d.WrapperPath),
		LockFields:                 nonNil(d.LockFields),
		SupportsPersonalLogin:      d.SupportsPersonalLogin,
		PersonalLoginEgressDomains: optSliceClone(egressDomains),
	}
}

func tenantProviderDTO(v service.TenantProviderView) gen.TenantProvider {
	return gen.TenantProvider{
		Driver:                     gen.ProviderDriverKind(v.Driver),
		AcpKey:                     optStr(v.ACPKey),
		AgentKey:                   optStr(v.AgentKey),
		DisplayName:                v.DisplayName,
		Category:                   gen.ProviderCategory(v.Category),
		PreinstalledByDefault:      v.PreinstalledByDefault,
		DefaultEnabled:             v.DefaultEnabled,
		Enabled:                    v.Enabled,
		Configured:                 v.Configured,
		SupportedProtocols:         gatewayProtocolsDTO(v.SupportedProtocols),
		DefaultProtocol:            optEnum[gen.GatewayProtocol](v.DefaultProtocol),
		RouteProtocolOverride:      optEnum[gen.GatewayProtocol](v.RouteProtocolOverride),
		EffectiveProtocol:          optEnum[gen.GatewayProtocol](v.EffectiveProtocol),
		DefaultModel:               optStr(v.DefaultModel),
		AvailableProtocols:         gatewayProtocolsDTO(v.AvailableProtocols),
		ProviderAvailable:          v.ProviderAvailable,
		SupportsPersonalLogin:      v.SupportsPersonalLogin,
		PersonalLoginAllowed:       v.PersonalLoginAllowed,
		PersonalLoginEgressDomains: optSliceClone(v.PersonalLoginEgressDomains),
		LockFields:                 nonNil(v.LockFields),
		UpdatedAt:                  v.UpdatedAt,
	}
}

func platformProviderPolicyDTO(p domain.PlatformProviderPolicy) gen.PlatformProviderPolicy {
	return gen.PlatformProviderPolicy{
		AllowPersonalProviderLogin:  p.AllowPersonalProviderLogin,
		AllowedPersonalLoginDrivers: providerDriverKindsDTO(p.AllowedPersonalLoginDrivers),
	}
}

func providerEnableRequestDTO(v service.ProviderEnableRequestView) gen.ProviderEnableRequest {
	return gen.ProviderEnableRequest{
		Id:                   v.ID,
		ProjectId:            v.ProjectID,
		RequestedBy:          v.RequestedBy,
		Driver:               gen.ProviderDriverKind(v.Driver),
		AcpKey:               optStr(v.ACPKey),
		RequestedMode:        gen.ProviderRequestMode(v.RequestedMode),
		Reason:               v.Reason,
		Status:               gen.ProviderRequestStatus(v.Status),
		DecidedBy:            optStr(v.DecidedBy),
		DecidedAt:            v.DecidedAt,
		DecisionReason:       v.DecisionReason,
		AppliedEgressRuleIds: nonNil(v.AppliedEgressRuleIDs),
		EgressPresetDomains:  optSliceClone(v.EgressPresetDomains),
		CreatedAt:            v.CreatedAt,
		UpdatedAt:            v.UpdatedAt,
	}
}

func providerRewriteSpecDTO(s domain.ProviderRewriteSpec) gen.ProviderRewriteSpec {
	models := make([]gen.ProviderRewriteModel, len(s.Models))
	for i, m := range s.Models {
		var defPtr *bool
		if m.Default {
			b := true
			defPtr = &b
		}
		models[i] = gen.ProviderRewriteModel{
			Slug:        m.Slug,
			Name:        optStr(m.Name),
			Default:     defPtr,
			DisplaySlug: optStr(m.DisplaySlug),
		}
	}
	envs := make([]gen.ProviderRewriteEnv, len(s.Rewrite.Env))
	for i, e := range s.Rewrite.Env {
		envs[i] = gen.ProviderRewriteEnv{
			Name:      e.Name,
			Template:  e.Template,
			Sensitive: e.Sensitive,
		}
	}
	files := make([]gen.ProviderRewriteFile, len(s.Rewrite.Files))
	for i, f := range s.Rewrite.Files {
		var mergePtr *bool
		if f.MergeJSON {
			b := true
			mergePtr = &b
		}
		files[i] = gen.ProviderRewriteFile{
			Path:      f.Path,
			Template:  f.Template,
			MergeJson: mergePtr,
		}
	}
	cfg := map[string]any{}
	if s.Rewrite.Config != nil {
		maps.Copy(cfg, s.Rewrite.Config)
	}
	return gen.ProviderRewriteSpec{
		Driver:               gen.ProviderDriverKind(s.Driver),
		AcpKey:               optStr(s.ACPKey),
		InstanceId:           s.InstanceID,
		LocalInstanceId:      s.LocalInstanceID,
		DisplayName:          s.DisplayName,
		Mode:                 gen.ProviderRewriteSpecMode(s.Mode),
		Protocol:             gen.GatewayProtocol(s.Protocol),
		Models:               models,
		Rewrite:              gen.ProviderRewritePayload{Env: envs, Config: cfg, Files: files},
		LockFields:           nonNil(s.LockFields),
		PersonalLoginAllowed: s.PersonalLoginAllowed,
	}
}

func (a *API) ListProviderDefinitions(ctx context.Context, _ gen.ListProviderDefinitionsRequestObject) (gen.ListProviderDefinitionsResponseObject, error) {
	defs := a.ProviderPolicies.ListDefinitions(ctx)
	return gen.ListProviderDefinitions200JSONResponse{Items: mapSlice(defs, providerDefinitionDTO)}, nil
}

func (a *API) GetPlatformProviderPolicy(ctx context.Context, _ gen.GetPlatformProviderPolicyRequestObject) (gen.GetPlatformProviderPolicyResponseObject, error) {
	p, err := a.ProviderPolicies.GetPlatformProviderPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetPlatformProviderPolicy200JSONResponse(platformProviderPolicyDTO(p)), nil
}

func (a *API) UpdatePlatformProviderPolicy(ctx context.Context, req gen.UpdatePlatformProviderPolicyRequestObject) (gen.UpdatePlatformProviderPolicyResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdatePlatformProviderPolicyRequest) (domain.PlatformProviderPolicy, error) {
		return a.ProviderPolicies.UpdatePlatformProviderPolicy(ctx, service.UpdatePlatformProviderPolicyInput{
			AllowPersonalProviderLogin:  b.AllowPersonalProviderLogin,
			AllowedPersonalLoginDrivers: providerDriversFromDTO(b.AllowedPersonalLoginDrivers),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdatePlatformProviderPolicy200JSONResponse(platformProviderPolicyDTO(p)), nil
}

func (a *API) ListTenantProviders(ctx context.Context, _ gen.ListTenantProvidersRequestObject) (gen.ListTenantProvidersResponseObject, error) {
	res, err := a.ProviderPolicies.ListTenantProvidersView(ctx)
	if err != nil {
		return nil, err
	}
	platDrivers := providerDriverKindsDTO(res.PlatformAllowedPersonalLoginDrivers)
	return gen.ListTenantProviders200JSONResponse{
		Items:                               mapSlice(res.Items, tenantProviderDTO),
		PlatformPersonalLoginEnabled:        &res.PlatformPersonalLoginEnabled,
		PlatformAllowedPersonalLoginDrivers: &platDrivers,
	}, nil
}

func (a *API) UpdateTenantProvider(ctx context.Context, req gen.UpdateTenantProviderRequestObject) (gen.UpdateTenantProviderResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateTenantProviderRequest) (service.TenantProviderView, error) {
		var protoOverride *string
		if b.RouteProtocolOverride != nil {
			s := string(*b.RouteProtocolOverride)
			protoOverride = &s
		}
		return a.ProviderPolicies.UpdateTenantProvider(ctx, string(req.Driver), service.UpdateTenantProviderInput{
			ACPKey:                deref(b.AcpKey),
			Enabled:               b.Enabled,
			RouteProtocolOverride: protoOverride,
			DefaultModel:          b.DefaultModel,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantProvider200JSONResponse(tenantProviderDTO(v)), nil
}

func (a *API) GetMyProviderConfigs(ctx context.Context, req gen.GetMyProviderConfigsRequestObject) (gen.GetMyProviderConfigsResponseObject, error) {
	v, err := a.ProviderPolicies.GetMyProviderConfigs(ctx, req.Params.ProjectId)
	if err != nil {
		return nil, err
	}
	disabled := providerDriverKindsDTO(v.DisabledDrivers)
	personalAllowed := providerDriverKindsDTO(v.PersonalLoginAllowedDrivers)
	platPersonal := providerDriverKindsDTO(v.PlatformPersonalLoginDrivers)
	return gen.GetMyProviderConfigs200JSONResponse{
		ProjectId:                    v.ProjectID,
		GatewayAvailable:             v.GatewayAvailable,
		Endpoints:                    modelEndpointsDTO(v.Endpoints),
		AllProvidersDisabled:         v.AllProvidersDisabled,
		DisabledDrivers:              disabled,
		PersonalLoginAllowedDrivers:  &personalAllowed,
		PlatformPersonalLoginDrivers: &platPersonal,
		AllowMemberProviderRequests:  &v.AllowMemberProviderRequests,
		Items:                        mapSlice(v.Items, providerRewriteSpecDTO),
	}, nil
}

func (a *API) ListProviderRequests(ctx context.Context, req gen.ListProviderRequestsRequestObject) (gen.ListProviderRequestsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ProviderPolicies.ListProviderRequests(ctx, service.ProviderRequestListInput{
		ProjectID:    deref(req.Params.ProjectId),
		Status:       enumStr(req.Params.Status),
		PageSize:     size,
		PageToken:    token,
		IncludeTotal: deref(req.Params.IncludeTotal),
	})
	if err != nil {
		return nil, err
	}
	return gen.ListProviderRequests200JSONResponse{
		Items:         mapSlice(page.Items, providerEnableRequestDTO),
		NextPageToken: optStr(page.NextPageToken),
		Total:         page.Total,
	}, nil
}

func (a *API) CreateProviderRequest(ctx context.Context, req gen.CreateProviderRequestRequestObject) (gen.CreateProviderRequestResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateProviderEnableRequest) (service.ProviderEnableRequestView, error) {
		return a.ProviderPolicies.CreateProviderRequest(ctx, service.CreateProviderRequestInput{
			ProjectID:     b.ProjectId,
			Driver:        string(b.Driver),
			ACPKey:        deref(b.AcpKey),
			RequestedMode: string(b.RequestedMode),
			Reason:        b.Reason,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateProviderRequest201JSONResponse(providerEnableRequestDTO(v)), nil
}

func (a *API) ApproveProviderRequest(ctx context.Context, req gen.ApproveProviderRequestRequestObject) (gen.ApproveProviderRequestResponseObject, error) {
	var in service.ApproveProviderRequestInput
	if req.Body != nil {
		in = service.ApproveProviderRequestInput{
			ApplyEgressPreset: req.Body.ApplyEgressPreset,
			EgressToTenant:    req.Body.EgressToTenant,
			DecisionReason:    deref(req.Body.DecisionReason),
		}
	}
	v, err := a.ProviderPolicies.ApproveProviderRequest(ctx, req.ProviderRequest, in)
	if err != nil {
		return nil, err
	}
	return gen.ApproveProviderRequest200JSONResponse(providerEnableRequestDTO(v)), nil
}

func (a *API) RejectProviderRequest(ctx context.Context, req gen.RejectProviderRequestRequestObject) (gen.RejectProviderRequestResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.RejectProviderEnableRequest) (service.ProviderEnableRequestView, error) {
		return a.ProviderPolicies.RejectProviderRequest(ctx, req.ProviderRequest, b.Reason)
	})
	if err != nil {
		return nil, err
	}
	return gen.RejectProviderRequest200JSONResponse(providerEnableRequestDTO(v)), nil
}
