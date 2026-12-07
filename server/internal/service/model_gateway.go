package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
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
	bundledKeys         []string
	opQueue             ModelGatewayOperationQueue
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
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return domain.GatewayPresets(), nil
}

func (s *ModelGatewayService) WithConnectionTester(t ModelConnectionTester) *ModelGatewayService {
	s.tester = t
	return s
}

var errGatewayTestUnavailable = errs.New(errs.CodeUnavailable, "the model gateway is not available for connection tests or model discovery")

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
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "testModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	}); err != nil {
		return gateway.ConnectionTestResult{}, fmt.Errorf("model gateway: %w", err)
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
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "listModelGatewayProviderUpstreamModels", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	}); err != nil {
		return gateway.ModelDiscoveryResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

// 瞬态 API Key 仅在内存中转发给 Gateway，严禁落盘或写入日志/审计；按租户限流。
func (s *ModelGatewayService) DetectProtocols(ctx context.Context, req gateway.ProtocolDetectRequest) (gateway.ProtocolDetectResult, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return gateway.ProtocolDetectResult{}, fmt.Errorf("model gateway: %w", err)
	}
	prober := s.probeClient()
	if prober == nil {
		return gateway.ProtocolDetectResult{}, errGatewayTestUnavailable
	}
	if err := validateProbeInputs(&req.BaseURL, &req.ChatBaseURL, &req.ResponsesBaseURL, &req.AnthropicBaseURL, &req.ModelsURL, req.BaseAPI, req.AuthHeader, req.APIKey); err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	if len(req.Models) > gateway.MaxProbeModels {
		return gateway.ProtocolDetectResult{}, invalidArgument("models", fmt.Errorf("at most %d models can be probed per request", gateway.MaxProbeModels))
	}
	cost := 1
	if req.PerModel && len(req.Models) > 0 {
		cost = min(max(len(req.Models)/2, 2), 5)
	}
	if err := s.allowProbe(ctx, sc.TenantID, cost); err != nil {
		return gateway.ProtocolDetectResult{}, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if err := checkGatewayPlugin(ctx, q, sc.TenantID, domain.GatewayPluginOpenGent, s.failedPlugins); err != nil {
			return err
		}
		if req.ProviderID == "" {
			return nil
		}
		prov, err := loadGatewayProvider(ctx, q, sc.TenantID, req.ProviderID, false)
		if err != nil {
			return err
		}
		if prov.ProviderKind != domain.GatewayKindNative {
			return invalidArgument("provider_id", errors.New("protocol detection is only supported for opengent native providers"))
		}
		if req.APIKey == "" {
			if prov.Status != domain.GatewayStatusActive {
				return errs.New(errs.CodeInvalidState, "the provider is disabled; enable it or provide a transient api_key")
			}
			if _, err := domain.ValidateSavedProbeOverrides(
				savedProviderURLSet(prov),
				req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
			); err != nil {
				return gatewayFieldErr(err)
			}
		}
		return nil
	}); err != nil {
		return gateway.ProtocolDetectResult{}, fmt.Errorf("model gateway: %w", err)
	}
	req.TenantID = sc.TenantID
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
	params := map[string]any{
		"hosts":        contacted,
		"protocols_ok": okCount,
		"per_model":    req.PerModel,
		"matrix_rows":  len(out.ModelMatrix),
	}
	if len(errorClasses) > 0 {
		params["error_classes"] = errorClasses
	}
	resID := req.ProviderID
	if resID == "" {
		resID = sc.TenantID
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "detectModelGatewayProtocols", ResourceType: "model_gateway_provider", ResourceID: resID, Params: params,
		})
	}); err != nil {
		return gateway.ProtocolDetectResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

// 瞬态 API Key 仅在内存中转发给 Gateway，严禁落盘或写入日志/审计；按租户限流。
func (s *ModelGatewayService) FetchUpstreamModels(ctx context.Context, req gateway.FetchModelsRequest) (gateway.ModelDiscoveryResult, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return gateway.ModelDiscoveryResult{}, fmt.Errorf("model gateway: %w", err)
	}
	prober := s.probeClient()
	if prober == nil {
		return gateway.ModelDiscoveryResult{}, errGatewayTestUnavailable
	}
	if err := validateProbeInputs(&req.BaseURL, &req.ChatBaseURL, &req.ResponsesBaseURL, &req.AnthropicBaseURL, &req.ModelsURL, req.BaseAPI, req.AuthHeader, req.APIKey); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	if err := s.allowProbe(ctx, sc.TenantID, 1); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if err := checkGatewayPlugin(ctx, q, sc.TenantID, domain.GatewayPluginOpenGent, s.failedPlugins); err != nil {
			return err
		}
		if req.ProviderID == "" {
			return nil
		}
		prov, err := loadGatewayProvider(ctx, q, sc.TenantID, req.ProviderID, false)
		if err != nil {
			return err
		}
		if prov.ProviderKind != domain.GatewayKindNative {
			return invalidArgument("provider_id", errors.New("transient model fetch is only supported for opengent native providers"))
		}
		if !prov.FetchModels {
			return errs.New(errs.CodeInvalidState, "upstream model fetching is disabled for this provider")
		}
		if req.APIKey == "" {
			if prov.Status != domain.GatewayStatusActive {
				return errs.New(errs.CodeInvalidState, "the provider is disabled; enable it or provide a transient api_key")
			}
			if _, err := domain.ValidateSavedProbeOverrides(
				savedProviderURLSet(prov),
				req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
			); err != nil {
				return gatewayFieldErr(err)
			}
		}
		return nil
	}); err != nil {
		return gateway.ModelDiscoveryResult{}, fmt.Errorf("model gateway: %w", err)
	}
	req.TenantID = sc.TenantID
	out, err := prober.FetchUpstreamModels(ctx, req)
	req.APIKey = ""
	if err := gatewayCallError(err); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	contacted := out.ContactedHosts
	if contacted == nil {
		contacted = []string{}
	}
	params := map[string]any{
		"hosts":     contacted,
		"models":    len(out.Models),
		"truncated": out.Truncated,
	}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	resID := req.ProviderID
	if resID == "" {
		resID = sc.TenantID
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "fetchModelGatewayUpstreamModels", ResourceType: "model_gateway_provider", ResourceID: resID, Params: params,
		})
	}); err != nil {
		return gateway.ModelDiscoveryResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

func validateProbeInputs(baseURL, chatURL, responsesURL, anthropicURL, modelsURL *string, baseAPI, authHeader, apiKey string) error {
	for field, ptr := range map[string]*string{
		"base_url": baseURL, "chat_base_url": chatURL, "responses_base_url": responsesURL,
		"anthropic_base_url": anthropicURL, "models_url": modelsURL,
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
		return invalidArgument("base_api", errors.New("must be anthropic, chat or responses"))
	}
	switch authHeader {
	case "", domain.GatewayAuthHeaderXAPIKey, domain.GatewayAuthHeaderBearer, domain.GatewayAuthHeaderBoth:
	default:
		return invalidArgument("auth_header", errors.New("must be empty, x-api-key, bearer or both"))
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

type Page[T any] struct {
	Items         []T
	NextPageToken string
}

func gatewayFieldErr(err error) error {
	var fe *domain.GatewayFieldError
	if errors.As(err, &fe) {
		return invalidArgument(fe.Field, err)
	}
	return err
}

func withGatewayAction(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return err
	}
	return st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	})
}

func withGatewayChange(ctx context.Context, st Store, syncer CapabilitySyncer, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return err
	}
	return st.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := fn(q, sc.TenantID, p.UserID); err != nil {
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
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.ModelGatewayManage, fn); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

func (s *ModelGatewayService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

// rows 须按 size+1 查询，多出的一条用于判断是否还有下一页。
func paginate[T any](rows []T, size int, key func(T) (time.Time, string)) ([]T, string) {
	if len(rows) <= size {
		return rows, ""
	}
	rows = rows[:size]
	at, id := key(rows[size-1])
	return rows, pagination.Encode(pagination.Cursor{CreatedAt: at.Format(time.RFC3339Nano), ID: id})
}

func gatewaySecretName(ownerID, purpose string) string { return ownerID + "." + purpose }

func (s *ModelGatewayService) newGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value string) (string, error) {
	id := ids.New(ids.Secret)
	enc, err := sealSecret(s.box, tenantID, id, value)
	if err != nil {
		return "", fmt.Errorf("seal model gateway secret %s: %w", id, err)
	}
	if _, err := q.CreateModelGatewaySecret(ctx, sqlc.CreateModelGatewaySecretParams{
		ID: id, TenantID: tenantID, Name: gatewaySecretName(ownerID, purpose), Description: "managed by the model gateway",
		ValueEnc: enc, Last4: secret.Last4(value), CreatedBy: pgtype.Text{String: userID, Valid: userID != ""}, Purpose: purpose,
	}); err != nil {
		return "", fmt.Errorf("create model gateway secret %s: %w", id, err)
	}
	return id, s.audit.Record(ctx, q, audit.Entry{
		Action: "createSecret", ResourceType: "secret", ResourceID: id,
		Params: map[string]any{"scope": domain.SecretScopeTenant, "type": domain.SecretTypeAPIKey, "purpose": purpose, "owner_id": ownerID},
	})
}

func (s *ModelGatewayService) rotateGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value string) error {
	enc, err := sealSecret(s.box, tenantID, secretID, value)
	if err != nil {
		return err
	}
	if _, err := q.RotateModelGatewaySecret(ctx, sqlc.RotateModelGatewaySecretParams{
		TenantID: tenantID, ID: secretID, Purpose: purpose, ValueEnc: enc, Last4: secret.Last4(value),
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
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errs.NotFound("model gateway provider")
	}
	if err != nil {
		return p, fmt.Errorf("load model gateway provider %s: %w", id, err)
	}
	return p, nil
}

type GatewayProviderInput struct {
	PluginKey, UpstreamProvider string
	Conversion                  *string
	Name                        *string
	UpstreamBaseURL             *string
	BaseAPI                     *string
	ChatBaseURL                 *string
	ResponsesBaseURL            *string
	AnthropicBaseURL            *string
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

func derefString(src *string) string {
	if src == nil {
		return ""
	}
	return *src
}

func (s *ModelGatewayService) ListProviders(ctx context.Context, pageSize int, pageToken string) (*Page[*GatewayProvider], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[*GatewayProvider]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListModelGatewayProviders(ctx, sqlc.ListModelGatewayProvidersParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelGatewayProvider) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		out.Items = make([]*GatewayProvider, 0, len(rows))
		for _, r := range rows {
			v, err := gatewayProviderView(ctx, q, r)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, v)
		}
		return nil
	})
	return out, err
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
		PluginKey: in.PluginKey, Conversion: derefString(in.Conversion), UpstreamProvider: in.UpstreamProvider,
		HasInferenceKey: in.InferenceAPIKey != nil, HasManagementKey: in.ManagementAPIKey != nil,
	}
	assign(&spec.Name, in.Name)
	assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
	assign(&spec.BaseAPI, in.BaseAPI)
	assign(&spec.ChatBaseURL, in.ChatBaseURL)
	assign(&spec.ResponsesBaseURL, in.ResponsesBaseURL)
	assign(&spec.AnthropicBaseURL, in.AnthropicBaseURL)
	assign(&spec.ModelsURL, in.ModelsURL)
	assign(&spec.AuthHeader, in.AuthHeader)
	assign(&spec.BackendVersion, in.BackendVersion)
	assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
	assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
	assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
	spec, kind, err := spec.Normalize()
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	type initAccount struct {
		label, authKind, apiKey, status string
		limits                          domain.AccountLimits
	}
	type initModel struct {
		spec     domain.CatalogEntrySpec
		enabled  bool
		price    *domain.ModelPrice
		priceRaw []byte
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
			authKind := a.AuthKind
			if authKind == "" {
				authKind = domain.AccountAuthAPIKey
			}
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
			if err := domain.ValidateAPIKey(*a.APIKey); err != nil {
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
			initAccounts = append(initAccounts, initAccount{label: label, authKind: authKind, apiKey: *a.APIKey, status: st, limits: lim})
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
			en := true
			if m.Enabled != nil {
				en = *m.Enabled
			}
			pr, prRaw, err := catalogPrice(m.Price)
			if err != nil {
				return nil, invalidArgument(field+".price", err)
			}
			initModels = append(initModels, initModel{spec: ms, enabled: en, price: pr, priceRaw: prRaw})
		}
	}
	fetchModels := true
	if in.FetchModels != nil {
		fetchModels = *in.FetchModels
	}
	opts := in.managementOptions(domain.DefaultConnectionManagementOptions())
	if err := domain.ValidateConnectionManagementOptions(kind, spec.PluginKey, opts); err != nil {
		return nil, gatewayFieldErr(err)
	}
	mscope := domain.GatewayManagementScopeNone
	assign(&mscope, in.ManagementScope)
	if err := domain.ValidateManagementScope(domain.ManagementScopeInput{
		Scope: mscope, External: kind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(spec.PluginKey),
		HasManagement: in.ManagementAPIKey != nil, ScopeRef: spec.ExternalScopeRef,
		ScopeRefRequired: domain.DedicatedScopeRefRequired(spec.PluginKey),
	}); err != nil {
		return nil, gatewayFieldErr(err)
	}
	dedicated := mscope == domain.GatewayManagementScopeDedicated
	if dedicated {
		if err := s.dedicatedPrecheck(derefString(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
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
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL,
			BaseApi: spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status,
			AllowedProjectIds: allowed, CreatedBy: text(userID), Conversion: spec.Conversion,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model gateway provider with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		for _, a := range initAccounts {
			aid := ids.New(ids.ModelGatewayAccount)
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, aid, domain.SecretPurposeUpstreamCredential, a.apiKey)
			if err != nil {
				return err
			}
			if _, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
				ID: aid, TenantID: tenantID, ProviderID: id, SecretID: text(sid), AccountLabel: a.label, AuthKind: a.authKind,
				Status: a.status, CreatedBy: text(userID), MaxConcurrency: int4Of(a.limits.MaxConcurrency), MaxRpm: int4Of(a.limits.MaxRPM),
			}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "createModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: aid,
				Params: map[string]any{
					"provider_id": id, "account_label": a.label, "auth_kind": a.authKind, "status": a.status, "limits": accountLimitsParam(a.limits),
				},
			}); err != nil {
				return err
			}
		}
		for _, m := range initModels {
			eid := ids.New(ids.ModelCatalogEntry)
			if _, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
				ID: eid, TenantID: tenantID, ProviderID: id, BackendModel: m.spec.BackendModel,
				BackendRouteRef: m.spec.BackendRouteRef, ModelSlug: m.spec.ModelSlug, DisplayName: m.spec.DisplayName,
				Protocols: m.spec.Protocols, ContextTokens: contextTokens(m.spec.ContextTokens), Source: "manual",
				Enabled: m.enabled, CreatedBy: text(userID), PriceSnapshot: m.priceRaw,
			}); err != nil {
				if isUniqueViolation(err) {
					return errs.New(errs.CodeConflict, "this backend model is already in the catalog").WithDetails(map[string]any{"field": "backend_model"})
				}
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: eid,
				Params: map[string]any{
					"provider_id": id, "backend_model": m.spec.BackendModel, "backend_route_ref": m.spec.BackendRouteRef,
					"model_slug": m.spec.ModelSlug, "protocols": m.spec.Protocols, "enabled": m.enabled,
				},
			}); err != nil {
				return err
			}
		}
		if syncOpts != (domain.ModelSyncOptions{}) {
			if p, err = setModelSyncOptions(ctx, q, tenantID, id, syncOpts); err != nil {
				return err
			}
		}
		if in.EffortRounding != nil && *in.EffortRounding != p.EffortRounding {
			if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
				TenantID: tenantID, ID: id, EffortRounding: *in.EffortRounding,
			}); err != nil {
				return err
			}
		}
		if def := domain.DefaultConnectionManagementOptions(); opts != def {
			if p, err = setManagementOptions(ctx, q, tenantID, id, def, opts, map[string]any{}); err != nil {
				return err
			}
		}
		if mscope != domain.GatewayManagementScopeNone {
			if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
				TenantID: tenantID, ID: id, ManagementScope: mscope, ManagementResult: domain.GatewayManagementProbePending,
			}); err != nil {
				return err
			}
		}
		if in.SingleUpstreamAccount != nil && *in.SingleUpstreamAccount {
			if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
				TenantID: tenantID, ID: id, SingleUpstreamAccount: true,
			}); err != nil {
				return err
			}
		}
		if dedicated {
			if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
				TenantID: tenantID, ID: id, DedicatedAttestedBy: text(userID), DedicatedAttestedAt: ts(s.now().UTC()),
			}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{
				"plugin_key": spec.PluginKey, "provider_kind": kind, "conversion": spec.Conversion, "name": spec.Name, "upstream_provider": spec.UpstreamProvider,
				"upstream_host": auditURLHost(spec.UpstreamBaseURL), "base_api": spec.BaseAPI, "chat_host": auditURLHost(spec.ChatBaseURL),
				"responses_host": auditURLHost(spec.ResponsesBaseURL), "anthropic_host": auditURLHost(spec.AnthropicBaseURL), "models_host": auditURLHost(spec.ModelsURL),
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
	if err != nil || mscope == domain.GatewayManagementScopeNone {
		return out, err
	}
	return s.probeAfterSave(ctx, out)
}

// 被路由组引用时禁止改址或改外部范围，防同 ID 静默重定向至其他后端；插件不可用时仅允许删除。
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
		var accountsInvalidated int
		if err := checkGatewayPlugin(ctx, q, tenantID, cur.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		// Serialized on the provider row lock with RotateInferenceKey so the key cannot change mid-rotation.
		if in.InferenceAPIKey != nil {
			if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: tenantID, ProviderID: id}); err == nil {
				return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if err := checkSingleUpstreamAccount(in.SingleUpstreamAccount, cur.ProviderKind, cur.PluginKey); err != nil {
			return err
		}
		removeManagement := in.ManagementBaseURL != nil && *in.ManagementBaseURL == "" && in.ManagementAPIKey == nil
		spec := domain.GatewayProviderSpec{
			PluginKey: cur.PluginKey, Name: cur.Name, Conversion: cur.Conversion, UpstreamProvider: cur.UpstreamProvider, UpstreamBaseURL: cur.UpstreamBaseUrl,
			BaseAPI: cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl,
			AnthropicBaseURL: cur.AnthropicBaseUrl, ModelsURL: cur.ModelsUrl, AuthHeader: cur.AuthHeader,
			BackendVersion: cur.BackendVersion, ExternalScopeRef: cur.ExternalScopeRef, InferenceBaseURL: cur.InferenceBaseUrl,
			ManagementBaseURL: cur.ManagementBaseUrl, HasInferenceKey: cur.InferenceSecretID.Valid || in.InferenceAPIKey != nil,
			HasManagementKey: (cur.ManagementSecretID.Valid && !removeManagement) || in.ManagementAPIKey != nil,
		}
		assign(&spec.Name, in.Name)
		assign(&spec.Conversion, in.Conversion)
		assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
		assign(&spec.BaseAPI, in.BaseAPI)
		assign(&spec.ChatBaseURL, in.ChatBaseURL)
		assign(&spec.ResponsesBaseURL, in.ResponsesBaseURL)
		assign(&spec.AnthropicBaseURL, in.AnthropicBaseURL)
		assign(&spec.ModelsURL, in.ModelsURL)
		assign(&spec.AuthHeader, in.AuthHeader)
		assign(&spec.BackendVersion, in.BackendVersion)
		assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
		assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
		assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
		perProtocolUpdated := in.ChatBaseURL != nil || in.ResponsesBaseURL != nil || in.AnthropicBaseURL != nil
		hadPerProtocol := cur.ChatBaseUrl != "" || cur.ResponsesBaseUrl != "" || cur.AnthropicBaseUrl != ""
		// 按协议模式下清空或替换按协议基址且未传 upstream_base_url 时，同步清空旧兼容地址以防静默回退。
		if perProtocolUpdated && hadPerProtocol && in.UpstreamBaseURL == nil {
			if !spec.HasProtocolBaseURLs() {
				spec.UpstreamBaseURL = ""
			} else {
				curSpec := domain.GatewayProviderSpec{
					BaseAPI: cur.BaseApi, ChatBaseURL: cur.ChatBaseUrl, ResponsesBaseURL: cur.ResponsesBaseUrl, AnthropicBaseURL: cur.AnthropicBaseUrl,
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
		fetchModels := cur.FetchModels
		if in.FetchModels != nil {
			fetchModels = *in.FetchModels
		}
		curOptions := providerManagementOptions(cur)
		options := in.managementOptions(curOptions)
		if options != curOptions {
			if err := domain.ValidateConnectionManagementOptions(cur.ProviderKind, cur.PluginKey, options); err != nil {
				return gatewayFieldErr(err)
			}
		}
		mscope := cur.ManagementScope
		assign(&mscope, in.ManagementScope)
		if mscope != cur.ManagementScope || mscope != domain.GatewayManagementScopeNone {
			if err := domain.ValidateManagementScope(domain.ManagementScopeInput{
				Scope: mscope, External: cur.ProviderKind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(cur.PluginKey),
				HasManagement: spec.HasManagementKey, ScopeRef: spec.ExternalScopeRef,
				ScopeRefRequired: domain.DedicatedScopeRefRequired(cur.PluginKey),
			}); err != nil {
				return gatewayFieldErr(err)
			}
		}
		dedicated := mscope == domain.GatewayManagementScopeDedicated
		attest := dedicated && (cur.ManagementScope != mscope || spec.InferenceBaseURL != cur.InferenceBaseUrl ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || in.DedicatedAttestation != nil)
		clearAttest := !dedicated && cur.DedicatedAttestedAt.Valid
		if attest {
			if err := s.dedicatedPrecheck(derefString(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
			if err := s.dedicatedAllowed(ctx, q, tenantID, cur.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		reprobe = mscope != domain.GatewayManagementScopeNone && (mscope != cur.ManagementScope || in.ManagementAPIKey != nil ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef || attest)
		clearProbe := mscope == domain.GatewayManagementScopeNone && (cur.ManagementScope != mscope || cur.ManagementResult != "")
		if cur.PluginKey != domain.GatewayPluginOpenGent && spec.ManagementBaseURL != cur.ManagementBaseUrl && spec.ManagementBaseURL != "" &&
			cur.ManagementSecretID.Valid && in.ManagementAPIKey == nil && !removeManagement {
			return errs.New(errs.CodeConflict, "changing management_base_url requires providing a new management_api_key").
				WithDetails(map[string]any{"field": "management_api_key"})
		}
		if providerBackendChanged(cur, spec) {
			inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: tenantID, ProviderID: id})
			if err != nil {
				return err
			}
			if inUse {
				return errs.New(errs.CodeConflict, "the provider is used by a route group; create a new provider to point to another backend").
					WithDetails(map[string]any{"field": "inference_base_url"})
			}
			if cur.PluginKey != domain.GatewayPluginOpenGent && spec.InferenceBaseURL != cur.InferenceBaseUrl && in.InferenceAPIKey == nil {
				return errs.New(errs.CodeConflict, "changing inference_base_url requires providing a new inference_api_key").
					WithDetails(map[string]any{"field": "inference_api_key"})
			}
			// 旧后端的 continuation 绑定不可随连接迁移到新后端，显式终止使其返回 CONTINUATION_EXPIRED。
			ended, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
				TenantID: tenantID, ProviderID: id,
			})
			if err != nil {
				return err
			}
			terminated = ended
			// 自有供应商改指向另一后端时同事务删除旧账户与密钥，防止旧凭据发往新目标。
			if cur.PluginKey == domain.GatewayPluginOpenGent {
				invalidated, err := s.invalidateProviderAccountsTx(ctx, q, tenantID, id)
				if err != nil {
					return err
				}
				accountsInvalidated = invalidated
			}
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
			"name": {cur.Name, spec.Name}, "conversion": {cur.Conversion, spec.Conversion},
			"upstream_host":      {auditURLHost(cur.UpstreamBaseUrl), auditURLHost(spec.UpstreamBaseURL)},
			"base_api":           {cur.BaseApi, spec.BaseAPI},
			"chat_host":          {auditURLHost(cur.ChatBaseUrl), auditURLHost(spec.ChatBaseURL)},
			"responses_host":     {auditURLHost(cur.ResponsesBaseUrl), auditURLHost(spec.ResponsesBaseURL)},
			"anthropic_host":     {auditURLHost(cur.AnthropicBaseUrl), auditURLHost(spec.AnthropicBaseURL)},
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
		if accountsInvalidated > 0 {
			changed["accounts_invalidated"] = accountsInvalidated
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
			TenantID: tenantID, ID: id, Name: spec.Name, Conversion: spec.Conversion, UpstreamBaseUrl: spec.UpstreamBaseURL,
			BaseApi: spec.BaseAPI, ChatBaseUrl: spec.ChatBaseURL, ResponsesBaseUrl: spec.ResponsesBaseURL,
			AnthropicBaseUrl: spec.AnthropicBaseURL, ModelsUrl: spec.ModelsURL, AuthHeader: spec.AuthHeader,
			FetchModels: fetchModels, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status, AllowedProjectIds: allowed,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model gateway provider with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, orphan); err != nil {
			return err
		}
		if syncOpts != curOpts {
			if p, err = setModelSyncOptions(ctx, q, tenantID, id, syncOpts); err != nil {
				return err
			}
		}
		if in.EffortRounding != nil && *in.EffortRounding != cur.EffortRounding {
			if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
				TenantID: tenantID, ID: id, EffortRounding: *in.EffortRounding,
			}); err != nil {
				return err
			}
			changed["effort_rounding"] = *in.EffortRounding
		}
		if options != curOptions {
			if p, err = setManagementOptions(ctx, q, tenantID, id, curOptions, options, changed); err != nil {
				return err
			}
		}
		if in.SingleUpstreamAccount != nil && *in.SingleUpstreamAccount != cur.SingleUpstreamAccount {
			// Keep existing bindings on withdrawal: calls return CONTINUATION_UNSUPPORTED and resume if re-attested within TTL.
			if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
				TenantID: tenantID, ID: id, SingleUpstreamAccount: *in.SingleUpstreamAccount,
			}); err != nil {
				return err
			}
			changed["single_upstream_account"] = *in.SingleUpstreamAccount
		}
		if reprobe || clearProbe {
			result := ""
			if reprobe {
				result = domain.GatewayManagementProbePending
			}
			if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
				TenantID: tenantID, ID: id, ManagementScope: mscope, ManagementResult: result,
			}); err != nil {
				return err
			}
			if mscope != cur.ManagementScope {
				changed["management_scope"] = mscope
			}
		}
		if attest || clearAttest {
			by, at := pgtype.Text{}, pgtype.Timestamptz{}
			if attest {
				by, at = text(userID), ts(s.now().UTC())
			}
			if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
				TenantID: tenantID, ID: id, DedicatedAttestedBy: by, DedicatedAttestedAt: at,
			}); err != nil {
				return err
			}
			changed["dedicated_attested"] = attest
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil || !reprobe {
		return out, err
	}
	return s.probeAfterSave(ctx, out)
}

// 逐协议比对 scheme/host/port/path 及目录与外部范围；仅允许同源同前缀新增原本缺失的兄弟协议。
func providerBackendChanged(cur sqlc.ModelGatewayProvider, spec domain.GatewayProviderSpec) bool {
	if spec.InferenceBaseURL != cur.InferenceBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef {
		return true
	}
	curSet := savedProviderURLSet(cur)
	primary, hasSinglePrimary := curSet.PrimaryConfiguredURL()
	allowSameOriginAddition := func(oldVal, newVal string) bool {
		if oldVal != "" || newVal == "" {
			return false
		}
		return hasSinglePrimary && domain.SameOriginAndPrefix(newVal, primary)
	}
	for _, proto := range []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolAnthropic} {
		oldEff, _ := domain.ResolveNativeProviderURL(cur.UpstreamProvider, cur.UpstreamBaseUrl, cur.ChatBaseUrl, cur.ResponsesBaseUrl, cur.AnthropicBaseUrl, proto)
		newEff, _ := domain.ResolveNativeProviderURL(spec.UpstreamProvider, spec.UpstreamBaseURL, spec.ChatBaseURL, spec.ResponsesBaseURL, spec.AnthropicBaseURL, proto)
		if oldEff.Raw != newEff.Raw || (oldEff.Raw != "" && oldEff.PathStyle != newEff.PathStyle) {
			if !allowSameOriginAddition(oldEff.Raw, newEff.Raw) {
				return true
			}
		}
	}
	// models_url 携带鉴权凭据，须按规范化有效目录端点比对，避免改址泄露或等价清空误删账户。
	if spec.ModelsURL != cur.ModelsUrl {
		newSet := domain.SavedProviderURLSet{
			UpstreamProvider: spec.UpstreamProvider,
			UpstreamBaseURL:  spec.UpstreamBaseURL,
			ChatBaseURL:      spec.ChatBaseURL,
			ResponsesBaseURL: spec.ResponsesBaseURL,
			AnthropicBaseURL: spec.AnthropicBaseURL,
			ModelsURL:        spec.ModelsURL,
		}
		oldScheme, oldHost, oldPath, oldOK := domain.EffectiveProviderCatalogURL(curSet, cur.BaseApi)
		newScheme, newHost, newPath, newOK := domain.EffectiveProviderCatalogURL(newSet, spec.BaseAPI)
		if !oldOK || !newOK || oldScheme != newScheme || oldHost != newHost || oldPath != newPath {
			return true
		}
	}
	if spec.UpstreamBaseURL != cur.UpstreamBaseUrl && !allowSameOriginAddition(cur.UpstreamBaseUrl, spec.UpstreamBaseURL) {
		return true
	}
	return false
}

func (s *ModelGatewayService) invalidateProviderAccountsTx(ctx context.Context, q *sqlc.Queries, tenantID, providerID string) (int, error) {
	secretIDs, err := q.ListModelGatewayAccountSecretIDs(ctx, sqlc.ListModelGatewayAccountSecretIDsParams{
		TenantID: tenantID, ProviderID: providerID,
	})
	if err != nil {
		return 0, err
	}
	deleted := 0
	var afterCreated pgtype.Timestamptz
	var afterID pgtype.Text
	for {
		rows, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
			TenantID:       tenantID,
			ProviderID:     providerID,
			AfterCreatedAt: afterCreated,
			AfterID:        afterID,
			PageLimit:      200,
		})
		if err != nil {
			return 0, err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			if _, err := q.DeleteModelGatewayAccount(ctx, sqlc.DeleteModelGatewayAccountParams{
				TenantID: tenantID, ProviderID: providerID, ID: r.ModelGatewayAccount.ID,
			}); err != nil {
				return 0, err
			}
			deleted++
		}
		if len(rows) < 200 {
			break
		}
		last := rows[len(rows)-1].ModelGatewayAccount
		afterCreated, afterID = last.CreatedAt, text(last.ID)
	}
	if err := s.deleteGatewaySecrets(ctx, q, tenantID, secretIDs...); err != nil {
		return 0, err
	}
	return deleted, nil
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

// 删托管 Key 须先于删连接（依赖凭据），此前先加锁复核无引用/轮换并停用连接以防继续承接流量。
func (s *ModelGatewayService) DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*ProviderDeletion, error) {
	var out *ProviderDeletion
	if deleteManagedKeys {
		res, err := s.cleanupManagedKeys(ctx, id)
		if err != nil {
			return nil, err
		}
		out = &ProviderDeletion{ManagedKeys: res}
	}
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: tenantID, ProviderID: id})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the provider is used by a route group")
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
		if out != nil {
			params["managed_keys_deleted"], params["managed_keys_failed"] = out.ManagedKeys.Deleted, out.ManagedKeys.Failed
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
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
		inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: sc.TenantID, ProviderID: id})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the provider is used by a route group")
		}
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
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.NotFound("model gateway account")
	}
	if err != nil {
		return nil, fmt.Errorf("load model gateway account %s: %w", id, err)
	}
	return newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4), nil
}

func (s *ModelGatewayService) ListAccounts(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[*GatewayAccount], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[*GatewayAccount]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ListModelGatewayAccountsRow) (time.Time, string) {
			return r.ModelGatewayAccount.CreatedAt.Time, r.ModelGatewayAccount.ID
		})
		out.Items = make([]*GatewayAccount, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, newGatewayAccount(r.ModelGatewayAccount, r.CredentialLast4))
		}
		return nil
	})
	return out, err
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
	if err := domain.ValidateAPIKey(*in.APIKey); err != nil {
		return nil, invalidArgument("api_key", err)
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
		id := ids.New(ids.ModelGatewayAccount)
		sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeUpstreamCredential, *in.APIKey)
		if err != nil {
			return err
		}
		a, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
			ID: id, TenantID: tenantID, ProviderID: providerID, SecretID: text(sid), AccountLabel: label, AuthKind: in.AuthKind,
			Status: status, CreatedBy: text(userID), MaxConcurrency: int4Of(limits.MaxConcurrency), MaxRpm: int4Of(limits.MaxRPM),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an account with this label already exists").WithDetails(map[string]any{"field": "account_label"})
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
			Params: map[string]any{
				"provider_id": providerID, "account_label": label, "auth_kind": in.AuthKind, "status": status, "limits": accountLimitsParam(limits),
			},
		}); err != nil {
			return err
		}
		out = newGatewayAccount(a, secret.Last4(*in.APIKey))
		return nil
	})
	return out, err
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
	if in.APIKey != nil {
		if err := domain.ValidateAPIKey(*in.APIKey); err != nil {
			return nil, invalidArgument("api_key", err)
		}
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
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if in.APIKey != nil {
			if !cur.row.SecretID.Valid {
				return invalidArgument("api_key", errors.New("this account has no OpenGent-managed credential"))
			}
			if err := s.rotateGatewaySecret(ctx, q, tenantID, cur.row.SecretID.String, domain.SecretPurposeUpstreamCredential, *in.APIKey); err != nil {
				return err
			}
			changed["value_rotated"] = true
		}
		arg.TenantID = tenantID
		if _, err := q.UpdateModelGatewayAccount(ctx, arg); isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an account with this label already exists").WithDetails(map[string]any{"field": "account_label"})
		} else if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	return out, err
}

func (s *ModelGatewayService) DeleteAccount(ctx context.Context, providerID, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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
	})
}

type CatalogEntryInput struct {
	BackendModel, BackendRouteRef string
	ModelSlug, DisplayName        *string
	Protocols                     *[]string
	ContextTokens                 *int64
	Enabled                       *bool
	Price                         *domain.ModelPrice
	ClearPrice                    bool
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
	if errors.Is(err, pgx.ErrNoRows) {
		return e, errs.NotFound("model catalog entry")
	}
	if err != nil {
		return e, fmt.Errorf("load model catalog entry %s: %w", id, err)
	}
	return e, nil
}

func contextTokens(n int64) pgtype.Int4 {
	return pgtype.Int4{Int32: int32(n), Valid: n > 0} //nolint:gosec // bounded by domain.MaxContextTokens
}

func (s *ModelGatewayService) ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[CatalogEntryView], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[CatalogEntryView]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelCatalogEntries(ctx, sqlc.ListModelCatalogEntriesParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelCatalogEntry) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		out.Items = make([]CatalogEntryView, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, newCatalogEntryView(r))
		}
		return nil
	})
	return out, err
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
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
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
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		out, err = q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
			ID: ids.New(ids.ModelCatalogEntry), TenantID: tenantID, ProviderID: providerID, BackendModel: spec.BackendModel,
			BackendRouteRef: spec.BackendRouteRef, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName, Protocols: spec.Protocols,
			ContextTokens: contextTokens(spec.ContextTokens), Source: "manual", Enabled: enabled, CreatedBy: text(userID),
			PriceSnapshot: priceRaw,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "this backend model is already in the catalog").WithDetails(map[string]any{"field": "backend_model"})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: out.ID,
			Params: map[string]any{
				"provider_id": providerID, "backend_model": spec.BackendModel, "backend_route_ref": spec.BackendRouteRef,
				"model_slug": spec.ModelSlug, "protocols": spec.Protocols, "enabled": enabled, "price": price,
			},
		})
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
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
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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
		switch {
		case in.ClearPrice:
			if len(snapshot) > 0 {
				changed["price"] = nil
			}
			snapshot = nil
		case price != nil:
			if old, ok := decodePrice(cur.PriceSnapshot); !ok || old != *price {
				changed["price"] = price
			}
			snapshot = priceRaw
		}
		out, err = q.UpdateModelCatalogEntry(ctx, sqlc.UpdateModelCatalogEntryParams{
			TenantID: tenantID, ProviderID: providerID, ID: id, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName,
			Protocols: spec.Protocols, ContextTokens: contextTokens(spec.ContextTokens), Enabled: enabled,
			PriceSnapshot: snapshot,
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id, Params: changed,
		})
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) DeleteCatalogEntry(ctx context.Context, providerID, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		inUse, err := q.ModelCatalogEntryInUse(ctx, sqlc.ModelCatalogEntryInUseParams{
			TenantID: tenantID, ProviderID: providerID, BackendModel: cur.BackendModel, BackendRouteRef: cur.BackendRouteRef,
		})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the catalog entry is used by a route group")
		}
		if _, err := q.DeleteModelCatalogEntry(ctx, sqlc.DeleteModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id,
			Params: map[string]any{"provider_id": providerID, "backend_model": cur.BackendModel, "model_slug": cur.ModelSlug},
		})
	})
}
