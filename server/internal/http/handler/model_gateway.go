package handler

import (
	"context"
	"slices"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

type ModelGatewayService interface {
	ListPresets(ctx context.Context) ([]domain.GatewayPreset, error)
	LookupCatalogMetadata(ctx context.Context, backendModel, providerHint string) (service.CatalogMetadataView, error)
	ListProviders(ctx context.Context, pageSize int, pageToken string) (*service.Page[*service.GatewayProvider], error)
	GetProvider(ctx context.Context, id string) (*service.GatewayProvider, error)
	CreateProvider(ctx context.Context, in service.GatewayProviderInput) (*service.GatewayProvider, error)
	UpdateProvider(ctx context.Context, id string, in service.GatewayProviderInput) (*service.GatewayProvider, error)
	DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*service.ProviderDeletion, error)
	PreviewDeleteProvider(ctx context.Context, id string) (*service.ProviderDeletePreview, error)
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
	StartDeviceSignin(ctx context.Context, providerID string, in service.StartDeviceSigninInput) (*service.GatewaySubscriptionSignin, error)
	GetDeviceSignin(ctx context.Context, signinID string) (*service.GatewaySubscriptionSignin, error)
	CancelDeviceSignin(ctx context.Context, signinID string) (*service.GatewaySubscriptionSignin, error)
	CompleteDeviceSigninCallback(ctx context.Context, signinID, callbackURL string) (*service.GatewaySubscriptionSignin, error)
	RefreshAccountUsage(ctx context.Context, accountID string) (*service.GatewayAccount, error)
	ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*service.Page[service.CatalogEntryView], error)
	GetCatalogEntry(ctx context.Context, providerID, id string) (service.CatalogEntryView, error)
	CreateCatalogEntry(ctx context.Context, providerID string, in service.CatalogEntryInput) (service.CatalogEntryView, error)
	UpdateCatalogEntry(ctx context.Context, providerID, id string, in service.CatalogEntryInput) (service.CatalogEntryView, error)
	DeleteCatalogEntry(ctx context.Context, providerID, id string) error
}

func (a *API) LookupModelGatewayCatalogMetadata(ctx context.Context, req gen.LookupModelGatewayCatalogMetadataRequestObject) (gen.LookupModelGatewayCatalogMetadataResponseObject, error) {
	meta, err := a.ModelGateway.LookupCatalogMetadata(ctx, req.Params.BackendModel, deref(req.Params.ProviderHint))
	if err != nil {
		return nil, err
	}
	out := gen.ModelGatewayCatalogMetadataResponse{
		Found:         meta.Found,
		ProviderId:    optStr(meta.ProviderID),
		ModelId:       optStr(meta.ModelID),
		DisplayName:   optStr(meta.DisplayName),
		ContextTokens: meta.ContextTokens,
		OutputTokens:  meta.OutputTokens,
		Reasoning:     meta.Reasoning,
		ToolCall:      meta.ToolCall,
		Vision:        meta.Vision,
		Family:        optStr(meta.Family),
	}
	if p := meta.Price; p != nil {
		out.Price = &gen.ModelPrice{
			Currency: ptr(gen.ModelPriceCurrency(p.Currency)), InputPerMtok: p.InputPerMTok, OutputPerMtok: p.OutputPerMTok,
			CacheReadPerMtok: optStr(p.CacheReadPerMTok), CacheWritePerMtok: optStr(p.CacheWritePerMTok),
			CacheWrite1hPerMtok: optStr(p.CacheWrite1hPerMTok),
		}
	}
	return gen.LookupModelGatewayCatalogMetadata200JSONResponse(out), nil
}

func (a *API) ListModelGatewayPresets(ctx context.Context, _ gen.ListModelGatewayPresetsRequestObject) (gen.ListModelGatewayPresetsResponseObject, error) {
	presets, err := a.ModelGateway.ListPresets(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayPresets200JSONResponse{
		Items: mapSlice(presets, func(p domain.GatewayPreset) gen.ModelGatewayPreset {
			return gen.ModelGatewayPreset{
				Id: p.ID, Name: p.Name, ShortName: optStr(p.ShortName),
				Category: gen.ModelGatewayPresetCategory(p.Category), UpstreamProvider: gen.ModelGatewayPresetUpstreamProvider(p.UpstreamProvider),
				UpstreamConfig: upstreamConfigDTO(p.UpstreamConfig),
				BaseApi:        gen.ModelGatewayPresetBaseApi(p.BaseAPI), ChatBaseUrl: optStr(p.ChatBaseURL),
				ResponsesBaseUrl: optStr(p.ResponsesBaseURL), AnthropicBaseUrl: optStr(p.AnthropicBaseURL), GeminiBaseUrl: optStr(p.GeminiBaseURL),
				ModelsUrl: optStr(p.ModelsURL), FetchModels: p.FetchModels, Note: optStr(p.Note),
				WebsiteUrl: optStr(p.WebsiteURL), KeysUrl: optStr(p.KeysURL),
				AuthHeader:        optEnum[gen.ModelGatewayPresetAuthHeader](p.AuthHeader),
				RegionLabel:       optEnum[gen.ModelGatewayPresetRegionLabel](p.RegionLabel),
				RecommendedModels: optSliceClone(p.RecommendedModels),
				Regions: optSlice(mapSlice(p.Regions, func(r domain.GatewayPresetRegion) gen.ModelGatewayPresetRegion {
					return gen.ModelGatewayPresetRegion{
						Id: r.ID, Name: r.Name, ChatBaseUrl: optStr(r.ChatBaseURL), ResponsesBaseUrl: optStr(r.ResponsesBaseURL),
						AnthropicBaseUrl: optStr(r.AnthropicBaseURL), GeminiBaseUrl: optStr(r.GeminiBaseURL), ModelsUrl: optStr(r.ModelsURL), FetchModels: r.FetchModels,
						WebsiteUrl: optStr(r.WebsiteURL), KeysUrl: optStr(r.KeysURL),
						AuthHeader:        optEnum[gen.ModelGatewayPresetRegionAuthHeader](r.AuthHeader),
						RecommendedModels: optSliceClone(r.RecommendedModels),
					}
				})),
			}
		}),
	}, nil
}

func (a *API) ListModelGatewayProviders(ctx context.Context, req gen.ListModelGatewayProvidersRequestObject) (gen.ListModelGatewayProvidersResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelGateway.ListProviders(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayProviders200JSONResponse{Items: mapSlice(page.Items, gatewayProviderDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateModelGatewayProvider(ctx context.Context, req gen.CreateModelGatewayProviderRequestObject) (gen.CreateModelGatewayProviderResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.CreateModelGatewayProviderRequest) (*service.GatewayProvider, error) {
		var accounts []service.GatewayAccountInput
		if b.Accounts != nil {
			accounts = mapSlice(*b.Accounts, func(ac gen.CreateModelGatewayAccountRequest) service.GatewayAccountInput {
				return service.GatewayAccountInput{
					AuthKind: string(ac.AuthKind), AccountLabel: ptr(ac.AccountLabel), APIKey: ptr(ac.ApiKey),
					Status: strPtr(ac.Status), Limits: accountLimitsIn(ac.Limits),
				}
			})
		}
		var models []service.CatalogEntryInput
		if b.Models != nil {
			models = mapSlice(*b.Models, func(m gen.CreateModelCatalogEntryRequest) service.CatalogEntryInput {
				return service.CatalogEntryInput{
					BackendModel: m.BackendModel, BackendRouteRef: deref(m.BackendRouteRef),
					ModelSlug: ptr(m.ModelSlug), DisplayName: m.DisplayName, Protocols: ptr(strs(m.Protocols)),
					ContextTokens: m.ContextTokens, Enabled: m.Enabled, Price: modelPriceIn(m.Price),
				}
			})
		}
		return a.ModelGateway.CreateProvider(requestContext(ctx), service.GatewayProviderInput{
			PluginKey: string(b.PluginKey), Conversion: strPtr(b.Conversion), UpstreamProvider: enumStr(b.UpstreamProvider), Name: &b.Name,
			UpstreamBaseURL: b.UpstreamBaseUrl, UpstreamConfig: upstreamConfigFromDTO(b.UpstreamConfig),
			BaseAPI: strPtr(b.BaseApi), ChatBaseURL: b.ChatBaseUrl,
			ResponsesBaseURL: b.ResponsesBaseUrl, AnthropicBaseURL: b.AnthropicBaseUrl, GeminiBaseURL: b.GeminiBaseUrl, ModelsURL: b.ModelsUrl,
			AuthHeader: strPtr(b.AuthHeader), FetchModels: b.FetchModels, Accounts: accounts, Models: models,
			BackendVersion: b.BackendVersion, InferenceBaseURL: b.InferenceBaseUrl,
			InferenceAPIKey: b.InferenceApiKey, ManagementBaseURL: b.ManagementBaseUrl, ManagementAPIKey: b.ManagementApiKey,
			ExternalScopeRef: b.ExternalScopeRef, Status: strPtr(b.Status), AllowedProjectIDs: b.AllowedProjectIds,
			ModelSync: strPtr(b.ModelSync), AutoDisableMissing: b.AutoDisableMissing,
			DisableOnEmptyList: b.DisableOnEmptyList, NotifyEmail: b.NotifyEmail, EffortRounding: strPtr(b.EffortRounding),
			PriceRate: b.PriceRate, CountFree: b.CountFree, UseFirst: b.UseFirst, NoStandIn: b.NoStandIn,
			ManagementScope: strPtr(b.ManagementScope), DedicatedAttestation: b.DedicatedAttestation,
			ReconcileQuotaPerUnit: b.ReconcileQuotaPerUnit, ReconcileScope: strPtr(b.ReconcileScope), RotationDeleteOriginalKey: b.RotationDeleteOriginalKey,
			SingleUpstreamAccount: b.SingleUpstreamAccount,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayProvider201JSONResponse(gatewayProviderDTO(p)), nil
}

func (a *API) GetModelGatewayProvider(ctx context.Context, req gen.GetModelGatewayProviderRequestObject) (gen.GetModelGatewayProviderResponseObject, error) {
	p, err := a.ModelGateway.GetProvider(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProvider200JSONResponse(gatewayProviderDTO(p)), nil
}

func (a *API) UpdateModelGatewayProvider(ctx context.Context, req gen.UpdateModelGatewayProviderRequestObject) (gen.UpdateModelGatewayProviderResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdateModelGatewayProviderRequest) (*service.GatewayProvider, error) {
		var accountKeys []service.AccountKeyReplacement
		if b.AccountKeys != nil {
			accountKeys = make([]service.AccountKeyReplacement, len(*b.AccountKeys))
			for i, ak := range *b.AccountKeys {
				accountKeys[i] = service.AccountKeyReplacement{AccountID: ak.AccountId, APIKey: ak.ApiKey}
			}
		}
		return a.ModelGateway.UpdateProvider(requestContext(ctx), req.Provider, service.GatewayProviderInput{
			PluginKey: enumStr(b.PluginKey), UpstreamProvider: enumStr(b.UpstreamProvider),
			Name: b.Name, Conversion: strPtr(b.Conversion), UpstreamBaseURL: b.UpstreamBaseUrl,
			UpstreamConfig: upstreamConfigFromDTO(b.UpstreamConfig),
			BaseAPI:        strPtr(b.BaseApi), ChatBaseURL: b.ChatBaseUrl, ResponsesBaseURL: b.ResponsesBaseUrl,
			AnthropicBaseURL: b.AnthropicBaseUrl, GeminiBaseURL: b.GeminiBaseUrl, ModelsURL: b.ModelsUrl, AuthHeader: strPtr(b.AuthHeader), FetchModels: b.FetchModels,
			BackendVersion: b.BackendVersion, InferenceBaseURL: b.InferenceBaseUrl,
			InferenceAPIKey: b.InferenceApiKey, ManagementBaseURL: b.ManagementBaseUrl, ManagementAPIKey: b.ManagementApiKey,
			ExternalScopeRef: b.ExternalScopeRef, Status: strPtr(b.Status), AllowedProjectIDs: b.AllowedProjectIds,
			ModelSync: strPtr(b.ModelSync), AutoDisableMissing: b.AutoDisableMissing,
			DisableOnEmptyList: b.DisableOnEmptyList, NotifyEmail: b.NotifyEmail, EffortRounding: strPtr(b.EffortRounding),
			PriceRate: b.PriceRate, CountFree: b.CountFree, UseFirst: b.UseFirst, NoStandIn: b.NoStandIn,
			ManagementScope: strPtr(b.ManagementScope), DedicatedAttestation: b.DedicatedAttestation,
			ReconcileQuotaPerUnit: b.ReconcileQuotaPerUnit, ReconcileScope: strPtr(b.ReconcileScope), RotationDeleteOriginalKey: b.RotationDeleteOriginalKey,
			SingleUpstreamAccount: b.SingleUpstreamAccount,
			AccountKeys:           accountKeys,
			DiscardCredentials:    deref(b.DiscardCredentials),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayProvider200JSONResponse(gatewayProviderDTO(p)), nil
}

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

func (a *API) PreviewDeleteModelGatewayProvider(ctx context.Context, req gen.PreviewDeleteModelGatewayProviderRequestObject) (gen.PreviewDeleteModelGatewayProviderResponseObject, error) {
	out, err := a.ModelGateway.PreviewDeleteProvider(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.PreviewDeleteModelGatewayProvider200JSONResponse{
		ProviderId: out.ProviderID,
		AffectedRouteGroups: mapSlice(out.AffectedRouteGroups, func(rg service.DeletePreviewRouteGroupImpact) gen.DeletePreviewRouteGroupImpact {
			return gen.DeletePreviewRouteGroupImpact{
				Id:                   rg.ID,
				Name:                 rg.Name,
				ModelSlug:            rg.ModelSlug,
				Status:               rg.Status,
				Published:            rg.Published,
				WillDisable:          rg.WillDisable,
				RemainingMemberCount: rg.RemainingMemberCount,
				DecisionModelCleared: rg.DecisionModelCleared,
			}
		}),
		AffectedPolicies: mapSlice(out.AffectedPolicies, func(p service.DeletePreviewPolicyImpact) gen.DeletePreviewPolicyImpact {
			return gen.DeletePreviewPolicyImpact{
				Id:          p.ID,
				Name:        p.Name,
				Enabled:     p.Enabled,
				WillDisable: p.WillDisable,
			}
		}),
	}, nil
}

func (a *API) TestModelGatewayProvider(ctx context.Context, req gen.TestModelGatewayProviderRequestObject) (gen.TestModelGatewayProviderResponseObject, error) {
	res, err := a.ModelGateway.TestProvider(requestContext(ctx), req.Provider)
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

func (a *API) ListModelGatewayProviderUpstreamModels(ctx context.Context, req gen.ListModelGatewayProviderUpstreamModelsRequestObject) (gen.ListModelGatewayProviderUpstreamModelsResponseObject, error) {
	res, err := a.ModelGateway.ListUpstreamModels(requestContext(ctx), req.Provider)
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

func fetchModelsRequest(
	providerID, baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, apiKey *string,
	baseAPI, authHeader, upstreamProvider string, upstreamConfig *gen.ModelGatewayUpstreamConfig,
) gateway.FetchModelsRequest {
	base, baseCleared := trimmedOptStr(baseURL)
	chat, chatCleared := trimmedOptStr(chatURL)
	resp, respCleared := trimmedOptStr(responsesURL)
	anth, anthCleared := trimmedOptStr(anthropicURL)
	gem, gemCleared := trimmedOptStr(geminiURL)
	mods, modsCleared := trimmedOptStr(modelsURL)
	var cfg domain.UpstreamCloudConfig
	if parsed := upstreamConfigFromDTO(upstreamConfig); parsed != nil {
		cfg = *parsed
	}
	return gateway.FetchModelsRequest{
		ProviderID: deref(providerID), UpstreamProvider: upstreamProvider, UpstreamConfig: cfg,
		BaseURL: base, BaseURLCleared: baseCleared, BaseAPI: baseAPI,
		ChatBaseURL: chat, ChatBaseURLCleared: chatCleared, ResponsesBaseURL: resp, ResponsesBaseURLCleared: respCleared,
		AnthropicBaseURL: anth, AnthropicBaseURLCleared: anthCleared, GeminiBaseURL: gem, GeminiBaseURLCleared: gemCleared,
		ModelsURL: mods, ModelsURLCleared: modsCleared,
		APIKey: deref(apiKey), AuthHeader: authHeader,
	}
}

func (a *API) DetectModelGatewayProtocols(ctx context.Context, req gen.DetectModelGatewayProtocolsRequestObject) (gen.DetectModelGatewayProtocolsResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.DetectModelGatewayProtocolsRequest) (gateway.ProtocolDetectResult, error) {
		f := fetchModelsRequest(
			b.ProviderId, b.BaseUrl, b.ChatBaseUrl, b.ResponsesBaseUrl, b.AnthropicBaseUrl, b.GeminiBaseUrl, b.ModelsUrl, b.ApiKey,
			enumStr(b.BaseApi), enumStr(b.AuthHeader), enumStr(b.UpstreamProvider), b.UpstreamConfig,
		)
		return a.ModelGateway.DetectProtocols(requestContext(ctx), gateway.ProtocolDetectRequest{
			ProviderID: f.ProviderID, UpstreamProvider: f.UpstreamProvider, UpstreamConfig: f.UpstreamConfig,
			BaseURL: f.BaseURL, BaseURLCleared: f.BaseURLCleared, BaseAPI: f.BaseAPI,
			ChatBaseURL: f.ChatBaseURL, ChatBaseURLCleared: f.ChatBaseURLCleared,
			ResponsesBaseURL: f.ResponsesBaseURL, ResponsesBaseURLCleared: f.ResponsesBaseURLCleared,
			AnthropicBaseURL: f.AnthropicBaseURL, AnthropicBaseURLCleared: f.AnthropicBaseURLCleared,
			GeminiBaseURL: f.GeminiBaseURL, GeminiBaseURLCleared: f.GeminiBaseURLCleared,
			ModelsURL: f.ModelsURL, ModelsURLCleared: f.ModelsURLCleared, APIKey: f.APIKey, AuthHeader: f.AuthHeader,
			Model: deref(b.Model), Models: slices.Clone(deref(b.Models)), PerModel: deref(b.PerModel),
			FetchModelsDisabled: b.FetchModels != nil && !*b.FetchModels,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.DetectModelGatewayProtocols200JSONResponse{
		Results:   protocolProbeItemsDTO(res.Results),
		CheckedAt: res.CheckedAt.UTC(),
		ModelMatrix: optSlice(mapSlice(res.ModelMatrix, func(row gateway.ModelProtocolProbeRow) gen.ModelProtocolProbeRow {
			return gen.ModelProtocolProbeRow{Model: row.Model, Results: protocolProbeItemsDTO(row.Results)}
		})),
	}, nil
}

func protocolProbeItemsDTO(items []gateway.ProtocolProbeItem) []gen.ProtocolProbeResult {
	return mapSlice(items, func(it gateway.ProtocolProbeItem) gen.ProtocolProbeResult {
		return gen.ProtocolProbeResult{
			Protocol: gen.ProtocolProbeResultProtocol(it.Protocol), BaseUrl: it.BaseURL, SuggestedBaseUrl: optStr(it.SuggestedBaseURL),
			Ok: it.OK, StatusCode: it.StatusCode, LatencyMs: it.LatencyMS, ErrorClass: optStr(it.ErrorClass), Model: optStr(it.Model),
		}
	})
}

func (a *API) FetchModelGatewayUpstreamModels(ctx context.Context, req gen.FetchModelGatewayUpstreamModelsRequestObject) (gen.FetchModelGatewayUpstreamModelsResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.FetchModelGatewayUpstreamModelsRequest) (gateway.ModelDiscoveryResult, error) {
		return a.ModelGateway.FetchUpstreamModels(requestContext(ctx), fetchModelsRequest(
			b.ProviderId, b.BaseUrl, b.ChatBaseUrl, b.ResponsesBaseUrl, b.AnthropicBaseUrl, b.GeminiBaseUrl, b.ModelsUrl, b.ApiKey,
			enumStr(b.BaseApi), enumStr(b.AuthHeader), enumStr(b.UpstreamProvider), b.UpstreamConfig,
		))
	})
	if err != nil {
		return nil, err
	}
	return gen.FetchModelGatewayUpstreamModels200JSONResponse(upstreamModelsDTO(res)), nil
}

func upstreamModelsDTO(r gateway.ModelDiscoveryResult) gen.ModelGatewayUpstreamModelList {
	items := make([]gen.ModelGatewayUpstreamModel, len(r.Models))
	for i, m := range r.Models {
		items[i] = gen.ModelGatewayUpstreamModel{Id: m.ID, ContextTokens: m.ContextTokens, DisplayName: optStr(m.DisplayName)}
	}
	out := gen.ModelGatewayUpstreamModelList{
		Items:     items,
		Truncated: r.Truncated, CheckedAt: r.CheckedAt.UTC(),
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

func (a *API) SyncModelGatewayProviderModels(ctx context.Context, req gen.SyncModelGatewayProviderModelsRequestObject) (gen.SyncModelGatewayProviderModelsResponseObject, error) {
	v, err := a.ModelGateway.SyncModels(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.SyncModelGatewayProviderModels200JSONResponse(modelSyncDTO(v)), nil
}

func (a *API) GetModelGatewayProviderModelSync(ctx context.Context, req gen.GetModelGatewayProviderModelSyncRequestObject) (gen.GetModelGatewayProviderModelSyncResponseObject, error) {
	v, err := a.ModelGateway.GetModelSync(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderModelSync200JSONResponse(modelSyncDTO(v)), nil
}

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
		Addable:            upstreamModelsDTO(gateway.ModelDiscoveryResult{Models: v.Addable}).Items,
		AutoDisableSkipped: optEnum[gen.ModelGatewayModelSyncAutoDisableSkipped](v.Skipped),
	}
	if v.Disabled != nil {
		entries := mapSlice(v.Disabled, func(d service.SyncDisabledEntry) gen.ModelGatewaySyncDisabledEntry {
			return gen.ModelGatewaySyncDisabledEntry{Id: d.ID, BackendModel: d.BackendModel, ModelSlug: d.ModelSlug}
		})
		out.DisabledEntries = &entries
	}
	if len(v.Reappeared) > 0 {
		entries := mapSlice(v.Reappeared, func(d service.SyncDisabledEntry) gen.ModelGatewaySyncDisabledEntry {
			return gen.ModelGatewaySyncDisabledEntry{Id: d.ID, BackendModel: d.BackendModel, ModelSlug: d.ModelSlug}
		})
		out.ReappearedEntries = &entries
	}
	return out
}

func (a *API) ListModelGatewayAccounts(ctx context.Context, req gen.ListModelGatewayAccountsRequestObject) (gen.ListModelGatewayAccountsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelGateway.ListAccounts(ctx, req.Provider, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayAccounts200JSONResponse{Items: mapSlice(page.Items, gatewayAccountDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateModelGatewayAccount(ctx context.Context, req gen.CreateModelGatewayAccountRequestObject) (gen.CreateModelGatewayAccountResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateModelGatewayAccountRequest) (*service.GatewayAccount, error) {
		return a.ModelGateway.CreateAccount(ctx, req.Provider, service.GatewayAccountInput{
			AuthKind: string(b.AuthKind), AccountLabel: &b.AccountLabel, APIKey: &b.ApiKey, Status: strPtr(b.Status),
			Limits: accountLimitsIn(b.Limits),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelGatewayAccount201JSONResponse(gatewayAccountDTO(v)), nil
}

func (a *API) GetModelGatewayAccount(ctx context.Context, req gen.GetModelGatewayAccountRequestObject) (gen.GetModelGatewayAccountResponseObject, error) {
	v, err := a.ModelGateway.GetAccount(ctx, req.Provider, req.Account)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayAccount200JSONResponse(gatewayAccountDTO(v)), nil
}

func (a *API) UpdateModelGatewayAccount(ctx context.Context, req gen.UpdateModelGatewayAccountRequestObject) (gen.UpdateModelGatewayAccountResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateModelGatewayAccountRequest) (*service.GatewayAccount, error) {
		return a.ModelGateway.UpdateAccount(ctx, req.Provider, req.Account, service.GatewayAccountInput{
			AccountLabel: b.AccountLabel, APIKey: b.ApiKey, Status: strPtr(b.Status), Limits: accountLimitsIn(b.Limits),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayAccount200JSONResponse(gatewayAccountDTO(v)), nil
}

func (a *API) DeleteModelGatewayAccount(ctx context.Context, req gen.DeleteModelGatewayAccountRequestObject) (gen.DeleteModelGatewayAccountResponseObject, error) {
	if err := a.ModelGateway.DeleteAccount(requestContext(ctx), req.Provider, req.Account); err != nil {
		return nil, err
	}
	return gen.DeleteModelGatewayAccount204Response{}, nil
}

func (a *API) StartModelGatewayDeviceSignin(ctx context.Context, req gen.StartModelGatewayDeviceSigninRequestObject) (gen.StartModelGatewayDeviceSigninResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.StartModelGatewayDeviceSigninRequest) (*service.GatewaySubscriptionSignin, error) {
		return a.ModelGateway.StartDeviceSignin(requestContext(ctx), req.Provider, service.StartDeviceSigninInput{
			AccountLabel:   deref(b.AccountLabel),
			FlowKind:       enumStr(b.FlowKind),
			EnterpriseHost: deref(b.EnterpriseHost),
			TosAccepted:    b.TosAccepted,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.StartModelGatewayDeviceSignin200JSONResponse(deviceSigninDTO(v)), nil
}

func (a *API) GetModelGatewayDeviceSignin(ctx context.Context, req gen.GetModelGatewayDeviceSigninRequestObject) (gen.GetModelGatewayDeviceSigninResponseObject, error) {
	v, err := a.ModelGateway.GetDeviceSignin(ctx, req.Signin)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayDeviceSignin200JSONResponse(deviceSigninDTO(v)), nil
}

func (a *API) CancelModelGatewayDeviceSignin(ctx context.Context, req gen.CancelModelGatewayDeviceSigninRequestObject) (gen.CancelModelGatewayDeviceSigninResponseObject, error) {
	v, err := a.ModelGateway.CancelDeviceSignin(ctx, req.Signin)
	if err != nil {
		return nil, err
	}
	return gen.CancelModelGatewayDeviceSignin200JSONResponse(deviceSigninDTO(v)), nil
}

func (a *API) CompleteModelGatewayDeviceSigninCallback(ctx context.Context, req gen.CompleteModelGatewayDeviceSigninCallbackRequestObject) (gen.CompleteModelGatewayDeviceSigninCallbackResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CompleteModelGatewayDeviceSigninCallbackRequest) (*service.GatewaySubscriptionSignin, error) {
		return a.ModelGateway.CompleteDeviceSigninCallback(requestContext(ctx), req.Signin, b.CallbackUrl)
	})
	if err != nil {
		return nil, err
	}
	return gen.CompleteModelGatewayDeviceSigninCallback200JSONResponse(deviceSigninDTO(v)), nil
}

func (a *API) RefreshModelGatewayAccountUsage(ctx context.Context, req gen.RefreshModelGatewayAccountUsageRequestObject) (gen.RefreshModelGatewayAccountUsageResponseObject, error) {
	v, err := a.ModelGateway.RefreshAccountUsage(requestContext(ctx), req.Account)
	if err != nil {
		return nil, err
	}
	return gen.RefreshModelGatewayAccountUsage200JSONResponse(gatewayAccountDTO(v)), nil
}

func deviceSigninDTO(v *service.GatewaySubscriptionSignin) gen.ModelGatewayDeviceSignin {
	return gen.ModelGatewayDeviceSignin{
		Id:                  v.ID,
		ProviderId:          v.ProviderID,
		UpstreamProvider:    gen.ModelGatewayDeviceSigninUpstreamProvider(v.UpstreamProvider),
		FlowKind:            gen.ModelGatewayDeviceSigninFlowKind(v.FlowKind),
		Status:              gen.ModelGatewayDeviceSigninStatus(v.Status),
		UserCode:            optStr(v.UserCode),
		VerificationUri:     optStr(v.VerificationURI),
		AuthorizeUrl:        optStr(v.AuthorizeURL),
		PollIntervalSeconds: v.PollIntervalSec,
		AccountId:           optStr(v.AccountID),
		ErrorCode:           optStr(v.ErrorCode),
		ExpiresAt:           v.ExpiresAt,
		CreatedAt:           v.CreatedAt,
		UpdatedAt:           v.UpdatedAt,
	}
}

func (a *API) ListModelCatalogEntries(ctx context.Context, req gen.ListModelCatalogEntriesRequestObject) (gen.ListModelCatalogEntriesResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelGateway.ListCatalogEntries(ctx, req.Provider, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelCatalogEntries200JSONResponse{Items: mapSlice(page.Items, catalogEntryDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateModelCatalogEntry(ctx context.Context, req gen.CreateModelCatalogEntryRequestObject) (gen.CreateModelCatalogEntryResponseObject, error) {
	e, err := requireBody(req.Body, func(b *gen.CreateModelCatalogEntryRequest) (service.CatalogEntryView, error) {
		return a.ModelGateway.CreateCatalogEntry(ctx, req.Provider, service.CatalogEntryInput{
			BackendModel: b.BackendModel, BackendRouteRef: deref(b.BackendRouteRef), ModelSlug: &b.ModelSlug, DisplayName: b.DisplayName,
			Protocols: ptr(strs(b.Protocols)), ContextTokens: b.ContextTokens, Enabled: b.Enabled, Price: modelPriceIn(b.Price),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateModelCatalogEntry201JSONResponse(catalogEntryDTO(e)), nil
}

func (a *API) GetModelCatalogEntry(ctx context.Context, req gen.GetModelCatalogEntryRequestObject) (gen.GetModelCatalogEntryResponseObject, error) {
	e, err := a.ModelGateway.GetCatalogEntry(ctx, req.Provider, req.Model)
	if err != nil {
		return nil, err
	}
	return gen.GetModelCatalogEntry200JSONResponse(catalogEntryDTO(e)), nil
}

func (a *API) UpdateModelCatalogEntry(ctx context.Context, req gen.UpdateModelCatalogEntryRequestObject) (gen.UpdateModelCatalogEntryResponseObject, error) {
	e, err := requireBody(req.Body, func(b *gen.UpdateModelCatalogEntryRequest) (service.CatalogEntryView, error) {
		return a.ModelGateway.UpdateCatalogEntry(ctx, req.Provider, req.Model, service.CatalogEntryInput{
			NewBackendModel: b.BackendModel, NewBackendRouteRef: b.BackendRouteRef,
			ModelSlug: b.ModelSlug, DisplayName: b.DisplayName, ContextTokens: b.ContextTokens, Enabled: b.Enabled,
			Protocols: strsPtr(b.Protocols), Price: modelPriceIn(b.Price), ClearPrice: deref(b.ClearPrice),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelCatalogEntry200JSONResponse(catalogEntryDTO(e)), nil
}

func (a *API) DeleteModelCatalogEntry(ctx context.Context, req gen.DeleteModelCatalogEntryRequestObject) (gen.DeleteModelCatalogEntryResponseObject, error) {
	if err := a.ModelGateway.DeleteCatalogEntry(ctx, req.Provider, req.Model); err != nil {
		return nil, err
	}
	return gen.DeleteModelCatalogEntry204Response{}, nil
}

func gatewayProviderDTO(p *service.GatewayProvider) gen.ModelGatewayProvider {
	return gen.ModelGatewayProvider{
		Id: p.ID, PluginKey: gen.ModelGatewayProviderPluginKey(p.PluginKey), ProviderKind: gen.ModelGatewayProviderProviderKind(p.ProviderKind),
		PluginVersion: p.PluginVersion, Name: p.Name, Conversion: gen.ModelGatewayProviderConversion(p.Conversion), UpstreamProvider: gen.ModelGatewayProviderUpstreamProvider(p.UpstreamProvider),
		UpstreamBaseUrl: p.UpstreamBaseURL, UpstreamConfig: upstreamConfigDTO(p.UpstreamConfig), BaseApi: ptr(gen.ModelGatewayProviderBaseApi(p.BaseAPI)),
		ChatBaseUrl: optStr(p.ChatBaseURL), ResponsesBaseUrl: optStr(p.ResponsesBaseURL),
		AnthropicBaseUrl: optStr(p.AnthropicBaseURL), GeminiBaseUrl: optStr(p.GeminiBaseURL), ModelsUrl: optStr(p.ModelsURL),
		AuthHeader: ptr(gen.ModelGatewayProviderAuthHeader(p.AuthHeader)), FetchModels: ptr(p.FetchModels),
		BackendVersion: p.BackendVersion, InferenceBaseUrl: p.InferenceBaseURL,
		InferenceKeyLast4: p.InferenceKeyLast4, ManagementBaseUrl: p.ManagementBaseURL, ManagementKeyLast4: p.ManagementKeyLast4,
		ExternalScopeRef: p.ExternalScopeRef, Status: gen.ModelGatewayProviderStatus(p.Status),
		AllowedProjectIds: nonNil(p.AllowedProjectIDs), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		ModelSync: gen.ModelGatewayProviderModelSync(p.ModelSync), AutoDisableMissing: p.AutoDisableMissing,
		DisableOnEmptyList: p.DisableOnEmptyList, NotifyEmail: p.NotifyEmail,
		LastSyncedAt: p.LastSyncedAt, LastSyncResult: syncResult(p.LastSyncResult),
		EffortRounding: ptr(gen.ModelGatewayProviderEffortRounding(p.EffortRounding)), PriceRate: ptr(p.PriceRate), CountFree: ptr(p.CountFree),
		UseFirst: ptr(p.UseFirst), NoStandIn: ptr(p.NoStandIn),
		ManagementScope:    gen.ModelGatewayManagementScope(p.ManagementScope),
		ManagementIdentity: p.ManagementIdentity, ManagementResult: probeResult(p.ManagementResult),
		ManagementCheckedAt: p.ManagementCheckedAt, DedicatedAttestedAt: p.DedicatedAttestedAt, DedicatedAttestedBy: optStr(p.DedicatedAttestedBy),
		ReconcileQuotaPerUnit: &p.ReconcileQuotaPerUnit, ReconcileScope: ptr(gen.ModelGatewayProviderReconcileScope(p.ReconcileScope)),
		RotationDeleteOriginalKey: &p.RotationDeleteOriginalKey, SingleUpstreamAccount: &p.SingleUpstreamAccount,
	}
}

func probeResult(r string) gen.ModelGatewayManagementProbeResult {
	v := gen.ModelGatewayManagementProbeResult(r)
	if !v.Valid() {
		return gen.ModelGatewayManagementProbeResultInternal
	}
	return v
}

func upstreamConfigFromDTO(in *gen.ModelGatewayUpstreamConfig) *domain.UpstreamCloudConfig {
	if in == nil {
		return nil
	}
	var pluginOpts map[string]bool
	if in.PluginOptions != nil {
		pluginOpts = make(map[string]bool, len(*in.PluginOptions))
		for k, v := range *in.PluginOptions {
			pluginOpts[k] = v
		}
	}
	return &domain.UpstreamCloudConfig{
		AWSRegion:        deref(in.AwsRegion),
		AWSAuthMode:      enumStr(in.AwsAuthMode),
		AWSAPIMode:       enumStr(in.AwsApiMode),
		GCPProjectID:     deref(in.GcpProjectId),
		GCPLocation:      deref(in.GcpLocation),
		GCPPublisher:     enumStr(in.GcpPublisher),
		GCPAuthMode:      enumStr(in.GcpAuthMode),
		AzureAPIVersion:  deref(in.AzureApiVersion),
		AzureDeployment:  deref(in.AzureDeployment),
		PluginID:         deref(in.PluginId),
		PluginSpec:       deref(in.PluginSpec),
		PluginProviderID: deref(in.PluginProviderId),
		PluginNPM:        deref(in.PluginNpm),
		PluginOptions:    pluginOpts,
	}
}

func upstreamConfigDTO(c domain.UpstreamCloudConfig) *gen.ModelGatewayUpstreamConfig {
	if c.IsEmpty() {
		return nil
	}
	var pluginOpts *map[string]bool
	if len(c.PluginOptions) > 0 {
		cp := make(map[string]bool, len(c.PluginOptions))
		for k, v := range c.PluginOptions {
			cp[k] = v
		}
		pluginOpts = &cp
	}
	return &gen.ModelGatewayUpstreamConfig{
		AwsRegion:        optStr(c.AWSRegion),
		AwsAuthMode:      optEnum[gen.ModelGatewayUpstreamConfigAwsAuthMode](c.AWSAuthMode),
		AwsApiMode:       optEnum[gen.ModelGatewayUpstreamConfigAwsApiMode](c.AWSAPIMode),
		GcpProjectId:     optStr(c.GCPProjectID),
		GcpLocation:      optStr(c.GCPLocation),
		GcpPublisher:     optEnum[gen.ModelGatewayUpstreamConfigGcpPublisher](c.GCPPublisher),
		GcpAuthMode:      optEnum[gen.ModelGatewayUpstreamConfigGcpAuthMode](c.GCPAuthMode),
		AzureApiVersion:  optStr(c.AzureAPIVersion),
		AzureDeployment:  optStr(c.AzureDeployment),
		PluginId:         optStr(c.PluginID),
		PluginSpec:       optStr(c.PluginSpec),
		PluginProviderId: optStr(c.PluginProviderID),
		PluginNpm:        optStr(c.PluginNPM),
		PluginOptions:    pluginOpts,
	}
}

func (a *API) CheckModelGatewayProviderManagement(ctx context.Context, req gen.CheckModelGatewayProviderManagementRequestObject) (gen.CheckModelGatewayProviderManagementResponseObject, error) {
	p, err := a.ModelGateway.CheckManagement(requestContext(ctx), req.Provider)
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
	out := gen.ModelGatewayAccount{
		Id: v.ID, ProviderId: v.ProviderID, AccountLabel: v.AccountLabel, AuthKind: gen.ModelGatewayAccountAuthKind(v.AuthKind),
		Status: gen.ModelGatewayAccountStatus(v.Status), CredentialLast4: v.CredentialLast4, ExternalAccountRef: v.ExternalAccountRef,
		PlanType: optStr(v.PlanType), TokenExpiresAt: v.TokenExpiresAt, LastErrorCode: optStr(v.LastErrorCode),
		Limits:    gen.ModelGatewayAccountLimits{MaxConcurrency: v.Limits.MaxConcurrency, MaxRpm: v.Limits.MaxRPM},
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, ObservedAt: v.ObservedAt,
	}
	if v.QuotaSnapshot != nil {
		snap := &gen.SubscriptionQuotaSnapshot{
			PlanType:   optStr(v.QuotaSnapshot.PlanType),
			HasCredits: ptr(v.QuotaSnapshot.HasCredits),
		}
		if t, err := time.Parse(time.RFC3339, v.QuotaSnapshot.ObservedAt); err == nil {
			utc := t.UTC()
			snap.ObservedAt = &utc
		}
		if len(v.QuotaSnapshot.Windows) > 0 {
			wins := make([]gen.SubscriptionQuotaWindow, 0, len(v.QuotaSnapshot.Windows))
			for _, w := range v.QuotaSnapshot.Windows {
				gw := gen.SubscriptionQuotaWindow{
					Name:        w.Name,
					UsedPercent: w.UsedPercent,
					Unlimited:   ptr(w.Unlimited),
					HasCredits:  ptr(w.HasCredits),
					Aside:       ptr(w.Aside),
					Remaining:   w.Remaining,
					Entitlement: w.Entitlement,
				}
				if w.WindowSeconds > 0 {
					ws := w.WindowSeconds
					gw.WindowSeconds = &ws
				}
				if w.ResetsAt != "" {
					if rt, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil {
						utc := rt.UTC()
						gw.ResetsAt = &utc
					}
				}
				wins = append(wins, gw)
			}
			snap.Windows = &wins
		}
		out.QuotaSnapshot = snap
	}
	return out
}

func catalogEntryDTO(e service.CatalogEntryView) gen.ModelCatalogEntry {
	out := gen.ModelCatalogEntry{
		Id: e.ID, ProviderId: e.ProviderID, BackendModel: e.BackendModel, BackendRouteRef: e.BackendRouteRef, ModelSlug: e.ModelSlug,
		DisplayName: e.DisplayName, Protocols: typed[gen.ModelCatalogEntryProtocols](e.Protocols), ContextTokens: e.ContextTokens,
		PriceSource: optEnum[gen.ModelCatalogEntryPriceSource](e.PriceSource),
		Source:      gen.ModelCatalogEntrySource(e.Source), Enabled: e.Enabled, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt,
		DisabledReason: optEnum[gen.ModelCatalogEntryDisabledReason](e.DisabledReason),
	}
	if e.DisabledReason != "" {
		out.DisabledAt = e.DisabledAt
	}
	if p := e.Price; p != nil {
		out.Price = &gen.ModelPrice{
			Currency: ptr(gen.ModelPriceCurrency(p.Currency)), InputPerMtok: p.InputPerMTok, OutputPerMtok: p.OutputPerMTok,
			CacheReadPerMtok: optStr(p.CacheReadPerMTok), CacheWritePerMtok: optStr(p.CacheWritePerMTok),
			CacheWrite1hPerMtok: optStr(p.CacheWrite1hPerMTok),
		}
	}
	return out
}

func modelPriceIn(p *gen.ModelPrice) *domain.ModelPrice {
	if p == nil {
		return nil
	}
	return &domain.ModelPrice{
		Currency: enumStr(p.Currency), InputPerMTok: p.InputPerMtok, OutputPerMTok: p.OutputPerMtok,
		CacheReadPerMTok: deref(p.CacheReadPerMtok), CacheWritePerMTok: deref(p.CacheWritePerMtok),
		CacheWrite1hPerMTok: deref(p.CacheWrite1hPerMtok),
	}
}

func (a *API) GetModelGatewayProviderCapabilities(ctx context.Context, req gen.GetModelGatewayProviderCapabilitiesRequestObject) (gen.GetModelGatewayProviderCapabilitiesResponseObject, error) {
	c, err := a.ModelGateway.ProviderCapabilities(ctx, req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderCapabilities200JSONResponse{
		ProviderId: c.ProviderID, PluginKey: gen.ModelGatewayProviderCapabilitiesPluginKey(c.PluginKey), PluginVersion: c.PluginVersion,
		AvailableTiers: typed[gen.ModelGatewayManagementTier](c.AvailableTiers),
		Items: mapSlice(c.Items, func(it domain.ConnectionCapability) gen.ModelGatewayProviderCapability {
			return gen.ModelGatewayProviderCapability{
				Capability: it.Name, Status: gen.ModelGatewayProviderCapabilityStatus(it.Status),
				Tier: optEnum[gen.ModelGatewayManagementTier](it.Tier), Reason: optEnum[gen.ModelGatewayProviderCapabilityReason](it.Reason),
			}
		}),
	}, nil
}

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

func (a *API) GetModelGatewayProviderExternalQuota(ctx context.Context, req gen.GetModelGatewayProviderExternalQuotaRequestObject) (gen.GetModelGatewayProviderExternalQuotaResponseObject, error) {
	res, err := a.ModelGateway.ExternalQuota(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	quota, err := remarshalPtr[gen.ModelGatewayBackendQuota](res.Quota)
	if err != nil {
		return nil, err
	}
	userQuota, err := remarshalPtr[gen.ModelGatewayBackendQuota](res.UserQuota)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderExternalQuota200JSONResponse{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(),
		UserQuotaErrorClass: managementErrorClass(res.UserQuotaErrorClass), Quota: quota, UserQuota: userQuota,
	}, nil
}

func (a *API) GetModelGatewayProviderExternalUsage(ctx context.Context, req gen.GetModelGatewayProviderExternalUsageRequestObject) (gen.GetModelGatewayProviderExternalUsageResponseObject, error) {
	res, err := a.ModelGateway.ExternalUsage(requestContext(ctx), req.Provider, optDate(req.Params.From), optDate(req.Params.To), service.ExternalUsageFilter{
		RequestID: deref(req.Params.RequestId), TokenName: deref(req.Params.TokenName),
	})
	if err != nil {
		return nil, err
	}
	usage, err := remarshalPtr[gen.ModelGatewayBackendUsage](res.Usage)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderExternalUsage200JSONResponse{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(),
		RequestsErrorClass: managementErrorClass(res.RequestsErrorClass), Usage: usage,
	}, nil
}

func (a *API) GetModelGatewayProviderExternalPricing(ctx context.Context, req gen.GetModelGatewayProviderExternalPricingRequestObject) (gen.GetModelGatewayProviderExternalPricingResponseObject, error) {
	res, err := a.ModelGateway.ExternalPricing(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	pricing, err := remarshalPtr[gen.ModelGatewayBackendPricing](res.Pricing)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderExternalPricing200JSONResponse{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(), Pricing: pricing,
	}, nil
}

func (a *API) GetModelGatewayProviderExternalRoutes(ctx context.Context, req gen.GetModelGatewayProviderExternalRoutesRequestObject) (gen.GetModelGatewayProviderExternalRoutesResponseObject, error) {
	res, err := a.ModelGateway.ExternalRoutes(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	routes, err := remarshalPtr[gen.ModelGatewayBackendRoutes](res.Routes)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderExternalRoutes200JSONResponse{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(), Routes: routes,
	}, nil
}

func (a *API) GetModelGatewayProviderExternalAccounts(ctx context.Context, req gen.GetModelGatewayProviderExternalAccountsRequestObject) (gen.GetModelGatewayProviderExternalAccountsResponseObject, error) {
	res, err := a.ModelGateway.ExternalAccounts(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	accounts, err := remarshalPtr[gen.ModelGatewayBackendAccounts](res.Accounts)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderExternalAccounts200JSONResponse{
		Ok: res.OK, ErrorClass: managementErrorClass(res.ErrorClass), CheckedAt: res.CheckedAt.UTC(), Accounts: accounts,
	}, nil
}

func (a *API) GetModelGatewayProviderReconciliation(ctx context.Context, req gen.GetModelGatewayProviderReconciliationRequestObject) (gen.GetModelGatewayProviderReconciliationResponseObject, error) {
	rec, err := a.ModelGateway.Reconciliation(ctx, req.Provider, optDate(req.Params.From), optDate(req.Params.To))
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
		out.Report = &gen.ModelGatewayReconciliationReport{
			Source: gen.ModelGatewayReconciliationReportSource(rec.Meta.Source), ObservedAt: rec.Meta.ObservedAt.UTC(),
			Unit: gen.ModelGatewayReconciliationReportUnit(rec.Unit), ComparedSince: r.ComparedSince.UTC(), ComparedUntil: r.ComparedUntil.UTC(),
			CostCompared: r.CostCompared, LedgerTruncated: rec.LedgerTruncated, BackendTruncated: rec.BackendTruncated,
			DifferencesTruncated: r.DifferencesTruncated, BackendVersion: optStr(rec.Meta.BackendVersion),
			ReconcileScope: optEnum[gen.ModelGatewayReconciliationReportReconcileScope](rec.Scope), QuotaPerUnit: optStr(rec.QuotaPerUnit),
			Notes:    optTyped[gen.ModelGatewayReconciliationReportNotes](rec.Notes),
			Warnings: optTyped[gen.ModelGatewayReconciliationReportWarnings](rec.Meta.Warnings),
			Counts: gen.ModelGatewayReconciliationCounts{
				LedgerAttempts: r.Counts.LedgerAttempts, BackendRecords: r.Counts.BackendRecords, Matched: r.Counts.Matched,
				TokenMismatch: r.Counts.TokenMismatch, CostMismatch: r.Counts.CostMismatch, MissingOnBackend: r.Counts.MissingOnBackend,
				MissingInOpengent: r.Counts.MissingInOpenGent, Untraced: r.Counts.Untraced, NotBilled: r.Counts.NotBilled, NotCompared: r.Counts.NotCompared,
			},
			Differences: mapSlice(r.Differences, func(d domain.ReconcileDifference) gen.ModelGatewayReconciliationDifference {
				return gen.ModelGatewayReconciliationDifference{
					Kind: gen.ModelGatewayReconciliationDifferenceKind(d.Kind), BackendRequestId: d.BackendRequestID, At: d.At.UTC(),
					AttemptId: optStr(d.AttemptID), RequestId: optStr(d.RequestID), Model: optStr(d.Model),
					Ledger: reconcileFigures(d.Ledger), Backend: reconcileFigures(d.Backend),
				}
			}),
		}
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
	return gen.ModelGatewayOperation{
		Id: op.ID, ProviderId: op.ProviderID, Type: gen.ModelGatewayOperationType(op.Type), Status: gen.ModelGatewayOperationStatus(op.Status),
		ErrorCode: op.ErrorCode, CreatedAt: op.CreatedAt, Warnings: typed[gen.ModelGatewayOperationWarnings](op.Warnings),
		StartedAt: op.StartedAt, FinishedAt: op.FinishedAt,
	}
}

func (a *API) RotateModelGatewayProviderInferenceKey(ctx context.Context, req gen.RotateModelGatewayProviderInferenceKeyRequestObject) (gen.RotateModelGatewayProviderInferenceKeyResponseObject, error) {
	op, err := a.ModelGateway.RotateInferenceKey(requestContext(ctx), req.Provider)
	if err != nil {
		return nil, err
	}
	return gen.RotateModelGatewayProviderInferenceKey202JSONResponse(gatewayOperationView(op)), nil
}

func (a *API) GetModelGatewayOperation(ctx context.Context, req gen.GetModelGatewayOperationRequestObject) (gen.GetModelGatewayOperationResponseObject, error) {
	op, err := a.ModelGateway.GetOperation(ctx, req.Operation)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayOperation200JSONResponse(gatewayOperationView(op)), nil
}

func (a *API) ListModelGatewayProviderOperations(ctx context.Context, req gen.ListModelGatewayProviderOperationsRequestObject) (gen.ListModelGatewayProviderOperationsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.ModelGateway.ListProviderOperations(ctx, req.Provider, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayProviderOperations200JSONResponse{
		Items: mapSlice(page.Items, gatewayOperationView), NextPageToken: optStr(page.NextPageToken),
	}, nil
}
