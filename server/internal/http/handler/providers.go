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
	return gen.ProviderDefinition{
		Driver:                gen.ProviderDriverKind(d.Driver),
		DisplayName:           d.DisplayName,
		Category:              gen.ProviderCategory(d.Category),
		AgentKey:              optStr(d.AgentKey),
		SupportedProtocols:    gatewayProtocolsDTO(d.SupportedProtocols),
		DefaultProtocol:       optEnum[gen.GatewayProtocol](d.DefaultProtocol),
		PreinstalledByDefault: d.PreinstalledByDefault,
		DefaultEnabled:        d.DefaultEnabled,
		WrapperPath:           optStr(d.WrapperPath),
		LockFields:            nonNil(d.LockFields),
		SupportsPersonalLogin: d.SupportsPersonalLogin,
	}
}

func tenantProviderDTO(v service.TenantProviderView) gen.TenantProvider {
	return gen.TenantProvider{
		Driver:                gen.ProviderDriverKind(v.Driver),
		AcpKey:                optStr(v.ACPKey),
		AgentKey:              optStr(v.AgentKey),
		DisplayName:           v.DisplayName,
		Category:              gen.ProviderCategory(v.Category),
		PreinstalledByDefault: v.PreinstalledByDefault,
		DefaultEnabled:        v.DefaultEnabled,
		Enabled:               v.Enabled,
		Configured:            v.Configured,
		SupportedProtocols:    gatewayProtocolsDTO(v.SupportedProtocols),
		DefaultProtocol:       optEnum[gen.GatewayProtocol](v.DefaultProtocol),
		RouteProtocolOverride: optEnum[gen.GatewayProtocol](v.RouteProtocolOverride),
		EffectiveProtocol:     optEnum[gen.GatewayProtocol](v.EffectiveProtocol),
		DefaultModel:          optStr(v.DefaultModel),
		AvailableProtocols:    gatewayProtocolsDTO(v.AvailableProtocols),
		ProviderAvailable:     v.ProviderAvailable,
		SupportsPersonalLogin: v.SupportsPersonalLogin,
		PersonalLoginAllowed:  v.PersonalLoginAllowed,
		LockFields:            nonNil(v.LockFields),
		UpdatedAt:             v.UpdatedAt,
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

func (a *API) ListTenantProviders(ctx context.Context, _ gen.ListTenantProvidersRequestObject) (gen.ListTenantProvidersResponseObject, error) {
	items, err := a.ProviderPolicies.ListTenantProviders(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListTenantProviders200JSONResponse{Items: mapSlice(items, tenantProviderDTO)}, nil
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
	disabled := make([]gen.ProviderDriverKind, len(v.DisabledDrivers))
	for i, d := range v.DisabledDrivers {
		disabled[i] = gen.ProviderDriverKind(d)
	}
	return gen.GetMyProviderConfigs200JSONResponse{
		ProjectId:            v.ProjectID,
		GatewayAvailable:     v.GatewayAvailable,
		Endpoints:            modelEndpointsDTO(v.Endpoints),
		AllProvidersDisabled: v.AllProvidersDisabled,
		DisabledDrivers:      disabled,
		Items:                mapSlice(v.Items, providerRewriteSpecDTO),
	}, nil
}
