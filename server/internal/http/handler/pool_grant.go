package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListPoolGrants(ctx context.Context, req gen.ListPoolGrantsRequestObject) (gen.ListPoolGrantsResponseObject, error) {
	rows, err := a.Platform.ListPoolGrants(ctx, deref(req.Params.TargetId))
	if err != nil {
		return nil, err
	}
	return gen.ListPoolGrants200JSONResponse{
		Items: mapSlice(rows, func(g service.PoolGrant) gen.PoolGrant { return poolGrantDTO(&g) }),
	}, nil
}

func (a *API) CreatePoolGrant(ctx context.Context, req gen.CreatePoolGrantRequestObject) (gen.CreatePoolGrantResponseObject, error) {
	g, err := requireBody(req.Body, func(b *gen.CreatePoolGrantRequest) (*service.PoolGrant, error) {
		return a.Platform.CreatePoolGrant(ctx, service.CreatePoolGrantInput{
			TargetID: b.TargetId, TenantID: deref(b.TenantId), PlanID: deref(b.PlanId),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreatePoolGrant201JSONResponse(poolGrantDTO(g)), nil
}

func (a *API) DeletePoolGrant(ctx context.Context, req gen.DeletePoolGrantRequestObject) (gen.DeletePoolGrantResponseObject, error) {
	if err := a.Platform.DeletePoolGrant(ctx, req.PoolGrant); err != nil {
		return nil, err
	}
	return gen.DeletePoolGrant204Response{}, nil
}

func poolGrantDTO(g *service.PoolGrant) gen.PoolGrant {
	out := gen.PoolGrant{Id: g.ID, TargetId: g.TargetID, TargetName: g.TargetName, CreatedAt: g.CreatedAt}
	if g.TenantID != "" {
		out.TenantId, out.TenantName = &g.TenantID, &g.TenantName
	}
	if g.PlanID != "" {
		out.PlanId, out.PlanName = &g.PlanID, &g.PlanName
	}
	return out
}
