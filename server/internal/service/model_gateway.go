package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelGatewayService struct {
	store               Store
	audit               *audit.Recorder
	box                 *secret.Box
	tester              ModelConnectionTester
	prober              ModelProbeClient
	probeLimitOnce      sync.Once
	probeLimiter        ProbeLimiter
	manager             ModelManagementReader
	catalog             map[string]catalog.Entry
	notifier            *notify.Notifier
	clock               clock.Clock
	syncInterval        time.Duration
	backendCostInterval time.Duration
	logger              *slog.Logger
	failedPlugins       []string
	instanceSync        CapabilitySyncer
	autoGroups          AutoGroupReconciler
	bundledKeys         []string
	opQueue             ModelGatewayOperationQueue
	alerts              AlertEmitter
}

func (s *ModelGatewayService) SetAlertEmitter(a AlertEmitter) {
	s.alerts = a
}

func (s *ModelGatewayService) SetAutoGroupReconciler(r AutoGroupReconciler) {
	s.autoGroups = r
}

func (s *ModelGatewayService) reconcileAutoGroupsBestEffort(ctx context.Context) {
	if s.autoGroups == nil {
		return
	}
	reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := s.autoGroups.ReconcileAutoGroupsIfEnabled(reconcileCtx); err != nil {
		s.log().WarnContext(reconcileCtx, "auto-group reconciliation failed", "error", err)
	}
}

func (s *ModelGatewayService) WithPluginIntegrityFailures(keys []string) *ModelGatewayService {
	s.failedPlugins = slices.Clone(keys)
	return s
}

func NewModelGatewayService(s Store, rec *audit.Recorder, box *secret.Box) *ModelGatewayService {
	return &ModelGatewayService{store: s, audit: rec, box: box}
}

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

func (s *ModelGatewayService) prepareTransientProbe(
	ctx context.Context, providerID, apiKey string,
	upstreamProvider *string, upstreamConfig *domain.UpstreamCloudConfig,
	baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL *string,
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
			if reqUp != "" && reqUp != prov.UpstreamProvider {
				return invalidArgument("upstream_provider", errors.New("cannot override upstream_provider while reusing saved credentials; provide a transient api_key"))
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

func gatewayFieldErr(err error) error {
	var fe *domain.GatewayFieldError
	if errors.As(err, &fe) {
		return invalidArgument(fe.Field, err)
	}
	return err
}

func withGatewayAction(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	return withTenantAction(ctx, st, action, func(q *sqlc.Queries, sc store.Scope, _ authz.Principal) error {
		return fn(q, sc.TenantID, sc.UserID)
	})
}

func withGatewayChange(ctx context.Context, st Store, syncer CapabilitySyncer, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	return withTenantTx(ctx, st, action, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		if err := fn(q, sc.TenantID, sc.UserID); err != nil {
			return err
		}
		if syncer == nil {
			return nil
		}
		return syncer.EnqueueCapabilitySync(ctx, tx, sc.TenantID, "")
	})
}

func (s *ModelGatewayService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, fn); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, userID string) error {
		// Enforce single per-tenant lock order: tenant route/auto-group advisory lock -> provider/catalog rows -> route groups.
		if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
			return err
		}
		return fn(q, tenantID, userID)
	}); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model gateway: %w", errs.Wrap(errs.CodeUnavailable, "model gateway configuration is busy; retry shortly", err))
		}
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

func gatewaySecretName(ownerID, purpose string) string { return ownerID + "." + purpose }

func (s *ModelGatewayService) newGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value string) (string, error) {
	return s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, ownerID, purpose, value, secret.Last4(value))
}

func (s *ModelGatewayService) newGatewaySecretWithLast4(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value, last4 string) (string, error) {
	id := ids.New(ids.Secret)
	enc, err := sealSecret(s.box, tenantID, id, value)
	if err != nil {
		return "", fmt.Errorf("seal model gateway secret %s: %w", id, err)
	}
	if _, err := q.CreateModelGatewaySecret(ctx, sqlc.CreateModelGatewaySecretParams{
		ID: id, TenantID: tenantID, Name: gatewaySecretName(ownerID, purpose), Description: "managed by the model gateway",
		ValueEnc: enc, Last4: last4, CreatedBy: pgtype.Text{String: userID, Valid: userID != ""}, Purpose: purpose,
	}); err != nil {
		return "", fmt.Errorf("create model gateway secret %s: %w", id, err)
	}
	return id, s.audit.Record(ctx, q, audit.Entry{
		Action: "createSecret", ResourceType: "secret", ResourceID: id,
		Params: map[string]any{"scope": domain.SecretScopeTenant, "type": domain.SecretTypeAPIKey, "purpose": purpose, "owner_id": ownerID},
	})
}

func (s *ModelGatewayService) rotateGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value string) error {
	return s.rotateGatewaySecretWithLast4(ctx, q, tenantID, secretID, purpose, value, secret.Last4(value))
}

func (s *ModelGatewayService) rotateGatewaySecretWithLast4(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value, last4 string) error {
	enc, err := sealSecret(s.box, tenantID, secretID, value)
	if err != nil {
		return err
	}
	if _, err := q.RotateModelGatewaySecret(ctx, sqlc.RotateModelGatewaySecretParams{
		TenantID: tenantID, ID: secretID, Purpose: purpose, ValueEnc: enc, Last4: last4,
	}); err != nil {
		return fmt.Errorf("rotate secret %s: %w", secretID, err)
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "updateSecret", ResourceType: "secret", ResourceID: secretID,
		Params: map[string]any{"purpose": purpose, "value_rotated": true},
	})
}

func (s *ModelGatewayService) deleteGatewaySecrets(ctx context.Context, q *sqlc.Queries, tenantID string, secretIDs ...string) error {
	for _, id := range secretIDs {
		if id == "" {
			continue
		}
		if _, err := q.DeleteModelGatewaySecret(ctx, sqlc.DeleteModelGatewaySecretParams{TenantID: tenantID, ID: id}); err != nil {
			return fmt.Errorf("delete secret %s: %w", id, err)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "deleteSecret", ResourceType: "secret", ResourceID: id}); err != nil {
			return err
		}
	}
	return nil
}

func secretLast4(ctx context.Context, q *sqlc.Queries, tenantID string, id pgtype.Text) (string, error) {
	if !id.Valid {
		return "", nil
	}
	l4, err := q.GetModelGatewaySecretLast4(ctx, sqlc.GetModelGatewaySecretLast4Params{TenantID: tenantID, ID: id.String})
	if err != nil {
		return "", fmt.Errorf("load secret %s: %w", id.String, err)
	}
	return l4, nil
}

func gatewayProviderView(ctx context.Context, q *sqlc.Queries, p sqlc.ModelGatewayProvider) (*GatewayProvider, error) {
	inference, err := secretLast4(ctx, q, p.TenantID, p.InferenceSecretID)
	if err != nil {
		return nil, err
	}
	management, err := secretLast4(ctx, q, p.TenantID, p.ManagementSecretID)
	if err != nil {
		return nil, err
	}
	return newGatewayProvider(p, inference, management), nil
}

func loadGatewayProvider(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelGatewayProvider, error) {
	var p sqlc.ModelGatewayProvider
	var err error
	if forUpdate {
		p, err = q.GetModelGatewayProviderForUpdate(ctx, sqlc.GetModelGatewayProviderForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		p, err = q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: tenantID, ID: id})
	}
	return p, notFoundOrWrap(err, "model gateway provider", "load model gateway provider "+id)
}

type GatewayProviderInput struct {
	PluginKey, UpstreamProvider string
	Conversion                  *string
	Name                        *string
	UpstreamBaseURL             *string
	UpstreamConfig              *domain.UpstreamCloudConfig
	BaseAPI                     *string
	ChatBaseURL                 *string
	ResponsesBaseURL            *string
	AnthropicBaseURL            *string
	GeminiBaseURL               *string
	ModelsURL                   *string
	AuthHeader                  *string
	FetchModels                 *bool
	Accounts                    []GatewayAccountInput
	Models                      []CatalogEntryInput
	BackendVersion              *string
	InferenceBaseURL            *string
	InferenceAPIKey             *string
	ManagementBaseURL           *string
	ManagementAPIKey            *string
	ExternalScopeRef            *string
	Status                      *string
	AllowedProjectIDs           *[]string
	ModelSync                   *string
	AutoDisableMissing          *bool
	DisableOnEmptyList          *bool
	NotifyEmail                 *bool
	EffortRounding              *string
	PriceRate                   *float64
	CountFree                   *bool
	ManagementScope             *string
	DedicatedAttestation        *string
	ReconcileQuotaPerUnit       *bool
	ReconcileScope              *string
	RotationDeleteOriginalKey   *bool
	SingleUpstreamAccount       *bool
}

func (in GatewayProviderInput) managementOptions(cur domain.ConnectionManagementOptions) domain.ConnectionManagementOptions {
	if in.ReconcileQuotaPerUnit != nil {
		cur.ReconcileQuotaPerUnit = *in.ReconcileQuotaPerUnit
	}
	if in.ReconcileScope != nil {
		cur.ReconcileScope = *in.ReconcileScope
	}
	if in.RotationDeleteOriginalKey != nil {
		cur.RotationDeleteOriginalKey = *in.RotationDeleteOriginalKey
	}
	return cur
}

func providerManagementOptions(p sqlc.ModelGatewayProvider) domain.ConnectionManagementOptions {
	return domain.ConnectionManagementOptions{
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope, RotationDeleteOriginalKey: p.RotationDeleteOriginalKey,
	}
}

func setManagementOptions(ctx context.Context, q *sqlc.Queries, tenantID, id string, cur, next domain.ConnectionManagementOptions, changed map[string]any) (sqlc.ModelGatewayProvider, error) {
	if next.ReconcileQuotaPerUnit != cur.ReconcileQuotaPerUnit {
		changed["reconcile_quota_per_unit"] = next.ReconcileQuotaPerUnit
	}
	if next.ReconcileScope != cur.ReconcileScope {
		changed["reconcile_scope"] = next.ReconcileScope
	}
	if next.RotationDeleteOriginalKey != cur.RotationDeleteOriginalKey {
		changed["rotation_delete_original_key"] = next.RotationDeleteOriginalKey
	}
	return q.SetModelGatewayProviderManagementOptions(ctx, sqlc.SetModelGatewayProviderManagementOptionsParams{
		TenantID: tenantID, ID: id, ReconcileQuotaPerUnit: next.ReconcileQuotaPerUnit, ReconcileScope: next.ReconcileScope,
		RotationDeleteOriginalKey: next.RotationDeleteOriginalKey,
	})
}

// 仅 New API/Sub2API 外部连接允许开启（CLIProxyAPI 会丢弃 previous_response_id）。
func checkSingleUpstreamAccount(v *bool, kind, pluginKey string) error {
	if v == nil || !*v || (kind == domain.GatewayKindExternal && domain.SingleUpstreamAccountPlugin(pluginKey)) {
		return nil
	}
	return invalidArgument("single_upstream_account", errors.New("only New API and Sub2API connections can attest a single upstream account"))
}

func validKeys(in GatewayProviderInput) error {
	for field, k := range map[string]*string{"inference_api_key": in.InferenceAPIKey, "management_api_key": in.ManagementAPIKey} {
		if k != nil {
			if err := domain.ValidateAPIKey(*k); err != nil {
				return invalidArgument(field, err)
			}
		}
	}
	if in.Status != nil {
		if err := domain.ValidateGatewayStatus(*in.Status); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.ModelSync != nil {
		if err := domain.ValidateModelSync(*in.ModelSync); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.EffortRounding != nil && !domain.ValidConnectionEffortRounding(*in.EffortRounding) {
		return invalidArgument("effort_rounding", errors.New("effort_rounding must be inherit, up or down"))
	}
	if in.ReconcileScope != nil && *in.ReconcileScope != domain.ReconcileScopeBackendUser && *in.ReconcileScope != domain.ReconcileScopeCurrentToken {
		return invalidArgument("reconcile_scope", errors.New("reconcile_scope must be backend_user or current_token"))
	}
	return nil
}

func assign(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func applyProviderInput(spec *domain.GatewayProviderSpec, in GatewayProviderInput) {
	assign(&spec.Name, in.Name)
	assign(&spec.Conversion, in.Conversion)
	assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
	if in.UpstreamConfig != nil {
		spec.UpstreamConfig = *in.UpstreamConfig
	}
	assign(&spec.BaseAPI, in.BaseAPI)
	assign(&spec.ChatBaseURL, in.ChatBaseURL)
	assign(&spec.ResponsesBaseURL, in.ResponsesBaseURL)
	assign(&spec.AnthropicBaseURL, in.AnthropicBaseURL)
	assign(&spec.GeminiBaseURL, in.GeminiBaseURL)
	assign(&spec.ModelsURL, in.ModelsURL)
	assign(&spec.AuthHeader, in.AuthHeader)
	assign(&spec.BackendVersion, in.BackendVersion)
	assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
	assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
	assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
}

func (s *ModelGatewayService) validateManagementScope(mscope, kind, pluginKey string, hasManagement bool, scopeRef string) error {
	return gatewayFieldErr(domain.ValidateManagementScope(domain.ManagementScopeInput{
		Scope: mscope, External: kind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(pluginKey),
		HasManagement: hasManagement, ScopeRef: scopeRef,
		ScopeRefRequired: domain.DedicatedScopeRefRequired(pluginKey),
	}))
}

type providerExtraUpdates struct {
	syncChanged           bool
	syncOpts              domain.ModelSyncOptions
	effortRounding        *string
	priceRate             *float64
	countFree             *bool
	optsChanged           bool
	curOpts, nextOpts     domain.ConnectionManagementOptions
	singleUpstreamAccount *bool
	setScope              bool
	mscope, probeResult   string
	setAttest             bool
	clearAttest           bool
}

func (s *ModelGatewayService) applyProviderExtras(
	ctx context.Context, q *sqlc.Queries, tenantID, userID string, p sqlc.ModelGatewayProvider, u providerExtraUpdates, changed map[string]any,
) (sqlc.ModelGatewayProvider, error) {
	var err error
	if u.syncChanged {
		if p, err = setModelSyncOptions(ctx, q, tenantID, p.ID, u.syncOpts); err != nil {
			return p, err
		}
	}
	if u.effortRounding != nil && *u.effortRounding != p.EffortRounding {
		if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
			TenantID: tenantID, ID: p.ID, EffortRounding: *u.effortRounding,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["effort_rounding"] = *u.effortRounding
		}
	}
	if u.priceRate != nil || u.countFree != nil {
		curRate := numericToPriceRate(p.PriceRate)
		prevFree := p.CountFree
		nextRate := curRate
		if u.priceRate != nil {
			nextRate = math.Round(*u.priceRate*10000) / 10000
		}
		nextFree := prevFree
		if u.countFree != nil {
			nextFree = *u.countFree
		}
		rateChanged := math.Round(nextRate*10000) != math.Round(curRate*10000)
		freeChanged := nextFree != prevFree
		if rateChanged || freeChanged {
			rateNum, err := priceRateToNumeric(nextRate)
			if err != nil {
				return p, err
			}
			if p, err = q.SetModelGatewayProviderPricing(ctx, sqlc.SetModelGatewayProviderPricingParams{
				TenantID: tenantID, ID: p.ID, PriceRate: rateNum, CountFree: nextFree,
			}); err != nil {
				return p, err
			}
			if changed != nil {
				if rateChanged {
					changed["price_rate"] = nextRate
				}
				if freeChanged {
					changed["count_free"] = nextFree
				}
			}
		}
	}
	if u.optsChanged {
		optsChanged := changed
		if optsChanged == nil {
			optsChanged = map[string]any{}
		}
		if p, err = setManagementOptions(ctx, q, tenantID, p.ID, u.curOpts, u.nextOpts, optsChanged); err != nil {
			return p, err
		}
	}
	if u.singleUpstreamAccount != nil && *u.singleUpstreamAccount != p.SingleUpstreamAccount {
		// Keep existing bindings on withdrawal: calls return CONTINUATION_UNSUPPORTED and resume if re-attested within TTL.
		if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
			TenantID: tenantID, ID: p.ID, SingleUpstreamAccount: *u.singleUpstreamAccount,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["single_upstream_account"] = *u.singleUpstreamAccount
		}
	}
	if u.setScope {
		prevScope := p.ManagementScope
		if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
			TenantID: tenantID, ID: p.ID, ManagementScope: u.mscope, ManagementResult: u.probeResult,
		}); err != nil {
			return p, err
		}
		if changed != nil && u.mscope != prevScope {
			changed["management_scope"] = u.mscope
		}
	}
	if u.setAttest || u.clearAttest {
		by, at := pgtype.Text{}, pgtype.Timestamptz{}
		if u.setAttest {
			by, at = text(userID), ts(s.now().UTC())
		}
		if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
			TenantID: tenantID, ID: p.ID, DedicatedAttestedBy: by, DedicatedAttestedAt: at,
		}); err != nil {
			return p, err
		}
		if changed != nil {
			changed["dedicated_attested"] = u.setAttest
		}
	}
	return p, nil
}

func (s *ModelGatewayService) ListProviders(ctx context.Context, pageSize int, pageToken string) (*Page[*GatewayProvider], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var out Page[*GatewayProvider]
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListModelGatewayProviders(ctx, sqlc.ListModelGatewayProvidersParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		out, err = buildPageErr(rows, size,
			func(r sqlc.ModelGatewayProvider) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			func(r sqlc.ModelGatewayProvider) (*GatewayProvider, error) { return gatewayProviderView(ctx, q, r) },
		)
		return err
	})
	return &out, err
}

func (s *ModelGatewayService) GetProvider(ctx context.Context, id string) (*GatewayProvider, error) {
	var out *GatewayProvider
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	return out, err
}

func (s *ModelGatewayService) CreateProvider(ctx context.Context, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	spec := domain.GatewayProviderSpec{
		PluginKey: in.PluginKey, UpstreamProvider: in.UpstreamProvider,
		HasInferenceKey: in.InferenceAPIKey != nil, HasManagementKey: in.ManagementAPIKey != nil,
	}
	applyProviderInput(&spec, in)
	spec, kind, err := spec.Normalize()
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	type initAccount struct {
		label, authKind, apiKey, last4, status string
		limits                                 domain.AccountLimits
	}
	type initModel struct {
		spec        domain.CatalogEntrySpec
		enabled     bool
		price       *domain.ModelPrice
		priceRaw    []byte
		priceSource string
	}
	var initAccounts []initAccount
	var initModels []initModel
	if len(in.Accounts) > 0 {
		if kind != domain.GatewayKindNative {
			return nil, invalidArgument("accounts", errors.New("inline accounts are only supported for opengent native providers"))
		}
		if len(in.Accounts) > 20 {
			return nil, invalidArgument("accounts", errors.New("at most 20 accounts can be created at once"))
		}
		seenLabels := map[string]bool{}
		for i, a := range in.Accounts {
			field := fmt.Sprintf("accounts[%d]", i)
			authKind := firstNonEmpty(a.AuthKind, domain.AccountAuthAPIKey)
			if err := domain.ValidateNewAccount(kind, authKind); err != nil {
				return nil, invalidArgument(field+".auth_kind", err)
			}
			if a.AccountLabel == nil || a.APIKey == nil {
				return nil, invalidArgument(field, errors.New("account_label and api_key are required"))
			}
			label, err := domain.NormalizeAccountLabel(*a.AccountLabel)
			if err != nil {
				return nil, invalidArgument(field+".account_label", err)
			}
			if seenLabels[strings.ToLower(label)] {
				return nil, invalidArgument(field+".account_label", errors.New("duplicates an earlier account label"))
			}
			seenLabels[strings.ToLower(label)] = true
			credVal, last4, err := domain.ValidateGatewayCredential(spec.UpstreamProvider, authKind, *a.APIKey)
			if err != nil {
				return nil, invalidArgument(field+".api_key", err)
			}
			st := domain.AccountStatusActive
			if a.Status != nil {
				if err := domain.ValidateAccountStatus(*a.Status); err != nil {
					return nil, invalidArgument(field+".status", err)
				}
				st = *a.Status
			}
			var lim domain.AccountLimits
			if a.Limits != nil {
				if err := a.Limits.Validate(); err != nil {
					return nil, invalidArgument(field+".limits", err)
				}
				lim = *a.Limits
			}
			initAccounts = append(initAccounts, initAccount{label: label, authKind: authKind, apiKey: credVal, last4: last4, status: st, limits: lim})
		}
	}
	if len(in.Models) > 0 {
		if kind != domain.GatewayKindNative {
			return nil, invalidArgument("models", errors.New("inline models are only supported for opengent native providers"))
		}
		if len(in.Models) > 500 {
			return nil, invalidArgument("models", errors.New("at most 500 models can be created at once"))
		}
		defaultProto := spec.BaseAPI
		if defaultProto == "" {
			if spec.UpstreamProvider == domain.UpstreamAnthropic {
				defaultProto = domain.GatewayProtocolAnthropic
			} else {
				defaultProto = domain.GatewayProtocolChat
			}
		}
		seenModels := map[string]bool{}
		for i, m := range in.Models {
			field := fmt.Sprintf("models[%d]", i)
			ms := domain.CatalogEntrySpec{BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef}
			assign(&ms.ModelSlug, m.ModelSlug)
			if strings.TrimSpace(ms.ModelSlug) == "" {
				ms.ModelSlug = m.BackendModel
			}
			assign(&ms.DisplayName, m.DisplayName)
			if m.Protocols != nil && len(*m.Protocols) > 0 {
				ms.Protocols = *m.Protocols
			} else {
				ms.Protocols = []string{defaultProto}
			}
			if m.ContextTokens != nil {
				ms.ContextTokens = *m.ContextTokens
			}
			ms, err := ms.Normalize(kind)
			if err != nil {
				return nil, invalidArgument(field, err)
			}
			if seenModels[ms.BackendModel] {
				return nil, invalidArgument(field+".backend_model", errors.New("duplicate backend_model in initial models"))
			}
			seenModels[ms.BackendModel] = true
			en := m.Enabled == nil || *m.Enabled
			pr, prRaw, err := catalogPrice(m.Price)
			if err != nil {
				return nil, invalidArgument(field+".price", err)
			}
			hint := providerMetaHint(spec.UpstreamProvider, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, spec.GeminiBaseURL)
			ms, pr, prRaw, prSrc := enrichCatalogFromModelsDev(ms, hint, pr, prRaw, false)
			initModels = append(initModels, initModel{spec: ms, enabled: en, price: pr, priceRaw: prRaw, priceSource: prSrc})
		}
	}
	fetchModels := in.FetchModels == nil || *in.FetchModels
	defOpts := domain.DefaultConnectionManagementOptions()
	opts := in.managementOptions(defOpts)
	if err := domain.ValidateConnectionManagementOptions(kind, spec.PluginKey, opts); err != nil {
		return nil, gatewayFieldErr(err)
	}
	mscope := domain.GatewayManagementScopeNone
	assign(&mscope, in.ManagementScope)
	if err := s.validateManagementScope(mscope, kind, spec.PluginKey, in.ManagementAPIKey != nil, spec.ExternalScopeRef); err != nil {
		return nil, err
	}
	dedicated := mscope == domain.GatewayManagementScopeDedicated
	if dedicated {
		if err := s.dedicatedPrecheck(deref(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
			return nil, err
		}
	}
	if err := checkSingleUpstreamAccount(in.SingleUpstreamAccount, kind, spec.PluginKey); err != nil {
		return nil, err
	}
	status := domain.GatewayStatusActive
	assign(&status, in.Status)
	modelSync := domain.ModelSyncOff
	assign(&modelSync, in.ModelSync)
	autoDisable := in.AutoDisableMissing != nil && *in.AutoDisableMissing
	syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, domain.ModelSyncOptions{}, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
	if err != nil {
		return nil, invalidArgument(field, err)
	}
	var out *GatewayProvider
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := checkGatewayPlugin(ctx, q, tenantID, spec.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		if domain.IsMagpiePluginProvider(spec.UpstreamProvider) {
			pp, err := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tenantID, ID: spec.UpstreamConfig.PluginID})
			if err != nil {
				return notFoundOr(err, "model gateway provider plugin")
			}
			if err := requireMagpieProviderPluginsD129(ctx, q, tenantID, pp.Spec); err != nil {
				return err
			}
			if spec.UpstreamConfig.PluginSpec == "" {
				spec.UpstreamConfig.PluginSpec = pp.Spec
			}
			if spec.UpstreamConfig.PluginProviderID == "" {
				spec.UpstreamConfig.PluginProviderID = pp.ProviderID
			}
			if spec.UpstreamConfig.PluginNPM == "" {
				spec.UpstreamConfig.PluginNPM = pp.DefaultNpm
			}
		}
		if dedicated {
			if err := s.dedicatedAllowed(ctx, q, tenantID, spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		id := ids.New(ids.ModelGatewayProvider)
		var inferenceSecret, managementSecret pgtype.Text
		if in.InferenceAPIKey != nil {
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendInference, *in.InferenceAPIKey)
			if err != nil {
				return err
			}
			inferenceSecret = text(sid)
		}
		if in.ManagementAPIKey != nil {
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey)
			if err != nil {
				return err
			}
			managementSecret = text(sid)
		}
		p, err := q.CreateModelGatewayProvider(ctx, sqlc.CreateModelGatewayProviderParams{
			ID: id, TenantID: tenantID, PluginKey: spec.PluginKey, ProviderKind: kind, Name: spec.Name,
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL, UpstreamConfig: spec.UpstreamConfig.JSON(),
			BaseApi: spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, GeminiBaseUrl: spec.GeminiBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status,
			AllowedProjectIds: allowed, CreatedBy: text(userID), Conversion: spec.Conversion,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if err != nil {
			return conflictOr(err, "a model gateway provider with this name already exists", "name")
		}
		for _, a := range initAccounts {
			if _, err := s.insertAccountTx(ctx, q, tenantID, userID, id, a.label, a.authKind, a.apiKey, a.last4, a.status, a.limits); err != nil {
				return err
			}
		}
		for _, m := range initModels {
			if _, err := s.insertCatalogEntryTx(ctx, q, tenantID, userID, id, m.spec, m.enabled, m.price, m.priceRaw, m.priceSource, false); err != nil {
				return err
			}
		}
		if p, err = s.applyProviderExtras(ctx, q, tenantID, userID, p, providerExtraUpdates{
			syncChanged: syncOpts != (domain.ModelSyncOptions{}), syncOpts: syncOpts,
			effortRounding: in.EffortRounding,
			priceRate:      in.PriceRate, countFree: in.CountFree,
			optsChanged: opts != defOpts, curOpts: defOpts, nextOpts: opts,
			singleUpstreamAccount: in.SingleUpstreamAccount,
			setScope:              mscope != domain.GatewayManagementScopeNone, mscope: mscope, probeResult: domain.GatewayManagementProbePending,
			setAttest: dedicated,
		}, nil); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{
				"plugin_key": spec.PluginKey, "provider_kind": kind, "conversion": spec.Conversion, "name": spec.Name, "upstream_provider": spec.UpstreamProvider,
				"upstream_host": auditURLHost(spec.UpstreamBaseURL), "base_api": spec.BaseAPI, "chat_host": auditURLHost(spec.ChatBaseURL),
				"responses_host": auditURLHost(spec.ResponsesBaseURL), "anthropic_host": auditURLHost(spec.AnthropicBaseURL), "gemini_host": auditURLHost(spec.GeminiBaseURL), "models_host": auditURLHost(spec.ModelsURL),
				"auth_header": spec.AuthHeader, "fetch_models": fetchModels, "accounts_created": len(initAccounts), "models_created": len(initModels),
				"inference_host":  auditURLHost(spec.InferenceBaseURL),
				"management_host": auditURLHost(spec.ManagementBaseURL), "external_scope_ref": spec.ExternalScopeRef, "status": status,
				"allowed_project_ids": allowed, "inference_key_set": inferenceSecret.Valid, "management_key_set": managementSecret.Valid,
				"model_sync": modelSync, "auto_disable_missing": autoDisable,
				"disable_on_empty_list": syncOpts.DisableOnEmptyList, "notify_email": syncOpts.NotifyEmail,
				"effort_rounding": p.EffortRounding, "management_scope": mscope, "dedicated_attested": dedicated,
				"reconcile_quota_per_unit": opts.ReconcileQuotaPerUnit, "reconcile_scope": opts.ReconcileScope,
				"rotation_delete_original_key": opts.RotationDeleteOriginalKey,
				"single_upstream_account":      p.SingleUpstreamAccount,
			},
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil {
		return out, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	if mscope == domain.GatewayManagementScopeNone {
		return out, nil
	}
	return s.probeAfterSave(ctx, out)
}

// 允许直接修改上游类型/外部插件、上游地址与隔离范围（含被路由组引用时）并保留已有账户与凭据，改址/换插件时自动联动关联路由组、清理旧 continuation 绑定并记审计（D-136、D-137）；插件不可用时仅允许删除。
func (s *ModelGatewayService) UpdateProvider(ctx context.Context, id string, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	var out *GatewayProvider
	var reprobe bool
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		var terminated int64
		if err := checkGatewayPlugin(ctx, q, tenantID, cur.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		nextPluginKey := cur.PluginKey
		if pk := strings.TrimSpace(in.PluginKey); pk != "" && pk != cur.PluginKey {
			nextKind, kerr := domain.GatewayPluginKind(pk)
			if kerr != nil {
				return gatewayFieldErr(kerr)
			}
			if nextKind != cur.ProviderKind {
				return invalidArgument("plugin_key", errors.New("cannot switch between native and external connector kinds"))
			}
			if err := checkGatewayPlugin(ctx, q, tenantID, pk, s.failedPlugins); err != nil {
				return err
			}
			nextPluginKey = pk
		}
		pluginKeyChanged := nextPluginKey != cur.PluginKey
		// Serialized on the provider row lock with RotateInferenceKey so key, plugin, and backend URLs cannot change mid-rotation.
		if in.InferenceAPIKey != nil || pluginKeyChanged ||
			(in.InferenceBaseURL != nil && strings.TrimSpace(*in.InferenceBaseURL) != cur.InferenceBaseUrl) ||
			(in.ManagementBaseURL != nil && strings.TrimSpace(*in.ManagementBaseURL) != cur.ManagementBaseUrl) {
			if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: tenantID, ProviderID: id}); err == nil {
				return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		nextSingleUpstream := in.SingleUpstreamAccount
		if pluginKeyChanged && nextSingleUpstream == nil && cur.SingleUpstreamAccount && !domain.SingleUpstreamAccountPlugin(nextPluginKey) {
			f := false
			nextSingleUpstream = &f
		}
		if err := checkSingleUpstreamAccount(nextSingleUpstream, cur.ProviderKind, nextPluginKey); err != nil {
			return err
		}
		removeManagement := in.ManagementBaseURL != nil && *in.ManagementBaseURL == "" && in.ManagementAPIKey == nil
		curCloudCfg, _ := domain.ParseUpstreamCloudConfig(cur.UpstreamConfig)
		nextUpstreamProvider := cur.UpstreamProvider
		if up := strings.TrimSpace(in.UpstreamProvider); up != "" && up != cur.UpstreamProvider {
			if cur.ProviderKind != domain.GatewayKindNative {
				return invalidArgument("upstream_provider", errors.New("only opengent native providers support upstream_provider"))
			}
			nextUpstreamProvider = up
		}
		nextCloudCfg := curCloudCfg
		if nextUpstreamProvider != cur.UpstreamProvider && in.UpstreamConfig == nil {
			nextCloudCfg = domain.UpstreamCloudConfig{}
		}
		spec := domain.GatewayProviderSpec{
			PluginKey: nextPluginKey, Name: cur.Name, Conversion: cur.Conversion, UpstreamProvider: nextUpstreamProvider, UpstreamBaseURL: cur.UpstreamBaseUrl,
			UpstreamConfig: nextCloudCfg,
			BaseAPI:        cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl,
			AnthropicBaseURL: cur.AnthropicBaseUrl, GeminiBaseURL: cur.GeminiBaseUrl, ModelsURL: cur.ModelsUrl, AuthHeader: cur.AuthHeader,
			BackendVersion: cur.BackendVersion, ExternalScopeRef: cur.ExternalScopeRef, InferenceBaseURL: cur.InferenceBaseUrl,
			ManagementBaseURL: cur.ManagementBaseUrl, HasInferenceKey: cur.InferenceSecretID.Valid || in.InferenceAPIKey != nil,
			HasManagementKey: (cur.ManagementSecretID.Valid && !removeManagement) || in.ManagementAPIKey != nil,
		}
		applyProviderInput(&spec, in)
		perProtocolUpdated := in.ChatBaseURL != nil || in.ResponsesBaseURL != nil || in.AnthropicBaseURL != nil || in.GeminiBaseURL != nil
		hadPerProtocol := cur.ChatBaseUrl != "" || cur.ResponsesBaseUrl != "" || cur.AnthropicBaseUrl != "" || cur.GeminiBaseUrl != ""
		// 按协议模式下清空或替换按协议基址且未传 upstream_base_url 时，同步清空旧兼容地址以防静默回退。
		if perProtocolUpdated && hadPerProtocol && in.UpstreamBaseURL == nil {
			if !spec.HasProtocolBaseURLs() {
				spec.UpstreamBaseURL = ""
			} else {
				curSpec := domain.GatewayProviderSpec{
					BaseAPI: cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl, AnthropicBaseURL: cur.AnthropicBaseUrl, GeminiBaseURL: cur.GeminiBaseUrl,
				}
				if cur.UpstreamBaseUrl == curSpec.PrimaryLegacyURL() {
					spec.UpstreamBaseURL = ""
				}
			}
		}
		spec, _, err = spec.Normalize()
		if err != nil {
			return gatewayFieldErr(err)
		}
		nextStatus := cur.Status
		assign(&nextStatus, in.Status)
		pluginChanged := cur.UpstreamProvider != spec.UpstreamProvider || spec.UpstreamConfig.PluginID != curCloudCfg.PluginID
		if domain.IsMagpiePluginProvider(spec.UpstreamProvider) && (pluginChanged || nextStatus != domain.GatewayStatusDisabled) {
			pp, perr := q.GetTenantProviderPlugin(ctx, sqlc.GetTenantProviderPluginParams{TenantID: tenantID, ID: spec.UpstreamConfig.PluginID})
			if perr != nil {
				return notFoundOr(perr, "model gateway provider plugin")
			}
			if err := requireMagpieProviderPluginsD129(ctx, q, tenantID, pp.Spec); err != nil {
				return err
			}
			if spec.UpstreamConfig.PluginSpec == "" {
				spec.UpstreamConfig.PluginSpec = pp.Spec
			}
			if spec.UpstreamConfig.PluginProviderID == "" {
				spec.UpstreamConfig.PluginProviderID = pp.ProviderID
			}
			if spec.UpstreamConfig.PluginNPM == "" {
				spec.UpstreamConfig.PluginNPM = pp.DefaultNpm
			}
		}
		fetchModels := cur.FetchModels
		if in.FetchModels != nil {
			fetchModels = *in.FetchModels
		}
		curOptions := providerManagementOptions(cur)
		baseOptions := curOptions
		if pluginKeyChanged {
			if domain.ValidateConnectionManagementOptions(cur.ProviderKind, spec.PluginKey, baseOptions) != nil {
				baseOptions = domain.DefaultConnectionManagementOptions()
			}
		}
		options := in.managementOptions(baseOptions)
		if options != curOptions {
			if err := domain.ValidateConnectionManagementOptions(cur.ProviderKind, spec.PluginKey, options); err != nil {
				return gatewayFieldErr(err)
			}
		}
		mscope := cur.ManagementScope
		assign(&mscope, in.ManagementScope)
		if pluginKeyChanged && in.ManagementScope == nil && mscope != domain.GatewayManagementScopeNone {
			if s.validateManagementScope(mscope, cur.ProviderKind, spec.PluginKey, spec.HasManagementKey, spec.ExternalScopeRef) != nil {
				mscope = domain.GatewayManagementScopeNone
			}
		}
		if mscope != cur.ManagementScope || mscope != domain.GatewayManagementScopeNone {
			if err := s.validateManagementScope(mscope, cur.ProviderKind, spec.PluginKey, spec.HasManagementKey, spec.ExternalScopeRef); err != nil {
				return err
			}
		}
		dedicated := mscope == domain.GatewayManagementScopeDedicated
		attest := dedicated && (cur.ManagementScope != mscope || pluginKeyChanged || spec.InferenceBaseURL != cur.InferenceBaseUrl ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || in.DedicatedAttestation != nil)
		clearAttest := !dedicated && cur.DedicatedAttestedAt.Valid
		if attest {
			if err := s.dedicatedPrecheck(deref(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
			if err := s.dedicatedAllowed(ctx, q, tenantID, spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		reprobe = mscope != domain.GatewayManagementScopeNone && (mscope != cur.ManagementScope || pluginKeyChanged || in.ManagementAPIKey != nil ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef || attest)
		clearProbe := mscope == domain.GatewayManagementScopeNone && (cur.ManagementScope != mscope || cur.ManagementResult != "")
		if pluginKeyChanged || providerBackendChanged(cur, spec) {
			// 旧后端的 continuation 绑定不可随连接迁移到新后端，显式终止使其返回 CONTINUATION_EXPIRED。
			ended, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
				TenantID: tenantID, ProviderID: id,
			})
			if err != nil {
				return err
			}
			terminated = ended
		}
		allowed := cur.AllowedProjectIds
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		status := cur.Status
		assign(&status, in.Status)
		modelSync := cur.ModelSync
		assign(&modelSync, in.ModelSync)
		autoDisable := cur.AutoDisableMissing
		if in.AutoDisableMissing != nil {
			autoDisable = *in.AutoDisableMissing
		}
		changed := map[string]any{}
		if autoDisable != cur.AutoDisableMissing {
			changed["auto_disable_missing"] = autoDisable
		}
		curOpts := domain.ModelSyncOptions{DisableOnEmptyList: cur.DisableOnEmptyList, NotifyEmail: cur.NotifyEmail}
		syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, curOpts, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
		if err != nil {
			return invalidArgument(field, err)
		}
		if syncOpts.DisableOnEmptyList != curOpts.DisableOnEmptyList {
			changed["disable_on_empty_list"] = syncOpts.DisableOnEmptyList
		}
		if syncOpts.NotifyEmail != curOpts.NotifyEmail {
			changed["notify_email"] = syncOpts.NotifyEmail
		}
		for k, v := range map[string][2]string{
			"plugin_key": {cur.PluginKey, spec.PluginKey}, "upstream_provider": {cur.UpstreamProvider, spec.UpstreamProvider},
			"name": {cur.Name, spec.Name}, "conversion": {cur.Conversion, spec.Conversion},
			"upstream_host":      {auditURLHost(cur.UpstreamBaseUrl), auditURLHost(spec.UpstreamBaseURL)},
			"base_api":           {cur.BaseApi, spec.BaseAPI},
			"chat_host":          {auditURLHost(cur.ChatBaseUrl), auditURLHost(spec.ChatBaseURL)},
			"responses_host":     {auditURLHost(cur.ResponsesBaseUrl), auditURLHost(spec.ResponsesBaseURL)},
			"anthropic_host":     {auditURLHost(cur.AnthropicBaseUrl), auditURLHost(spec.AnthropicBaseURL)},
			"gemini_host":        {auditURLHost(cur.GeminiBaseUrl), auditURLHost(spec.GeminiBaseURL)},
			"models_host":        {auditURLHost(cur.ModelsUrl), auditURLHost(spec.ModelsURL)},
			"auth_header":        {cur.AuthHeader, spec.AuthHeader},
			"backend_version":    {cur.BackendVersion, spec.BackendVersion},
			"inference_host":     {auditURLHost(cur.InferenceBaseUrl), auditURLHost(spec.InferenceBaseURL)},
			"management_host":    {auditURLHost(cur.ManagementBaseUrl), auditURLHost(spec.ManagementBaseURL)},
			"external_scope_ref": {cur.ExternalScopeRef, spec.ExternalScopeRef},
			"status":             {cur.Status, status}, "model_sync": {cur.ModelSync, modelSync},
		} {
			if v[0] != v[1] {
				changed[k] = v[1]
			}
		}
		if cur.UpstreamBaseUrl != spec.UpstreamBaseURL || cur.ChatBaseUrl != spec.ChatBaseURL ||
			cur.ResponsesBaseUrl != spec.ResponsesBaseURL || cur.AnthropicBaseUrl != spec.AnthropicBaseURL ||
			cur.GeminiBaseUrl != spec.GeminiBaseURL ||
			cur.ModelsUrl != spec.ModelsURL || cur.InferenceBaseUrl != spec.InferenceBaseURL ||
			cur.ManagementBaseUrl != spec.ManagementBaseURL {
			changed["endpoints_changed"] = true
		}
		if fetchModels != cur.FetchModels {
			changed["fetch_models"] = fetchModels
		}
		if !slices.Equal(allowed, cur.AllowedProjectIds) {
			changed["allowed_project_ids"] = allowed
		}
		if terminated > 0 {
			changed["continuations_terminated"] = terminated
		}
		inferenceSecret, managementSecret := cur.InferenceSecretID, cur.ManagementSecretID
		var orphan string
		if in.InferenceAPIKey != nil {
			if err := s.rotateGatewaySecret(ctx, q, tenantID, inferenceSecret.String, domain.SecretPurposeBackendInference, *in.InferenceAPIKey); err != nil {
				return err
			}
			changed["inference_key_rotated"] = true
		}
		switch {
		case in.ManagementAPIKey != nil && managementSecret.Valid:
			if err := s.rotateGatewaySecret(ctx, q, tenantID, managementSecret.String, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey); err != nil {
				return err
			}
			changed["management_key_rotated"] = true
		case in.ManagementAPIKey != nil:
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey)
			if err != nil {
				return err
			}
			managementSecret, changed["management_key_set"] = text(sid), true
		case removeManagement && managementSecret.Valid:
			orphan, managementSecret, changed["management_key_removed"] = managementSecret.String, pgtype.Text{}, true
		}
		p, err := q.UpdateModelGatewayProvider(ctx, sqlc.UpdateModelGatewayProviderParams{
			TenantID: tenantID, ID: id, PluginKey: spec.PluginKey, Name: spec.Name, Conversion: spec.Conversion,
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL,
			UpstreamConfig: spec.UpstreamConfig.JSON(),
			BaseApi:        spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, GeminiBaseUrl: spec.GeminiBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status, AllowedProjectIds: allowed,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if err != nil {
			return conflictOr(err, "a model gateway provider with this name already exists", "name")
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, orphan); err != nil {
			return err
		}
		probeResult := ""
		if reprobe {
			probeResult = domain.GatewayManagementProbePending
		}
		if p, err = s.applyProviderExtras(ctx, q, tenantID, userID, p, providerExtraUpdates{
			syncChanged: syncOpts != curOpts, syncOpts: syncOpts,
			effortRounding: in.EffortRounding,
			priceRate:      in.PriceRate, countFree: in.CountFree,
			optsChanged: options != curOptions, curOpts: curOptions, nextOpts: options,
			singleUpstreamAccount: nextSingleUpstream,
			setScope:              reprobe || clearProbe, mscope: mscope, probeResult: probeResult,
			setAttest: attest, clearAttest: clearAttest,
		}, changed); err != nil {
			return err
		}
		cascaded, err := cascadeProviderUpdateTx(ctx, q, s.clock, s.audit, tenantID, userID, cur, p)
		if err != nil {
			return err
		}
		if len(cascaded) > 0 {
			changed["cascaded_route_groups"] = detachedRouteGroupsAuditParam(cascaded)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil {
		return out, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	if !reprobe {
		return out, nil
	}
	return s.probeAfterSave(ctx, out)
}

func sameNativeWireEndpoint(oldEff, newEff domain.ResolvedProviderURL, proto string) bool {
	if oldEff.Raw == "" && newEff.Raw == "" {
		return true
	}
	if oldEff.Raw == "" || newEff.Raw == "" {
		return false
	}
	oldScheme, oldHost, oldPath, oldOK := domain.EffectiveWireEndpointURL(oldEff.Raw, proto, oldEff.PathStyle)
	newScheme, newHost, newPath, newOK := domain.EffectiveWireEndpointURL(newEff.Raw, proto, newEff.PathStyle)
	return oldOK && newOK && oldScheme == newScheme && oldHost == newHost && oldPath == newPath
}

// 逐协议比对 scheme/host/port/path 及目录与外部范围；允许同源同前缀新增原本缺失的兄弟协议，
// 以及将旧式单地址（upstream_base_url）无损迁移为等效的按协议地址（最终推理与目录端点完全不变）。
func providerBackendChanged(cur sqlc.ModelGatewayProvider, spec domain.GatewayProviderSpec) bool {
	if spec.InferenceBaseURL != cur.InferenceBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef {
		return true
	}
	curSet := savedProviderURLSet(cur)
	newSet := domain.SavedProviderURLSet{
		UpstreamProvider: spec.UpstreamProvider,
		UpstreamBaseURL:  spec.UpstreamBaseURL,
		ChatBaseURL:      spec.ChatBaseURL,
		ResponsesBaseURL: spec.ResponsesBaseURL,
		AnthropicBaseURL: spec.AnthropicBaseURL,
		GeminiBaseURL:    spec.GeminiBaseURL,
		ModelsURL:        spec.ModelsURL,
	}
	primary, hasSinglePrimary := curSet.PrimaryConfiguredURL()
	allowSameOriginAddition := func(oldVal, newVal string) bool {
		if oldVal != "" || newVal == "" {
			return false
		}
		return hasSinglePrimary && domain.SameOriginAndPrefix(newVal, primary)
	}
	isLegacyToPerProtocolMigration := cur.UpstreamBaseUrl != "" &&
		cur.ChatBaseUrl == "" && cur.ResponsesBaseUrl == "" && cur.AnthropicBaseUrl == "" && cur.GeminiBaseUrl == "" &&
		spec.HasProtocolBaseURLs()

	curCloud, _ := domain.ParseUpstreamCloudConfig(cur.UpstreamConfig)
	for _, proto := range []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic, domain.GatewayProtocolGemini} {
		oldEff, _ := domain.ResolveNativeProviderURLWithGemini(cur.UpstreamProvider, curCloud, cur.UpstreamBaseUrl, cur.ChatBaseUrl, cur.ResponsesBaseUrl, cur.AnthropicBaseUrl, cur.GeminiBaseUrl, proto)
		newEff, _ := domain.ResolveNativeProviderURLWithGemini(spec.UpstreamProvider, spec.UpstreamConfig, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, spec.GeminiBaseURL, proto)
		if sameNativeWireEndpoint(oldEff, newEff, proto) {
			continue
		}
		if allowSameOriginAddition(oldEff.Raw, newEff.Raw) {
			continue
		}
		// 从旧式单地址迁移到按协议地址时，仅禁用未勾选/不支持的协议（newEff 为空）不会将凭据发往新目标。
		if isLegacyToPerProtocolMigration && newEff.Raw == "" {
			continue
		}
		return true
	}
	// models_url 携带鉴权凭据，须按规范化有效目录端点比对，避免改址泄露或等价清空误删账户。
	if spec.ModelsURL != cur.ModelsUrl || isLegacyToPerProtocolMigration {
		oldScheme, oldHost, oldPath, oldOK := domain.EffectiveProviderCatalogURL(curSet, cur.BaseApi)
		newScheme, newHost, newPath, newOK := domain.EffectiveProviderCatalogURL(newSet, spec.BaseAPI)
		if !oldOK || !newOK || oldScheme != newScheme || oldHost != newHost || oldPath != newPath {
			return true
		}
	}
	if spec.UpstreamBaseURL != cur.UpstreamBaseUrl && !isLegacyToPerProtocolMigration && !allowSameOriginAddition(cur.UpstreamBaseUrl, spec.UpstreamBaseURL) {
		return true
	}
	return false
}

func (s *ModelGatewayService) dedicatedPrecheck(attestation, name, inferenceURL, managementURL string) error {
	if !domain.ValidDedicatedAttestation(attestation, name) {
		return invalidArgument("dedicated_attestation", errors.New("type the connection's name to confirm that the backend serves this tenant only"))
	}
	if s.bundledHost(domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)) {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the connection points at the backend bundled with the platform").
			WithDetails(map[string]any{"reason": domain.GatewayManagementProbeBundledBackend})
	}
	return nil
}

func (s *ModelGatewayService) dedicatedAllowed(ctx context.Context, q *sqlc.Queries, tenantID, pluginKey, inferenceURL, managementURL string) error {
	row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: pluginKey})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !row.AllowDedicatedManagement {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the platform does not allow dedicated management for this plugin").
			WithDetails(map[string]any{"reason": "platform_disallowed", "plugin_key": pluginKey})
	}
	var keys []string
	for _, k := range []string{domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)} {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	shared, err := s.backendShared(ctx, tenantID, keys)
	if err != nil {
		return err
	}
	if shared {
		return errs.New(errs.CodeModelGatewayBackendShared, "a connection of another tenant points at the same backend")
	}
	return nil
}

type ProviderDeletion struct {
	ManagedKeys gateway.KeyCleanupOutcome
}

// 删托管 Key 须先于删连接（依赖凭据），此前先加锁复核无轮换并停用连接以防继续承接流量。
// 删除连接时会自动从引用该连接的路由组解绑成员：有可用剩余成员的已发布路由组将自动重新发布，否则自动停用。
func (s *ModelGatewayService) DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*ProviderDeletion, error) {
	var out *ProviderDeletion
	if deleteManagedKeys {
		res, err := s.cleanupManagedKeys(ctx, id)
		if err != nil {
			return nil, err
		}
		out = &ProviderDeletion{ManagedKeys: res}
	}
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		return s.deleteProviderTx(ctx, q, tenantID, userID, cur, deleteManagedKeys, out)
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) deleteProviderTx(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, userID string,
	cur sqlc.ModelGatewayProvider,
	deleteManagedKeys bool,
	managedOut *ProviderDeletion,
) error {
	id := cur.ID
	detached, err := detachFromRouteGroupsTx(
		ctx, q, s.clock, s.audit, tenantID, userID, "provider_deleted",
		func(m domain.RouteMember) bool { return m.ProviderID == id },
		func(dm *domain.DecisionModelConfig) bool { return dm != nil && dm.ProviderID == id },
	)
	if err != nil {
		return err
	}
	policiesCleaned, err := cleanupPoliciesForDeletedProviderTx(ctx, q, s.audit, tenantID, id)
	if err != nil {
		return err
	}
	if _, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
		TenantID: tenantID, ProviderID: id,
	}); err != nil {
		return err
	}
	secrets, err := q.ListModelGatewayAccountSecretIDs(ctx, sqlc.ListModelGatewayAccountSecretIDsParams{TenantID: tenantID, ProviderID: id})
	if err != nil {
		return err
	}
	secrets = append(secrets, cur.InferenceSecretID.String, cur.ManagementSecretID.String)
	if _, err := q.DeleteModelGatewayProvider(ctx, sqlc.DeleteModelGatewayProviderParams{TenantID: tenantID, ID: id}); err != nil {
		return err
	}
	if err := s.deleteGatewaySecrets(ctx, q, tenantID, secrets...); err != nil {
		return err
	}
	params := map[string]any{"plugin_key": cur.PluginKey, "name": cur.Name, "delete_managed_keys": deleteManagedKeys}
	if len(detached) > 0 {
		params["detached_route_groups"] = detachedRouteGroupsAuditParam(detached)
	}
	if policiesCleaned > 0 {
		params["policies_cleaned"] = policiesCleaned
	}
	if managedOut != nil {
		params["managed_keys_deleted"], params["managed_keys_failed"] = managedOut.ManagedKeys.Deleted, managedOut.ManagedKeys.Failed
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "deleteModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
	})
}

// 在删连接前经 Gateway 尽力清理托管 Key；清理结果单独记审计，即使后续删连接失败也能留痕。
func (s *ModelGatewayService) cleanupManagedKeys(ctx context.Context, id string) (gateway.KeyCleanupOutcome, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.KeyCleanupOutcome{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	var capability domain.ConnectionCapability
	var dedicated bool
	var keys []string
	deletable := func(q *sqlc.Queries) error {
		if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: sc.TenantID, ProviderID: id}); err == nil {
			return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		if err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		// Evaluate capability as active so connections disabled prior to deletion can still clean up managed keys.
		p.Status = domain.GatewayStatusActive
		capability, dedicated, keys, err = s.tokensIssue(ctx, q, sc.TenantID, p)
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if capability.Status != domain.GatewayCapabilitySupported {
		return gateway.KeyCleanupOutcome{}, capabilityUnavailable(capability.Reason)
	}
	if dedicated {
		shared, err := s.backendShared(ctx, sc.TenantID, keys)
		if err != nil {
			return gateway.KeyCleanupOutcome{}, err
		}
		if shared {
			return gateway.KeyCleanupOutcome{}, capabilityUnavailable(domain.GatewayManagementProbeSharedBackend)
		}
	}
	if s.manager == nil {
		return gateway.KeyCleanupOutcome{}, errGatewayTestUnavailable
	}
	disabled := false
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := loadGatewayProvider(ctx, q, sc.TenantID, id, true); err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		n, err := q.DisableModelGatewayProviderForDeletion(ctx, sqlc.DisableModelGatewayProviderForDeletionParams{TenantID: sc.TenantID, ID: id})
		disabled = n > 0
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	res, err := s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
		ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: sc.TenantID, ProviderID: id},
		Op:                    domain.GatewayManageTokensCleanup, Dedicated: dedicated,
	})
	callErr := gatewayCallError(err)
	out := gateway.KeyCleanupOutcome{Code: res.ErrorClass}
	if res.Cleanup != nil {
		out = *res.Cleanup
	}
	params := map[string]any{"deleted": out.Deleted, "failed": out.Failed, "disabled_for_deletion": disabled}
	if out.Code != "" {
		params["error_code"] = out.Code
	}
	entry := audit.Entry{Action: "cleanupModelGatewayProviderManagedKeys", ResourceType: "model_gateway_provider", ResourceID: id, Params: params}
	if callErr != nil {
		params = map[string]any{"disabled_for_deletion": disabled, "error_code": "gateway_unavailable"}
		entry.Params, entry.Result = params, audit.ResultFailure
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, entry) }); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if callErr != nil {
		return gateway.KeyCleanupOutcome{}, callErr
	}
	return out, nil
}

type GatewayAccountInput struct {
	AuthKind     string
	AccountLabel *string
	APIKey       *string
	Status       *string
	Limits       *domain.AccountLimits
}

func int4Ptr(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	return &v.Int32
}

func int4Of(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

func accountLimitsParam(l domain.AccountLimits) map[string]any {
	return map[string]any{"max_concurrency": l.MaxConcurrency, "max_rpm": l.MaxRPM}
}

func loadGatewayAccount(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (*GatewayAccount, error) {
	r, err := q.GetModelGatewayAccount(ctx, sqlc.GetModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	if err != nil {
		return nil, notFoundOrWrap(err, "model gateway account", "load model gateway account "+id)
	}
	return newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4), nil
}

func (s *ModelGatewayService) insertAccountTx(
	ctx context.Context, q *sqlc.Queries, tenantID, userID, providerID, label, authKind, apiKey, last4, status string, limits domain.AccountLimits,
) (sqlc.ModelGatewayAccount, error) {
	id := ids.New(ids.ModelGatewayAccount)
	if last4 == "" {
		last4 = secret.Last4(apiKey)
	}
	sid, err := s.newGatewaySecretWithLast4(ctx, q, tenantID, userID, id, domain.SecretPurposeUpstreamCredential, apiKey, last4)
	if err != nil {
		return sqlc.ModelGatewayAccount{}, err
	}
	a, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
		ID: id, TenantID: tenantID, ProviderID: providerID, SecretID: text(sid), AccountLabel: label, AuthKind: authKind,
		Status: status, CreatedBy: text(userID), MaxConcurrency: int4Of(limits.MaxConcurrency), MaxRpm: int4Of(limits.MaxRPM),
	})
	if err != nil {
		return sqlc.ModelGatewayAccount{}, conflictOr(err, "an account with this label already exists", "account_label")
	}
	err = s.audit.Record(ctx, q, audit.Entry{
		Action: "createModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
		Params: map[string]any{
			"provider_id": providerID, "account_label": label, "auth_kind": authKind, "status": status, "limits": accountLimitsParam(limits),
		},
	})
	return a, err
}

func (s *ModelGatewayService) ListAccounts(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[*GatewayAccount], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var out Page[*GatewayAccount]
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		out = buildPage(rows, size,
			func(r sqlc.ListModelGatewayAccountsRow) (time.Time, string) {
				return r.ModelGatewayAccount.CreatedAt.Time, r.ModelGatewayAccount.ID
			},
			func(r sqlc.ListModelGatewayAccountsRow) *GatewayAccount {
				return newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4)
			},
		)
		return nil
	})
	return &out, err
}

func (s *ModelGatewayService) GetAccount(ctx context.Context, providerID, id string) (*GatewayAccount, error) {
	var out *GatewayAccount
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	return out, err
}

func (s *ModelGatewayService) CreateAccount(ctx context.Context, providerID string, in GatewayAccountInput) (*GatewayAccount, error) {
	if in.AccountLabel == nil || in.APIKey == nil {
		return nil, invalidArgument("api_key", errors.New("account_label and api_key are required"))
	}
	label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	status := domain.AccountStatusActive
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		status = *in.Status
	}
	var limits domain.AccountLimits
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		limits = *in.Limits
	}
	var out *GatewayAccount
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, true)
		if err != nil {
			return err
		}
		if err := domain.ValidateNewAccount(p.ProviderKind, in.AuthKind); err != nil {
			return gatewayFieldErr(err)
		}
		credVal, last4, err := domain.ValidateGatewayCredential(p.UpstreamProvider, in.AuthKind, *in.APIKey)
		if err != nil {
			return gatewayFieldErr(err)
		}
		a, err := s.insertAccountTx(ctx, q, tenantID, userID, providerID, label, in.AuthKind, credVal, last4, status, limits)
		if err != nil {
			return err
		}
		out = newGatewayAccount(a, last4)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) UpdateAccount(ctx context.Context, providerID, id string, in GatewayAccountInput) (*GatewayAccount, error) {
	arg := sqlc.UpdateModelGatewayAccountParams{TenantID: "", ProviderID: providerID, ID: id}
	changed := map[string]any{}
	if in.AccountLabel != nil {
		label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
		if err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.AccountLabel, changed["account_label"] = text(label), label
	}
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.Status, changed["status"] = text(*in.Status), *in.Status
	}
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.SetLimits, arg.MaxConcurrency, arg.MaxRpm = true, int4Of(in.Limits.MaxConcurrency), int4Of(in.Limits.MaxRPM)
		changed["limits"] = accountLimitsParam(*in.Limits)
	}
	var out *GatewayAccount
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if in.APIKey != nil {
			if !cur.row.SecretID.Valid {
				return invalidArgument("api_key", errors.New("this account has no OpenGent-managed credential"))
			}
			credVal, last4, err := domain.ValidateGatewayCredential(p.UpstreamProvider, cur.AuthKind, *in.APIKey)
			if err != nil {
				return gatewayFieldErr(err)
			}
			if err := s.rotateGatewaySecretWithLast4(ctx, q, tenantID, cur.row.SecretID.String, domain.SecretPurposeUpstreamCredential, credVal, last4); err != nil {
				return err
			}
			changed["value_rotated"] = true
		}
		arg.TenantID = tenantID
		if _, err := q.UpdateModelGatewayAccount(ctx, arg); err != nil {
			return conflictOr(err, "an account with this label already exists", "account_label")
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return out, nil
}

func (s *ModelGatewayService) DeleteAccount(ctx context.Context, providerID, id string) error {
	if err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelGatewayAccount(ctx, sqlc.DeleteModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, cur.row.SecretID.String); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
			Params: map[string]any{"provider_id": providerID, "account_label": cur.AccountLabel},
		})
	}); err != nil {
		return err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return nil
}

type CatalogEntryInput struct {
	BackendModel, BackendRouteRef       string
	NewBackendModel, NewBackendRouteRef *string
	ModelSlug, DisplayName              *string
	Protocols                           *[]string
	ContextTokens                       *int64
	Enabled                             *bool
	Price                               *domain.ModelPrice
	ClearPrice                          bool
}

func catalogPrice(price *domain.ModelPrice) (*domain.ModelPrice, []byte, error) {
	if price == nil {
		return nil, nil, nil
	}
	p, err := price.Normalize()
	if err != nil {
		return nil, nil, gatewayFieldErr(err)
	}
	raw, err := json.Marshal(p)
	return &p, raw, err
}

func loadCatalogEntry(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (sqlc.ModelCatalogEntry, error) {
	e, err := q.GetModelCatalogEntry(ctx, sqlc.GetModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	return e, notFoundOrWrap(err, "model catalog entry", "load model catalog entry "+id)
}

func (s *ModelGatewayService) insertCatalogEntryTx(
	ctx context.Context, q *sqlc.Queries, tenantID, userID, providerID string,
	spec domain.CatalogEntrySpec, enabled bool, price *domain.ModelPrice, priceRaw []byte, priceSource string, auditPrice bool,
) (sqlc.ModelCatalogEntry, error) {
	if priceSource == "" {
		priceSource = domain.PriceSourceManual
	}
	out, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
		ID: ids.New(ids.ModelCatalogEntry), TenantID: tenantID, ProviderID: providerID, BackendModel: spec.BackendModel,
		BackendRouteRef: spec.BackendRouteRef, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName, Protocols: spec.Protocols,
		ContextTokens: contextTokens(spec.ContextTokens), Source: "manual", Enabled: enabled, CreatedBy: text(userID),
		PriceSnapshot: priceRaw, PriceSource: priceSource,
	})
	if err != nil {
		return sqlc.ModelCatalogEntry{}, conflictOr(err, "this backend model is already in the catalog", "backend_model")
	}
	params := map[string]any{
		"provider_id": providerID, "backend_model": spec.BackendModel, "backend_route_ref": spec.BackendRouteRef,
		"model_slug": spec.ModelSlug, "protocols": spec.Protocols, "enabled": enabled,
	}
	if auditPrice {
		params["price"] = price
	}
	return out, s.audit.Record(ctx, q, audit.Entry{
		Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: out.ID, Params: params,
	})
}

func contextTokens(n int64) pgtype.Int4 {
	return pgtype.Int4{Int32: int32(n), Valid: n > 0} //nolint:gosec // bounded by domain.MaxContextTokens
}

func (s *ModelGatewayService) ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[CatalogEntryView], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var out Page[CatalogEntryView]
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelCatalogEntries(ctx, sqlc.ListModelCatalogEntriesParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		out = buildPage(rows, size,
			func(r sqlc.ModelCatalogEntry) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			newCatalogEntryView,
		)
		return nil
	})
	return &out, err
}

func (s *ModelGatewayService) GetCatalogEntry(ctx context.Context, providerID, id string) (CatalogEntryView, error) {
	var out sqlc.ModelCatalogEntry
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = loadCatalogEntry(ctx, q, tenantID, providerID, id)
		return err
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) CreateCatalogEntry(ctx context.Context, providerID string, in CatalogEntryInput) (CatalogEntryView, error) {
	spec := domain.CatalogEntrySpec{BackendModel: in.BackendModel, BackendRouteRef: in.BackendRouteRef}
	assign(&spec.ModelSlug, in.ModelSlug)
	assign(&spec.DisplayName, in.DisplayName)
	if in.Protocols != nil {
		spec.Protocols = *in.Protocols
	}
	if in.ContextTokens != nil {
		spec.ContextTokens = *in.ContextTokens
	}
	enabled := in.Enabled == nil || *in.Enabled
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return CatalogEntryView{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		hint := providerMetaHint(p.UpstreamProvider, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl)
		var prSrc string
		spec, price, priceRaw, prSrc = enrichCatalogFromModelsDev(spec, hint, price, priceRaw, false)
		out, err = s.insertCatalogEntryTx(ctx, q, tenantID, userID, providerID, spec, enabled, price, priceRaw, prSrc, true)
		return err
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) UpdateCatalogEntry(ctx context.Context, providerID, id string, in CatalogEntryInput) (CatalogEntryView, error) {
	if in.ClearPrice && in.Price != nil {
		return CatalogEntryView{}, invalidArgument("clear_price", errors.New("clear_price cannot be combined with price"))
	}
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return CatalogEntryView{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		spec := domain.CatalogEntrySpec{
			BackendModel: cur.BackendModel, BackendRouteRef: cur.BackendRouteRef, ModelSlug: cur.ModelSlug,
			DisplayName: cur.DisplayName, Protocols: cur.Protocols, ContextTokens: int64(cur.ContextTokens.Int32),
		}
		assign(&spec.BackendModel, in.NewBackendModel)
		assign(&spec.BackendRouteRef, in.NewBackendRouteRef)
		assign(&spec.ModelSlug, in.ModelSlug)
		assign(&spec.DisplayName, in.DisplayName)
		changed := map[string]any{}
		if in.Protocols != nil {
			spec.Protocols = *in.Protocols
		}
		if in.ContextTokens != nil {
			spec.ContextTokens = *in.ContextTokens
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if spec.BackendModel != cur.BackendModel {
			changed["backend_model"] = spec.BackendModel
		}
		if spec.BackendRouteRef != cur.BackendRouteRef {
			changed["backend_route_ref"] = spec.BackendRouteRef
		}
		if spec.ModelSlug != cur.ModelSlug {
			changed["model_slug"] = spec.ModelSlug
		}
		if spec.DisplayName != cur.DisplayName {
			changed["display_name"] = spec.DisplayName
		}
		if !slices.Equal(spec.Protocols, cur.Protocols) {
			changed["protocols"] = spec.Protocols
		}
		if spec.ContextTokens != int64(cur.ContextTokens.Int32) {
			changed["context_tokens"] = spec.ContextTokens
		}
		if enabled != cur.Enabled {
			changed["enabled"] = enabled
		}
		snapshot := cur.PriceSnapshot
		priceSource := cur.PriceSource
		if priceSource == "" {
			priceSource = domain.PriceSourceManual
		}
		switch {
		case in.ClearPrice:
			if len(snapshot) > 0 {
				changed["price"] = nil
			}
			snapshot = nil
			priceSource = domain.PriceSourceManual
		case price != nil:
			if old, ok := decodePrice(cur.PriceSnapshot); !ok || old != *price {
				changed["price"] = price
			}
			snapshot = priceRaw
			priceSource = domain.PriceSourceManual
		}
		out, err = q.UpdateModelCatalogEntry(ctx, sqlc.UpdateModelCatalogEntryParams{
			TenantID: tenantID, ProviderID: providerID, ID: id,
			BackendModel: spec.BackendModel, BackendRouteRef: spec.BackendRouteRef,
			ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName,
			Protocols: spec.Protocols, ContextTokens: contextTokens(spec.ContextTokens), Enabled: enabled,
			PriceSnapshot: snapshot, PriceSource: priceSource,
		})
		if err != nil {
			return conflictOr(err, "this backend model is already in the catalog", "backend_model")
		}
		cascaded, err := cascadeCatalogEntryUpdateTx(ctx, q, s.clock, s.audit, tenantID, userID, p, cur, out)
		if err != nil {
			return err
		}
		if len(cascaded) > 0 {
			changed["cascaded_route_groups"] = detachedRouteGroupsAuditParam(cascaded)
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id, Params: changed,
		})
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) DeleteCatalogEntry(ctx context.Context, providerID, id string) error {
	if err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		detached, err := detachFromRouteGroupsTx(
			ctx, q, s.clock, s.audit, tenantID, userID, "catalog_entry_deleted",
			func(m domain.RouteMember) bool {
				return m.ProviderID == providerID && m.BackendModel == cur.BackendModel && m.BackendRouteRef == cur.BackendRouteRef
			},
			func(dm *domain.DecisionModelConfig) bool {
				return dm != nil && dm.ProviderID == providerID && dm.BackendModel == cur.BackendModel && cur.BackendRouteRef == ""
			},
		)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelCatalogEntry(ctx, sqlc.DeleteModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		params := map[string]any{"provider_id": providerID, "backend_model": cur.BackendModel, "model_slug": cur.ModelSlug}
		if len(detached) > 0 {
			params["detached_route_groups"] = detachedRouteGroupsAuditParam(detached)
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id,
			Params: params,
		})
	}); err != nil {
		return err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return nil
}
