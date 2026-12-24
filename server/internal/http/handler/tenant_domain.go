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
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.TenantDomains.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListTenantDomains200JSONResponse{Items: mapSlice(page.Items, tenantDomainDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateTenantDomain(ctx context.Context, req gen.CreateTenantDomainRequestObject) (gen.CreateTenantDomainResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.CreateTenantDomainJSONRequestBody) (service.TenantDomainView, error) {
		return a.TenantDomains.Create(ctx, b.Domain)
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateTenantDomain201JSONResponse(tenantDomainDTO(d)), nil
}

func (a *API) VerifyTenantDomain(ctx context.Context, req gen.VerifyTenantDomainRequestObject) (gen.VerifyTenantDomainResponseObject, error) {
	d, err := a.TenantDomains.Verify(requestContext(ctx), req.Id)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTenantDomain200JSONResponse(tenantDomainDTO(d)), nil
}

func (a *API) UpdateTenantDomain(ctx context.Context, req gen.UpdateTenantDomainRequestObject) (gen.UpdateTenantDomainResponseObject, error) {
	d, err := requireBody(req.Body, func(b *gen.UpdateTenantDomainJSONRequestBody) (service.TenantDomainView, error) {
		return a.TenantDomains.Update(ctx, req.Id, b.AutoJoin, b.RequireSso)
	})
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
