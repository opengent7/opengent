package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func serviceAccountDTO(v service.SAView) gen.ServiceAccount {
	return gen.ServiceAccount{
		Id: v.ID, Name: v.Name, Description: v.Description, Role: gen.ServiceAccountRole(v.Role),
		ProjectIds: nonNil(v.ProjectIDs), Scopes: typed[gen.ServiceAccountScopes](v.Scopes),
		Status: gen.ServiceAccountStatus(v.Status), KeyCount: int(v.KeyCount),
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, CreatedBy: optStr(v.CreatedBy), LastUsedAt: v.LastUsedAt,
	}
}

func (a *API) ListServiceAccounts(ctx context.Context, _ gen.ListServiceAccountsRequestObject) (gen.ListServiceAccountsResponseObject, error) {
	rows, err := a.ServiceAccounts.List(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListServiceAccounts200JSONResponse{Items: mapSlice(rows, serviceAccountDTO)}, nil
}

func (a *API) CreateServiceAccount(ctx context.Context, req gen.CreateServiceAccountRequestObject) (gen.CreateServiceAccountResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateServiceAccountRequest) (service.SAView, error) {
		return a.ServiceAccounts.Create(ctx, service.SAInput{
			Name: &b.Name, Description: b.Description, Role: ptr(string(b.Role)),
			ProjectIDs: b.ProjectIds, Scopes: ptr(strs(b.Scopes)),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateServiceAccount201JSONResponse(serviceAccountDTO(v)), nil
}

func (a *API) GetServiceAccount(ctx context.Context, req gen.GetServiceAccountRequestObject) (gen.GetServiceAccountResponseObject, error) {
	v, err := a.ServiceAccounts.Get(ctx, req.ServiceAccount)
	if err != nil {
		return nil, err
	}
	return gen.GetServiceAccount200JSONResponse(serviceAccountDTO(v)), nil
}

func (a *API) UpdateServiceAccount(ctx context.Context, req gen.UpdateServiceAccountRequestObject) (gen.UpdateServiceAccountResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateServiceAccountRequest) (service.SAView, error) {
		return a.ServiceAccounts.Update(ctx, req.ServiceAccount, service.SAInput{
			Name: b.Name, Description: b.Description, ProjectIDs: b.ProjectIds,
			Role: strPtr(b.Role), Scopes: strsPtr(b.Scopes), Status: strPtr(b.Status),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateServiceAccount200JSONResponse(serviceAccountDTO(v)), nil
}

func (a *API) ListServiceAccountKeys(ctx context.Context, req gen.ListServiceAccountKeysRequestObject) (gen.ListServiceAccountKeysResponseObject, error) {
	keys, err := a.ServiceAccounts.ListKeys(ctx, req.ServiceAccount)
	if err != nil {
		return nil, err
	}
	return gen.ListServiceAccountKeys200JSONResponse{Items: mapSlice(keys, apiTokenDTO)}, nil
}

func (a *API) CreateServiceAccountKey(ctx context.Context, req gen.CreateServiceAccountKeyRequestObject) (gen.CreateServiceAccountKeyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	rec, token, err := a.ServiceAccounts.CreateKey(ctx, req.ServiceAccount, service.SAKeyInput{
		Name: req.Body.Name, ExpiresInDays: req.Body.ExpiresInDays, RotateFrom: deref(req.Body.RotateFrom),
		OverlapHours: req.Body.OverlapHours,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateServiceAccountKey201JSONResponse(createdAPIToken(rec, token)), nil
}

func (a *API) RevokeServiceAccountKey(ctx context.Context, req gen.RevokeServiceAccountKeyRequestObject) (gen.RevokeServiceAccountKeyResponseObject, error) {
	if err := a.ServiceAccounts.RevokeKey(ctx, req.ServiceAccount, req.Key); err != nil {
		return nil, err
	}
	return gen.RevokeServiceAccountKey204Response{}, nil
}
