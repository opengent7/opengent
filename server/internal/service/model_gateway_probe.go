package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 控制面无外部出站路径且不持有上游凭据，连接测试与目录拉取均经 Gateway 执行。
type ModelConnectionTester interface {
	TestModelConnection(ctx context.Context, tenantID, providerID string) (gateway.ConnectionTestResult, error)
	ListUpstreamModels(ctx context.Context, tenantID, providerID string) (gateway.ModelDiscoveryResult, error)
}

type ModelProbeClient interface {
	DetectProtocols(ctx context.Context, req gateway.ProtocolDetectRequest) (gateway.ProtocolDetectResult, error)
	FetchUpstreamModels(ctx context.Context, req gateway.FetchModelsRequest) (gateway.ModelDiscoveryResult, error)
}

type ProbeLimiter interface {
	AllowN(ctx context.Context, tenantID string, cost int) (bool, time.Duration, error)
}

type memoryProbeLimiter struct{ mem *ratelimit.Memory }

func (l memoryProbeLimiter) AllowN(_ context.Context, tenantID string, cost int) (bool, time.Duration, error) {
	ok, retry := l.mem.AllowN(tenantID, cost)
	return ok, retry, nil
}

type PGProbeLimiter struct {
	store  Store
	limit  int
	period time.Duration
	clock  clock.Clock
}

func NewPGProbeLimiter(s Store, clk clock.Clock) *PGProbeLimiter {
	if clk == nil {
		clk = clock.Real{}
	}
	return &PGProbeLimiter{store: s, limit: probeRateLimitPerMinute, period: time.Minute, clock: clk}
}

func (l *PGProbeLimiter) AllowN(ctx context.Context, tenantID string, cost int) (bool, time.Duration, error) {
	if cost <= 0 {
		cost = 1
	}
	if cost > l.limit {
		return false, l.period, nil
	}
	now := l.clock.Now().UTC()
	var allowed bool
	var retry time.Duration
	err := l.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		// Ensure the tenant bucket row exists first so concurrent first-ever requests serialize on FOR UPDATE.
		if err := q.EnsureModelGatewayProbeBucket(ctx, sqlc.EnsureModelGatewayProbeBucketParams{
			TenantID:    tenantID,
			WindowStart: ts(time.Unix(0, 0).UTC()),
		}); err != nil {
			return err
		}
		row, err := q.GetModelGatewayProbeBucketForUpdate(ctx, tenantID)
		if err != nil {
			return err
		}
		if !row.WindowStart.Valid || now.Sub(row.WindowStart.Time) >= l.period {
			if err := q.UpsertModelGatewayProbeBucket(ctx, sqlc.UpsertModelGatewayProbeBucketParams{
				TenantID: tenantID, WindowStart: ts(now), UsedCount: int32(cost), UpdatedAt: ts(now), //nolint:gosec // cost <= limit
			}); err != nil {
				return err
			}
			allowed = true
			return nil
		}
		used := int(row.UsedCount)
		if used+cost > l.limit {
			retry = row.WindowStart.Time.Add(l.period).Sub(now)
			if retry < 0 {
				retry = 0
			}
			allowed = false
			return nil
		}
		if err := q.UpsertModelGatewayProbeBucket(ctx, sqlc.UpsertModelGatewayProbeBucketParams{
			TenantID: tenantID, WindowStart: row.WindowStart, UsedCount: int32(used + cost), UpdatedAt: ts(now), //nolint:gosec // bounded by limit
		}); err != nil {
			return err
		}
		allowed = true
		return nil
	})
	return allowed, retry, err
}

func (s *ModelGatewayService) WithProbeClient(p ModelProbeClient) *ModelGatewayService {
	s.prober = p
	return s
}

func (s *ModelGatewayService) WithProbeLimiter(l ProbeLimiter) *ModelGatewayService {
	s.probeLimiter = l
	return s
}

func (s *ModelGatewayService) probeClient() ModelProbeClient {
	if s.prober != nil {
		return s.prober
	}
	if p, ok := s.tester.(ModelProbeClient); ok {
		return p
	}
	return nil
}

const probeRateLimitPerMinute = 10

func (s *ModelGatewayService) allowProbe(ctx context.Context, tenantID string, cost int) error {
	if s.probeLimiter == nil {
		s.probeLimitOnce.Do(func() {
			clk := s.clock
			if clk == nil {
				clk = clock.Real{}
			}
			s.probeLimiter = memoryProbeLimiter{mem: ratelimit.NewMemory(probeRateLimitPerMinute, time.Minute, clk)}
		})
	}
	ok, retry, err := s.probeLimiter.AllowN(ctx, tenantID, cost)
	if err != nil {
		return fmt.Errorf("model gateway probe rate limit: %w", err)
	}
	if !ok {
		return errs.New(errs.CodeRateLimited, "too many model gateway probe requests; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	return nil
}

func (s *ModelGatewayService) ListPresets(ctx context.Context) ([]domain.GatewayPreset, error) {
	if _, _, err := tenantAuth(ctx, authz.ModelGatewayManage); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return domain.GatewayPresets(), nil
}

func (s *ModelGatewayService) WithConnectionTester(t ModelConnectionTester) *ModelGatewayService {
	s.tester = t
	return s
}

var errGatewayTestUnavailable = errs.New(errs.CodeUnavailable, "the model gateway is not available for connection tests or model discovery")

func (s *ModelGatewayService) recordProviderAudit(ctx context.Context, scope store.Scope, action, resourceID string, params map[string]any) error {
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_gateway_provider", ResourceID: resourceID, Params: params,
		})
	}); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

// 审计严禁含凭据与上游信息；上游失败经结果返回，仅网关不可达报错。
func (s *ModelGatewayService) TestProvider(ctx context.Context, id string) (gateway.ConnectionTestResult, error) {
	var out gateway.ConnectionTestResult
	tenantID, scope, _, err := s.beforeGatewayCall(ctx, id)
	if err != nil {
		return out, err
	}
	out, err = s.tester.TestModelConnection(ctx, tenantID, id)
	if err := gatewayCallError(err); err != nil {
		return gateway.ConnectionTestResult{}, err
	}
	params := map[string]any{"ok": out.OK, "latency_ms": out.LatencyMS}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.recordProviderAudit(ctx, scope, "testModelGatewayProvider", id, params); err != nil {
		return gateway.ConnectionTestResult{}, err
	}
	return out, nil
}

// 审计严禁含模型 ID、凭据与上游信息；上游失败经 ErrorClass 返回。
func (s *ModelGatewayService) ListUpstreamModels(ctx context.Context, id string) (gateway.ModelDiscoveryResult, error) {
	var out gateway.ModelDiscoveryResult
	tenantID, scope, prov, err := s.beforeGatewayCall(ctx, id)
	if err != nil {
		return out, err
	}
	if prov.ID != "" && !prov.FetchModels {
		return out, errs.New(errs.CodeInvalidState, "upstream model fetching is disabled for this provider")
	}
	out, err = s.tester.ListUpstreamModels(ctx, tenantID, id)
	if err := gatewayCallError(err); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	params := map[string]any{"models": len(out.Models), "truncated": out.Truncated}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.recordProviderAudit(ctx, scope, "listModelGatewayProviderUpstreamModels", id, params); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	return out, nil
}

type transientProbeCleared struct {
	base, chat, responses, anthropic, gemini, models bool
}

func (s *ModelGatewayService) prepareTransientProbe(
	ctx context.Context, providerID, apiKey string,
	upstreamProvider *string, upstreamConfig *domain.UpstreamCloudConfig,
	baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL *string,
	cleared transientProbeCleared,
	baseAPI, authHeader string, cost int, nativeErrMsg string, requireFetchModels bool,
	extraCheck func() error,
) (store.Scope, ModelProbeClient, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return store.Scope{}, nil, err
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return store.Scope{}, nil, fmt.Errorf("model gateway: %w", err)
	}
	prober := s.probeClient()
	if prober == nil {
		return store.Scope{}, nil, errGatewayTestUnavailable
	}
	if err := validateProbeInputs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, baseAPI, authHeader, apiKey); err != nil {
		return store.Scope{}, nil, err
	}
	reqUp := ""
	if upstreamProvider != nil {
		reqUp = strings.TrimSpace(*upstreamProvider)
		*upstreamProvider = reqUp
	}
	if providerID == "" && (reqUp != "" || (upstreamConfig != nil && !upstreamConfig.IsEmpty())) {
		if upstreamConfig != nil {
			norm, nerr := upstreamConfig.Normalize(reqUp)
			if nerr != nil {
				return store.Scope{}, nil, gatewayFieldErr(nerr)
			}
			*upstreamConfig = norm
		}
	}
	if extraCheck != nil {
		if err := extraCheck(); err != nil {
			return store.Scope{}, nil, err
		}
	}
	if err := s.allowProbe(ctx, sc.TenantID, cost); err != nil {
		return store.Scope{}, nil, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if err := checkGatewayPlugin(ctx, q, sc.TenantID, domain.GatewayPluginOpenGent, s.failedPlugins); err != nil {
			return err
		}
		if providerID == "" {
			return nil
		}
		prov, err := loadGatewayProvider(ctx, q, sc.TenantID, providerID, false)
		if err != nil {
			return err
		}
		if prov.ProviderKind != domain.GatewayKindNative {
			return invalidArgument("provider_id", errors.New(nativeErrMsg))
		}
		if requireFetchModels && !prov.FetchModels && !domain.IsCloudUpstreamProvider(prov.UpstreamProvider) {
			return errs.New(errs.CodeInvalidState, "upstream model fetching is disabled for this provider")
		}
		effUp := reqUp
		if effUp == "" {
			effUp = prov.UpstreamProvider
		}
		if upstreamConfig != nil && !upstreamConfig.IsEmpty() {
			norm, nerr := upstreamConfig.Normalize(effUp)
			if nerr != nil {
				return gatewayFieldErr(nerr)
			}
			*upstreamConfig = norm
		}
		if apiKey == "" {
			if prov.Status != domain.GatewayStatusActive {
				return errs.New(errs.CodeInvalidState, "the provider is disabled; enable it or provide a transient api_key")
			}
			// D-150: 无论交互会话还是 API Token，复用已存只写凭据执行探测均须严格受限于原已授权目标集合。
			if reqUp != "" && reqUp != prov.UpstreamProvider {
				return errs.New(errs.CodeCredentialRebindRequired, "cannot override upstream_provider while reusing saved credentials; provide a transient api_key").
					WithDetails(map[string]any{"fields": []string{"api_key"}, "reason": "destination_changed"})
			}
			if !probeDestinationAuthorized(prov, upstreamConfig, baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, cleared) {
				return errs.New(errs.CodeCredentialRebindRequired, "probing a different backend destination with saved credentials is not allowed; provide a transient api_key").
					WithDetails(map[string]any{"fields": []string{"api_key"}, "reason": "destination_changed"})
			}
		}
		return nil
	}); err != nil {
		return store.Scope{}, nil, fmt.Errorf("model gateway: %w", err)
	}
	return scope, prober, nil
}

// 瞬态 API Key 仅在内存中转发给 Gateway，严禁落盘或写入日志/审计；按租户限流。
func (s *ModelGatewayService) DetectProtocols(ctx context.Context, req gateway.ProtocolDetectRequest) (gateway.ProtocolDetectResult, error) {
	cost := 1
	if req.PerModel && len(req.Models) > 0 {
		cost = min(max(len(req.Models)/2, 2), 5)
	}
	scope, prober, err := s.prepareTransientProbe(
		ctx, req.ProviderID, req.APIKey,
		&req.UpstreamProvider, &req.UpstreamConfig,
		&req.BaseURL, &req.ChatBaseURL, &req.ResponsesBaseURL, &req.AnthropicBaseURL, &req.GeminiBaseURL, &req.ModelsURL,
		transientProbeCleared{
			base: req.BaseURLCleared, chat: req.ChatBaseURLCleared, responses: req.ResponsesBaseURLCleared,
			anthropic: req.AnthropicBaseURLCleared, gemini: req.GeminiBaseURLCleared, models: req.ModelsURLCleared,
		},
		req.BaseAPI, req.AuthHeader, cost,
		"protocol detection is only supported for opengent native providers", false,
		func() error {
			if len(req.Models) > gateway.MaxProbeModels {
				return invalidArgument("models", fmt.Errorf("at most %d models can be probed per request", gateway.MaxProbeModels))
			}
			return nil
		},
	)
	if err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	req.TenantID = scope.TenantID
	out, err := prober.DetectProtocols(ctx, req)
	req.APIKey = ""
	if err := gatewayCallError(err); err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	okCount := 0
	var errorClasses []string
	for _, r := range out.Results {
		if r.OK {
			okCount++
		} else if r.ErrorClass != "" && !slices.Contains(errorClasses, r.ErrorClass) {
			errorClasses = append(errorClasses, r.ErrorClass)
		}
	}
	contacted := out.ContactedHosts
	if contacted == nil {
		contacted = []string{}
	}
	params := map[string]any{"hosts": contacted, "protocols_ok": okCount, "per_model": req.PerModel, "matrix_rows": len(out.ModelMatrix)}
	if len(errorClasses) > 0 {
		params["error_classes"] = errorClasses
	}
	if err := s.recordProviderAudit(ctx, scope, "detectModelGatewayProtocols", firstNonEmpty(req.ProviderID, scope.TenantID), params); err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	return out, nil
}

// 瞬态 API Key 仅在内存中转发给 Gateway，严禁落盘或写入日志/审计；按租户限流。
func (s *ModelGatewayService) FetchUpstreamModels(ctx context.Context, req gateway.FetchModelsRequest) (gateway.ModelDiscoveryResult, error) {
	scope, prober, err := s.prepareTransientProbe(
		ctx, req.ProviderID, req.APIKey,
		&req.UpstreamProvider, &req.UpstreamConfig,
		&req.BaseURL, &req.ChatBaseURL, &req.ResponsesBaseURL, &req.AnthropicBaseURL, &req.GeminiBaseURL, &req.ModelsURL,
		transientProbeCleared{
			base: req.BaseURLCleared, chat: req.ChatBaseURLCleared, responses: req.ResponsesBaseURLCleared,
			anthropic: req.AnthropicBaseURLCleared, gemini: req.GeminiBaseURLCleared, models: req.ModelsURLCleared,
		},
		req.BaseAPI, req.AuthHeader, 1,
		"transient model fetch is only supported for opengent native providers", true, nil,
	)
	if err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	req.TenantID = scope.TenantID
	out, err := prober.FetchUpstreamModels(ctx, req)
	req.APIKey = ""
	if err := gatewayCallError(err); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	contacted := out.ContactedHosts
	if contacted == nil {
		contacted = []string{}
	}
	params := map[string]any{"hosts": contacted, "models": len(out.Models), "truncated": out.Truncated}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.recordProviderAudit(ctx, scope, "fetchModelGatewayUpstreamModels", firstNonEmpty(req.ProviderID, scope.TenantID), params); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	return out, nil
}

func validateProbeInputs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL *string, baseAPI, authHeader, apiKey string) error {
	for field, ptr := range map[string]*string{
		"base_url": baseURL, "chat_base_url": chatURL, "responses_base_url": responsesURL,
		"anthropic_base_url": anthropicURL, "gemini_base_url": geminiURL, "models_url": modelsURL,
	} {
		if ptr == nil || strings.TrimSpace(*ptr) == "" {
			continue
		}
		norm, err := domain.NormalizeGatewayURL(*ptr)
		if err != nil {
			return invalidArgument(field, err)
		}
		*ptr = norm
	}
	if baseAPI != "" && !domain.ValidGatewayProtocol(baseAPI) {
		return invalidArgument("base_api", errors.New("must be anthropic, chat, responses or gemini"))
	}
	switch authHeader {
	case "", domain.GatewayAuthHeaderXAPIKey, domain.GatewayAuthHeaderXGoogAPIKey, domain.GatewayAuthHeaderBearer, domain.GatewayAuthHeaderAPIKey, domain.GatewayAuthHeaderBoth:
	default:
		return invalidArgument("auth_header", errors.New("must be empty, x-api-key, x-goog-api-key, bearer, api-key or both"))
	}
	if apiKey != "" {
		if err := domain.ValidateAPIKey(apiKey); err != nil {
			return invalidArgument("api_key", err)
		}
	}
	return nil
}

func auditURLHost(raw string) string {
	return domain.BackendHostKey(raw)
}

func savedProviderURLSet(p sqlc.ModelGatewayProvider) domain.SavedProviderURLSet {
	return domain.SavedProviderURLSet{
		UpstreamProvider: p.UpstreamProvider,
		UpstreamBaseURL:  p.UpstreamBaseUrl,
		ChatBaseURL:      p.ChatBaseUrl,
		ResponsesBaseURL: p.ResponsesBaseUrl,
		AnthropicBaseURL: p.AnthropicBaseUrl,
		GeminiBaseURL:    p.GeminiBaseUrl,
		ModelsURL:        p.ModelsUrl,
	}
}

func probeDestinationAuthorized(
	prov sqlc.ModelGatewayProvider,
	upstreamConfig *domain.UpstreamCloudConfig,
	baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL *string,
	cleared transientProbeCleared,
) bool {
	savedDests, savedOK := nativeProviderDestinations(prov)
	if !savedOK {
		return false
	}
	curCloud, _ := domain.ParseUpstreamCloudConfig(prov.UpstreamConfig)
	mergedCloud := curCloud
	if upstreamConfig != nil && !upstreamConfig.IsEmpty() {
		mergedCloud = *upstreamConfig
	}
	mergeField := func(req *string, orig string, isCleared bool) string {
		if req != nil && strings.TrimSpace(*req) != "" {
			return strings.TrimSpace(*req)
		}
		if isCleared {
			return ""
		}
		return orig
	}
	anyProtoCleared := cleared.chat || cleared.responses || cleared.anthropic || cleared.gemini
	effBase := mergeField(baseURL, prov.UpstreamBaseUrl, cleared.base || anyProtoCleared)
	effChat := mergeField(chatURL, prov.ChatBaseUrl, cleared.chat)
	effResp := mergeField(responsesURL, prov.ResponsesBaseUrl, cleared.responses)
	effAnth := mergeField(anthropicURL, prov.AnthropicBaseUrl, cleared.anthropic)
	effGem := mergeField(geminiURL, prov.GeminiBaseUrl, cleared.gemini)
	effModels := mergeField(modelsURL, prov.ModelsUrl, cleared.models)

	var proposed []string
	addDest := func(raw string, isCatalog bool) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return true
		}
		var (
			k  string
			ok bool
		)
		if isCatalog {
			k, ok = domain.CatalogDestinationKey(raw)
			if ok && prov.UpstreamProvider == domain.UpstreamVertex && strings.TrimSpace(mergedCloud.GCPProjectID) != "" {
				k += "/projects/" + strings.TrimSpace(mergedCloud.GCPProjectID)
			}
		} else {
			k, ok = domain.UpstreamDestinationKey(raw, prov.UpstreamProvider, mergedCloud)
		}
		if !ok {
			return false
		}
		if !slices.Contains(proposed, k) {
			proposed = append(proposed, k)
		}
		return true
	}
	// 逐个校验显式与合并后的 URL（包括 base_url 推导路径、按协议 URL 与自定义 models_url）。
	for _, raw := range []string{effBase, effChat, effResp, effAnth, effGem} {
		if !addDest(raw, false) {
			return false
		}
	}
	if !addDest(effModels, true) {
		return false
	}
	// 同时校验合并后整体规格的最终有效目标（捕获清空全部 URL 后回落至官方/云默认端点的场景）。
	effSet := domain.SavedProviderURLSet{
		UpstreamProvider: prov.UpstreamProvider,
		UpstreamBaseURL:  effBase,
		ChatBaseURL:      effChat,
		ResponsesBaseURL: effResp,
		AnthropicBaseURL: effAnth,
		GeminiBaseURL:    effGem,
		ModelsURL:        effModels,
	}
	if specDests, ok := domain.NativeProviderDestinationKeys(effSet, mergedCloud); ok {
		for _, k := range specDests {
			if !slices.Contains(proposed, k) {
				proposed = append(proposed, k)
			}
		}
	} else if len(proposed) == 0 {
		return false
	}
	return domain.AuthorizeCredentialDestinations(savedDests, proposed)
}

func (s *ModelGatewayService) beforeGatewayCall(ctx context.Context, id string) (string, store.Scope, sqlc.ModelGatewayProvider, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return "", store.Scope{}, sqlc.ModelGatewayProvider{}, err
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return "", store.Scope{}, sqlc.ModelGatewayProvider{}, fmt.Errorf("model gateway: %w", err)
	}
	if s.tester == nil {
		return "", store.Scope{}, sqlc.ModelGatewayProvider{}, errGatewayTestUnavailable
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var prov sqlc.ModelGatewayProvider
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var loadErr error
		prov, loadErr = loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		return loadErr
	}); err != nil {
		return "", store.Scope{}, sqlc.ModelGatewayProvider{}, fmt.Errorf("model gateway: %w", err)
	}
	return sc.TenantID, scope, prov, nil
}

func gatewayCallError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gateway.ErrGatewayReplicaMismatch):
		return errs.Wrap(errs.CodeUnavailable, errGatewayTestUnavailable.Message, err)
	case errors.Is(err, gateway.ErrModelConnectionNotFound):
		return errs.NotFound("model gateway provider")
	case errors.Is(err, gateway.ErrRouteRevisionConflict):
		return errs.New(errs.CodeConflict, "published revision changed; refresh health view and retry").
			WithDetails(map[string]any{"reason": "revision_changed"})
	case errors.Is(err, gateway.ErrGatewayInstanceConflict):
		return errs.New(errs.CodeConflict, "gateway replica changed; refresh health view and retry").
			WithDetails(map[string]any{"reason": "gateway_instance_changed"})
	default:
		return errs.Wrap(errs.CodeUnavailable, errGatewayTestUnavailable.Message, err)
	}
}
