package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func serviceAccountDTO(v service.SAView) gen.ServiceAccount {
	scopes := make([]gen.ServiceAccountScopes, 0, len(v.Scopes))
	for _, s := range v.Scopes {
		scopes = append(scopes, gen.ServiceAccountScopes(s))
	}
	projects := v.ProjectIds
	if projects == nil {
		projects = []string{}
	}
	out := gen.ServiceAccount{
		Id: v.ID, Name: v.Name, Description: v.Description, Role: gen.ServiceAccountRole(v.Role), ProjectIds: projects,
		Scopes: scopes, Status: gen.ServiceAccountStatus(v.Status), KeyCount: int(v.KeyCount),
		CreatedAt: v.CreatedAt.Time, UpdatedAt: v.UpdatedAt.Time,
	}
	if v.CreatedBy.Valid {
		out.CreatedBy = &v.CreatedBy.String
	}
	if v.LastUsedAt.Valid {
		at := v.LastUsedAt.Time
		out.LastUsedAt = &at
	}
	return out
}

func stringsOf[T ~string](in []T) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, string(s))
	}
	return out
}

// ListServiceAccounts 返回租户的服务账号。
func (a *API) ListServiceAccounts(ctx context.Context, _ gen.ListServiceAccountsRequestObject) (gen.ListServiceAccountsResponseObject, error) {
	rows, err := a.ServiceAccounts.List(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ServiceAccount, 0, len(rows))
	for _, r := range rows {
		items = append(items, serviceAccountDTO(r))
	}
	return gen.ListServiceAccounts200JSONResponse{Items: items}, nil
}

// CreateServiceAccount 创建服务账号。
func (a *API) CreateServiceAccount(ctx context.Context, req gen.CreateServiceAccountRequestObject) (gen.CreateServiceAccountResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	role, scopes := string(req.Body.Role), stringsOf(req.Body.Scopes)
	v, err := a.ServiceAccounts.Create(ctx, service.SAInput{
		Name: &req.Body.Name, Description: req.Body.Description, Role: &role, ProjectIDs: req.Body.ProjectIds, Scopes: &scopes,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateServiceAccount201JSONResponse(serviceAccountDTO(v)), nil
}

// GetServiceAccount 返回一个服务账号。
func (a *API) GetServiceAccount(ctx context.Context, req gen.GetServiceAccountRequestObject) (gen.GetServiceAccountResponseObject, error) {
	v, err := a.ServiceAccounts.Get(ctx, req.ServiceAccount)
	if err != nil {
		return nil, err
	}
	return gen.GetServiceAccount200JSONResponse(serviceAccountDTO(v)), nil
}

// UpdateServiceAccount 修改服务账号。
func (a *API) UpdateServiceAccount(ctx context.Context, req gen.UpdateServiceAccountRequestObject) (gen.UpdateServiceAccountResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.SAInput{Name: req.Body.Name, Description: req.Body.Description, ProjectIDs: req.Body.ProjectIds}
	if req.Body.Role != nil {
		r := string(*req.Body.Role)
		in.Role = &r
	}
	if req.Body.Scopes != nil {
		s := stringsOf(*req.Body.Scopes)
		in.Scopes = &s
	}
	if req.Body.Status != nil {
		s := string(*req.Body.Status)
		in.Status = &s
	}
	v, err := a.ServiceAccounts.Update(ctx, req.ServiceAccount, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateServiceAccount200JSONResponse(serviceAccountDTO(v)), nil
}

// ListServiceAccountKeys 返回服务账号有效的 API Key。
func (a *API) ListServiceAccountKeys(ctx context.Context, req gen.ListServiceAccountKeysRequestObject) (gen.ListServiceAccountKeysResponseObject, error) {
	keys, err := a.ServiceAccounts.ListKeys(ctx, req.ServiceAccount)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ApiToken, 0, len(keys))
	for _, k := range keys {
		items = append(items, apiTokenDTO(k))
	}
	return gen.ListServiceAccountKeys200JSONResponse{Items: items}, nil
}

// CreateServiceAccountKey 生成或轮换 API Key（Key 只在响应中出现一次）。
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

// RevokeServiceAccountKey 吊销 API Key。
func (a *API) RevokeServiceAccountKey(ctx context.Context, req gen.RevokeServiceAccountKeyRequestObject) (gen.RevokeServiceAccountKeyResponseObject, error) {
	if err := a.ServiceAccounts.RevokeKey(ctx, req.ServiceAccount, req.Key); err != nil {
		return nil, err
	}
	return gen.RevokeServiceAccountKey204Response{}, nil
}
