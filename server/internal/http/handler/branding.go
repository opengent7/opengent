package handler

import (
	"bytes"
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) SetTenantBranding(ctx context.Context, req gen.SetTenantBrandingRequestObject) (gen.SetTenantBrandingResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.Branding) (*service.TenantView, error) {
		return a.Tenants.SetBranding(ctx, brandingFrom(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTenantBranding200JSONResponse(tenantDTO(v)), nil
}

func (a *API) SetTenantSecurityPolicy(ctx context.Context, req gen.SetTenantSecurityPolicyRequestObject) (gen.SetTenantSecurityPolicyResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.TenantSecurityPolicy) (*service.TenantView, error) {
		allowDirect := true // 兼容旧客户端：省略时保持 true
		if b.AllowDirectModelKeys != nil {
			allowDirect = *b.AllowDirectModelKeys
		}
		return a.Tenants.SetSecurityPolicy(ctx, domain.SecurityPolicy{
			MinSandboxLevel: string(b.MinSandboxLevel), AllowMemberCapabilities: b.AllowMemberCapabilities,
			AllowDirectModelKeys: allowDirect, BreakGlassApproval: enumStr(b.BreakGlassApproval),
		}, service.SecurityPolicyOptions{
			AllowMCP: b.AllowMcpEndpoint, InstanceGateway: b.InstanceModelGateway,
			AllowModelVirtualKeys: b.AllowModelVirtualKeys, ModelVirtualKeyMaxTTLDays: b.ModelVirtualKeyMaxTtlDays,
			Switches: runtimeSwitchOptions(b), SandboxUpgradeApply: (*string)(b.SandboxUpgradeApply),
			ModelKeyIssuers: strPtr(b.ModelVirtualKeyIssuers), ModelKeyMemberLimit: b.ModelVirtualKeyMemberLimit,
			ModelKeyProjectAdminsLoosen: b.ModelVirtualKeyProjectAdminsLoosen,
			ContinuationModelMismatch:   strPtr(b.ContinuationModelMismatch),
			ModelGatewayRestartChanges:  strPtr(b.ModelGatewayRestartChanges),
			HideTenantEgressRules:       b.HideTenantEgressRules, TargetsRequireProjectMembership: b.TargetsRequireProjectMembership,
			RecordBackendCost: b.RecordBackendCost, ModelGatewayLoopGuard: b.ModelGatewayLoopGuard,
			ModelGatewayStreamContinuation: b.ModelGatewayStreamContinuation,
			ModelGatewayPIIMasking:         b.ModelGatewayPiiMasking,
			ModelGatewayContentRouting:     b.ModelGatewayContentRouting,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTenantSecurityPolicy200JSONResponse(tenantDTO(v)), nil
}

func (a *API) CreateTenantBrandAsset(ctx context.Context, req gen.CreateTenantBrandAssetRequestObject) (gen.CreateTenantBrandAssetResponseObject, error) {
	asset, err := requireBody(req.Body, func(b *gen.BrandAssetUpload) (*service.BrandAsset, error) {
		return a.Tenants.CreateBrandAsset(ctx, string(b.ContentType), b.Data)
	})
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
	return gen.GetBrandAsset200ImageResponse{
		Body: bytes.NewReader(asset.Data), ContentType: asset.ContentType, ContentLength: int64(len(asset.Data)),
		Headers: gen.GetBrandAsset200ResponseHeaders{
			CacheControl: ptr("public, max-age=31536000, immutable"), XContentTypeOptions: ptr("nosniff"), ContentSecurityPolicy: ptr("default-src 'none'"),
		},
	}, nil
}

func brandingFrom(b gen.Branding) domain.Branding {
	return domain.Branding{
		DisplayName: deref(b.DisplayName), PrimaryColor: deref(b.PrimaryColor),
		LogoLightAssetID: deref(b.LogoLightAssetId), LogoDarkAssetID: deref(b.LogoDarkAssetId),
	}
}

func brandingDTO(b domain.Branding) gen.Branding {
	return gen.Branding{
		DisplayName: optStr(b.DisplayName), PrimaryColor: optStr(b.PrimaryColor),
		LogoLightAssetId: optStr(b.LogoLightAssetID), LogoDarkAssetId: optStr(b.LogoDarkAssetID),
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

func applySecurityPolicySwitches(p gen.TenantSecurityPolicy, s domain.SecurityPolicy) gen.TenantSecurityPolicy {
	p.SandboxUpgradeApply = ptr(gen.TenantSecurityPolicySandboxUpgradeApply(s.SandboxUpgradeApply))
	p.IdeTerminalEnv = ptr(gen.TenantSecurityPolicyIdeTerminalEnv(s.IDETerminalEnv))
	p.IdeExtensionMarketplace = ptr(gen.TenantSecurityPolicyIdeExtensionMarketplace(s.IDEExtensionMarketplace))
	p.IdeExtensionGalleryUrl = optStr(s.IDEExtensionGalleryURL)
	p.RebuildSnapshotFallback = ptr(gen.TenantSecurityPolicyRebuildSnapshotFallback(s.RebuildSnapshotFallback))
	p.ModelGatewayUnroutedKeys = ptr(gen.TenantSecurityPolicyModelGatewayUnroutedKeys(s.ModelGatewayUnroutedKeys))
	p.ModelVirtualKeyIssuers = ptr(gen.TenantSecurityPolicyModelVirtualKeyIssuers(s.ModelVirtualKeyIssuers))
	p.ModelVirtualKeyMemberLimit = &s.ModelVirtualKeyMemberLimit
	p.ModelVirtualKeyProjectAdminsLoosen = &s.ModelVirtualKeyProjectAdminsLoosen
	p.ContinuationModelMismatch = ptr(gen.TenantSecurityPolicyContinuationModelMismatch(s.ContinuationModelMismatch))
	p.ModelGatewayRestartChanges = ptr(gen.TenantSecurityPolicyModelGatewayRestartChanges(s.RestartChanges()))
	p.HideTenantEgressRules = &s.HideTenantEgressRules
	p.TargetsRequireProjectMembership = &s.TargetsRequireProjectMembership
	p.RecordBackendCost = &s.RecordBackendCost
	return p
}
