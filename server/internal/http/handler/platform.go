package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// GetSystemSettings 返回系统设置。
func (a *API) GetSystemSettings(ctx context.Context, _ gen.GetSystemSettingsRequestObject) (gen.GetSystemSettingsResponseObject, error) {
	st, err := a.Platform.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSystemSettings200JSONResponse(systemSettingsDTO(st)), nil
}

// UpdateSystemSettings 修改系统设置。
func (a *API) UpdateSystemSettings(ctx context.Context, req gen.UpdateSystemSettingsRequestObject) (gen.UpdateSystemSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	st, err := a.Platform.UpdateSettings(ctx, service.SystemSettingsUpdate{
		Verification: verificationSettingsFrom(req.Body.Verification), Branding: brandingFrom(req.Body.Branding), DefaultLocale: string(req.Body.DefaultLocale), DefaultTimezone: req.Body.DefaultTimezone,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSystemSettings200JSONResponse(systemSettingsDTO(st)), nil
}

// GetPublicBranding 公开返回平台品牌。
func (a *API) GetPublicBranding(ctx context.Context, _ gen.GetPublicBrandingRequestObject) (gen.GetPublicBrandingResponseObject, error) {
	b, locale, err := a.Platform.PublicBranding(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetPublicBranding200JSONResponse{Branding: brandingDTO(b), DefaultLocale: gen.PublicBrandingDefaultLocale(locale)}, nil
}

// CreatePlatformBrandAsset 上传平台品牌素材。
func (a *API) CreatePlatformBrandAsset(ctx context.Context, req gen.CreatePlatformBrandAssetRequestObject) (gen.CreatePlatformBrandAssetResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	asset, err := a.Platform.CreateBrandAsset(ctx, string(req.Body.ContentType), req.Body.Data)
	if err != nil {
		return nil, err
	}
	return gen.CreatePlatformBrandAsset201JSONResponse(brandAssetDTO(asset)), nil
}

// UpdatePlan 修改套餐。
func (a *API) UpdatePlan(ctx context.Context, req gen.UpdatePlanRequestObject) (gen.UpdatePlanResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.PlanUpdate{Name: req.Body.Name, AllowSaaSSandbox: req.Body.AllowSaasSandbox, SelfService: req.Body.SelfService, AllowRelay: req.Body.AllowRelay}
	if req.Body.DefaultQuotas != nil {
		q := quotasFromDTO(*req.Body.DefaultQuotas)
		in.DefaultQuotas = &q
	}
	if req.Body.MaxProjects != nil {
		n := int32(min(max(*req.Body.MaxProjects, -1), 1<<30)) //nolint:gosec // 防止负数溢出为有效配额，负值交给 service 拒绝
		in.MaxProjects = &n
	}
	p, err := a.Platform.UpdatePlan(ctx, req.Plan, in)
	if err != nil {
		return nil, err
	}
	dto, err := planDTO(p)
	if err != nil {
		return nil, err
	}
	return gen.UpdatePlan200JSONResponse(dto), nil
}

// ListPlatformProjects 跨租户列出项目。
func (a *API) ListPlatformProjects(ctx context.Context, req gen.ListPlatformProjectsRequestObject) (gen.ListPlatformProjectsResponseObject, error) {
	p := req.Params
	page, err := a.Platform.ListProjects(ctx, deref(p.TenantId), deref(p.Q), deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListPlatformProjects200JSONResponse{Items: make([]gen.PlatformProject, 0, len(page.Items))}
	for _, r := range page.Items {
		resp.Items = append(resp.Items, gen.PlatformProject{
			Id: r.ID, TenantId: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, Slug: r.Slug, Name: r.Name,
			Status: gen.PlatformProjectStatus(r.Status), MemberCount: int(r.MemberCount), InstanceCount: int(r.InstanceCount),
			CreatedAt: r.CreatedAt.Time.UTC(),
		})
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// ListPlatformUsers 跨租户列出用户。
func (a *API) ListPlatformUsers(ctx context.Context, req gen.ListPlatformUsersRequestObject) (gen.ListPlatformUsersResponseObject, error) {
	p := req.Params
	page, err := a.Platform.ListUsers(ctx, deref(p.Q), deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListPlatformUsers200JSONResponse{Items: make([]gen.PlatformUser, 0, len(page.Items))}
	for _, u := range page.Items {
		item := gen.PlatformUser{
			Id: u.ID, Email: u.Email, Name: u.Name, Status: gen.PlatformUserStatus(u.Status), IsSuperAdmin: u.IsSuperAdmin,
			Tenants: make([]gen.PlatformUserTenant, 0, len(u.Memberships)), CreatedAt: u.CreatedAt.Time.UTC(),
		}
		for _, m := range u.Memberships {
			item.Tenants = append(item.Tenants, gen.PlatformUserTenant{Id: m.ID, Slug: m.Slug, Role: gen.PlatformUserTenantRole(m.Role)})
		}
		if u.LastLoginAt.Valid {
			at := u.LastLoginAt.Time.UTC()
			item.LastLoginAt = &at
		}
		resp.Items = append(resp.Items, item)
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// ListPlatformImageBuilds 跨租户列出自定义镜像构建（构建队列）。
func (a *API) ListPlatformImageBuilds(ctx context.Context, req gen.ListPlatformImageBuildsRequestObject) (gen.ListPlatformImageBuildsResponseObject, error) {
	p := req.Params
	f := service.PlatformImageBuildFilter{TenantID: deref(p.TenantId), BuilderTargetID: deref(p.BuilderTargetId)}
	if p.Status != nil {
		for _, st := range *p.Status {
			f.Statuses = append(f.Statuses, string(st))
		}
	}
	page, err := a.Platform.ListImageBuilds(ctx, f, deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListPlatformImageBuilds200JSONResponse{Items: make([]gen.PlatformImageBuild, 0, len(page.Items))}
	for _, r := range page.Items {
		resp.Items = append(resp.Items, gen.PlatformImageBuild{
			Id: r.ID, TenantId: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, ProjectId: textPtr(r.ProjectID),
			CustomImageId: r.CustomImageID, CustomImageKey: r.CustomImageKey, CustomImageName: r.CustomImageName, Revision: int(r.Revision),
			RuntimeVersionId: r.RuntimeVersionID, RuntimeVersion: r.RuntimeVersion, Platform: gen.PlatformImageBuildPlatform(r.Platform),
			Trigger: gen.PlatformImageBuildTrigger(r.Trigger), Status: gen.PlatformImageBuildStatus(r.Status), ErrorCode: r.ErrorCode,
			ScanStatus: gen.PlatformImageBuildScanStatus(r.ScanStatus), VerificationStatus: gen.PlatformImageBuildVerificationStatus(r.VerificationStatus),
			BuilderTargetId: textPtr(r.BuilderTargetID), BuilderTargetName: optString(r.BuilderTargetName), BuilderNodeId: textPtr(r.BuilderNodeID),
			AddedBytes: r.AddedBytes, BuildSeconds: int(r.BuildSeconds), StartedAt: timePtr(r.StartedAt), FinishedAt: timePtr(r.FinishedAt),
			CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
		})
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// EnterTenantView 记录超级管理员进入租户视图。
func (a *API) EnterTenantView(ctx context.Context, _ gen.EnterTenantViewRequestObject) (gen.EnterTenantViewResponseObject, error) {
	if err := a.Platform.EnterTenantView(ctx); err != nil {
		return nil, err
	}
	return gen.EnterTenantView204Response{}, nil
}

func systemSettingsDTO(st *service.SystemSettings) gen.SystemSettings {
	publicURL, envDomain := st.Deployment.PublicURL, st.Deployment.EnvDomain
	return gen.SystemSettings{
		Verification: verificationSettingsDTO(st.Verification), Branding: brandingDTO(st.Branding), DefaultLocale: gen.SystemSettingsDefaultLocale(st.DefaultLocale),
		DefaultTimezone: st.DefaultTimezone, PublicUrl: &publicURL, EnvDomain: &envDomain, UpdatedAt: st.UpdatedAt,
	}
}

func verificationSettingsFrom(v *gen.RuntimeVerificationSettings) *service.VerificationSettings {
	if v == nil {
		return nil
	}
	return &service.VerificationSettings{TenantID: v.TenantId, ProjectID: v.ProjectId, OwnerID: v.OwnerId, InstanceClass: deref(v.InstanceClass)}
}

func verificationSettingsDTO(v *service.VerificationSettings) *gen.RuntimeVerificationSettings {
	if v == nil {
		return nil
	}
	return &gen.RuntimeVerificationSettings{TenantId: v.TenantID, ProjectId: v.ProjectID, OwnerId: v.OwnerID, InstanceClass: &v.InstanceClass}
}
