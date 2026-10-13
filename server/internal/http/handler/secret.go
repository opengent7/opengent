package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SecretService 是密钥与实例绑定接口依赖的用例（G4）。
type SecretService interface {
	List(ctx context.Context, scope, projectID string) ([]sqlc.Secret, error)
	Get(ctx context.Context, id string) (sqlc.Secret, error)
	Create(ctx context.Context, in service.SecretInput) (sqlc.Secret, error)
	Update(ctx context.Context, id string, in service.SecretInput) (sqlc.Secret, error)
	Delete(ctx context.Context, id string) error
	ListBindings(ctx context.Context, instanceID string) ([]service.SecretBinding, error)
	SetBindings(ctx context.Context, instanceID string, secretIDs []string) ([]service.SecretBinding, error)
}

// ListSecrets 返回调用者可见的密钥元数据。
func (a *API) ListSecrets(ctx context.Context, req gen.ListSecretsRequestObject) (gen.ListSecretsResponseObject, error) {
	var scope string
	if req.Params.Scope != nil {
		scope = string(*req.Params.Scope)
	}
	rows, err := a.Secrets.List(ctx, scope, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	resp := gen.ListSecrets200JSONResponse{Items: make([]gen.Secret, 0, len(rows))}
	for _, r := range rows {
		resp.Items = append(resp.Items, secretDTO(r))
	}
	return resp, nil
}

// CreateSecret 新建密钥。
func (a *API) CreateSecret(ctx context.Context, req gen.CreateSecretRequestObject) (gen.CreateSecretResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	r, err := a.Secrets.Create(ctx, service.SecretInput{
		Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Type: string(b.Type), Name: &b.Name, EnvName: b.EnvName,
		FileName: b.FileName, Description: b.Description, Value: &b.Value, AllowedProjectIDs: b.AllowedProjectIds,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSecret201JSONResponse(secretDTO(r)), nil
}

// GetSecret 返回密钥元数据。
func (a *API) GetSecret(ctx context.Context, req gen.GetSecretRequestObject) (gen.GetSecretResponseObject, error) {
	r, err := a.Secrets.Get(ctx, req.Secret)
	if err != nil {
		return nil, err
	}
	return gen.GetSecret200JSONResponse(secretDTO(r)), nil
}

// UpdateSecret 修改或轮换密钥。
func (a *API) UpdateSecret(ctx context.Context, req gen.UpdateSecretRequestObject) (gen.UpdateSecretResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	r, err := a.Secrets.Update(ctx, req.Secret, service.SecretInput{
		Name: b.Name, EnvName: b.EnvName, FileName: b.FileName, Description: b.Description, Value: b.Value,
		AllowedProjectIDs: b.AllowedProjectIds,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSecret200JSONResponse(secretDTO(r)), nil
}

// DeleteSecret 撤销密钥。
func (a *API) DeleteSecret(ctx context.Context, req gen.DeleteSecretRequestObject) (gen.DeleteSecretResponseObject, error) {
	if err := a.Secrets.Delete(ctx, req.Secret); err != nil {
		return nil, err
	}
	return gen.DeleteSecret204Response{}, nil
}

// ListInstanceSecretBindings 返回实例绑定的密钥。
func (a *API) ListInstanceSecretBindings(ctx context.Context, req gen.ListInstanceSecretBindingsRequestObject) (gen.ListInstanceSecretBindingsResponseObject, error) {
	bs, err := a.Secrets.ListBindings(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceSecretBindings200JSONResponse(bindingsDTO(bs)), nil
}

// SetInstanceSecretBindings 整体替换实例绑定的密钥。
func (a *API) SetInstanceSecretBindings(ctx context.Context, req gen.SetInstanceSecretBindingsRequestObject) (gen.SetInstanceSecretBindingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	bs, err := a.Secrets.SetBindings(ctx, req.Instance, req.Body.SecretIds)
	if err != nil {
		return nil, err
	}
	return gen.SetInstanceSecretBindings200JSONResponse(bindingsDTO(bs)), nil
}

func secretDTO(r sqlc.Secret) gen.Secret {
	out := gen.Secret{
		Id: r.ID, Scope: gen.SecretScope(r.Scope), Name: r.Name, Type: gen.SecretType(r.Type), EnvName: r.EnvName,
		FileName: r.FileName, Description: r.Description, AllowedProjectIds: nonNil(r.AllowedProjectIds), Last4: r.Last4,
		CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
	if r.ProjectID != "" {
		out.ProjectId = &r.ProjectID
	}
	if r.OwnerID != "" {
		out.OwnerId = &r.OwnerID
	}
	return out
}

func bindingsDTO(bs []service.SecretBinding) gen.InstanceSecretBindingList {
	out := gen.InstanceSecretBindingList{Items: make([]gen.InstanceSecretBinding, 0, len(bs))}
	for _, b := range bs {
		out.Items = append(out.Items, gen.InstanceSecretBinding{
			SecretId: b.Secret.ID, Name: b.Secret.Name, Scope: gen.InstanceSecretBindingScope(b.Secret.Scope),
			Type: gen.InstanceSecretBindingType(b.Secret.Type), Usable: b.Usable,
		})
	}
	return out
}

// nonNil 让空列表序列化为 [] 而不是 null。
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
