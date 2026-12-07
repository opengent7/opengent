package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func tenantDomainDTO(d service.TenantDomainView) gen.TenantDomain {
	return gen.TenantDomain{
		Id: d.ID, TenantId: d.TenantID, Domain: d.Domain,
		VerificationToken: d.VerificationToken, Status: gen.TenantDomainStatus(d.Status), AutoJoin: d.AutoJoin, RequireSso: d.RequireSSO,
		VerifiedAt: d.VerifiedAt, CreatedBy: d.CreatedBy,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, TxtRecordName: d.TXTRecordName, TxtRecordValue: d.TXTRecordValue,
	}
}

func (a *API) ListTenantDomains(ctx context.Context, req gen.ListTenantDomainsRequestObject) (gen.ListTenantDomainsResponseObject, error) {
	page, err := a.TenantDomains.List(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListTenantDomains200JSONResponse{Items: make([]gen.TenantDomain, 0, len(page.Items))}
	for _, d := range page.Items {
		out.Items = append(out.Items, tenantDomainDTO(d))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return out, nil
}

func (a *API) CreateTenantDomain(ctx context.Context, req gen.CreateTenantDomainRequestObject) (gen.CreateTenantDomainResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	d, err := a.TenantDomains.Create(ctx, req.Body.Domain)
	if err != nil {
		return nil, err
	}
	return gen.CreateTenantDomain201JSONResponse(tenantDomainDTO(d)), nil
}

func (a *API) VerifyTenantDomain(ctx context.Context, req gen.VerifyTenantDomainRequestObject) (gen.VerifyTenantDomainResponseObject, error) {
	d, err := a.TenantDomains.Verify(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTenantDomain200JSONResponse(tenantDomainDTO(d)), nil
}

func (a *API) UpdateTenantDomain(ctx context.Context, req gen.UpdateTenantDomainRequestObject) (gen.UpdateTenantDomainResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	d, err := a.TenantDomains.Update(ctx, req.Id, req.Body.AutoJoin, req.Body.RequireSso)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantDomain200JSONResponse(tenantDomainDTO(d)), nil
}

func (a *API) DeleteTenantDomain(ctx context.Context, req gen.DeleteTenantDomainRequestObject) (gen.DeleteTenantDomainResponseObject, error) {
	if err := a.TenantDomains.Delete(ctx, req.Id); err != nil {
		return nil, err
	}
	return gen.DeleteTenantDomain204Response{}, nil
}

func (a *API) GetSSORoute(ctx context.Context, req gen.GetSSORouteRequestObject) (gen.GetSSORouteResponseObject, error) {
	route, err := a.Auth.SSORoute(ctx, req.Params.Email)
	if err != nil {
		return nil, err
	}
	return gen.GetSSORoute200JSONResponse{TenantSlug: route.TenantSlug, RequireSso: route.RequireSSO}, nil
}
