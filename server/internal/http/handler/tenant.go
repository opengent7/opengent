package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// GetTenant 返回租户详情。租户由租户中间件按路径参数解析，handler 不再读取 req.Tenant。
func (a *API) GetTenant(ctx context.Context, _ gen.GetTenantRequestObject) (gen.GetTenantResponseObject, error) {
	t, err := a.Tenants.Get(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenant200JSONResponse(tenantDTO(t)), nil
}

// UpdateTenant 修改租户。
func (a *API) UpdateTenant(ctx context.Context, req gen.UpdateTenantRequestObject) (gen.UpdateTenantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.TenantUpdate{Name: req.Body.Name, DefaultTimezone: req.Body.DefaultTimezone}
	if req.Body.DefaultLocale != nil {
		l := string(*req.Body.DefaultLocale)
		in.DefaultLocale = &l
	}
	t, err := a.Tenants.Update(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenant200JSONResponse(tenantDTO(t)), nil
}

func tenantDTO(t sqlc.Tenant) gen.Tenant {
	return gen.Tenant{
		Id: t.ID, Slug: t.Slug, Name: t.Name, Status: gen.TenantStatus(t.Status), PlanId: t.PlanID,
		DefaultLocale: gen.TenantDefaultLocale(t.DefaultLocale), DefaultTimezone: t.DefaultTimezone,
		CreatedAt: t.CreatedAt.Time,
	}
}
