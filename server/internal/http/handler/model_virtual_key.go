package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelVirtualKeyService 是模型网关虚拟 Key 接口依赖的用例（P1，plan-model-gateway-plugins.md §5.3、§8）。
type ModelVirtualKeyService interface {
	ListMine(ctx context.Context, pageSize int, pageToken string) (*service.ModelVirtualKeyPage, error)
	ListMineModels(ctx context.Context, projectID string) ([]service.ModelKeyModel, error)
	CreateMine(ctx context.Context, in service.CreateModelVirtualKeyInput) (*service.IssuedModelVirtualKey, error)
	RotateMine(ctx context.Context, keyID string, ttlDays *int) (*service.IssuedModelVirtualKey, error)
	RevokeMine(ctx context.Context, keyID string) (service.ModelVirtualKeyView, error)
	ListTenant(ctx context.Context, f service.ModelVirtualKeyFilter, pageSize int, pageToken string) (*service.ModelVirtualKeyPage, error)
	RevokeTenant(ctx context.Context, keyID string) (service.ModelVirtualKeyView, error)
}

func modelVirtualKeyDTO(v service.ModelVirtualKeyView) gen.ModelVirtualKey {
	out := gen.ModelVirtualKey{
		Id: v.ID, Name: v.Name, ProjectId: v.ProjectID, ProjectName: v.ProjectName, UserId: v.UserID,
		UserEmail: optString(v.UserEmail), UserName: optString(v.UserName), InstanceId: optString(v.InstanceID.String),
		RouteGroupIds: v.RouteGroupIds, ModelPatterns: v.ModelPatterns, Last4: v.Last4,
		Status: gen.ModelVirtualKeyStatus(v.Status), ExpiresAt: v.ExpiresAt.Time, RevokedAt: timePtr(v.RevokedAt),
		RotatedAt: timePtr(v.RotatedAt), LastUsedAt: timePtr(v.LastUsedAt), CreatedAt: v.CreatedAt.Time,
	}
	if out.RouteGroupIds == nil {
		out.RouteGroupIds = []string{}
	}
	if out.ModelPatterns == nil {
		out.ModelPatterns = []string{}
	}
	if v.RevokedReason.Valid {
		r := gen.ModelVirtualKeyRevokedReason(v.RevokedReason.String)
		out.RevokedReason = &r
	}
	return out
}

func modelEndpointsDTO(e *service.ModelGatewayEndpoints) *gen.ModelGatewayEndpoints {
	if e == nil {
		return nil
	}
	return &gen.ModelGatewayEndpoints{Anthropic: e.Anthropic, Chat: e.Chat, Responses: e.Responses}
}

func modelVirtualKeyListDTO(p *service.ModelVirtualKeyPage) gen.ModelVirtualKeyList {
	out := gen.ModelVirtualKeyList{
		Items: make([]gen.ModelVirtualKey, 0, len(p.Items)), NextPageToken: optString(p.NextPageToken),
		Policy: gen.ModelVirtualKeyPolicy{
			Enabled: p.Policy.Enabled, MaxTtlDays: p.Policy.MaxTTLDays, DefaultTtlDays: p.Policy.DefaultTTLDays,
			GatewayAvailable: p.Policy.GatewayAvailable, Endpoints: modelEndpointsDTO(p.Policy.Endpoints),
			MemberLimit: &p.Policy.MemberLimit, Issuers: enumPtr(gen.ModelVirtualKeyPolicyIssuers(p.Policy.Issuers)),
		},
	}
	for _, v := range p.Items {
		out.Items = append(out.Items, modelVirtualKeyDTO(v))
	}
	return out
}

func issuedModelVirtualKeyDTO(k *service.IssuedModelVirtualKey) gen.CreatedModelVirtualKey {
	v := modelVirtualKeyDTO(k.ModelVirtualKeyView)
	out := gen.CreatedModelVirtualKey{
		Id: v.Id, Name: v.Name, ProjectId: v.ProjectId, ProjectName: v.ProjectName, UserId: v.UserId, UserEmail: v.UserEmail,
		UserName: v.UserName, InstanceId: v.InstanceId, RouteGroupIds: v.RouteGroupIds, ModelPatterns: v.ModelPatterns,
		Last4: v.Last4, Status: gen.CreatedModelVirtualKeyStatus(v.Status), ExpiresAt: v.ExpiresAt, RevokedAt: v.RevokedAt,
		RotatedAt: v.RotatedAt, LastUsedAt: v.LastUsedAt, CreatedAt: v.CreatedAt, Token: k.Token,
		Endpoints: modelEndpointsDTO(k.Endpoints),
	}
	if v.RevokedReason != nil {
		r := gen.CreatedModelVirtualKeyRevokedReason(*v.RevokedReason)
		out.RevokedReason = &r
	}
	return out
}

// ListMyModelKeys 返回本人的虚拟 Key。
func (a *API) ListMyModelKeys(ctx context.Context, req gen.ListMyModelKeysRequestObject) (gen.ListMyModelKeysResponseObject, error) {
	p, err := a.ModelVirtualKeys.ListMine(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	return gen.ListMyModelKeys200JSONResponse(modelVirtualKeyListDTO(p)), nil
}

// ListMyModelKeyModels 返回本人在项目中经虚拟 Key 能使用的模型。
func (a *API) ListMyModelKeyModels(ctx context.Context, req gen.ListMyModelKeyModelsRequestObject) (gen.ListMyModelKeyModelsResponseObject, error) {
	models, err := a.ModelVirtualKeys.ListMineModels(ctx, req.Params.ProjectId)
	if err != nil {
		return nil, err
	}
	out := gen.ListMyModelKeyModels200JSONResponse{Items: make([]gen.ModelKeyModel, 0, len(models))}
	for _, m := range models {
		out.Items = append(out.Items, gen.ModelKeyModel{Name: optString(m.Name), Protocol: gen.ModelKeyModelProtocol(m.Protocol), Slug: m.Slug})
	}
	return out, nil
}

// CreateMyModelKey 签发本人的虚拟 Key（令牌只在响应中出现一次）。
func (a *API) CreateMyModelKey(ctx context.Context, req gen.CreateMyModelKeyRequestObject) (gen.CreateMyModelKeyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	k, err := a.ModelVirtualKeys.CreateMine(ctx, service.CreateModelVirtualKeyInput{
		ProjectID: b.ProjectId, Name: deref(b.Name), TTLDays: b.TtlDays, InstanceID: deref(b.InstanceId),
		RouteGroupIDs: deref(b.RouteGroupIds), ModelPatterns: deref(b.ModelPatterns),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateMyModelKey201JSONResponse(issuedModelVirtualKeyDTO(k)), nil
}

// RotateMyModelKey 轮换本人的虚拟 Key。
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

// RevokeMyModelKey 吊销本人的虚拟 Key。
func (a *API) RevokeMyModelKey(ctx context.Context, req gen.RevokeMyModelKeyRequestObject) (gen.RevokeMyModelKeyResponseObject, error) {
	v, err := a.ModelVirtualKeys.RevokeMine(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	return gen.RevokeMyModelKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}

// ListModelVirtualKeys 返回本租户的虚拟 Key（租户管理员）。
func (a *API) ListModelVirtualKeys(ctx context.Context, req gen.ListModelVirtualKeysRequestObject) (gen.ListModelVirtualKeysResponseObject, error) {
	p := req.Params
	page, err := a.ModelVirtualKeys.ListTenant(ctx, service.ModelVirtualKeyFilter{ProjectID: deref(p.ProjectId), UserID: deref(p.UserId)},
		deref(p.PageSize), deref(p.PageToken))
	if err != nil {
		return nil, err
	}
	return gen.ListModelVirtualKeys200JSONResponse(modelVirtualKeyListDTO(page)), nil
}

// RevokeModelVirtualKey 吊销本租户的一个虚拟 Key（租户管理员）。
func (a *API) RevokeModelVirtualKey(ctx context.Context, req gen.RevokeModelVirtualKeyRequestObject) (gen.RevokeModelVirtualKeyResponseObject, error) {
	v, err := a.ModelVirtualKeys.RevokeTenant(ctx, req.Key)
	if err != nil {
		return nil, err
	}
	return gen.RevokeModelVirtualKey200JSONResponse(modelVirtualKeyDTO(v)), nil
}
