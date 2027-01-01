package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetPlatformOverview(ctx context.Context, req gen.GetPlatformOverviewRequestObject) (gen.GetPlatformOverviewResponseObject, error) {
	p := req.Params
	out, err := a.Platform.Overview(ctx, deref(p.Days), deref(p.Tz), a.now())
	if err != nil {
		return nil, err
	}
	return gen.GetPlatformOverview200JSONResponse{
		Counts: gen.PlatformOverviewCounts{
			TenantsTotal: out.Counts.TenantsTotal, TenantsActive: out.Counts.TenantsActive, TenantsSuspended: out.Counts.TenantsSuspended,
			TenantsDeleting: out.Counts.TenantsDeleting, SignupRequestsPending: out.Counts.SignupRequestsPending,
			ProjectsTotal: out.Counts.ProjectsTotal, ProjectsActive: out.Counts.ProjectsActive,
			UsersTotal: out.Counts.UsersTotal, UsersActive: out.Counts.UsersActive,
		},
		Instances: gen.PlatformOverviewInstances{
			Total: out.Instances.Total, ByState: out.Instances.ByState,
			RunningCpuMillis: out.Instances.RunningCPUMillis, RunningMemoryBytes: out.Instances.RunningMemoryBytes,
		},
		Targets: gen.PlatformOverviewTargets{
			TenantTargetsTotal: out.Targets.TenantTargetsTotal, TenantTargetsReady: out.Targets.TenantTargetsReady,
			TenantNodesTotal: out.Targets.TenantNodesTotal, TenantNodesReady: out.Targets.TenantNodesReady,
			PoolTargetsTotal: out.Targets.PoolTargetsTotal, PoolTargetsReady: out.Targets.PoolTargetsReady,
			PoolNodesTotal: out.Targets.PoolNodesTotal, PoolNodesReady: out.Targets.PoolNodesReady,
		},
		ImageBuilds: gen.PlatformOverviewImageBuilds{Active: out.ImageBuilds.Active, Failed24h: out.ImageBuilds.Failed24h},
		Daily:       dailyUsageSliceDTO(out.Daily),
		TopTenants: mapSlice(out.TopTenants, func(t service.PlatformTenantUsageView) gen.PlatformTenantUsageSummary {
			return gen.PlatformTenantUsageSummary{
				Id: t.ID, Slug: t.Slug, Name: t.Name, Status: gen.PlatformTenantUsageSummaryStatus(t.Status),
				ProjectsCount: t.ProjectsCount, InstancesTotal: t.InstancesTotal, RunningInstances: t.RunningInstances,
				RunningCpuMillis: t.RunningCPUMillis, RunningMemoryBytes: t.RunningMemoryBytes, CreatedAt: t.CreatedAt,
			}
		}),
		SystemStatus: systemStatusDTO(&out.SystemStatus),
	}, nil
}

func (a *API) GetSystemSettings(ctx context.Context, _ gen.GetSystemSettingsRequestObject) (gen.GetSystemSettingsResponseObject, error) {
	st, err := a.Platform.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetSystemSettings200JSONResponse(systemSettingsDTO(st)), nil
}

func (a *API) UpdateSystemSettings(ctx context.Context, req gen.UpdateSystemSettingsRequestObject) (gen.UpdateSystemSettingsResponseObject, error) {
	st, err := requireBody(req.Body, func(b *gen.UpdateSystemSettingsJSONRequestBody) (*service.SystemSettings, error) {
		return a.Platform.UpdateSettings(ctx, service.SystemSettingsUpdate{
			Verification: verificationSettingsFrom(b.Verification), Branding: brandingFrom(b.Branding), DefaultLocale: string(b.DefaultLocale), DefaultTimezone: b.DefaultTimezone,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSystemSettings200JSONResponse(systemSettingsDTO(st)), nil
}

func (a *API) UpdateRuntimeVerificationSettings(ctx context.Context, req gen.UpdateRuntimeVerificationSettingsRequestObject) (gen.UpdateRuntimeVerificationSettingsResponseObject, error) {
	st, err := requireBody(req.Body, func(b *gen.UpdateRuntimeVerificationSettingsJSONRequestBody) (*service.SystemSettings, error) {
		return a.Platform.UpdateRuntimeVerificationSettings(ctx, verificationSettingsFrom(b.Verification))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateRuntimeVerificationSettings200JSONResponse(systemSettingsDTO(st)), nil
}

func (a *API) GetPublicBranding(ctx context.Context, _ gen.GetPublicBrandingRequestObject) (gen.GetPublicBrandingResponseObject, error) {
	b, locale, err := a.Platform.PublicBranding(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetPublicBranding200JSONResponse{Branding: brandingDTO(b), DefaultLocale: gen.PublicBrandingDefaultLocale(locale)}, nil
}

func (a *API) CreatePlatformBrandAsset(ctx context.Context, req gen.CreatePlatformBrandAssetRequestObject) (gen.CreatePlatformBrandAssetResponseObject, error) {
	asset, err := requireBody(req.Body, func(b *gen.BrandAssetUpload) (*service.BrandAsset, error) {
		return a.Platform.CreateBrandAsset(ctx, string(b.ContentType), b.Data)
	})
	if err != nil {
		return nil, err
	}
	return gen.CreatePlatformBrandAsset201JSONResponse(brandAssetDTO(asset)), nil
}

func (a *API) UpdatePlan(ctx context.Context, req gen.UpdatePlanRequestObject) (gen.UpdatePlanResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.PlanUpdate) (service.PlanView, error) {
		in := service.PlanUpdate{Name: b.Name, AllowSaaSSandbox: b.AllowSaasSandbox, SelfService: b.SelfService, AllowRelay: b.AllowRelay}
		if b.DefaultQuotas != nil {
			in.DefaultQuotas = ptr(quotasFromDTO(*b.DefaultQuotas))
		}
		if b.MaxProjects != nil {
			in.MaxProjects = ptr(int32(min(max(*b.MaxProjects, -1), 1<<30))) //nolint:gosec // 防止负数溢出为有效配额，负值交给 service 拒绝
		}
		return a.Platform.UpdatePlan(ctx, req.Plan, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdatePlan200JSONResponse(planDTO(p)), nil
}

func (a *API) ListPlatformProjects(ctx context.Context, req gen.ListPlatformProjectsRequestObject) (gen.ListPlatformProjectsResponseObject, error) {
	p := req.Params
	var status string
	if p.Status != nil {
		if !p.Status.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
		status = string(*p.Status)
	}
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.Platform.ListProjects(ctx, deref(p.TenantId), status, deref(p.Q), size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformProjects200JSONResponse{
		Items: mapSlice(page.Items, func(r service.PlatformProjectView) gen.PlatformProject {
			return gen.PlatformProject{
				Id: r.ID, TenantId: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, Slug: r.Slug, Name: r.Name,
				Status: gen.PlatformProjectStatus(r.Status), MemberCount: int(r.MemberCount), InstanceCount: int(r.InstanceCount),
				CreatedAt: r.CreatedAt,
			}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) ListPlatformUsers(ctx context.Context, req gen.ListPlatformUsersRequestObject) (gen.ListPlatformUsersResponseObject, error) {
	p := req.Params
	var status string
	if p.Status != nil {
		if !p.Status.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
		status = string(*p.Status)
	}
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.Platform.ListUsers(ctx, deref(p.Q), status, p.IsSuperAdmin, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformUsers200JSONResponse{
		Items: mapSlice(page.Items, func(u service.PlatformUser) gen.PlatformUser {
			return gen.PlatformUser{
				Id: u.ID, Email: u.Email, Name: u.Name, Status: gen.PlatformUserStatus(u.Status), IsSuperAdmin: u.IsSuperAdmin,
				Tenants: mapSlice(u.Memberships, func(m service.PlatformUserTenant) gen.PlatformUserTenant {
					return gen.PlatformUserTenant{Id: m.ID, Slug: m.Slug, Role: gen.PlatformUserTenantRole(m.Role)}
				}),
				CreatedAt: u.CreatedAt, LastLoginAt: u.LastLoginAt,
			}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) ListPlatformImageBuilds(ctx context.Context, req gen.ListPlatformImageBuildsRequestObject) (gen.ListPlatformImageBuildsResponseObject, error) {
	p := req.Params
	f := service.PlatformImageBuildFilter{TenantID: deref(p.TenantId), BuilderTargetID: deref(p.BuilderTargetId)}
	if p.Status != nil {
		f.Statuses = strs(*p.Status)
	}
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.Platform.ListImageBuilds(ctx, f, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListPlatformImageBuilds200JSONResponse{
		Items: mapSlice(page.Items, func(r service.PlatformImageBuildView) gen.PlatformImageBuild {
			return gen.PlatformImageBuild{
				Id: r.ID, TenantId: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, ProjectId: optStr(r.ProjectID),
				CustomImageId: r.CustomImageID, CustomImageKey: r.CustomImageKey, CustomImageName: r.CustomImageName, Revision: int(r.Revision),
				RuntimeVersionId: r.RuntimeVersionID, RuntimeVersion: r.RuntimeVersion, Platform: gen.PlatformImageBuildPlatform(r.Platform),
				Trigger: gen.PlatformImageBuildTrigger(r.Trigger), Status: gen.PlatformImageBuildStatus(r.Status), ErrorCode: r.ErrorCode,
				ScanStatus: gen.PlatformImageBuildScanStatus(r.ScanStatus), VerificationStatus: gen.PlatformImageBuildVerificationStatus(r.VerificationStatus),
				BuilderTargetId: optStr(r.BuilderTargetID), BuilderTargetName: optStr(r.BuilderTargetName), BuilderNodeId: optStr(r.BuilderNodeID),
				AddedBytes: r.AddedBytes, BuildSeconds: int(r.BuildSeconds), StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
				CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			}
		}),
		NextPageToken: optStr(page.NextPageToken),
	}, nil
}

func (a *API) EnterTenantView(ctx context.Context, _ gen.EnterTenantViewRequestObject) (gen.EnterTenantViewResponseObject, error) {
	if err := a.Platform.EnterTenantView(ctx); err != nil {
		return nil, err
	}
	return gen.EnterTenantView204Response{}, nil
}

func systemSettingsDTO(st *service.SystemSettings) gen.SystemSettings {
	return gen.SystemSettings{
		Verification: verificationSettingsDTO(st.Verification), Branding: brandingDTO(st.Branding), DefaultLocale: gen.SystemSettingsDefaultLocale(st.DefaultLocale),
		DefaultTimezone: st.DefaultTimezone, PublicUrl: ptr(st.Deployment.PublicURL), EnvDomain: ptr(st.Deployment.EnvDomain), UpdatedAt: st.UpdatedAt,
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
