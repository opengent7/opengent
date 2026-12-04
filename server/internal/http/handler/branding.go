package handler

import (
	"bytes"
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// SetTenantBranding 设置租户品牌。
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

// SetTenantSecurityPolicy 设置租户安全策略。
func (a *API) SetTenantSecurityPolicy(ctx context.Context, req gen.SetTenantSecurityPolicyRequestObject) (gen.SetTenantSecurityPolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	allowDirect := true // 省略时为 true（旧客户端不知道这一项，不能因此关闭直接注入）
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

// CreateTenantBrandAsset 上传租户品牌素材。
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

// GetBrandAsset 公开返回品牌素材。素材不可变，可以长期缓存；禁止内容嗅探，并以严格的 CSP 返回。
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

// runtimeSwitchOptions 取出安全策略中实例与 Runtime 的开关（省略的项保持当前值）。
func runtimeSwitchOptions(b *gen.TenantSecurityPolicy) service.RuntimeSwitchOptions {
	return service.RuntimeSwitchOptions{
		IDETerminalEnv: (*string)(b.IdeTerminalEnv), IDEExtensionMarketplace: (*string)(b.IdeExtensionMarketplace),
		IDEExtensionGalleryURL: b.IdeExtensionGalleryUrl, RebuildSnapshotFallback: (*string)(b.RebuildSnapshotFallback),
		ModelGatewayUnroutedKeys: (*string)(b.ModelGatewayUnroutedKeys),
	}
}

// withRuntimeSwitches 在安全策略的响应中填入实例与 Runtime 的开关（读取时已规范化，总是有值）。
func withRuntimeSwitches(p gen.TenantSecurityPolicy, r domain.RuntimeSwitches, sb domain.SandboxSwitches) gen.TenantSecurityPolicy {
	p.SandboxUpgradeApply = enumPtr(gen.TenantSecurityPolicySandboxUpgradeApply(sb.SandboxUpgradeApply))
	p.IdeTerminalEnv = enumPtr(gen.TenantSecurityPolicyIdeTerminalEnv(r.IDETerminalEnv))
	p.IdeExtensionMarketplace = enumPtr(gen.TenantSecurityPolicyIdeExtensionMarketplace(r.IDEExtensionMarketplace))
	p.IdeExtensionGalleryUrl = optString(r.IDEExtensionGalleryURL)
	p.RebuildSnapshotFallback = enumPtr(gen.TenantSecurityPolicyRebuildSnapshotFallback(r.RebuildSnapshotFallback))
	p.ModelGatewayUnroutedKeys = enumPtr(gen.TenantSecurityPolicyModelGatewayUnroutedKeys(r.ModelGatewayUnroutedKeys))
	return p
}

// withModelKeySwitches 在安全策略的响应中填入模型 API Key 的签发人范围与每人上限（D-084 第 151 项，读取时已规范化）。
func withModelKeySwitches(p gen.TenantSecurityPolicy, m domain.ModelKeySwitches) gen.TenantSecurityPolicy {
	p.ModelVirtualKeyIssuers = enumPtr(gen.TenantSecurityPolicyModelVirtualKeyIssuers(m.ModelVirtualKeyIssuers))
	p.ModelVirtualKeyMemberLimit = &m.ModelVirtualKeyMemberLimit
	p.ModelVirtualKeyProjectAdminsLoosen = &m.ModelVirtualKeyProjectAdminsLoosen
	return p
}

// withContinuationSwitches 在安全策略的响应中填入 continuation 的开关（第 191 项，读取时已规范化）。
func withContinuationSwitches(p gen.TenantSecurityPolicy, m domain.ModelContinuationSwitches) gen.TenantSecurityPolicy {
	p.ContinuationModelMismatch = enumPtr(gen.TenantSecurityPolicyContinuationModelMismatch(m.ContinuationModelMismatch))
	return p
}

// withRestartSwitches 在安全策略的响应中填入模型变更需要重启时的处理（第 219、220、239 项，读取时已规范化）。
func withRestartSwitches(p gen.TenantSecurityPolicy, m domain.ModelRestartSwitches) gen.TenantSecurityPolicy {
	p.ModelGatewayRestartChanges = enumPtr(gen.TenantSecurityPolicyModelGatewayRestartChanges(m.RestartChanges()))
	return p
}

// withVisibilitySwitches 在安全策略的响应中填入可见范围的开关（第 197、198 项）。
func withVisibilitySwitches(p gen.TenantSecurityPolicy, v domain.VisibilitySwitches) gen.TenantSecurityPolicy {
	p.HideTenantEgressRules = &v.HideTenantEgressRules
	p.TargetsRequireProjectMembership = &v.TargetsRequireProjectMembership
	return p
}

// withBackendCostSwitches 在安全策略的响应中填入是否记录后端实际费用（第 202 项）。
func withBackendCostSwitches(p gen.TenantSecurityPolicy, m domain.BackendCostSwitches) gen.TenantSecurityPolicy {
	p.RecordBackendCost = &m.RecordBackendCost
	return p
}

func enumPtr[T ~string](v T) *T { return &v }
