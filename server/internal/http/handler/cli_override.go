package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListRuntimeCliOverrides(ctx context.Context, _ gen.ListRuntimeCliOverridesRequestObject) (gen.ListRuntimeCliOverridesResponseObject, error) {
	items, err := a.Catalog.ListRuntimeCLIOverrides(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListRuntimeCliOverrides200JSONResponse{Items: mapSlice(items, runtimeCLIOverrideDTO)}, nil
}

func (a *API) CreateRuntimeCliOverride(ctx context.Context, req gen.CreateRuntimeCliOverrideRequestObject) (gen.CreateRuntimeCliOverrideResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateRuntimeCliOverrideRequest) (service.RuntimeCLIOverrideView, error) {
		return a.Catalog.CreateRuntimeCLIOverride(ctx, service.CreateRuntimeCLIOverrideInput{
			Driver:   string(b.Driver),
			Version:  b.Version,
			Packages: packagesFromDTO(&b.Packages),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntimeCliOverride201JSONResponse(runtimeCLIOverrideDTO(v)), nil
}

func (a *API) BlockRuntimeCliOverride(ctx context.Context, req gen.BlockRuntimeCliOverrideRequestObject) (gen.BlockRuntimeCliOverrideResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.BlockRequest) (service.RuntimeCLIOverrideView, error) {
		return a.Catalog.BlockRuntimeCLIOverride(ctx, req.Override, b.Reason)
	})
	if err != nil {
		return nil, err
	}
	return gen.BlockRuntimeCliOverride200JSONResponse(runtimeCLIOverrideDTO(v)), nil
}

func (a *API) DeleteRuntimeCliOverride(ctx context.Context, req gen.DeleteRuntimeCliOverrideRequestObject) (gen.DeleteRuntimeCliOverrideResponseObject, error) {
	if err := a.Catalog.DeleteRuntimeCLIOverride(ctx, req.Override); err != nil {
		return nil, err
	}
	return gen.DeleteRuntimeCliOverride204Response{}, nil
}

func runtimeCLIOverrideDTO(v service.RuntimeCLIOverrideView) gen.RuntimeCliOverride {
	out := gen.RuntimeCliOverride{
		Id:            v.ID,
		Driver:        v.Driver,
		Key:           v.Key,
		Bin:           v.Bin,
		Version:       v.Version,
		Status:        gen.RuntimeCliOverrideStatus(v.Status),
		BlockedReason: optStr(v.BlockedReason),
		CreatedBy:     optStr(v.CreatedBy),
		CreatedAt:     v.CreatedAt,
		UpdatedAt:     v.UpdatedAt,
	}
	if p := packagesDTO(v.Packages); p != nil {
		out.Packages = *p
	}
	return out
}
