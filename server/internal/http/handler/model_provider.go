package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetModelProviderSettings(ctx context.Context, _ gen.GetModelProviderSettingsRequestObject) (gen.GetModelProviderSettingsResponseObject, error) {
	s, err := a.ModelProviders.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetModelProviderSettings200JSONResponse(modelProviderSettingsDTO(s)), nil
}

func (a *API) UpdateModelProviderSettings(ctx context.Context, req gen.UpdateModelProviderSettingsRequestObject) (gen.UpdateModelProviderSettingsResponseObject, error) {
	s, err := requireBody(req.Body, func(b *gen.ModelProviderSettingsUpdate) (service.ModelProviderSettings, error) {
		return a.ModelProviders.UpdateSettings(ctx, b.AutoTest)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelProviderSettings200JSONResponse(modelProviderSettingsDTO(s)), nil
}

func modelProviderSettingsDTO(s service.ModelProviderSettings) gen.ModelProviderSettings {
	return gen.ModelProviderSettings{AutoTest: s.AutoTest, AutoTestIntervalMinutes: int(s.AutoTestInterval / time.Minute)}
}

func modelProviderLastTestDTO(p *service.ModelProvider) *gen.ModelProviderLastTest {
	t := p.LastTest
	if t == nil {
		return nil
	}
	out := &gen.ModelProviderLastTest{Ok: t.OK, LatencyMs: t.LatencyMS, CheckedAt: t.CheckedAt, Automatic: t.Automatic}
	if !out.Ok {
		out.ErrorClass = optStr(t.ErrorClass)
	}
	return out
}

func (a *API) TestModelProvider(ctx context.Context, req gen.TestModelProviderRequestObject) (gen.TestModelProviderResponseObject, error) {
	res, err := a.ModelProviders.Test(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.TestModelProvider200JSONResponse(connectionTestDTO(res)), nil
}

func (a *API) ListModelProviders(ctx context.Context, _ gen.ListModelProvidersRequestObject) (gen.ListModelProvidersResponseObject, error) {
	ps, err := a.ModelProviders.List(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListModelProviders200JSONResponse{Items: mapSlice(ps, modelProviderDTO)}, nil
}

func (a *API) CreateModelProvider(ctx context.Context, req gen.CreateModelProviderRequestObject) (gen.CreateModelProviderResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.CreateModelProviderRequest) (*service.ModelProvider, error) {
		return a.ModelProviders.Create(ctx, service.ModelProviderInput{
			Type: string(b.Type), Name: &b.Name, BaseURL: b.BaseUrl, APIKey: b.ApiKey, SecretID: b.SecretId,
			AllowedProjectIDs: b.AllowedProjectIds, Models: providerModels(b.Models), CredentialMode: (*string)(b.CredentialMode),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelProvider201JSONResponse(modelProviderDTO(p)), nil
}

func (a *API) GetModelProvider(ctx context.Context, req gen.GetModelProviderRequestObject) (gen.GetModelProviderResponseObject, error) {
	p, err := a.ModelProviders.Get(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelProvider200JSONResponse(modelProviderDTO(p)), nil
}

func (a *API) UpdateModelProvider(ctx context.Context, req gen.UpdateModelProviderRequestObject) (gen.UpdateModelProviderResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdateModelProviderRequest) (*service.ModelProvider, error) {
		in := service.ModelProviderInput{
			TypePtr: (*string)(b.Type),
			Name:    b.Name, BaseURL: b.BaseUrl, APIKey: b.ApiKey, SecretID: b.SecretId, AllowedProjectIDs: b.AllowedProjectIds,
			CredentialMode: (*string)(b.CredentialMode),
		}
		if b.Models != nil {
			in.Models = providerModels(*b.Models)
		}
		return a.ModelProviders.Update(ctx, req.Provider, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelProvider200JSONResponse(modelProviderDTO(p)), nil
}

func (a *API) DeleteModelProvider(ctx context.Context, req gen.DeleteModelProviderRequestObject) (gen.DeleteModelProviderResponseObject, error) {
	if err := a.ModelProviders.Delete(ctx, req.Provider); err != nil {
		return nil, err
	}
	return gen.DeleteModelProvider204Response{}, nil
}

func providerModels(in []gen.ProviderModel) []domain.ProviderModel {
	return mapSlice(in, func(m gen.ProviderModel) domain.ProviderModel {
		return domain.ProviderModel{Slug: m.Slug, Name: deref(m.Name)}
	})
}

func modelProviderDTO(p *service.ModelProvider) gen.ModelProvider {
	return gen.ModelProvider{
		Id: p.ID, Type: gen.ModelProviderType(p.Type), Name: p.Name, BaseUrl: p.BaseURL,
		Models: mapSlice(p.Models, func(m domain.ProviderModel) gen.ProviderModel {
			return gen.ProviderModel{Slug: m.Slug, Name: optStr(m.Name)}
		}),
		SecretId: p.SecretID, ApiKeyLast4: p.KeyLast4, AllowedProjectIds: nonNil(p.AllowedProjectIDs),
		CredentialMode: gen.ModelProviderCredentialMode(p.CredentialMode), LastTest: modelProviderLastTestDTO(p),
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}
