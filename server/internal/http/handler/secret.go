package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListSecrets(ctx context.Context, req gen.ListSecretsRequestObject) (gen.ListSecretsResponseObject, error) {
	rows, err := a.Secrets.List(ctx, enumStr(req.Params.Scope), deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListSecrets200JSONResponse{Items: mapSlice(rows, secretDTO)}, nil
}

func (a *API) CreateSecret(ctx context.Context, req gen.CreateSecretRequestObject) (gen.CreateSecretResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.CreateSecretRequest) (service.SecretView, error) {
		return a.Secrets.Create(ctx, service.SecretInput{
			Scope: string(b.Scope), ProjectID: deref(b.ProjectId), Type: string(b.Type), Name: &b.Name, EnvName: b.EnvName,
			FileName: b.FileName, Description: b.Description, Value: &b.Value, AllowedProjectIDs: b.AllowedProjectIds,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSecret201JSONResponse(secretDTO(r)), nil
}

func (a *API) GetSecret(ctx context.Context, req gen.GetSecretRequestObject) (gen.GetSecretResponseObject, error) {
	r, err := a.Secrets.Get(ctx, req.Secret)
	if err != nil {
		return nil, err
	}
	return gen.GetSecret200JSONResponse(secretDTO(r)), nil
}

func (a *API) UpdateSecret(ctx context.Context, req gen.UpdateSecretRequestObject) (gen.UpdateSecretResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.UpdateSecretRequest) (service.SecretView, error) {
		return a.Secrets.Update(ctx, req.Secret, service.SecretInput{
			Name: b.Name, EnvName: b.EnvName, FileName: b.FileName, Description: b.Description, Value: b.Value,
			AllowedProjectIDs: b.AllowedProjectIds,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateSecret200JSONResponse(secretDTO(r)), nil
}

func (a *API) DeleteSecret(ctx context.Context, req gen.DeleteSecretRequestObject) (gen.DeleteSecretResponseObject, error) {
	if err := a.Secrets.Delete(ctx, req.Secret); err != nil {
		return nil, err
	}
	return gen.DeleteSecret204Response{}, nil
}

func (a *API) ListInstanceSecretBindings(ctx context.Context, req gen.ListInstanceSecretBindingsRequestObject) (gen.ListInstanceSecretBindingsResponseObject, error) {
	bs, err := a.Secrets.ListBindings(ctx, req.Instance)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceSecretBindings200JSONResponse(bindingsDTO(bs)), nil
}

func (a *API) SetInstanceSecretBindings(ctx context.Context, req gen.SetInstanceSecretBindingsRequestObject) (gen.SetInstanceSecretBindingsResponseObject, error) {
	bs, err := requireBody(req.Body, func(b *gen.SetInstanceSecretBindingsJSONRequestBody) ([]service.SecretBinding, error) {
		return a.Secrets.SetBindings(ctx, req.Instance, b.SecretIds)
	})
	if err != nil {
		return nil, err
	}
	return gen.SetInstanceSecretBindings200JSONResponse(bindingsDTO(bs)), nil
}

func secretDTO(r service.SecretView) gen.Secret {
	return gen.Secret{
		Id: r.ID, Scope: gen.SecretScope(r.Scope), Name: r.Name, Type: gen.SecretType(r.Type), EnvName: r.EnvName,
		FileName: r.FileName, Description: r.Description, AllowedProjectIds: nonNil(r.AllowedProjectIDs), Last4: r.Last4,
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		ProjectId: optStr(r.ProjectID), OwnerId: optStr(r.OwnerID),
	}
}

func bindingsDTO(bs []service.SecretBinding) gen.InstanceSecretBindingList {
	return gen.InstanceSecretBindingList{
		Items: mapSlice(bs, func(b service.SecretBinding) gen.InstanceSecretBinding {
			return gen.InstanceSecretBinding{
				SecretId: b.Secret.ID, Name: b.Secret.Name, Scope: gen.InstanceSecretBindingScope(b.Secret.Scope),
				Type: gen.InstanceSecretBindingType(b.Secret.Type), Usable: b.Usable,
			}
		}),
	}
}
