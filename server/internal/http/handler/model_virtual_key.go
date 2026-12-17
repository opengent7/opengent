package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func modelVirtualKeyDTO(v service.ModelVirtualKeyView) gen.ModelVirtualKey {
	return gen.ModelVirtualKey{
		Id: v.ID, Name: v.Name, ProjectId: v.ProjectID, ProjectName: v.ProjectName, UserId: v.UserID,
		UserEmail: optStr(v.UserEmail), UserName: optStr(v.UserName), InstanceId: optStr(v.InstanceID),
		RouteGroupIds: nonNil(v.RouteGroupIDs), ModelPatterns: nonNil(v.ModelPatterns), Last4: v.Last4,
		Status: gen.ModelVirtualKeyStatus(v.Status), ExpiresAt: v.ExpiresAt, RevokedAt: v.RevokedAt,
		RotatedAt: v.RotatedAt, LastUsedAt: v.LastUsedAt, CreatedAt: v.CreatedAt,
		RevokedReason:  optEnum[gen.ModelVirtualKeyRevokedReason](v.RevokedReason),
		BudgetUsdDaily: v.BudgetUSDDaily, BudgetUsdMonthly: v.BudgetUSDMonthly,
		BudgetTokensDaily: v.BudgetTokensDaily, MaxConcurrency: v.MaxConcurrency,
		UsageUsdDaily: v.UsageUSDDaily, UsageUsdMonthly: v.UsageUSDMonthly, UsageTokensDaily: v.UsageTokensDaily,
	}
}

func modelEndpointsDTO(e *service.ModelGatewayEndpoints) *gen.ModelGatewayEndpoints {
	if e == nil {
		return nil
	}
	return &gen.ModelGatewayEndpoints{Anthropic: e.Anthropic, Chat: e.Chat, Responses: e.Responses, Gemini: optStr(e.Gemini)}
}

func modelVirtualKeyListDTO(p *service.ModelVirtualKeyPage) gen.ModelVirtualKeyList {
	return gen.ModelVirtualKeyList{
		Items: mapSlice(p.Items, modelVirtualKeyDTO), NextPageToken: optStr(p.NextPageToken),
		Policy: gen.ModelVirtualKeyPolicy{
			Enabled: p.Policy.Enabled, MaxTtlDays: p.Policy.MaxTTLDays, DefaultTtlDays: p.Policy.DefaultTTLDays,
			GatewayAvailable: p.Policy.GatewayAvailable, Endpoints: modelEndpointsDTO(p.Policy.Endpoints),
			MemberLimit: &p.Policy.MemberLimit, Issuers: ptr(gen.ModelVirtualKeyPolicyIssuers(p.Policy.Issuers)),
		},
	}
}

func issuedModelVirtualKeyDTO(k *service.IssuedModelVirtualKey) gen.CreatedModelVirtualKey {
	v := modelVirtualKeyDTO(k.ModelVirtualKeyView)
	return gen.CreatedModelVirtualKey{
		Id: v.Id, Name: v.Name, ProjectId: v.ProjectId, ProjectName: v.ProjectName, UserId: v.UserId, UserEmail: v.UserEmail,
		UserName: v.UserName, InstanceId: v.InstanceId, RouteGroupIds: v.RouteGroupIds, ModelPatterns: v.ModelPatterns,
		Last4: v.Last4, Status: gen.CreatedModelVirtualKeyStatus(v.Status), ExpiresAt: v.ExpiresAt, RevokedAt: v.RevokedAt,
		RotatedAt: v.RotatedAt, LastUsedAt: v.LastUsedAt, CreatedAt: v.CreatedAt, Token: k.Token,
		Endpoints: modelEndpointsDTO(k.Endpoints), RevokedReason: optEnum[gen.CreatedModelVirtualKeyRevokedReason](k.RevokedReason),
		BudgetUsdDaily: v.BudgetUsdDaily, BudgetUsdMonthly: v.BudgetUsdMonthly,
		BudgetTokensDaily: v.BudgetTokensDaily, MaxConcurrency: v.MaxConcurrency,
		UsageUsdDaily: v.UsageUsdDaily, UsageUsdMonthly: v.UsageUsdMonthly, UsageTokensDaily: v.UsageTokensDaily,
	}
}

func (a *API) ListMyModelKeys(ctx context.Context, req gen.ListMyModelKeysRequestObject) (gen.ListMyModelKeysResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	p, err := a.ModelVirtualKeys.ListMine(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListMyModelKeys200JSONResponse(modelVirtualKeyListDTO(p)), nil
}

func (a *API) ListMyModelKeyModels(ctx context.Context, req gen.ListMyModelKeyModelsRequestObject) (gen.ListMyModelKeyModelsResponseObject, error) {
	models, err := a.ModelVirtualKeys.ListMineModels(ctx, req.Params.ProjectId)
	if err != nil {
		return nil, err
	}
	return gen.ListMyModelKeyModels200JSONResponse{
		Items: mapSlice(models, func(m service.ModelKeyModel) gen.ModelKeyModel {
			return gen.ModelKeyModel{
				Name: optStr(m.Name), Protocol: gen.ModelKeyModelProtocol(m.Protocol),
				Slug: m.Slug, RouteGroupId: optStr(m.RouteGroupID),
			}
		}),
	}, nil
}

func (a *API) CreateMyModelKey(ctx context.Context, req gen.CreateMyModelKeyRequestObject) (gen.CreateMyModelKeyResponseObject, error) {
	k, err := requireBody(req.Body, func(b *gen.CreateModelVirtualKeyRequest) (*service.IssuedModelVirtualKey, error) {
		return a.ModelVirtualKeys.CreateMine(ctx, service.CreateModelVirtualKeyInput{
			ProjectID: b.ProjectId, Name: deref(b.Name), TTLDays: b.TtlDays, InstanceID: deref(b.InstanceId),
			RouteGroupIDs: deref(b.RouteGroupIds), ModelPatterns: deref(b.ModelPatterns),
			BudgetUSDDaily: b.BudgetUsdDaily, BudgetUSDMonthly: b.BudgetUsdMonthly,
			BudgetTokensDaily: b.BudgetTokensDaily, MaxConcurrency: b.MaxConcurrency,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateMyModelKey201JSONResponse(issuedModelVirtualKeyDTO(k)), nil
}

func (a *API) RotateMyModelKey(ctx context.Context, req gen.RotateMyModelKeyRequestObject) (gen.RotateMyModelKeyResponseObject, error) {
	var ttl *int
	if req.Body != nil {
		ttl = req.Body.TtlDays
	}
	k, err := a.ModelVirtualKeys.RotateMine(ctx, req.Key, ttl)
	if err != nil {
		return nil, err
	}
	return gen.RotateMyModelKey200JSONResponse(issuedModelVirtualKeyDTO(k)), nil
}

func (a *API) UpdateMyModelKey(ctx context.Context, req gen.UpdateMyModelKeyRequestObject) (gen.UpdateMyModelKeyResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateModelVirtualKeyRequest) (service.ModelVirtualKeyView, error) {
		return a.ModelVirtualKeys.UpdateMine(ctx, req.Key, service.UpdateModelVirtualKeyInput{
			Name: b.Name, InstanceID: b.InstanceId, RouteGroupIDs: b.RouteGroupIds, ModelPatterns: b.ModelPatterns,
			BudgetUSDDaily: b.BudgetUsdDaily, BudgetUSDMonthly: b.BudgetUsdMonthly,
			BudgetTokensDaily: b.BudgetTokensDaily, MaxConcurrency: b.MaxConcurrency,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateMyModelKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}

func (a *API) RevokeMyModelKey(ctx context.Context, req gen.RevokeMyModelKeyRequestObject) (gen.RevokeMyModelKeyResponseObject, error) {
	v, err := a.ModelVirtualKeys.RevokeMine(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	return gen.RevokeMyModelKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}

func (a *API) ListModelVirtualKeys(ctx context.Context, req gen.ListModelVirtualKeysRequestObject) (gen.ListModelVirtualKeysResponseObject, error) {
	p := req.Params
	size, token := pageParams(p.PageSize, p.PageToken)
	page, err := a.ModelVirtualKeys.ListTenant(ctx, service.ModelVirtualKeyFilter{ProjectID: deref(p.ProjectId), UserID: deref(p.UserId)}, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelVirtualKeys200JSONResponse(modelVirtualKeyListDTO(page)), nil
}

func (a *API) UpdateModelVirtualKey(ctx context.Context, req gen.UpdateModelVirtualKeyRequestObject) (gen.UpdateModelVirtualKeyResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateModelVirtualKeyRequest) (service.ModelVirtualKeyView, error) {
		return a.ModelVirtualKeys.UpdateTenant(ctx, req.Key, service.UpdateModelVirtualKeyInput{
			Name: b.Name, InstanceID: b.InstanceId, RouteGroupIDs: b.RouteGroupIds, ModelPatterns: b.ModelPatterns,
			BudgetUSDDaily: b.BudgetUsdDaily, BudgetUSDMonthly: b.BudgetUsdMonthly,
			BudgetTokensDaily: b.BudgetTokensDaily, MaxConcurrency: b.MaxConcurrency,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelVirtualKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}

func (a *API) RevokeModelVirtualKey(ctx context.Context, req gen.RevokeModelVirtualKeyRequestObject) (gen.RevokeModelVirtualKeyResponseObject, error) {
	v, err := a.ModelVirtualKeys.RevokeTenant(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	return gen.RevokeModelVirtualKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}
