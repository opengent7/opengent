package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) SetModelGatewayPluginTenantDefault(ctx context.Context, req gen.SetModelGatewayPluginTenantDefaultRequestObject) (gen.SetModelGatewayPluginTenantDefaultResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.SetModelGatewayPluginTenantDefaultJSONRequestBody) (service.PlatformGatewayPlugin, error) {
		return a.ModelGatewayPlugins.SetPlatformPluginTenantDefault(ctx, req.Plugin, string(b.TenantDefaultStatus))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetModelGatewayPluginTenantDefault200JSONResponse(platformPluginDTO(p)), nil
}

func (a *API) ListModelGatewayPlugins(ctx context.Context, _ gen.ListModelGatewayPluginsRequestObject) (gen.ListModelGatewayPluginsResponseObject, error) {
	items, err := a.ModelGatewayPlugins.ListTenantPlugins(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayPlugins200JSONResponse{Items: mapSlice(items, tenantPluginDTO)}, nil
}

func (a *API) EnableModelGatewayPlugin(ctx context.Context, req gen.EnableModelGatewayPluginRequestObject) (gen.EnableModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.EnableTenantPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.EnableModelGatewayPlugin200JSONResponse(tenantPluginDTO(p)), nil
}

func (a *API) DisableModelGatewayPlugin(ctx context.Context, req gen.DisableModelGatewayPluginRequestObject) (gen.DisableModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.DisableTenantPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.DisableModelGatewayPlugin200JSONResponse(tenantPluginDTO(p)), nil
}

func (a *API) ListPlatformModelGatewayPlugins(ctx context.Context, _ gen.ListPlatformModelGatewayPluginsRequestObject) (gen.ListPlatformModelGatewayPluginsResponseObject, error) {
	items, err := a.ModelGatewayPlugins.ListPlatformPlugins(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformModelGatewayPlugins200JSONResponse{Items: mapSlice(items, platformPluginDTO)}, nil
}

func (a *API) AllowModelGatewayPlugin(ctx context.Context, req gen.AllowModelGatewayPluginRequestObject) (gen.AllowModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.AllowPlatformPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.AllowModelGatewayPlugin200JSONResponse(platformPluginDTO(p)), nil
}

func (a *API) DenyModelGatewayPlugin(ctx context.Context, req gen.DenyModelGatewayPluginRequestObject) (gen.DenyModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.DenyPlatformPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.DenyModelGatewayPlugin200JSONResponse(platformPluginDTO(p)), nil
}

func (a *API) SetModelGatewayPluginDedicatedManagement(ctx context.Context, req gen.SetModelGatewayPluginDedicatedManagementRequestObject) (gen.SetModelGatewayPluginDedicatedManagementResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.SetModelGatewayPluginDedicatedManagementJSONRequestBody) (service.PlatformGatewayPlugin, error) {
		return a.ModelGatewayPlugins.SetPlatformPluginDedicatedManagement(ctx, req.Plugin, b.AllowDedicatedManagement)
	})
	if err != nil {
		return nil, err
	}
	return gen.SetModelGatewayPluginDedicatedManagement200JSONResponse(platformPluginDTO(p)), nil
}

func tenantPluginDTO(p service.TenantGatewayPlugin) gen.ModelGatewayTenantPlugin {
	return gen.ModelGatewayTenantPlugin{
		Id: p.ID, PluginKey: gen.ModelGatewayTenantPluginPluginKey(p.Entry.Manifest.PluginKey),
		Manifest: pluginManifestDTO(p.Entry), Compatibility: pluginCompatibilityDTO(p.Entry.Compatibility),
		PlatformStatus: gen.ModelGatewayTenantPluginPlatformStatus(p.PlatformStatus),
		Status:         gen.ModelGatewayTenantPluginStatus(p.Status), StatusSource: gen.ModelGatewayTenantPluginStatusSource(p.StatusSource),
		Available: p.Available, UnavailableReason: optEnum[gen.ModelGatewayTenantPluginUnavailableReason](p.Reason),
		Capabilities: mapSlice(p.Capabilities, func(c domain.GatewayCapability) gen.ModelGatewayPluginCapability {
			return gen.ModelGatewayPluginCapability{
				Capability: c.Name, Status: gen.ModelGatewayPluginCapabilityStatus(c.Status),
				Reason: optEnum[gen.ModelGatewayPluginCapabilityReason](c.Reason),
			}
		}),
		ConnectionCount: p.ConnectionCount, UpdatedAt: p.UpdatedAt,
		DefaultStatus:            ptr(gen.ModelGatewayTenantPluginDefaultStatus(p.DefaultStatus)),
		Integrity:                ptr(gen.ModelGatewayTenantPluginIntegrity(p.Entry.Integrity)),
		AllowDedicatedManagement: &p.AllowDedicatedManagement,
	}
}

func platformPluginDTO(p service.PlatformGatewayPlugin) gen.ModelGatewayPlatformPlugin {
	return gen.ModelGatewayPlatformPlugin{
		Id: p.ID, PluginKey: gen.ModelGatewayPlatformPluginPluginKey(p.Entry.Manifest.PluginKey),
		Manifest: pluginManifestDTO(p.Entry), Compatibility: pluginCompatibilityDTO(p.Entry.Compatibility),
		PlatformStatus:         gen.ModelGatewayPlatformPluginPlatformStatus(p.PlatformStatus),
		TenantsWithConnections: p.TenantsWithConnections, UpdatedAt: p.UpdatedAt,
		TenantDefaultStatus:      ptr(gen.ModelGatewayPlatformPluginTenantDefaultStatus(p.TenantDefaultStatus)),
		TenantsUsingDefault:      &p.TenantsUsingDefault,
		Integrity:                ptr(gen.ModelGatewayPlatformPluginIntegrity(p.Entry.Integrity)),
		BuiltDigest:              optStr(p.Entry.BuiltDigest),
		AllowDedicatedManagement: &p.AllowDedicatedManagement, DedicatedConnections: &p.DedicatedConnections,
	}
}

func pluginManifestDTO(e catalog.Entry) gen.ModelGatewayPluginManifest {
	m := e.Manifest
	var tiers *map[string]gen.ModelGatewayManagementTier
	if len(m.CapabilityTiers) > 0 {
		t := make(map[string]gen.ModelGatewayManagementTier, len(m.CapabilityTiers))
		for k, v := range m.CapabilityTiers {
			t[k] = gen.ModelGatewayManagementTier(v)
		}
		tiers = &t
	}
	return gen.ModelGatewayPluginManifest{
		CapabilityTiers: tiers, PluginKey: gen.ModelGatewayPluginManifestPluginKey(m.PluginKey), Version: m.Version,
		PluginKind: gen.ModelGatewayPluginManifestPluginKind(m.Kind), ContractVersion: m.ContractVersion, Sha256: m.SHA256,
		ConnectionMode: gen.ModelGatewayPluginManifestConnectionMode(m.ConnectionMode),
		Capabilities:   nonNil(m.Capabilities), OptionalCapabilities: nonNil(m.OptionalCapabilities),
		CredentialPurposes:      nonNil(m.CredentialPurposes),
		SupportedProtocols:      typed[gen.ModelGatewayPluginManifestSupportedProtocols](strs(m.SupportedProtocols)),
		BackendCompatibilityRef: m.BackendCompatibilityRef, BackendVersions: nonNil(m.BackendVersions),
	}
}

func pluginCompatibilityDTO(c catalog.Compatibility) gen.ModelGatewayPluginCompatibility {
	return gen.ModelGatewayPluginCompatibility{
		Source: gen.ModelGatewayPluginSource{
			Upstream: c.Source.Upstream, License: c.Source.License, Fork: optStr(c.Source.Fork), Commit: optStr(c.Source.Commit),
		},
		LockedVersions: mapSlice(c.LockedVersions, func(v catalog.LockedVersion) gen.ModelGatewayPluginLockedVersion {
			return gen.ModelGatewayPluginLockedVersion{Version: v.Version, Commit: optStr(v.Commit), Image: optStr(v.Image)}
		}),
		VerifiedCapabilities: nonNil(c.VerifiedCapabilities),
		KnownIssues: mapSlice(c.KnownIssues, func(k catalog.KnownIssue) gen.ModelGatewayPluginKnownIssue {
			return gen.ModelGatewayPluginKnownIssue{Code: k.Code, Summary: k.Summary}
		}),
		VerifiedAt: c.VerifiedAt,
	}
}
