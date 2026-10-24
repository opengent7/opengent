package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelGatewayPluginService 是模型网关插件目录接口依赖的用例（plan-model-gateway-plugins.md §8）。
type ModelGatewayPluginService interface {
	ListTenantPlugins(ctx context.Context) ([]service.TenantGatewayPlugin, error)
	EnableTenantPlugin(ctx context.Context, id string) (service.TenantGatewayPlugin, error)
	DisableTenantPlugin(ctx context.Context, id string) (service.TenantGatewayPlugin, error)
	ListPlatformPlugins(ctx context.Context) ([]service.PlatformGatewayPlugin, error)
	AllowPlatformPlugin(ctx context.Context, id string) (service.PlatformGatewayPlugin, error)
	DenyPlatformPlugin(ctx context.Context, id string) (service.PlatformGatewayPlugin, error)
	SetPlatformPluginTenantDefault(ctx context.Context, id, status string) (service.PlatformGatewayPlugin, error)
	SetPlatformPluginDedicatedManagement(ctx context.Context, id string, allow bool) (service.PlatformGatewayPlugin, error)
}

// SetModelGatewayPluginTenantDefault 设置插件的租户默认值（超级管理员，D-084 第 91 项）。
func (a *API) SetModelGatewayPluginTenantDefault(ctx context.Context, req gen.SetModelGatewayPluginTenantDefaultRequestObject) (gen.SetModelGatewayPluginTenantDefaultResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	p, err := a.ModelGatewayPlugins.SetPlatformPluginTenantDefault(ctx, req.Plugin, string(req.Body.TenantDefaultStatus))
	if err != nil {
		return nil, err
	}
	return gen.SetModelGatewayPluginTenantDefault200JSONResponse(platformPluginDTO(p)), nil
}

// ListModelGatewayPlugins 返回本租户的插件目录。
func (a *API) ListModelGatewayPlugins(ctx context.Context, _ gen.ListModelGatewayPluginsRequestObject) (gen.ListModelGatewayPluginsResponseObject, error) {
	items, err := a.ModelGatewayPlugins.ListTenantPlugins(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.ListModelGatewayPlugins200JSONResponse{Items: make([]gen.ModelGatewayTenantPlugin, 0, len(items))}
	for _, p := range items {
		out.Items = append(out.Items, tenantPluginDTO(p))
	}
	return out, nil
}

// EnableModelGatewayPlugin 为本租户启用插件。
func (a *API) EnableModelGatewayPlugin(ctx context.Context, req gen.EnableModelGatewayPluginRequestObject) (gen.EnableModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.EnableTenantPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.EnableModelGatewayPlugin200JSONResponse(tenantPluginDTO(p)), nil
}

// DisableModelGatewayPlugin 为本租户停用插件。
func (a *API) DisableModelGatewayPlugin(ctx context.Context, req gen.DisableModelGatewayPluginRequestObject) (gen.DisableModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.DisableTenantPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.DisableModelGatewayPlugin200JSONResponse(tenantPluginDTO(p)), nil
}

// ListPlatformModelGatewayPlugins 返回平台插件目录（超级管理员）。
func (a *API) ListPlatformModelGatewayPlugins(ctx context.Context, _ gen.ListPlatformModelGatewayPluginsRequestObject) (gen.ListPlatformModelGatewayPluginsResponseObject, error) {
	items, err := a.ModelGatewayPlugins.ListPlatformPlugins(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.ListPlatformModelGatewayPlugins200JSONResponse{Items: make([]gen.ModelGatewayPlatformPlugin, 0, len(items))}
	for _, p := range items {
		out.Items = append(out.Items, platformPluginDTO(p))
	}
	return out, nil
}

// AllowModelGatewayPlugin 平台允许插件。
func (a *API) AllowModelGatewayPlugin(ctx context.Context, req gen.AllowModelGatewayPluginRequestObject) (gen.AllowModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.AllowPlatformPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.AllowModelGatewayPlugin200JSONResponse(platformPluginDTO(p)), nil
}

// DenyModelGatewayPlugin 平台禁止插件。
func (a *API) DenyModelGatewayPlugin(ctx context.Context, req gen.DenyModelGatewayPluginRequestObject) (gen.DenyModelGatewayPluginResponseObject, error) {
	p, err := a.ModelGatewayPlugins.DenyPlatformPlugin(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.DenyModelGatewayPlugin200JSONResponse(platformPluginDTO(p)), nil
}

// SetModelGatewayPluginDedicatedManagement 允许或禁止插件的专属后端级别管理（超级管理员，PR E.5）。
func (a *API) SetModelGatewayPluginDedicatedManagement(ctx context.Context, req gen.SetModelGatewayPluginDedicatedManagementRequestObject) (gen.SetModelGatewayPluginDedicatedManagementResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	p, err := a.ModelGatewayPlugins.SetPlatformPluginDedicatedManagement(ctx, req.Plugin, req.Body.AllowDedicatedManagement)
	if err != nil {
		return nil, err
	}
	return gen.SetModelGatewayPluginDedicatedManagement200JSONResponse(platformPluginDTO(p)), nil
}

func tenantPluginDTO(p service.TenantGatewayPlugin) gen.ModelGatewayTenantPlugin {
	out := gen.ModelGatewayTenantPlugin{
		Id: p.ID, PluginKey: gen.ModelGatewayTenantPluginPluginKey(p.Entry.Manifest.PluginKey),
		Manifest: pluginManifestDTO(p.Entry), Compatibility: pluginCompatibilityDTO(p.Entry.Compatibility),
		PlatformStatus: gen.ModelGatewayTenantPluginPlatformStatus(p.PlatformStatus),
		Status:         gen.ModelGatewayTenantPluginStatus(p.Status), StatusSource: gen.ModelGatewayTenantPluginStatusSource(p.StatusSource),
		Available: p.Available, Capabilities: make([]gen.ModelGatewayPluginCapability, 0, len(p.Capabilities)),
		ConnectionCount: p.ConnectionCount, UpdatedAt: p.UpdatedAt,
		DefaultStatus:            enumPtr(gen.ModelGatewayTenantPluginDefaultStatus(p.DefaultStatus)),
		Integrity:                enumPtr(gen.ModelGatewayTenantPluginIntegrity(p.Entry.Integrity)),
		AllowDedicatedManagement: &p.AllowDedicatedManagement,
	}
	if p.Reason != "" {
		r := gen.ModelGatewayTenantPluginUnavailableReason(p.Reason)
		out.UnavailableReason = &r
	}
	for _, c := range p.Capabilities {
		item := gen.ModelGatewayPluginCapability{Capability: c.Name, Status: gen.ModelGatewayPluginCapabilityStatus(c.Status)}
		if c.Reason != "" {
			r := gen.ModelGatewayPluginCapabilityReason(c.Reason)
			item.Reason = &r
		}
		out.Capabilities = append(out.Capabilities, item)
	}
	return out
}

func platformPluginDTO(p service.PlatformGatewayPlugin) gen.ModelGatewayPlatformPlugin {
	return gen.ModelGatewayPlatformPlugin{
		Id: p.ID, PluginKey: gen.ModelGatewayPlatformPluginPluginKey(p.Entry.Manifest.PluginKey),
		Manifest: pluginManifestDTO(p.Entry), Compatibility: pluginCompatibilityDTO(p.Entry.Compatibility),
		PlatformStatus:         gen.ModelGatewayPlatformPluginPlatformStatus(p.PlatformStatus),
		TenantsWithConnections: p.TenantsWithConnections, UpdatedAt: p.UpdatedAt,
		TenantDefaultStatus:      enumPtr(gen.ModelGatewayPlatformPluginTenantDefaultStatus(p.TenantDefaultStatus)),
		TenantsUsingDefault:      &p.TenantsUsingDefault,
		Integrity:                enumPtr(gen.ModelGatewayPlatformPluginIntegrity(p.Entry.Integrity)),
		BuiltDigest:              optString(p.Entry.BuiltDigest),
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
		CapabilityTiers: tiers,
		PluginKey:       gen.ModelGatewayPluginManifestPluginKey(m.PluginKey), Version: m.Version,
		PluginKind: gen.ModelGatewayPluginManifestPluginKind(m.Kind), ContractVersion: m.ContractVersion, Sha256: m.SHA256,
		ConnectionMode:          gen.ModelGatewayPluginManifestConnectionMode(m.ConnectionMode),
		Capabilities:            nonNil(m.Capabilities),
		OptionalCapabilities:    nonNil(m.OptionalCapabilities),
		CredentialPurposes:      nonNil(m.CredentialPurposes),
		SupportedProtocols:      typed[gen.ModelGatewayPluginManifestSupportedProtocols](strs(m.SupportedProtocols)),
		BackendCompatibilityRef: m.BackendCompatibilityRef,
		BackendVersions:         nonNil(m.BackendVersions),
	}
}

func pluginCompatibilityDTO(c catalog.Compatibility) gen.ModelGatewayPluginCompatibility {
	out := gen.ModelGatewayPluginCompatibility{
		Source: gen.ModelGatewayPluginSource{
			Upstream: c.Source.Upstream, License: c.Source.License, Fork: optString(c.Source.Fork), Commit: optString(c.Source.Commit),
		},
		LockedVersions:       make([]gen.ModelGatewayPluginLockedVersion, 0, len(c.LockedVersions)),
		VerifiedCapabilities: nonNil(c.VerifiedCapabilities),
		KnownIssues:          make([]gen.ModelGatewayPluginKnownIssue, 0, len(c.KnownIssues)),
		VerifiedAt:           c.VerifiedAt,
	}
	for _, v := range c.LockedVersions {
		out.LockedVersions = append(out.LockedVersions, gen.ModelGatewayPluginLockedVersion{
			Version: v.Version, Commit: optString(v.Commit), Image: optString(v.Image),
		})
	}
	for _, k := range c.KnownIssues {
		out.KnownIssues = append(out.KnownIssues, gen.ModelGatewayPluginKnownIssue{Code: k.Code, Summary: k.Summary})
	}
	return out
}
