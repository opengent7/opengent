package handler

import (
	"context"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelProviderService 是模型供应商接口依赖的用例。
type ModelProviderService interface {
	List(ctx context.Context) ([]*service.ModelProvider, error)
	Get(ctx context.Context, id string) (*service.ModelProvider, error)
	Create(ctx context.Context, in service.ModelProviderInput) (*service.ModelProvider, error)
	Update(ctx context.Context, id string, in service.ModelProviderInput) (*service.ModelProvider, error)
	Delete(ctx context.Context, id string) error
	Test(ctx context.Context, id string) (gateway.ConnectionTestResult, error)
	GetSettings(ctx context.Context) (service.ModelProviderSettings, error)
	UpdateSettings(ctx context.Context, autoTest bool) (service.ModelProviderSettings, error)
}

// GetModelProviderSettings 返回模型供应商设置（第 233 项）。
func (a *API) GetModelProviderSettings(ctx context.Context, _ gen.GetModelProviderSettingsRequestObject) (gen.GetModelProviderSettingsResponseObject, error) {
	s, err := a.ModelProviders.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetModelProviderSettings200JSONResponse(modelProviderSettingsDTO(s)), nil
}

// UpdateModelProviderSettings 修改模型供应商设置。
func (a *API) UpdateModelProviderSettings(ctx context.Context, req gen.UpdateModelProviderSettingsRequestObject) (gen.UpdateModelProviderSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	s, err := a.ModelProviders.UpdateSettings(ctx, req.Body.AutoTest)
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelProviderSettings200JSONResponse(modelProviderSettingsDTO(s)), nil
}

func modelProviderSettingsDTO(s service.ModelProviderSettings) gen.ModelProviderSettings {
	return gen.ModelProviderSettings{AutoTest: s.AutoTest, AutoTestIntervalMinutes: int(s.AutoTestInterval / time.Minute)}
}

// modelProviderLastTestDTO 返回保存的最近一次测试结果（第 233 项）；没有保存时为 nil。
func modelProviderLastTestDTO(p *service.ModelProvider) *gen.ModelProviderLastTest {
	if !p.LastTestedAt.Valid {
		return nil
	}
	out := &gen.ModelProviderLastTest{
		Ok: p.LastTestOk.Bool, LatencyMs: p.LastTestLatencyMs, CheckedAt: p.LastTestedAt.Time.UTC(), Automatic: p.LastTestAutomatic,
	}
	if !out.Ok && p.LastTestErrorClass != "" {
		class := p.LastTestErrorClass
		out.ErrorClass = &class
	}
	return out
}

// TestModelProvider 经 Gateway 测试供应商连通性，只返回结果分类与耗时。
func (a *API) TestModelProvider(ctx context.Context, req gen.TestModelProviderRequestObject) (gen.TestModelProviderResponseObject, error) {
	res, err := a.ModelProviders.Test(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.TestModelProvider200JSONResponse(connectionTestDTO(res)), nil
}

// ListModelProviders 返回模型供应商。
func (a *API) ListModelProviders(ctx context.Context, _ gen.ListModelProvidersRequestObject) (gen.ListModelProvidersResponseObject, error) {
	ps, err := a.ModelProviders.List(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListModelProviders200JSONResponse{Items: make([]gen.ModelProvider, 0, len(ps))}
	for _, p := range ps {
		resp.Items = append(resp.Items, modelProviderDTO(p))
	}
	return resp, nil
}

// CreateModelProvider 新建模型供应商。
func (a *API) CreateModelProvider(ctx context.Context, req gen.CreateModelProviderRequestObject) (gen.CreateModelProviderResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	p, err := a.ModelProviders.Create(ctx, service.ModelProviderInput{
		Type: string(b.Type), Name: &b.Name, BaseURL: b.BaseUrl, APIKey: b.ApiKey, SecretID: b.SecretId,
		AllowedProjectIDs: b.AllowedProjectIds, Models: providerModels(b.Models),
		CredentialMode: (*string)(b.CredentialMode),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelProvider201JSONResponse(modelProviderDTO(p)), nil
}

// GetModelProvider 返回模型供应商。
func (a *API) GetModelProvider(ctx context.Context, req gen.GetModelProviderRequestObject) (gen.GetModelProviderResponseObject, error) {
	p, err := a.ModelProviders.Get(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelProvider200JSONResponse(modelProviderDTO(p)), nil
}

// UpdateModelProvider 修改模型供应商。
func (a *API) UpdateModelProvider(ctx context.Context, req gen.UpdateModelProviderRequestObject) (gen.UpdateModelProviderResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.ModelProviderInput{
		Name: b.Name, BaseURL: b.BaseUrl, APIKey: b.ApiKey, SecretID: b.SecretId, AllowedProjectIDs: b.AllowedProjectIds,
		CredentialMode: (*string)(b.CredentialMode),
	}
	if b.Models != nil {
		in.Models = providerModels(*b.Models)
	}
	p, err := a.ModelProviders.Update(ctx, req.Provider, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelProvider200JSONResponse(modelProviderDTO(p)), nil
}

// DeleteModelProvider 删除模型供应商。
func (a *API) DeleteModelProvider(ctx context.Context, req gen.DeleteModelProviderRequestObject) (gen.DeleteModelProviderResponseObject, error) {
	if err := a.ModelProviders.Delete(ctx, req.Provider); err != nil {
		return nil, err
	}
	return gen.DeleteModelProvider204Response{}, nil
}

func providerModels(in []gen.ProviderModel) []domain.ProviderModel {
	out := make([]domain.ProviderModel, 0, len(in))
	for _, m := range in {
		out = append(out, domain.ProviderModel{Slug: m.Slug, Name: deref(m.Name)})
	}
	return out
}

func modelProviderDTO(p *service.ModelProvider) gen.ModelProvider {
	models := make([]gen.ProviderModel, 0, len(p.Models))
	for _, m := range p.Models {
		gm := gen.ProviderModel{Slug: m.Slug}
		if m.Name != "" {
			name := m.Name
			gm.Name = &name
		}
		models = append(models, gm)
	}
	return gen.ModelProvider{
		Id: p.ID, Type: gen.ModelProviderType(p.Type), Name: p.Name, BaseUrl: p.BaseUrl, Models: models,
		SecretId: p.SecretID.String, ApiKeyLast4: p.KeyLast4, AllowedProjectIds: nonNil(p.AllowedProjectIds),
		CredentialMode: gen.ModelProviderCredentialMode(p.CredentialMode), LastTest: modelProviderLastTestDTO(p),
		CreatedAt: p.CreatedAt.Time.UTC(), UpdatedAt: p.UpdatedAt.Time.UTC(),
	}
}
