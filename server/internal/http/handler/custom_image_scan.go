package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// 自定义镜像的发布、弃用、扫描报告、豁免与重新扫描，租户镜像策略与平台构建设置（CI4）。

// PublishCustomImage 发布修订。
func (a *API) PublishCustomImage(ctx context.Context, req gen.PublishCustomImageRequestObject) (gen.PublishCustomImageResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	rollout := ""
	if req.Body.Rollout != nil {
		rollout = string(*req.Body.Rollout)
	}
	v, err := a.CustomImages.Publish(ctx, req.CustomImage, revisionNumber(req.Body.Revision), rollout)
	if err != nil {
		return nil, err
	}
	return gen.PublishCustomImage200JSONResponse(customImageDTO(v)), nil
}

// DeprecateCustomImage 弃用镜像。
func (a *API) DeprecateCustomImage(ctx context.Context, req gen.DeprecateCustomImageRequestObject) (gen.DeprecateCustomImageResponseObject, error) {
	v, err := a.CustomImages.Deprecate(ctx, req.CustomImage)
	if err != nil {
		return nil, err
	}
	return gen.DeprecateCustomImage200JSONResponse(customImageDTO(v)), nil
}

func scanWaiverDTO(w *service.CustomImageScanWaiver) *gen.CustomImageScanWaiver {
	if w == nil {
		return nil
	}
	return &gen.CustomImageScanWaiver{By: w.By, Reason: w.Reason, At: w.At.UTC()}
}

// GetCustomImageBuildScan 返回扫描报告。
func (a *API) GetCustomImageBuildScan(ctx context.Context, req gen.GetCustomImageBuildScanRequestObject) (gen.GetCustomImageBuildScanResponseObject, error) {
	r, err := a.CustomImages.GetScan(ctx, req.Build, string(deref(req.Params.Severity)), string(deref(req.Params.Layer)))
	if err != nil {
		return nil, err
	}
	out := gen.GetCustomImageBuildScan200JSONResponse{
		BuildId: r.Build.ID, ScanStatus: gen.CustomImageScanReportScanStatus(r.Build.ScanStatus), ScanDbVersion: r.Build.ScanDbVersion,
		ScannedAt: timePtr(r.Build.ScannedAt), Summary: r.Summary, Waiver: scanWaiverDTO(r.Waiver),
		Vulnerabilities: make([]gen.CustomImageVulnerability, 0, len(r.Vulnerabilities)),
	}
	if t, ok := r.Summary["total"].(float64); ok {
		out.Total = int(t)
	}
	if t, ok := r.Summary["truncated"].(bool); ok {
		out.Truncated = t
	}
	for _, v := range r.Vulnerabilities {
		layer := gen.CustomImageVulnerabilityLayer("added")
		if v.Base {
			layer = "base"
		}
		out.Vulnerabilities = append(out.Vulnerabilities, gen.CustomImageVulnerability{
			Id: v.ID, Pkg: v.Pkg, Installed: v.Installed, Fixed: v.Fixed, Severity: gen.CustomImageVulnerabilitySeverity(v.Severity),
			Status: v.Status, Layer: layer, Target: v.Target, Type: v.Type, Title: v.Title,
		})
	}
	return out, nil
}

// WaiveCustomImageBuildScan 豁免扫描阻断。
func (a *API) WaiveCustomImageBuildScan(ctx context.Context, req gen.WaiveCustomImageBuildScanRequestObject) (gen.WaiveCustomImageBuildScanResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.CustomImages.WaiveScan(ctx, req.Build, req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return gen.WaiveCustomImageBuildScan200JSONResponse(customImageBuildDTO(v)), nil
}

// RescanCustomImageBuild 重新扫描已推送的产物。
func (a *API) RescanCustomImageBuild(ctx context.Context, req gen.RescanCustomImageBuildRequestObject) (gen.RescanCustomImageBuildResponseObject, error) {
	v, err := a.CustomImages.Rescan(ctx, req.Build)
	if err != nil {
		return nil, err
	}
	return gen.RescanCustomImageBuild202JSONResponse(customImageBuildDTO(v)), nil
}

func scanPolicyDTO(p domain.ScanPolicy) gen.ScanPolicy {
	return gen.ScanPolicy{BlockSeverity: gen.ScanPolicyBlockSeverity(p.BlockSeverity), BlockUnfixed: p.BlockUnfixed, AllowWaiver: p.AllowWaiver}
}

func tenantImagePolicyDTO(v service.TenantImagePolicyView) gen.TenantImagePolicyView {
	p := v.Policy
	return gen.TenantImagePolicyView{
		RequireProjectApproval: p.RequireProjectApproval, ScanBlockSeverity: gen.TenantImagePolicyViewScanBlockSeverity(p.ScanBlockSeverity),
		ScanBlockUnfixed: p.ScanBlockUnfixed, AllowScanWaiver: p.AllowScanWaiver,
		Effective: scanPolicyDTO(v.Effective), PlatformFloor: scanPolicyDTO(v.Floor),
		// 镜像开关（2026-10-24）。
		BuildBeforeApproval: p.BuildBeforeApproval, SecretScanScope: gen.TenantImagePolicyViewSecretScanScope(p.SecretScanScope),
		VerificationMode: gen.TenantImagePolicyViewVerificationMode(p.VerificationMode), RequireTenantImageVerification: p.RequireTenantImageVerification,
		BlockedRuntimeAction: gen.TenantImagePolicyViewBlockedRuntimeAction(p.BlockedRuntimeAction), BlockedRuntimeGraceHours: p.BlockedRuntimeGraceHours,
		UpgradeWhenImageNotReady: gen.TenantImagePolicyViewUpgradeWhenImageNotReady(p.UpgradeWhenImageNotReady),
		RevisionRollout:          gen.TenantImagePolicyViewRevisionRollout(p.RevisionRollout),
		EffectiveSwitches: gen.ImagePolicySwitches{
			VerificationMode:         gen.ImagePolicySwitchesVerificationMode(v.Switches.VerificationMode),
			BlockedRuntimeAction:     gen.ImagePolicySwitchesBlockedRuntimeAction(v.Switches.BlockedRuntimeAction),
			BlockedRuntimeGraceHours: v.Switches.BlockedRuntimeGraceHours,
		},
		SwitchFloor: gen.ImagePolicySwitchFloor{
			VerificationMinMode:         gen.ImagePolicySwitchFloorVerificationMinMode(v.SwitchMin.VerificationMinMode),
			AllowBlockedRuntimeStay:     v.SwitchMin.AllowBlockedRuntimeStay,
			BlockedRuntimeMaxGraceHours: v.SwitchMin.BlockedRuntimeMaxGraceHours,
		},
	}
}

// GetTenantImagePolicy 返回租户镜像策略。
func (a *API) GetTenantImagePolicy(ctx context.Context, _ gen.GetTenantImagePolicyRequestObject) (gen.GetTenantImagePolicyResponseObject, error) {
	v, err := a.CustomImages.GetImagePolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantImagePolicy200JSONResponse(tenantImagePolicyDTO(v)), nil
}

// SetTenantImagePolicy 设置租户镜像策略。
func (a *API) SetTenantImagePolicy(ctx context.Context, req gen.SetTenantImagePolicyRequestObject) (gen.SetTenantImagePolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.CustomImages.SetImagePolicy(ctx, func(p *domain.ImagePolicy) {
		p.RequireProjectApproval, p.ScanBlockSeverity = b.RequireProjectApproval, string(b.ScanBlockSeverity)
		p.ScanBlockUnfixed, p.AllowScanWaiver = b.ScanBlockUnfixed, b.AllowScanWaiver
		// 镜像开关：省略时保持当前值。
		setIf(&p.BuildBeforeApproval, b.BuildBeforeApproval)
		setEnumIf(&p.SecretScanScope, b.SecretScanScope)
		setEnumIf(&p.VerificationMode, b.VerificationMode)
		setIf(&p.RequireTenantImageVerification, b.RequireTenantImageVerification)
		setEnumIf(&p.BlockedRuntimeAction, b.BlockedRuntimeAction)
		setIf(&p.BlockedRuntimeGraceHours, b.BlockedRuntimeGraceHours)
		setEnumIf(&p.UpgradeWhenImageNotReady, b.UpgradeWhenImageNotReady)
		setEnumIf(&p.RevisionRollout, b.RevisionRollout)
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTenantImagePolicy200JSONResponse(tenantImagePolicyDTO(v)), nil
}

func imageBuildSettingsDTO(s domain.ImageBuildSettings) gen.ImageBuildSettings {
	verificationMin := gen.ImageBuildSettingsVerificationMinMode(s.VerificationMinMode)
	access := gen.ImageBuildSettingsSuperAdminTenantImageAccess(s.SuperAdminTenantImageAccess)
	out := gen.ImageBuildSettings{
		MaxConcurrentPerTenant: s.MaxConcurrentPerTenant, BuildTimeoutMinutes: s.BuildTimeoutMinutes, TotalTimeoutMinutes: s.TotalTimeoutMinutes,
		CpuCores: s.CPUCores, MemoryGib: s.MemoryGiB, DiskGib: s.DiskGiB, MaxAddedGib: s.MaxAddedGiB, LogMib: s.LogMiB,
		LogRetentionDays: s.LogRetentionDays, AllowScanWaiver: s.AllowScanWaiver,
		ScanMinBlockSeverity: gen.ImageBuildSettingsScanMinBlockSeverity(s.ScanMinBlockSeverity), ScanBlockUnfixed: s.ScanBlockUnfixed,
		Platforms: make([]gen.ImageBuildSettingsPlatforms, 0, len(s.Platforms)),
		// 镜像开关（2026-10-24）：响应总是返回。
		VerificationMinMode: &verificationMin, AllowBlockedRuntimeStay: &s.AllowBlockedRuntimeStay,
		BlockedRuntimeMaxGraceHours: &s.BlockedRuntimeMaxGraceHours, SuperAdminTenantImageAccess: &access,
		AuditRegistryTokens: &s.AuditRegistryTokens, NotifyExistingK8sWarnings: &s.NotifyExistingK8sWarnings,
		NodeImageGc: &gen.NodeImageGCSettings{
			MinIdleMinutes: s.NodeImageGC.MinIdleMinutes, MaxIdleHours: s.NodeImageGC.MaxIdleHours,
			MaxCacheGib: s.NodeImageGC.MaxCacheGiB, RootfsUnreferencedHours: s.NodeImageGC.RootfsUnreferencedHours,
		},
	}
	for _, p := range s.Platforms {
		out.Platforms = append(out.Platforms, gen.ImageBuildSettingsPlatforms(p))
	}
	return out
}

// GetImageBuildSettings 返回平台的镜像构建设置。
func (a *API) GetImageBuildSettings(ctx context.Context, _ gen.GetImageBuildSettingsRequestObject) (gen.GetImageBuildSettingsResponseObject, error) {
	s, err := a.Platform.GetImageBuildSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetImageBuildSettings200JSONResponse(imageBuildSettingsDTO(s)), nil
}

// UpdateImageBuildSettings 修改平台的镜像构建设置。
func (a *API) UpdateImageBuildSettings(ctx context.Context, req gen.UpdateImageBuildSettingsRequestObject) (gen.UpdateImageBuildSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	s, err := a.Platform.UpdateImageBuildSettings(ctx, func(in *domain.ImageBuildSettings) {
		in.MaxConcurrentPerTenant, in.BuildTimeoutMinutes, in.TotalTimeoutMinutes = b.MaxConcurrentPerTenant, b.BuildTimeoutMinutes, b.TotalTimeoutMinutes
		in.CPUCores, in.MemoryGiB, in.DiskGiB, in.MaxAddedGiB, in.LogMiB = b.CpuCores, b.MemoryGib, b.DiskGib, b.MaxAddedGib, b.LogMib
		in.LogRetentionDays, in.AllowScanWaiver = b.LogRetentionDays, b.AllowScanWaiver
		in.ScanMinBlockSeverity, in.ScanBlockUnfixed = string(b.ScanMinBlockSeverity), b.ScanBlockUnfixed
		in.Platforms = nil
		for _, p := range b.Platforms {
			in.Platforms = append(in.Platforms, string(p))
		}
		// 镜像开关：省略时保持当前值。
		setEnumIf(&in.VerificationMinMode, b.VerificationMinMode)
		setIf(&in.AllowBlockedRuntimeStay, b.AllowBlockedRuntimeStay)
		setIf(&in.BlockedRuntimeMaxGraceHours, b.BlockedRuntimeMaxGraceHours)
		setEnumIf(&in.SuperAdminTenantImageAccess, b.SuperAdminTenantImageAccess)
		setIf(&in.AuditRegistryTokens, b.AuditRegistryTokens)
		setIf(&in.NotifyExistingK8sWarnings, b.NotifyExistingK8sWarnings)
		if gc := b.NodeImageGc; gc != nil {
			in.NodeImageGC = domain.NodeImageGC{
				MinIdleMinutes: gc.MinIdleMinutes, MaxIdleHours: gc.MaxIdleHours, MaxCacheGiB: gc.MaxCacheGib,
				RootfsUnreferencedHours: gc.RootfsUnreferencedHours,
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateImageBuildSettings200JSONResponse(imageBuildSettingsDTO(s)), nil
}

// setIf 在接口给出字段时覆盖当前值（省略的镜像开关保持当前值）。
func setIf[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// setEnumIf 与 setIf 相同，用于生成的字符串枚举类型。
func setEnumIf[E ~string](dst *string, v *E) {
	if v != nil {
		*dst = string(*v)
	}
}
