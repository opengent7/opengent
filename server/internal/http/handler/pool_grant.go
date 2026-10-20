package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ListPoolGrants 列出平台资源池分配（M6 R）。
func (a *API) ListPoolGrants(ctx context.Context, req gen.ListPoolGrantsRequestObject) (gen.ListPoolGrantsResponseObject, error) {
	rows, err := a.Platform.ListPoolGrants(ctx, deref(req.Params.TargetId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListPoolGrants200JSONResponse{Items: make([]gen.PoolGrant, 0, len(rows))}
	for i := range rows {
		resp.Items = append(resp.Items, poolGrantDTO(&rows[i]))
	}
	return resp, nil
}

// CreatePoolGrant 把资源池机器分配给租户或套餐。
func (a *API) CreatePoolGrant(ctx context.Context, req gen.CreatePoolGrantRequestObject) (gen.CreatePoolGrantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	g, err := a.Platform.CreatePoolGrant(ctx, service.CreatePoolGrantInput{
		TargetID: req.Body.TargetId, TenantID: deref(req.Body.TenantId), PlanID: deref(req.Body.PlanId),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreatePoolGrant201JSONResponse(poolGrantDTO(g)), nil
}

// DeletePoolGrant 撤销资源池分配。
func (a *API) DeletePoolGrant(ctx context.Context, req gen.DeletePoolGrantRequestObject) (gen.DeletePoolGrantResponseObject, error) {
	if err := a.Platform.DeletePoolGrant(ctx, req.PoolGrant); err != nil {
		return nil, err
	}
	return gen.DeletePoolGrant204Response{}, nil
}

func poolGrantDTO(g *service.PoolGrant) gen.PoolGrant {
	out := gen.PoolGrant{Id: g.ID, TargetId: g.TargetID, TargetName: g.TargetName, CreatedAt: g.CreatedAt.Time}
	if g.TenantID.Valid {
		out.TenantId, out.TenantName = &g.TenantID.String, &g.TenantName
	}
	if g.PlanID.Valid {
		out.PlanId, out.PlanName = &g.PlanID.String, &g.PlanName
	}
	return out
}
