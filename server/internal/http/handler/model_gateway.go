package handler

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ModelGatewayService 是模型网关供应商配置、外部连接、账户与模型目录接口依赖的用例（M6 L 阶段 1）。
type ModelGatewayService interface {
	ListPresets(ctx context.Context) ([]domain.GatewayPreset, error)
	ListProviders(ctx context.Context, pageSize int, pageToken string) (*service.Page[*service.GatewayProvider], error)
	GetProvider(ctx context.Context, id string) (*service.GatewayProvider, error)
	CreateProvider(ctx context.Context, in service.GatewayProviderInput) (*service.GatewayProvider, error)
	UpdateProvider(ctx context.Context, id string, in service.GatewayProviderInput) (*service.GatewayProvider, error)
	DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*service.ProviderDeletion, error)
	TestProvider(ctx context.Context, id string) (gateway.ConnectionTestResult, error)
	ListUpstreamModels(ctx context.Context, id string) (gateway.ModelDiscoveryResult, error)
	DetectProtocols(ctx context.Context, req gateway.ProtocolDetectRequest) (gateway.ProtocolDetectResult, error)
	FetchUpstreamModels(ctx context.Context, req gateway.FetchModelsRequest) (gateway.ModelDiscoveryResult, error)
	SyncModels(ctx context.Context, id string) (*service.ModelSyncView, error)
	GetModelSync(ctx context.Context, id string) (*service.ModelSyncView, error)
	ProviderCapabilities(ctx context.Context, id string) (*service.ProviderCapabilities, error)
	ExternalQuota(ctx context.Context, id string) (gateway.ManagementResult, error)
	ExternalUsage(ctx context.Context, id string, from, to *time.Time, f service.ExternalUsageFilter) (gateway.ManagementResult, error)
	ExternalPricing(ctx context.Context, id string) (gateway.ManagementResult, error)
	ExternalRoutes(ctx context.Context, id string) (gateway.ManagementResult, error)
	ExternalAccounts(ctx context.Context, id string) (gateway.ManagementResult, error)
	Reconciliation(ctx context.Context, id string, from, to *time.Time) (*service.ProviderReconciliation, error)
	// 外部后端上报的实际费用（第 202 项）。
	SyncBackendCosts(ctx context.Context, id string, from, to *time.Time) (*service.BackendCostSync, error)
	ListBackendCosts(ctx context.Context, from, to *time.Time, providerID string, pageSize int, pageToken string) (*service.BackendCostList, error)
	RotateInferenceKey(ctx context.Context, id string) (service.GatewayOperationView, error)
	GetOperation(ctx context.Context, id string) (service.GatewayOperationView, error)
	ListProviderOperations(ctx context.Context, providerID string, pageSize int, pageToken string) (*service.Page[service.GatewayOperationView], error)
	CheckManagement(ctx context.Context, id string) (*service.GatewayProvider, error)
	ListAccounts(ctx context.Context, providerID string, pageSize int, pageToken string) (*service.Page[*service.GatewayAccount], error)
	GetAccount(ctx context.Context, providerID, id string) (*service.GatewayAccount, error)
	CreateAccount(ctx context.Context, providerID string, in service.GatewayAccountInput) (*service.GatewayAccount, error)
	UpdateAccount(ctx context.Context, providerID, id string, in service.GatewayAccountInput) (*service.GatewayAccount, error)
	DeleteAccount(ctx context.Context, providerID, id string) error
	ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*service.Page[service.CatalogEntryView], error)
	GetCatalogEntry(ctx context.Context, providerID, id string) (service.CatalogEntryView, error)
	CreateCatalogEntry(ctx context.Context, providerID string, in service.CatalogEntryInput) (service.CatalogEntryView, error)
	UpdateCatalogEntry(ctx context.Context, providerID, id string, in service.CatalogEntryInput) (service.CatalogEntryView, error)
	DeleteCatalogEntry(ctx context.Context, providerID, id string) error
}

func strs[T ~string](in []T) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, string(v))
	}
	return out
}

func typed[T ~string](in []string) []T {
	out := make([]T, 0, len(in))
	for _, v := range in {
		out = append(out, T(v))
	}
	return out
}

func pageToken(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	return p
}

// ListModelGatewayPresets 返回内置的自有模型供应商与中转站预设模板列表（D-125）。
func (a *API) ListModelGatewayPresets(ctx context.Context, _ gen.ListModelGatewayPresetsRequestObject) (gen.ListModelGatewayPresetsResponseObject, error) {
	presets, err := a.ModelGateway.ListPresets(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]gen.ModelGatewayPreset, 0, len(presets))
	for _, p := range presets {
		item := gen.ModelGatewayPreset{
			Id:               p.ID,
			Name:             p.Name,
			ShortName:        optStr(p.ShortName),
			Category:         gen.ModelGatewayPresetCategory(p.Category),
			UpstreamProvider: gen.ModelGatewayPresetUpstreamProvider(p.UpstreamProvider),
			BaseApi:          gen.ModelGatewayPresetBaseApi(p.BaseAPI),
			ChatBaseUrl:      optStr(p.ChatBaseURL),
			ResponsesBaseUrl: optStr(p.ResponsesBaseURL),
			AnthropicBaseUrl: optStr(p.AnthropicBaseURL),
			ModelsUrl:        optStr(p.ModelsURL),
			FetchModels:      p.FetchModels,
			Note:             optStr(p.Note),
			WebsiteUrl:       optStr(p.WebsiteURL),
			KeysUrl:          optStr(p.KeysURL),
		}
		if p.AuthHeader != "" {
			ah := gen.ModelGatewayPresetAuthHeader(p.AuthHeader)
			item.AuthHeader = &ah
		}
		if p.RegionLabel != "" {
			rl := gen.ModelGatewayPresetRegionLabel(p.RegionLabel)
			item.RegionLabel = &rl
		}
		if len(p.RecommendedModels) > 0 {
			ms := append([]string(nil), p.RecommendedModels...)
			item.RecommendedModels = &ms
		}
		if len(p.Regions) > 0 {
			regs := make([]gen.ModelGatewayPresetRegion, 0, len(p.Regions))
			for _, r := range p.Regions {
				reg := gen.ModelGatewayPresetRegion{
					Id:               r.ID,
					Name:             r.Name,
					ChatBaseUrl:      optStr(r.ChatBaseURL),
					ResponsesBaseUrl: optStr(r.ResponsesBaseURL),
					AnthropicBaseUrl: optStr(r.AnthropicBaseURL),
					ModelsUrl:        optStr(r.ModelsURL),
					FetchModels:      r.FetchModels,
					WebsiteUrl:       optStr(r.WebsiteURL),
					KeysUrl:          optStr(r.KeysURL),
				}
				if r.AuthHeader != "" {
					ah := gen.ModelGatewayPresetRegionAuthHeader(r.AuthHeader)
					reg.AuthHeader = &ah
				}
				if len(r.RecommendedModels) > 0 {
					ms := append([]string(nil), r.RecommendedModels...)
					reg.RecommendedModels = &ms
				}
				regs = append(regs, reg)
			}
			item.Regions = &regs
		}
		items = append(items, item)
	}
	return gen.ListModelGatewayPresets200JSONResponse{Items: items}, nil
}

// ListModelGatewayProviders 返回供应商配置与外部连接。
func (a *API) ListModelGatewayProviders(ctx context.Context, req gen.ListModelGatewayProvidersRequestObject) (gen.ListModelGatewayProvidersResponseObject, error) {
	page, err := a.ModelGateway.ListProviders(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelGatewayProviders200JSONResponse{Items: make([]gen.ModelGatewayProvider, 0, len(page.Items)), NextPageToken: pageToken(&page.NextPageToken)}
	for _, p := range page.Items {
		out.Items = append(out.Items, gatewayProviderDTO(p))
	}
	return out, nil
}

// CreateModelGatewayProvider 新建供应商配置或外部连接。
func (a *API) CreateModelGatewayProvider(ctx context.Context, req gen.CreateModelGatewayProviderRequestObject) (gen.CreateModelGatewayProviderResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	var accounts []service.GatewayAccountInput
	if b.Accounts != nil {
		accounts = make([]service.GatewayAccountInput, 0, len(*b.Accounts))
		for _, ac := range *b.Accounts {
			label, key := ac.AccountLabel, ac.ApiKey
			accounts = append(accounts, service.GatewayAccountInput{
				AuthKind: string(ac.AuthKind), AccountLabel: &label, APIKey: &key,
				Status: strPtr(ac.Status), Limits: accountLimitsIn(ac.Limits),
			})
		}
	}
	var models []service.CatalogEntryInput
	if b.Models != nil {
		models = make([]service.CatalogEntryInput, 0, len(*b.Models))
		for _, m := range *b.Models {
			slug := m.ModelSlug
			protos := strs(m.Protocols)
			models = append(models, service.CatalogEntryInput{
				BackendModel: m.BackendModel, BackendRouteRef: deref(m.BackendRouteRef),
				ModelSlug: &slug, DisplayName: m.DisplayName, Protocols: &protos,
				ContextTokens: m.ContextTokens, Enabled: m.Enabled, Price: modelPriceIn(m.Price),
			})
		}
	}
	p, err := a.ModelGateway.CreateProvider(ctx, service.GatewayProviderInput{
		PluginKey: string(b.PluginKey), Conversion: strPtr(b.Conversion), UpstreamProvider: deref(strPtr(b.UpstreamProvider)), Name: &b.Name,
		UpstreamBaseURL: b.UpstreamBaseUrl, BaseAPI: strPtr(b.BaseApi), ChatBaseURL: b.ChatBaseUrl,
		ResponsesBaseURL: b.ResponsesBaseUrl, AnthropicBaseURL: b.AnthropicBaseUrl, ModelsURL: b.ModelsUrl,
		AuthHeader: strPtr(b.AuthHeader), FetchModels: b.FetchModels, Accounts: accounts, Models: models,
		BackendVersion: b.BackendVersion, InferenceBaseURL: b.InferenceBaseUrl,
		InferenceAPIKey: b.InferenceApiKey, ManagementBaseURL: b.ManagementBaseUrl, ManagementAPIKey: b.ManagementApiKey,
		ExternalScopeRef: b.ExternalScopeRef, Status: strPtr(b.Status), AllowedProjectIDs: b.AllowedProjectIds,
		ModelSync: strPtr(b.ModelSync), AutoDisableMissing: b.AutoDisableMissing,
		DisableOnEmptyList: b.DisableOnEmptyList, NotifyEmail: b.NotifyEmail, EffortRounding: strPtr(b.EffortRounding),
		ManagementScope: strPtr(b.ManagementScope), DedicatedAttestation: b.DedicatedAttestation,
		ReconcileQuotaPerUnit: b.ReconcileQuotaPerUnit, ReconcileScope: strPtr(b.ReconcileScope), RotationDeleteOriginalKey: b.RotationDeleteOriginalKey,
		SingleUpstreamAccount: b.SingleUpstreamAccount,
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayProvider201JSONResponse(gatewayProviderDTO(p)), nil
}

// GetModelGatewayProvider 返回供应商配置或外部连接。
func (a *API) GetModelGatewayProvider(ctx context.Context, req gen.GetModelGatewayProviderRequestObject) (gen.GetModelGatewayProviderResponseObject, error) {
	p, err := a.ModelGateway.GetProvider(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProvider200JSONResponse(gatewayProviderDTO(p)), nil
}

// UpdateModelGatewayProvider 修改供应商配置或外部连接。
func (a *API) UpdateModelGatewayProvider(ctx context.Context, req gen.UpdateModelGatewayProviderRequestObject) (gen.UpdateModelGatewayProviderResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	p, err := a.ModelGateway.UpdateProvider(ctx, req.Provider, service.GatewayProviderInput{
		Name: b.Name, Conversion: strPtr(b.Conversion), UpstreamBaseURL: b.UpstreamBaseUrl,
		BaseAPI: strPtr(b.BaseApi), ChatBaseURL: b.ChatBaseUrl, ResponsesBaseURL: b.ResponsesBaseUrl,
		AnthropicBaseURL: b.AnthropicBaseUrl, ModelsURL: b.ModelsUrl, AuthHeader: strPtr(b.AuthHeader), FetchModels: b.FetchModels,
		BackendVersion: b.BackendVersion, InferenceBaseURL: b.InferenceBaseUrl,
		InferenceAPIKey: b.InferenceApiKey, ManagementBaseURL: b.ManagementBaseUrl, ManagementAPIKey: b.ManagementApiKey,
		ExternalScopeRef: b.ExternalScopeRef, Status: strPtr(b.Status), AllowedProjectIDs: b.AllowedProjectIds,
		ModelSync: strPtr(b.ModelSync), AutoDisableMissing: b.AutoDisableMissing,
		DisableOnEmptyList: b.DisableOnEmptyList, NotifyEmail: b.NotifyEmail, EffortRounding: strPtr(b.EffortRounding),
		ManagementScope: strPtr(b.ManagementScope), DedicatedAttestation: b.DedicatedAttestation,
		ReconcileQuotaPerUnit: b.ReconcileQuotaPerUnit, ReconcileScope: strPtr(b.ReconcileScope), RotationDeleteOriginalKey: b.RotationDeleteOriginalKey,
		SingleUpstreamAccount: b.SingleUpstreamAccount,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayProvider200JSONResponse(gatewayProviderDTO(p)), nil
}

// DeleteModelGatewayProvider 删除供应商配置或外部连接。
func (a *API) DeleteModelGatewayProvider(ctx context.Context, req gen.DeleteModelGatewayProviderRequestObject) (gen.DeleteModelGatewayProviderResponseObject, error) {
	del, err := a.ModelGateway.DeleteProvider(ctx, req.Provider, deref(req.Params.DeleteManagedKeys))
	if err != nil {
		return nil, err
	}
	if del == nil {
		return gen.DeleteModelGatewayProvider204Response{}, nil
	}
	out := gen.DeleteModelGatewayProvider200JSONResponse{}
	out.ManagedKeys.Deleted, out.ManagedKeys.Failed, out.ManagedKeys.ErrorCode = del.ManagedKeys.Deleted, del.ManagedKeys.Failed, optStr(del.ManagedKeys.Code)
	return out, nil
}

// TestModelGatewayProvider 经 Gateway 测试连接，只返回结果分类与耗时。
func (a *API) TestModelGatewayProvider(ctx context.Context, req gen.TestModelGatewayProviderRequestObject) (gen.TestModelGatewayProviderResponseObject, error) {
	res, err := a.ModelGateway.TestProvider(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.TestModelGatewayProvider200JSONResponse(connectionTestDTO(res)), nil
}

func connectionTestDTO(r gateway.ConnectionTestResult) gen.ModelGatewayConnectionTestResult {
	out := gen.ModelGatewayConnectionTestResult{Ok: r.OK, LatencyMs: r.LatencyMS, CheckedAt: r.CheckedAt.UTC()}
	if !r.OK {
		class := gen.ModelGatewayConnectionTestResultErrorClass(r.ErrorClass)
		if !class.Valid() {
			class = gen.ModelGatewayConnectionTestResultErrorClassInternal
		}
		out.ErrorClass = &class
	}
	return out
}

// ListModelGatewayProviderUpstreamModels 经 Gateway 读取连接的上游模型目录，只返回模型的公开元数据与失败分类。
func (a *API) ListModelGatewayProviderUpstreamModels(ctx context.Context, req gen.ListModelGatewayProviderUpstreamModelsRequestObject) (gen.ListModelGatewayProviderUpstreamModelsResponseObject, error) {
	res, err := a.ModelGateway.ListUpstreamModels(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayProviderUpstreamModels200JSONResponse(upstreamModelsDTO(res)), nil
}

func trimmedOptStr(p *string) (string, bool) {
	if p == nil {
		return "", false
	}
	s := strings.TrimSpace(*p)
	return s, s == ""
}

// DetectModelGatewayProtocols 经 Gateway 探测自有供应商各协议端点与可选逐模型矩阵（D-124）。
func (a *API) DetectModelGatewayProtocols(ctx context.Context, req gen.DetectModelGatewayProtocolsRequestObject) (gen.DetectModelGatewayProtocolsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	var models []string
	if b.Models != nil {
		models = append([]string(nil), (*b.Models)...)
	}
	baseURL, baseCleared := trimmedOptStr(b.BaseUrl)
	chatURL, chatCleared := trimmedOptStr(b.ChatBaseUrl)
	responsesURL, responsesCleared := trimmedOptStr(b.ResponsesBaseUrl)
	anthropicURL, anthropicCleared := trimmedOptStr(b.AnthropicBaseUrl)
	modelsURL, modelsCleared := trimmedOptStr(b.ModelsUrl)
	res, err := a.ModelGateway.DetectProtocols(ctx, gateway.ProtocolDetectRequest{
		ProviderID:              deref(b.ProviderId),
		BaseURL:                 baseURL,
		BaseURLCleared:          baseCleared,
		BaseAPI:                 deref(strPtr(b.BaseApi)),
		ChatBaseURL:             chatURL,
		ChatBaseURLCleared:      chatCleared,
		ResponsesBaseURL:        responsesURL,
		ResponsesBaseURLCleared: responsesCleared,
		AnthropicBaseURL:        anthropicURL,
		AnthropicBaseURLCleared: anthropicCleared,
		ModelsURL:               modelsURL,
		ModelsURLCleared:        modelsCleared,
		APIKey:                  deref(b.ApiKey),
		AuthHeader:              deref(strPtr(b.AuthHeader)),
		Model:                   deref(b.Model),
		Models:                  models,
		PerModel:                deref(b.PerModel),
		FetchModelsDisabled:     b.FetchModels != nil && !*b.FetchModels,
	})
	if err != nil {
		return nil, err
	}
	out := gen.DetectModelGatewayProtocolsResponse{
		Results:   protocolProbeItemsDTO(res.Results),
		CheckedAt: res.CheckedAt.UTC(),
	}
	if len(res.ModelMatrix) > 0 {
		matrix := make([]gen.ModelProtocolProbeRow, 0, len(res.ModelMatrix))
		for _, row := range res.ModelMatrix {
			matrix = append(matrix, gen.ModelProtocolProbeRow{
				Model:   row.Model,
				Results: protocolProbeItemsDTO(row.Results),
			})
		}
		out.ModelMatrix = &matrix
	}
	return gen.DetectModelGatewayProtocols200JSONResponse(out), nil
}

func protocolProbeItemsDTO(items []gateway.ProtocolProbeItem) []gen.ProtocolProbeResult {
	out := make([]gen.ProtocolProbeResult, 0, len(items))
	for _, it := range items {
		out = append(out, gen.ProtocolProbeResult{
			Protocol:         gen.ProtocolProbeResultProtocol(it.Protocol),
			BaseUrl:          it.BaseURL,
			SuggestedBaseUrl: optStr(it.SuggestedBaseURL),
			Ok:               it.OK,
			StatusCode:       it.StatusCode,
			LatencyMs:        it.LatencyMS,
			ErrorClass:       optStr(it.ErrorClass),
			Model:            optStr(it.Model),
		})
	}
	return out
}

// FetchModelGatewayUpstreamModels 经 Gateway 拉取未保存或已保存自有供应商的上游模型列表（D-124）。
func (a *API) FetchModelGatewayUpstreamModels(ctx context.Context, req gen.FetchModelGatewayUpstreamModelsRequestObject) (gen.FetchModelGatewayUpstreamModelsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	baseURL, baseCleared := trimmedOptStr(b.BaseUrl)
	chatURL, chatCleared := trimmedOptStr(b.ChatBaseUrl)
	responsesURL, responsesCleared := trimmedOptStr(b.ResponsesBaseUrl)
	anthropicURL, anthropicCleared := trimmedOptStr(b.AnthropicBaseUrl)
	modelsURL, modelsCleared := trimmedOptStr(b.ModelsUrl)
	res, err := a.ModelGateway.FetchUpstreamModels(ctx, gateway.FetchModelsRequest{
		ProviderID:              deref(b.ProviderId),
		BaseURL:                 baseURL,
		BaseURLCleared:          baseCleared,
		BaseAPI:                 deref(strPtr(b.BaseApi)),
		ChatBaseURL:             chatURL,
		ChatBaseURLCleared:      chatCleared,
		ResponsesBaseURL:        responsesURL,
		ResponsesBaseURLCleared: responsesCleared,
		AnthropicBaseURL:        anthropicURL,
		AnthropicBaseURLCleared: anthropicCleared,
		ModelsURL:               modelsURL,
		ModelsURLCleared:        modelsCleared,
		APIKey:                  deref(b.ApiKey),
		AuthHeader:              deref(strPtr(b.AuthHeader)),
	})
	if err != nil {
		return nil, err
	}
	return gen.FetchModelGatewayUpstreamModels200JSONResponse(upstreamModelsDTO(res)), nil
}

func upstreamModelsDTO(r gateway.ModelDiscoveryResult) gen.ModelGatewayUpstreamModelList {
	out := gen.ModelGatewayUpstreamModelList{
		Items: make([]gen.ModelGatewayUpstreamModel, 0, len(r.Models)), Truncated: r.Truncated, CheckedAt: r.CheckedAt.UTC(),
	}
	for _, m := range r.Models {
		item := gen.ModelGatewayUpstreamModel{Id: m.ID, ContextTokens: m.ContextTokens}
		if m.DisplayName != "" {
			item.DisplayName = &m.DisplayName
		}
		out.Items = append(out.Items, item)
	}
	if r.ErrorClass != "" {
		class := gen.ModelGatewayUpstreamModelListErrorClass(r.ErrorClass)
		if !class.Valid() {
			class = gen.ModelGatewayUpstreamModelListErrorClassInternal
		}
		out.ErrorClass = &class
	}
	return out
}

// SyncModelGatewayProviderModels 立即同步连接的上游模型列表，返回本次结果。
func (a *API) SyncModelGatewayProviderModels(ctx context.Context, req gen.SyncModelGatewayProviderModelsRequestObject) (gen.SyncModelGatewayProviderModelsResponseObject, error) {
	v, err := a.ModelGateway.SyncModels(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.SyncModelGatewayProviderModels200JSONResponse(modelSyncDTO(v)), nil
}

// GetModelGatewayProviderModelSync 返回连接的模型同步状态。
func (a *API) GetModelGatewayProviderModelSync(ctx context.Context, req gen.GetModelGatewayProviderModelSyncRequestObject) (gen.GetModelGatewayProviderModelSyncResponseObject, error) {
	v, err := a.ModelGateway.GetModelSync(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderModelSync200JSONResponse(modelSyncDTO(v)), nil
}

// syncResult maps a stored sync result; "" (never synced) is nil.
func syncResult(r string) *gen.ModelGatewaySyncResult {
	if r == "" {
		return nil
	}
	v := gen.ModelGatewaySyncResult(r)
	if !v.Valid() {
		v = gen.ModelGatewaySyncResultInternal
	}
	return &v
}

func modelSyncDTO(v *service.ModelSyncView) gen.ModelGatewayModelSync {
	out := gen.ModelGatewayModelSync{
		ModelSync: gen.ModelGatewayModelSyncModelSync(v.ModelSync), AutoDisableMissing: v.AutoDisableMissing,
		DisableOnEmptyList: v.DisableOnEmptyList, NotifyEmail: v.NotifyEmail,
		LastSyncedAt: v.LastSyncedAt, Result: syncResult(v.Result), ModelsCheckedAt: v.ModelsCheckedAt, Truncated: v.Truncated,
		Addable: upstreamModelsDTO(gateway.ModelDiscoveryResult{Models: v.Addable}).Items,
	}
	if v.Disabled != nil {
		entries := make([]gen.ModelGatewaySyncDisabledEntry, 0, len(v.Disabled))
		for _, d := range v.Disabled {
			entries = append(entries, gen.ModelGatewaySyncDisabledEntry{Id: d.ID, BackendModel: d.BackendModel, ModelSlug: d.ModelSlug})
		}
		out.DisabledEntries = &entries
	}
	if v.Skipped != "" {
		skipped := gen.ModelGatewayModelSyncAutoDisableSkipped(v.Skipped)
		out.AutoDisableSkipped = &skipped
	}
	return out
}

// ListModelGatewayAccounts 返回账户。
func (a *API) ListModelGatewayAccounts(ctx context.Context, req gen.ListModelGatewayAccountsRequestObject) (gen.ListModelGatewayAccountsResponseObject, error) {
	page, err := a.ModelGateway.ListAccounts(ctx, req.Provider, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelGatewayAccounts200JSONResponse{Items: make([]gen.ModelGatewayAccount, 0, len(page.Items)), NextPageToken: pageToken(&page.NextPageToken)}
	for _, v := range page.Items {
		out.Items = append(out.Items, gatewayAccountDTO(v))
	}
	return out, nil
}

// CreateModelGatewayAccount 新建账户。
func (a *API) CreateModelGatewayAccount(ctx context.Context, req gen.CreateModelGatewayAccountRequestObject) (gen.CreateModelGatewayAccountResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.ModelGateway.CreateAccount(ctx, req.Provider, service.GatewayAccountInput{
		AuthKind: string(b.AuthKind), AccountLabel: &b.AccountLabel, APIKey: &b.ApiKey, Status: strPtr(b.Status),
		Limits: accountLimitsIn(b.Limits),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayAccount201JSONResponse(gatewayAccountDTO(v)), nil
}

// GetModelGatewayAccount 返回账户。
func (a *API) GetModelGatewayAccount(ctx context.Context, req gen.GetModelGatewayAccountRequestObject) (gen.GetModelGatewayAccountResponseObject, error) {
	v, err := a.ModelGateway.GetAccount(ctx, req.Provider, req.Account)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayAccount200JSONResponse(gatewayAccountDTO(v)), nil
}

// UpdateModelGatewayAccount 修改账户。
func (a *API) UpdateModelGatewayAccount(ctx context.Context, req gen.UpdateModelGatewayAccountRequestObject) (gen.UpdateModelGatewayAccountResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.ModelGateway.UpdateAccount(ctx, req.Provider, req.Account, service.GatewayAccountInput{
		AccountLabel: b.AccountLabel, APIKey: b.ApiKey, Status: strPtr(b.Status), Limits: accountLimitsIn(b.Limits),
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayAccount200JSONResponse(gatewayAccountDTO(v)), nil
}

// DeleteModelGatewayAccount 删除账户。
func (a *API) DeleteModelGatewayAccount(ctx context.Context, req gen.DeleteModelGatewayAccountRequestObject) (gen.DeleteModelGatewayAccountResponseObject, error) {
	if err := a.ModelGateway.DeleteAccount(ctx, req.Provider, req.Account); err != nil {
		return nil, err
	}
	return gen.DeleteModelGatewayAccount204Response{}, nil
}

// ListModelCatalogEntries 返回模型目录。
func (a *API) ListModelCatalogEntries(ctx context.Context, req gen.ListModelCatalogEntriesRequestObject) (gen.ListModelCatalogEntriesResponseObject, error) {
	page, err := a.ModelGateway.ListCatalogEntries(ctx, req.Provider, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListModelCatalogEntries200JSONResponse{Items: make([]gen.ModelCatalogEntry, 0, len(page.Items)), NextPageToken: pageToken(&page.NextPageToken)}
	for _, e := range page.Items {
		out.Items = append(out.Items, catalogEntryDTO(e))
	}
	return out, nil
}

// CreateModelCatalogEntry 发布后端模型到模型目录。
func (a *API) CreateModelCatalogEntry(ctx context.Context, req gen.CreateModelCatalogEntryRequestObject) (gen.CreateModelCatalogEntryResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	protocols := strs(b.Protocols)
	e, err := a.ModelGateway.CreateCatalogEntry(ctx, req.Provider, service.CatalogEntryInput{
		BackendModel: b.BackendModel, BackendRouteRef: deref(b.BackendRouteRef), ModelSlug: &b.ModelSlug, DisplayName: b.DisplayName,
		Protocols: &protocols, ContextTokens: b.ContextTokens, Enabled: b.Enabled, Price: modelPriceIn(b.Price),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelCatalogEntry201JSONResponse(catalogEntryDTO(e)), nil
}

// GetModelCatalogEntry 返回模型目录条目。
func (a *API) GetModelCatalogEntry(ctx context.Context, req gen.GetModelCatalogEntryRequestObject) (gen.GetModelCatalogEntryResponseObject, error) {
	e, err := a.ModelGateway.GetCatalogEntry(ctx, req.Provider, req.Model)
	if err != nil {
		return nil, err
	}
	return gen.GetModelCatalogEntry200JSONResponse(catalogEntryDTO(e)), nil
}

// UpdateModelCatalogEntry 修改模型目录条目。
func (a *API) UpdateModelCatalogEntry(ctx context.Context, req gen.UpdateModelCatalogEntryRequestObject) (gen.UpdateModelCatalogEntryResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.CatalogEntryInput{
		ModelSlug: b.ModelSlug, DisplayName: b.DisplayName, ContextTokens: b.ContextTokens, Enabled: b.Enabled,
		Price: modelPriceIn(b.Price), ClearPrice: deref(b.ClearPrice),
	}
	if b.Protocols != nil {
		p := strs(*b.Protocols)
		in.Protocols = &p
	}
	e, err := a.ModelGateway.UpdateCatalogEntry(ctx, req.Provider, req.Model, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelCatalogEntry200JSONResponse(catalogEntryDTO(e)), nil
}

// DeleteModelCatalogEntry 删除模型目录条目。
func (a *API) DeleteModelCatalogEntry(ctx context.Context, req gen.DeleteModelCatalogEntryRequestObject) (gen.DeleteModelCatalogEntryResponseObject, error) {
	if err := a.ModelGateway.DeleteCatalogEntry(ctx, req.Provider, req.Model); err != nil {
		return nil, err
	}
	return gen.DeleteModelCatalogEntry204Response{}, nil
}

func gatewayProviderDTO(p *service.GatewayProvider) gen.ModelGatewayProvider {
	fetchModels := p.FetchModels
	return gen.ModelGatewayProvider{
		Id: p.ID, PluginKey: gen.ModelGatewayProviderPluginKey(p.PluginKey), ProviderKind: gen.ModelGatewayProviderProviderKind(p.ProviderKind),
		PluginVersion: p.PluginVersion, Name: p.Name, Conversion: gen.ModelGatewayProviderConversion(p.Conversion), UpstreamProvider: gen.ModelGatewayProviderUpstreamProvider(p.UpstreamProvider),
		UpstreamBaseUrl: p.UpstreamBaseURL,
		BaseApi:         enumPtr(gen.ModelGatewayProviderBaseApi(p.BaseAPI)),
		ChatBaseUrl:     optStr(p.ChatBaseURL), ResponsesBaseUrl: optStr(p.ResponsesBaseURL),
		AnthropicBaseUrl: optStr(p.AnthropicBaseURL), ModelsUrl: optStr(p.ModelsURL),
		AuthHeader:     enumPtr(gen.ModelGatewayProviderAuthHeader(p.AuthHeader)),
		FetchModels:    &fetchModels,
		BackendVersion: p.BackendVersion, InferenceBaseUrl: p.InferenceBaseURL,
		InferenceKeyLast4: p.InferenceKeyLast4, ManagementBaseUrl: p.ManagementBaseURL, ManagementKeyLast4: p.ManagementKeyLast4,
		ExternalScopeRef: p.ExternalScopeRef, Status: gen.ModelGatewayProviderStatus(p.Status),
		AllowedProjectIds: nonNil(p.AllowedProjectIDs), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		ModelSync: gen.ModelGatewayProviderModelSync(p.ModelSync), AutoDisableMissing: p.AutoDisableMissing,
		DisableOnEmptyList: p.DisableOnEmptyList, NotifyEmail: p.NotifyEmail,
		LastSyncedAt: p.LastSyncedAt, LastSyncResult: syncResult(p.LastSyncResult),
		EffortRounding:     enumPtr(gen.ModelGatewayProviderEffortRounding(p.EffortRounding)),
		ManagementScope:    gen.ModelGatewayManagementScope(p.ManagementScope),
		ManagementIdentity: p.ManagementIdentity, ManagementResult: probeResult(p.ManagementResult),
		ManagementCheckedAt: p.ManagementCheckedAt,
		DedicatedAttestedAt: p.DedicatedAttestedAt, DedicatedAttestedBy: optStr(p.DedicatedAttestedBy),
		ReconcileQuotaPerUnit: &p.ReconcileQuotaPerUnit, ReconcileScope: enumPtr(gen.ModelGatewayProviderReconcileScope(p.ReconcileScope)),
		RotationDeleteOriginalKey: &p.RotationDeleteOriginalKey,
		SingleUpstreamAccount:     &p.SingleUpstreamAccount,
	}
}

// probeResult maps a stored scope-probe result to the API enum (an unknown class is internal).
func probeResult(r string) gen.ModelGatewayManagementProbeResult {
	v := gen.ModelGatewayManagementProbeResult(r)
	if !v.Valid() {
		return gen.ModelGatewayManagementProbeResultInternal
	}
	return v
}

// CheckModelGatewayProviderManagement 重新探测连接的管理级别。
func (a *API) CheckModelGatewayProviderManagement(ctx context.Context, req gen.CheckModelGatewayProviderManagementRequestObject) (gen.CheckModelGatewayProviderManagementResponseObject, error) {
	p, err := a.ModelGateway.CheckManagement(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.CheckModelGatewayProviderManagement200JSONResponse(gatewayProviderDTO(p)), nil
}

func accountLimitsIn(in *gen.ModelGatewayAccountLimits) *domain.AccountLimits {
	if in == nil {
		return nil
	}
	return &domain.AccountLimits{MaxConcurrency: in.MaxConcurrency, MaxRPM: in.MaxRpm}
}

func gatewayAccountDTO(v *service.GatewayAccount) gen.ModelGatewayAccount {
	return gen.ModelGatewayAccount{
		Id: v.ID, ProviderId: v.ProviderID, AccountLabel: v.AccountLabel, AuthKind: gen.ModelGatewayAccountAuthKind(v.AuthKind),
		Status: gen.ModelGatewayAccountStatus(v.Status), CredentialLast4: v.CredentialLast4, ExternalAccountRef: v.ExternalAccountRef,
		Limits:    gen.ModelGatewayAccountLimits{MaxConcurrency: v.Limits.MaxConcurrency, MaxRpm: v.Limits.MaxRPM},
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, ObservedAt: v.ObservedAt,
	}
}

func catalogEntryDTO(e service.CatalogEntryView) gen.ModelCatalogEntry {
	out := gen.ModelCatalogEntry{
		Id: e.ID, ProviderId: e.ProviderID, BackendModel: e.BackendModel, BackendRouteRef: e.BackendRouteRef, ModelSlug: e.ModelSlug,
		DisplayName: e.DisplayName, Protocols: typed[gen.ModelCatalogEntryProtocols](e.Protocols), ContextTokens: e.ContextTokens,
		Source: gen.ModelCatalogEntrySource(e.Source), Enabled: e.Enabled, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
	}
	if e.DisabledReason != "" {
		reason := gen.ModelCatalogEntryDisabledReason(e.DisabledReason)
		out.DisabledReason, out.DisabledAt = &reason, e.DisabledAt
	}
	if p := e.Price; p != nil {
		currency := gen.ModelPriceCurrency(p.Currency)
		out.Price = &gen.ModelPrice{
			Currency: &currency, InputPerMtok: p.InputPerMTok, OutputPerMtok: p.OutputPerMTok,
			CacheReadPerMtok: optStr(p.CacheReadPerMTok), CacheWritePerMtok: optStr(p.CacheWritePerMTok),
		}
	}
	return out
}

func modelPriceIn(p *gen.ModelPrice) *domain.ModelPrice {
	if p == nil {
		return nil
	}
	return &domain.ModelPrice{
		Currency: string(deref(p.Currency)), InputPerMTok: p.InputPerMtok, OutputPerMTok: p.OutputPerMtok,
		CacheReadPerMTok: deref(p.CacheReadPerMtok), CacheWritePerMTok: deref(p.CacheWritePerMtok),
	}
}

// optStr is nil for an empty string.
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// GetModelGatewayProviderCapabilities 返回连接的有效能力（只读控制面数据）。
func (a *API) GetModelGatewayProviderCapabilities(ctx context.Context, req gen.GetModelGatewayProviderCapabilitiesRequestObject) (gen.GetModelGatewayProviderCapabilitiesResponseObject, error) {
	c, err := a.ModelGateway.ProviderCapabilities(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayProviderCapabilities{
		ProviderId: c.ProviderID, PluginKey: gen.ModelGatewayProviderCapabilitiesPluginKey(c.PluginKey), PluginVersion: c.PluginVersion,
		AvailableTiers: make([]gen.ModelGatewayManagementTier, 0, len(c.AvailableTiers)),
		Items:          make([]gen.ModelGatewayProviderCapability, 0, len(c.Items)),
	}
	for _, t := range c.AvailableTiers {
		out.AvailableTiers = append(out.AvailableTiers, gen.ModelGatewayManagementTier(t))
	}
	for _, it := range c.Items {
		item := gen.ModelGatewayProviderCapability{Capability: it.Name, Status: gen.ModelGatewayProviderCapabilityStatus(it.Status)}
		if it.Tier != "" {
			tier := gen.ModelGatewayManagementTier(it.Tier)
			item.Tier = &tier
		}
		if it.Reason != "" {
			reason := gen.ModelGatewayProviderCapabilityReason(it.Reason)
			item.Reason = &reason
		}
		out.Items = append(out.Items, item)
	}
	return gen.GetModelGatewayProviderCapabilities200JSONResponse(out), nil
}

// managementErrorClass maps a management read's class to the API enum (unknown classes are internal).
func managementErrorClass(class string) *gen.ModelGatewayManagementErrorClass {
	if class == "" {
		return nil
	}
	c := gen.ModelGatewayManagementErrorClass(class)
	if !c.Valid() {
		c = gen.ModelGatewayManagementErrorClassInternal
	}
	return &c
}

// remarshal converts a projected management result (white-listed fields only) to its API type; both share the
// JSON field names.
func remarshal[T any](in any) (*T, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetModelGatewayProviderExternalQuota 经 Gateway 读取后端上报的额度。
func (a *API) GetModelGatewayProviderExternalQuota(ctx context.Context, req gen.GetModelGatewayProviderExternalQuotaRequestObject) (gen.GetModelGatewayProviderExternalQuotaResponseObject, error) {
	res, err := a.ModelGateway.ExternalQuota(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayExternalQuota{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(),
		UserQuotaErrorClass: managementErrorClass(res.UserQuotaErrorClass),
	}
	if res.Quota != nil {
		if out.Quota, err = remarshal[gen.ModelGatewayBackendQuota](res.Quota); err != nil {
			return nil, err
		}
	}
	if res.UserQuota != nil {
		if out.UserQuota, err = remarshal[gen.ModelGatewayBackendQuota](res.UserQuota); err != nil {
			return nil, err
		}
	}
	return gen.GetModelGatewayProviderExternalQuota200JSONResponse(out), nil
}

// GetModelGatewayProviderExternalUsage 经 Gateway 读取后端上报的用量。
func (a *API) GetModelGatewayProviderExternalUsage(ctx context.Context, req gen.GetModelGatewayProviderExternalUsageRequestObject) (gen.GetModelGatewayProviderExternalUsageResponseObject, error) {
	var from, to *time.Time
	if req.Params.From != nil {
		from = &req.Params.From.Time
	}
	if req.Params.To != nil {
		to = &req.Params.To.Time
	}
	res, err := a.ModelGateway.ExternalUsage(ctx, req.Provider, from, to, service.ExternalUsageFilter{
		RequestID: deref(req.Params.RequestId), TokenName: deref(req.Params.TokenName),
	})
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayExternalUsage{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(),
		RequestsErrorClass: managementErrorClass(res.RequestsErrorClass),
	}
	if res.Usage != nil {
		if out.Usage, err = remarshal[gen.ModelGatewayBackendUsage](res.Usage); err != nil {
			return nil, err
		}
	}
	return gen.GetModelGatewayProviderExternalUsage200JSONResponse(out), nil
}

// GetModelGatewayProviderExternalPricing 经 Gateway 读取后端上报的价格与倍率。
func (a *API) GetModelGatewayProviderExternalPricing(ctx context.Context, req gen.GetModelGatewayProviderExternalPricingRequestObject) (gen.GetModelGatewayProviderExternalPricingResponseObject, error) {
	res, err := a.ModelGateway.ExternalPricing(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayExternalPricing{Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC()}
	if res.Pricing != nil {
		if out.Pricing, err = remarshal[gen.ModelGatewayBackendPricing](res.Pricing); err != nil {
			return nil, err
		}
	}
	return gen.GetModelGatewayProviderExternalPricing200JSONResponse(out), nil
}

// GetModelGatewayProviderExternalRoutes 经 Gateway 读取后端的分组与可用模型。
func (a *API) GetModelGatewayProviderExternalRoutes(ctx context.Context, req gen.GetModelGatewayProviderExternalRoutesRequestObject) (gen.GetModelGatewayProviderExternalRoutesResponseObject, error) {
	res, err := a.ModelGateway.ExternalRoutes(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayExternalRoutes{Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC()}
	if res.Routes != nil {
		if out.Routes, err = remarshal[gen.ModelGatewayBackendRoutes](res.Routes); err != nil {
			return nil, err
		}
	}
	return gen.GetModelGatewayProviderExternalRoutes200JSONResponse(out), nil
}

// GetModelGatewayProviderExternalAccounts 经 Gateway 读取后端的上游账户（dedicated）。
func (a *API) GetModelGatewayProviderExternalAccounts(ctx context.Context, req gen.GetModelGatewayProviderExternalAccountsRequestObject) (gen.GetModelGatewayProviderExternalAccountsResponseObject, error) {
	res, err := a.ModelGateway.ExternalAccounts(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayExternalAccounts{Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC()}
	if res.Accounts != nil {
		if out.Accounts, err = remarshal[gen.ModelGatewayBackendAccounts](res.Accounts); err != nil {
			return nil, err
		}
	}
	return gen.GetModelGatewayProviderExternalAccounts200JSONResponse(out), nil
}

// GetModelGatewayProviderReconciliation 生成连接的对账报告（后端记录与 OpenGent 账本逐条比对，只读）。
func (a *API) GetModelGatewayProviderReconciliation(ctx context.Context, req gen.GetModelGatewayProviderReconciliationRequestObject) (gen.GetModelGatewayProviderReconciliationResponseObject, error) {
	var from, to *time.Time
	if req.Params.From != nil {
		from = &req.Params.From.Time
	}
	if req.Params.To != nil {
		to = &req.Params.To.Time
	}
	rec, err := a.ModelGateway.Reconciliation(ctx, req.Provider, from, to)
	if err != nil {
		return nil, err
	}
	fromDay, _ := time.Parse(time.DateOnly, rec.From)
	toDay, _ := time.Parse(time.DateOnly, rec.To)
	out := gen.ModelGatewayReconciliation{
		Ok: rec.Result.OK, ErrorClass: managementErrorClass(rec.Result.ErrorClass), CheckedAt: rec.Result.CheckedAt.UTC(),
		From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay},
	}
	if r := rec.Report; r != nil {
		rep := gen.ModelGatewayReconciliationReport{
			Source: gen.ModelGatewayReconciliationReportSource(rec.Meta.Source), ObservedAt: rec.Meta.ObservedAt.UTC(),
			Unit: gen.ModelGatewayReconciliationReportUnit(rec.Unit), ComparedSince: r.ComparedSince.UTC(), ComparedUntil: r.ComparedUntil.UTC(),
			CostCompared: r.CostCompared, LedgerTruncated: rec.LedgerTruncated, BackendTruncated: rec.BackendTruncated,
			DifferencesTruncated: r.DifferencesTruncated,
			Counts: gen.ModelGatewayReconciliationCounts{
				LedgerAttempts: r.Counts.LedgerAttempts, BackendRecords: r.Counts.BackendRecords, Matched: r.Counts.Matched,
				TokenMismatch: r.Counts.TokenMismatch, CostMismatch: r.Counts.CostMismatch, MissingOnBackend: r.Counts.MissingOnBackend,
				MissingInOpengent: r.Counts.MissingInOpenGent, Untraced: r.Counts.Untraced, NotBilled: r.Counts.NotBilled,
				NotCompared: r.Counts.NotCompared,
			},
			Differences: make([]gen.ModelGatewayReconciliationDifference, 0, len(r.Differences)),
		}
		if rec.Meta.BackendVersion != "" {
			rep.BackendVersion = &rec.Meta.BackendVersion
		}
		if rec.Scope != "" {
			rep.ReconcileScope = enumPtr(gen.ModelGatewayReconciliationReportReconcileScope(rec.Scope))
		}
		rep.QuotaPerUnit = optStr(rec.QuotaPerUnit)
		if len(rec.Notes) > 0 {
			ns := make([]gen.ModelGatewayReconciliationReportNotes, 0, len(rec.Notes))
			for _, n := range rec.Notes {
				ns = append(ns, gen.ModelGatewayReconciliationReportNotes(n))
			}
			rep.Notes = &ns
		}
		if len(rec.Meta.Warnings) > 0 {
			ws := make([]gen.ModelGatewayReconciliationReportWarnings, 0, len(rec.Meta.Warnings))
			for _, w := range rec.Meta.Warnings {
				ws = append(ws, gen.ModelGatewayReconciliationReportWarnings(w))
			}
			rep.Warnings = &ws
		}
		for _, d := range r.Differences {
			rep.Differences = append(rep.Differences, gen.ModelGatewayReconciliationDifference{
				Kind: gen.ModelGatewayReconciliationDifferenceKind(d.Kind), BackendRequestId: d.BackendRequestID, At: d.At.UTC(),
				AttemptId: optStr(d.AttemptID), RequestId: optStr(d.RequestID), Model: optStr(d.Model),
				Ledger: reconcileFigures(d.Ledger), Backend: reconcileFigures(d.Backend),
			})
		}
		out.Report = &rep
	}
	return gen.GetModelGatewayProviderReconciliation200JSONResponse(out), nil
}

func reconcileFigures(f *domain.ReconcileFigures) *gen.ModelGatewayReconciliationFigures {
	if f == nil {
		return nil
	}
	return &gen.ModelGatewayReconciliationFigures{
		InputTokens: f.InputTokens, OutputTokens: f.OutputTokens, CacheReadTokens: f.CacheReadTokens, CacheWriteTokens: f.CacheWriteTokens,
		Cost: optStr(f.Cost), ActualCost: optStr(f.ActualCost),
	}
}

func gatewayOperationView(op service.GatewayOperationView) gen.ModelGatewayOperation {
	out := gen.ModelGatewayOperation{
		Id: op.ID, ProviderId: op.ProviderID, Type: gen.ModelGatewayOperationType(op.Type), Status: gen.ModelGatewayOperationStatus(op.Status),
		ErrorCode: op.ErrorCode, CreatedAt: op.CreatedAt, Warnings: make([]gen.ModelGatewayOperationWarnings, 0, len(op.Warnings)),
		StartedAt: op.StartedAt, FinishedAt: op.FinishedAt,
	}
	for _, w := range op.Warnings {
		out.Warnings = append(out.Warnings, gen.ModelGatewayOperationWarnings(w))
	}
	return out
}

// RotateModelGatewayProviderInferenceKey 请求托管轮换外部连接的推理 Key（202 + 操作）。
func (a *API) RotateModelGatewayProviderInferenceKey(ctx context.Context, req gen.RotateModelGatewayProviderInferenceKeyRequestObject) (gen.RotateModelGatewayProviderInferenceKeyResponseObject, error) {
	op, err := a.ModelGateway.RotateInferenceKey(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.RotateModelGatewayProviderInferenceKey202JSONResponse(gatewayOperationView(op)), nil
}

// GetModelGatewayOperation 读取模型网关的异步操作。
func (a *API) GetModelGatewayOperation(ctx context.Context, req gen.GetModelGatewayOperationRequestObject) (gen.GetModelGatewayOperationResponseObject, error) {
	op, err := a.ModelGateway.GetOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayOperation200JSONResponse(gatewayOperationView(op)), nil
}

// ListModelGatewayProviderOperations 列出连接的异步操作。
func (a *API) ListModelGatewayProviderOperations(ctx context.Context, req gen.ListModelGatewayProviderOperationsRequestObject) (gen.ListModelGatewayProviderOperationsResponseObject, error) {
	page, err := a.ModelGateway.ListProviderOperations(ctx, req.Provider, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayOperationList{Items: make([]gen.ModelGatewayOperation, 0, len(page.Items))}
	for _, op := range page.Items {
		out.Items = append(out.Items, gatewayOperationView(op))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return gen.ListModelGatewayProviderOperations200JSONResponse(out), nil
}
