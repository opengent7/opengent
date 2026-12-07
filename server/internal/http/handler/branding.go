package handler

import (
	"bytes"
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) SetTenantBranding(ctx context.Context, req gen.SetTenantBrandingRequestObject) (gen.SetTenantBrandingResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Tenants.SetBranding(ctx, brandingFrom(*req.Body))
	if err != nil {
		return nil, err
	}
	return gen.SetTenantBranding200JSONResponse(tenantDTO(v)), nil
}

func (a *API) SetTenantSecurityPolicy(ctx context.Context, req gen.SetTenantSecurityPolicyRequestObject) (gen.SetTenantSecurityPolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	allowDirect := true // 兼容旧客户端：省略时保持 true
	if req.Body.AllowDirectModelKeys != nil {
		allowDirect = *req.Body.AllowDirectModelKeys
	}
	v, err := a.Tenants.SetSecurityPolicy(ctx, domain.SecurityPolicy{
		MinSandboxLevel: string(req.Body.MinSandboxLevel), AllowMemberCapabilities: req.Body.AllowMemberCapabilities,
		AllowDirectModelKeys: allowDirect, BreakGlassApproval: string(deref(req.Body.BreakGlassApproval)),
	}, service.SecurityPolicyOptions{
		AllowMCP: req.Body.AllowMcpEndpoint, InstanceGateway: req.Body.InstanceModelGateway,
		AllowModelVirtualKeys: req.Body.AllowModelVirtualKeys, ModelVirtualKeyMaxTTLDays: req.Body.ModelVirtualKeyMaxTtlDays,
		Switches: runtimeSwitchOptions(req.Body), SandboxUpgradeApply: (*string)(req.Body.SandboxUpgradeApply),
		ModelKeyIssuers: strPtr(req.Body.ModelVirtualKeyIssuers), ModelKeyMemberLimit: req.Body.ModelVirtualKeyMemberLimit,
		ModelKeyProjectAdminsLoosen: req.Body.ModelVirtualKeyProjectAdminsLoosen,
		ContinuationModelMismatch:   strPtr(req.Body.ContinuationModelMismatch),
		ModelGatewayRestartChanges:  strPtr(req.Body.ModelGatewayRestartChanges),
		HideTenantEgressRules:       req.Body.HideTenantEgressRules, TargetsRequireProjectMembership: req.Body.TargetsRequireProjectMembership,
		RecordBackendCost: req.Body.RecordBackendCost, ModelGatewayLoopGuard: req.Body.ModelGatewayLoopGuard,
		ModelGatewayStreamContinuation: req.Body.ModelGatewayStreamContinuation,
		ModelGatewayPIIMasking:         req.Body.ModelGatewayPiiMasking,
		ModelGatewayContentRouting:     req.Body.ModelGatewayContentRouting,
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTenantSecurityPolicy200JSONResponse(tenantDTO(v)), nil
}

func (a *API) CreateTenantBrandAsset(ctx context.Context, req gen.CreateTenantBrandAssetRequestObject) (gen.CreateTenantBrandAssetResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	asset, err := a.Tenants.CreateBrandAsset(ctx, string(req.Body.ContentType), req.Body.Data)
	if err != nil {
		return nil, err
	}
	return gen.CreateTenantBrandAsset201JSONResponse(brandAssetDTO(asset)), nil
}

func (a *API) GetBrandAsset(ctx context.Context, req gen.GetBrandAssetRequestObject) (gen.GetBrandAssetResponseObject, error) {
	asset, err := a.BrandAssets.Get(ctx, req.Asset)
	if err != nil {
		return nil, err
	}
	cache, nosniff, csp := "public, max-age=31536000, immutable", "nosniff", "default-src 'none'"
	return gen.GetBrandAsset200ImageResponse{
		Body: bytes.NewReader(asset.Data), ContentType: asset.ContentType, ContentLength: int64(len(asset.Data)),
		Headers: gen.GetBrandAsset200ResponseHeaders{CacheControl: &cache, XContentTypeOptions: &nosniff, ContentSecurityPolicy: &csp},
	}, nil
}

func brandingFrom(b gen.Branding) domain.Branding {
	return domain.Branding{
		DisplayName: deref(b.DisplayName), PrimaryColor: deref(b.PrimaryColor),
		LogoLightAssetID: deref(b.LogoLightAssetId), LogoDarkAssetID: deref(b.LogoDarkAssetId),
	}
}

func brandingDTO(b domain.Branding) gen.Branding {
	opt := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	return gen.Branding{
		DisplayName: opt(b.DisplayName), PrimaryColor: opt(b.PrimaryColor),
		LogoLightAssetId: opt(b.LogoLightAssetID), LogoDarkAssetId: opt(b.LogoDarkAssetID),
	}
}

func brandAssetDTO(a *service.BrandAsset) gen.BrandAsset {
	return gen.BrandAsset{
		Id: a.ID, ContentType: a.ContentType, SizeBytes: a.SizeBytes, Sha256: a.SHA256,
		Url: "/api/v1/brand-assets/" + a.ID, CreatedAt: a.CreatedAt,
	}
}

func runtimeSwitchOptions(b *gen.TenantSecurityPolicy) service.RuntimeSwitchOptions {
	return service.RuntimeSwitchOptions{
		IDETerminalEnv: (*string)(b.IdeTerminalEnv), IDEExtensionMarketplace: (*string)(b.IdeExtensionMarketplace),
		IDEExtensionGalleryURL: b.IdeExtensionGalleryUrl, RebuildSnapshotFallback: (*string)(b.RebuildSnapshotFallback),
		ModelGatewayUnroutedKeys: (*string)(b.ModelGatewayUnroutedKeys),
	}
}

func withRuntimeSwitches(p gen.TenantSecurityPolicy, r domain.RuntimeSwitches, sb domain.SandboxSwitches) gen.TenantSecurityPolicy {
	p.SandboxUpgradeApply = enumPtr(gen.TenantSecurityPolicySandboxUpgradeApply(sb.SandboxUpgradeApply))
	p.IdeTerminalEnv = enumPtr(gen.TenantSecurityPolicyIdeTerminalEnv(r.IDETerminalEnv))
	p.IdeExtensionMarketplace = enumPtr(gen.TenantSecurityPolicyIdeExtensionMarketplace(r.IDEExtensionMarketplace))
	p.IdeExtensionGalleryUrl = optString(r.IDEExtensionGalleryURL)
	p.RebuildSnapshotFallback = enumPtr(gen.TenantSecurityPolicyRebuildSnapshotFallback(r.RebuildSnapshotFallback))
	p.ModelGatewayUnroutedKeys = enumPtr(gen.TenantSecurityPolicyModelGatewayUnroutedKeys(r.ModelGatewayUnroutedKeys))
	return p
}

func withModelKeySwitches(p gen.TenantSecurityPolicy, m domain.ModelKeySwitches) gen.TenantSecurityPolicy {
	p.ModelVirtualKeyIssuers = enumPtr(gen.TenantSecurityPolicyModelVirtualKeyIssuers(m.ModelVirtualKeyIssuers))
	p.ModelVirtualKeyMemberLimit = &m.ModelVirtualKeyMemberLimit
	p.ModelVirtualKeyProjectAdminsLoosen = &m.ModelVirtualKeyProjectAdminsLoosen
	return p
}

func withContinuationSwitches(p gen.TenantSecurityPolicy, m domain.ModelContinuationSwitches) gen.TenantSecurityPolicy {
	p.ContinuationModelMismatch = enumPtr(gen.TenantSecurityPolicyContinuationModelMismatch(m.ContinuationModelMismatch))
	return p
}

func withRestartSwitches(p gen.TenantSecurityPolicy, m domain.ModelRestartSwitches) gen.TenantSecurityPolicy {
	p.ModelGatewayRestartChanges = enumPtr(gen.TenantSecurityPolicyModelGatewayRestartChanges(m.RestartChanges()))
	return p
}

func withVisibilitySwitches(p gen.TenantSecurityPolicy, v domain.VisibilitySwitches) gen.TenantSecurityPolicy {
	p.HideTenantEgressRules = &v.HideTenantEgressRules
	p.TargetsRequireProjectMembership = &v.TargetsRequireProjectMembership
	return p
}

func withBackendCostSwitches(p gen.TenantSecurityPolicy, m domain.BackendCostSwitches) gen.TenantSecurityPolicy {
	p.RecordBackendCost = &m.RecordBackendCost
	return p
}

func enumPtr[T ~string](v T) *T { return &v }
