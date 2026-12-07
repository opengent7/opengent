package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetTenantQuota(ctx context.Context, _ gen.GetTenantQuotaRequestObject) (gen.GetTenantQuotaResponseObject, error) {
	q, err := a.Quotas.Tenant(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantQuota200JSONResponse(tenantQuotaDTO(q)), nil
}

func (a *API) SetMemberQuotaDefaults(ctx context.Context, req gen.SetMemberQuotaDefaultsRequestObject) (gen.SetMemberQuotaDefaultsResponseObject, error) {
	q, err := requireBody(req.Body, func(b *gen.QuotaLimits) (*service.TenantQuota, error) {
		return a.Quotas.SetMemberDefaults(ctx, limitsFrom(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetMemberQuotaDefaults200JSONResponse(tenantQuotaDTO(q)), nil
}

func (a *API) GetProjectQuota(ctx context.Context, req gen.GetProjectQuotaRequestObject) (gen.GetProjectQuotaResponseObject, error) {
	q, err := a.Quotas.Project(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	return gen.GetProjectQuota200JSONResponse(scopeQuotaDTO(*q)), nil
}

func (a *API) SetProjectQuota(ctx context.Context, req gen.SetProjectQuotaRequestObject) (gen.SetProjectQuotaResponseObject, error) {
	q, err := requireBody(req.Body, func(b *gen.QuotaLimits) (*service.ScopeQuota, error) {
		return a.Quotas.SetProject(ctx, req.Project, limitsFrom(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetProjectQuota200JSONResponse(scopeQuotaDTO(*q)), nil
}

func (a *API) GetMemberQuota(ctx context.Context, req gen.GetMemberQuotaRequestObject) (gen.GetMemberQuotaResponseObject, error) {
	q, err := a.Quotas.Member(ctx, req.User)
	if err != nil {
		return nil, err
	}
	return gen.GetMemberQuota200JSONResponse(memberQuotaDTO(q)), nil
}

func (a *API) SetMemberQuota(ctx context.Context, req gen.SetMemberQuotaRequestObject) (gen.SetMemberQuotaResponseObject, error) {
	q, err := requireBody(req.Body, func(b *gen.QuotaLimits) (*service.MemberQuota, error) {
		return a.Quotas.SetMember(ctx, req.User, limitsFrom(*b))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetMemberQuota200JSONResponse(memberQuotaDTO(q)), nil
}

func limitsFrom(b gen.QuotaLimits) domain.Limits {
	return domain.Limits{
		Instances: b.Instances, RunningInstances: b.RunningInstances, CPUCores: b.CpuCores, MemoryGiB: b.MemoryGib, StorageGiB: b.StorageGib,
		CustomImages: b.CustomImages,
	}
}

func limitsDTO(l domain.Limits) gen.QuotaLimits {
	return gen.QuotaLimits{
		Instances: l.Instances, RunningInstances: l.RunningInstances, CpuCores: l.CPUCores, MemoryGib: l.MemoryGiB, StorageGib: l.StorageGiB,
		CustomImages: l.CustomImages,
	}
}

func usageDTO(u domain.ScopeUsage) gen.QuotaUsage {
	return gen.QuotaUsage{Instances: u.Instances, RunningInstances: u.Running, CpuMillis: u.CPUMillis, MemoryBytes: u.MemoryBytes, DiskBytes: u.DiskBytes}
}

func scopeQuotaDTO(q service.ScopeQuota) gen.ScopeQuota {
	usage := usageDTO(q.Usage)
	usage.CustomImages = &q.CustomImages
	return gen.ScopeQuota{Limits: limitsDTO(q.Limits), Usage: usage}
}

func tenantQuotaDTO(q *service.TenantQuota) gen.TenantQuota {
	img := q.Images
	return gen.TenantQuota{
		Tenant: scopeQuotaDTO(q.Tenant), MemberDefaults: limitsDTO(q.MemberDefaults), AdminMemberDefaults: limitsDTO(q.AdminMemberDefaults),
		Images: gen.TenantImageQuota{
			CustomImages: img.CustomImages, CustomImagesLimit: img.CustomImagesLimit, StorageBytes: img.StorageBytes,
			StorageLimitGib: img.StorageLimitGiB, BuildSeconds: img.BuildSeconds, BuildMinutesLimit: img.BuildMinutesLimit,
			BuildPeriodStart: img.BuildPeriodStart.UTC(),
		},
	}
}

func memberQuotaDTO(q *service.MemberQuota) gen.MemberQuota {
	return gen.MemberQuota{Override: limitsDTO(q.Override), Effective: limitsDTO(q.Effective), Usage: usageDTO(q.Usage)}
}
