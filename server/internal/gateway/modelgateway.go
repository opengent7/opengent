package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/copilot"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

// 统一 404，不区分路由组不存在或无权限，防跨项目枚举。
var ErrModelRouteNotFound = errors.New("model route not found")

var errAttemptNotPersisted = errors.New("model attempt not persisted")

type AttemptRecorder interface {
	// 调用上游前先写 dispatching 记录；失败时禁止调用上游。
	StartAttempt(ctx context.Context, a ModelAttempt) error
	// 仅更新 dispatching/unknown 尝试；末次尝试通常随终态事件同事务提交。
	FinishAttempt(ctx context.Context, r ModelAttemptResult) error
}

// 仅含尝试元数据，严禁包含正文、头与凭据。
type ModelAttempt struct {
	AttemptID      string
	RequestID      string
	AttemptNo      int
	TenantID       string
	ProjectID      string
	UserID         string
	InstanceID     string
	CallerKind     string
	VirtualKeyID   string
	TargetScope    string
	RouteGroupID   string
	RevisionID     string
	ProviderID     string
	AccountID      string
	RequestedModel string
	StartedAt      time.Time
	// true 时 RevisionID 为绑定快照版本而非当前发布版本。
	Continuation           bool
	MatchedPolicyIDs       []string
	ContentRouteSource     string
	ContentRouteRuleID     string
	ContentRouteConfidence string
}

type ModelAttemptResult struct {
	TenantID       string
	RequestID      string
	AttemptID      string
	Status         string
	ErrorClass     string
	StatusCode     int32
	Wrote          bool
	FirstByteMS    int64
	LatencyMS      int64
	FinishedAt     time.Time
	BackendTraceID string
	// 仅在失败切换被替换时设置；末次尝试用量记在终态事件上，避免重复计费。
	Usage *ModelAttemptUsage
}

// UsageStatus 为 unknown 时账本存 NULL，绝不当作 0。
type ModelAttemptUsage struct {
	ServedModel                       string
	UsageStatus                       string
	InputTokens, OutputTokens         int64
	CacheReadTokens, CacheWriteTokens int64
	CacheWrite1hTokens                int64
	ReasoningTokens                   int64
	WebSearchRequests                 int64
	StopReason                        string
	Price                             *ModelPriceSnapshot
	IsSubscription                    bool
}

type ModelAlertEmitter interface {
	EmitAlert(ctx context.Context, tenantID string, payload notify.AlertPayload)
}

// EvalTrialPayloadEvent carries scrubbed request/response previews and all 3 D-142/D-144
// capture epochs pinned at request start for an mTLS ephemeral agent_eval instance.
type EvalTrialPayloadEvent struct {
	TenantID                   string
	SuiteID                    string
	RunID                      string
	TrialID                    string
	RequestID                  string
	CallerKind                 string
	RequestBody                string
	ResponseBody               string
	PlatformBodyCaptureEpoch   int64
	TenantEvalBodyCaptureEpoch int64
	SuiteCaptureEpoch          int64
	MaxBytes                   int
	RetentionDays              int
	OccurredAt                 time.Time
}

// EvalPayloadSink persists envelope-encrypted Eval trial payloads under D-142/D-144 epoch fencing.
type EvalPayloadSink interface {
	RecordEvalTrialPayload(ctx context.Context, ev EvalTrialPayloadEvent) (bool, error)
}

type ModelGateway struct {
	Limits                 wire.Limits
	Routes                 ModelRouteResolver
	Plugins                map[string]modelgateway.Plugin
	Registry               *route.Registry
	MaxAttempts            int
	AccountLimits          route.Limits
	Attempts               AttemptRecorder
	Connections            ModelConnectionResolver
	TestTimeout            time.Duration
	Management             ModelManagementResolver
	ManagementTimeout      time.Duration
	KeyRotations           ModelKeyRotationStore
	RotationVerifyWindow   time.Duration
	breaker                managementBreaker
	Metrics                *ModelGatewayMetrics
	Continuations          ContinuationResolver
	RevisionFencer         RouteRevisionFencer
	ContinuationTTL        time.Duration
	PIIRegistry            *pii.Registry
	Budget                 BudgetChecker
	Alerts                 ModelAlertEmitter
	MagpiePlugins          *magpieplugin.Manager
	CredentialUpdater      ModelCredentialUpdater
	SubscriptionOps        SubscriptionAccountOps
	ChatGPTEndpoints       chatgpt.Endpoints
	CopilotEndpoints       copilot.Endpoints
	SessionHMACKey         []byte
	ProbeClient            *http.Client
	SavedNativeProbeClient *http.Client
	// D-144: server-side ephemeral lease resolver for RV replay locking and Eval trial attribution.
	EphemeralLeases EphemeralLeaseResolver
	// D-144 M4: envelope-encrypted Eval trial body capture sink (independent of model_gateway_body_capture).
	EvalPayloads EvalPayloadSink
	// 仅供测试放行 httptest 回环地址，生产永不启用。
	AllowLoopbackProbe            bool
	InstanceID                    string
	instanceIDOnce                sync.Once
	autoInstanceID                string
	probeClientOnce               sync.Once
	defaultProbeClient            *http.Client
	savedNativeProbeOnce          sync.Once
	defaultSavedNativeProbeClient *http.Client
}

func (g *ModelGateway) instanceID() string {
	if g == nil {
		return ""
	}
	if g.InstanceID != "" {
		return g.InstanceID
	}
	g.instanceIDOnce.Do(func() {
		var buf [12]byte
		_, _ = rand.Read(buf[:])
		g.autoInstanceID = "mgwinst_" + hex.EncodeToString(buf[:])
	})
	return g.autoInstanceID
}

// Close drains background ModelGateway workers (such as the bounded async Eval payload queue)
// up to ctx deadline and closes plugin host processes. Safe to call multiple times.
func (g *ModelGateway) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var errsList []error
	if closer, ok := g.EvalPayloads.(interface{ Close(context.Context) error }); ok && closer != nil {
		if err := closer.Close(ctx); err != nil {
			errsList = append(errsList, err)
		}
	}
	if g.MagpiePlugins != nil {
		if err := g.MagpiePlugins.Close(); err != nil {
			errsList = append(errsList, err)
		}
	}
	return errors.Join(errsList...)
}

type ResolvedUpstreamURL struct {
	URL              *url.URL
	PathStyle        string
	AuthHeader       string
	UpstreamProvider string
	CloudConfig      domain.UpstreamCloudConfig
	PluginDefaultURL bool
}

type ModelRouteResolver interface {
	ResolveModelRoute(ctx context.Context, caller Upstream, model string) (ModelRoute, error)
	ModelCredential(ctx context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error)
}

type ModelRoute struct {
	RouteGroupID string
	// continuation_model_mismatch=ignore 时仍以此发布 slug 匹配策略。
	ModelSlug  string
	RevisionID string
	Strategy   string
	Members    []route.Member
	// 成员在 members_snapshot 中的序号（供 continuation 绑定定位），为空时取 Members 下标。
	MemberIndexes         []int
	BaseURLs              map[string]*url.URL
	ProviderURLs          map[string]map[wire.Protocol]ResolvedUpstreamURL
	ProviderUpdatedAt     map[string]time.Time
	AffinityMode          string
	SinkMode              string
	FirstTokenTimeoutSec  int32
	PatienceSec           int32
	AccountLimits         map[string]domain.AccountLimits
	AccountMeta           map[string]AccountRouteMeta
	Prices                []*ModelPriceSnapshot
	Skipped               []SkippedMember
	LoopGuard             bool
	StreamContinuation    bool
	PIIMasking            bool
	PIIMaskingOverride    string
	PIIConfig             *domain.PIIMaskingConfig
	ContentRoutingEnabled bool
	ContentRouting        *domain.ContentRoutingPolicy
	DecisionTarget        *DecisionTarget
	Policies              []domain.ModelGatewayPolicy
	D129                  domain.EffectiveModelGatewayD129
}

type SkippedMember struct {
	ProviderID string
	PluginKey  string
	Reason     string
}

type ModelPriceSnapshot struct {
	CatalogEntryID string
	Price          domain.ModelPrice
}

func (g *ModelGateway) memberLimits(m route.Member, overrides map[string]domain.AccountLimits) route.Member {
	m.Limits = g.AccountLimits
	for _, acct := range m.Accounts {
		l, ok := overrides[acct]
		if !ok {
			continue
		}
		if m.AccountLimits == nil {
			m.AccountLimits = map[string]route.Limits{}
		}
		conc, rpm := l.Effective(g.AccountLimits.MaxConcurrency, g.AccountLimits.MaxRPM)
		m.AccountLimits[acct] = route.Limits{MaxConcurrency: conc, MaxRPM: rpm}
	}
	return m
}

func (g *ModelGateway) attempts() int {
	if g.MaxAttempts <= 0 {
		return 3
	}
	return g.MaxAttempts
}

// ProviderURLs 命中 providerID 时为权威来源，缺失协议绝不回退到 BaseURLs。
func (rt ModelRoute) upstreamURL(providerID string, proto wire.Protocol) (ResolvedUpstreamURL, bool) {
	if byProto, hasMap := rt.ProviderURLs[providerID]; hasMap {
		if u, ok := byProto[proto]; ok && u.URL != nil {
			return u, true
		}
		return ResolvedUpstreamURL{}, false
	}
	if u := rt.BaseURLs[providerID]; u != nil {
		return ResolvedUpstreamURL{URL: u}, true
	}
	return ResolvedUpstreamURL{}, false
}

func candidateProtocol(plugin modelgateway.Plugin, conversion string, client, fallback wire.Protocol) (wire.Protocol, bool) {
	if conversion == domain.GatewayConversionBackend {
		manifest := plugin.Manifest()
		if manifest.Kind == modelgateway.KindExternalConnector && slices.Contains(manifest.SupportedProtocols, client) {
			return client, true
		}
	}
	return fallback, false
}

// 正文与上游 Key 仅驻留内存不入日志/事件；调用上游前先写 dispatching 尝试记录。
func (p *CredentialProxy) serveModelGateway(w http.ResponseWriter, r *http.Request, instanceID, serial, rest string) {
	seg, path, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !wire.AllowedEndpoint(proto, r.Method, path) {
		// 仅放行推理端点：batches/files/fine-tuning 会触及共享上游账户中其他成员的数据，鉴权前即拒绝。
		p.ModelGateway.Metrics.endpointBlocked(p.Logger, proto, r.Method, path, entryInstance, instanceID)
		writeEndpointNotFound(w, proto)
		return
	}
	if !p.allow(w, instanceID, proto) {
		return
	}
	detectAndStripTrialSpoofHeaders(r.Header, p.ModelGateway.Metrics)
	stripModelKeyHeaders(r.Header)
	stripModelKeyQuery(r)
	start := time.Now()
	caller, err := p.Resolver.ResolveCaller(r.Context(), instanceID, serial)
	p.dispatchModel(w, r, proto, path, ModelCaller{Upstream: caller, InstanceID: instanceID, CertSerial: serial}, err, start)
}

type ModelCaller struct {
	Upstream
	InstanceID        string
	CertSerial        string
	VirtualKeyID      string
	RouteGroupIDs     []string
	ModelPatterns     []string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

func (c ModelCaller) callerKind() string {
	if c.VirtualKeyID != "" {
		return domain.LLMCallerVirtualKey
	}
	return domain.LLMCallerInstance
}

func (c ModelCaller) stickyScope() string {
	if c.VirtualKeyID != "" {
		return "vk:" + c.VirtualKeyID
	}
	return c.InstanceID
}

type stickyPreprocessInput struct {
	proto                wire.Protocol
	body                 []byte
	headers              http.Header
	caller               ModelCaller
	revisionID           string
	affinityMode         string
	candCount            int
	continuation         bool
	contentRoutingActive bool
}

func effectiveAffinityMode(mode string) string {
	if mode == "" {
		return route.AffinitySession
	}
	return mode
}

func affinityNeedsNewUserTurn(mode string) bool {
	return mode == route.AffinityTurn || mode == route.AffinityAuto
}

func resolveStickyAndTurn(in stickyPreprocessInput) (sticky string, isNewUserTurn bool) {
	return resolveStickyAndTurnWith(in, translate.PrefixHash, translate.IsNewUserTurn)
}

func resolveStickyAndTurnWith(
	in stickyPreprocessInput,
	prefixHashFn func(wire.Protocol, []byte) string,
	isNewUserTurnFn func(wire.Protocol, []byte) bool,
) (sticky string, isNewUserTurn bool) {
	if in.candCount <= 1 || in.continuation || in.contentRoutingActive || in.affinityMode == route.AffinityOff {
		return "", false
	}
	scope := in.caller.stickyScope() + "|" + in.revisionID
	// 先尝试从请求头推导会话键；命中时避免扫描正文计算前缀哈希。
	sticky = route.SessionKey(scope, in.headers, "")
	if sticky == "" {
		if prefixHash := prefixHashFn(in.proto, in.body); prefixHash != "" {
			sticky = route.SessionKey(scope, nil, prefixHash)
		}
	}
	if sticky != "" && affinityNeedsNewUserTurn(in.affinityMode) {
		isNewUserTurn = isNewUserTurnFn(in.proto, in.body)
	}
	return sticky, isNewUserTurn
}

func (p *CredentialProxy) dispatchModel(w http.ResponseWriter, r *http.Request, proto wire.Protocol, path string, mc ModelCaller,
	authErr error, start time.Time,
) {
	g := p.ModelGateway
	caller, instanceID, err := mc.Upstream, mc.InstanceID, authErr
	rec := modelRequest{proxy: p, r: r, up: caller, instanceID: instanceID, path: domain.LLMPathModelGateway, start: start}
	rec.gateway.RequestID = ids.New(ids.ModelRequest)
	rec.gateway.CallerKind, rec.gateway.VirtualKeyID = mc.callerKind(), mc.VirtualKeyID
	rec.gateway.ClientProtocol = string(proto)
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	var (
		status              int
		outcome, errorClass string
		bytesIn             int64
		attempts            int
		wrote               bool
		continuation        bool
		finishPendingSpend  func(committed bool)
	)
	defer func() {
		if wrote {
			rec.firstByte = cw.first
		}
		recorded := false
		defer func() {
			if finishPendingSpend != nil {
				finishPendingSpend(recorded)
			}
		}()
		recorded = rec.record(status, outcome, errorClass, bytesIn, cw.n)
		if finishPendingSpend != nil {
			finishPendingSpend(recorded)
			finishPendingSpend = nil
		}
		if !recorded && rec.gateway.FinalAttempt != nil {
			// 终态事件未写入时仍须关闭末次尝试，否则将残留 dispatching 被判 unknown。
			g.finishAttempt(r.Context(), p, rec.gateway.FinalAttempt)
		}
		p.Logger.InfoContext(r.Context(), "model gateway request",
			"instance_id", instanceID, "virtual_key_id", mc.VirtualKeyID, "tenant_id", caller.TenantID, "protocol", string(proto), "method", r.Method,
			"status", status, "outcome", outcome, "error_class", errorClass, "route_group_id", rec.gateway.RouteGroupID,
			"revision_id", rec.gateway.RevisionID, "provider_id", rec.gateway.ProviderID, "account_id", rec.gateway.AccountID,
			"attempts", attempts, "continuation", continuation, "usage_status", rec.gateway.UsageStatus,
			"duration_ms", time.Since(start).Milliseconds())
	}()
	fail := func(code int, o, class string, e errs.Code, msg string) {
		status, outcome, errorClass = code, o, class
		wire.WriteError(cw, proto, code, e, msg)
	}
	switch {
	case errors.Is(err, ErrCredentialDenied):
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePermissionDenied, "model gateway access denied")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model gateway caller", "instance_id", instanceID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}

	body, code, err := wire.ReadRequestBody(cw, r, g.Limits)
	defer clear(body)
	bytesIn = int64(len(body))
	if err != nil {
		msg, e := "the request body could not be read", errs.CodeInvalidArgument
		if code == http.StatusRequestEntityTooLarge {
			msg, e = "the request body is too large", errs.CodePayloadTooLarge
		}
		fail(code, domain.LLMStatusFailed, domain.LLMErrorBadRequest, e, msg)
		return
	}
	if err := wire.RejectAmbiguousRequestKeys(proto, body); err != nil {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"the request must not contain duplicate or non-canonical JSON fields")
		return
	}
	// D-144: resolve server-side ephemeral lease ONLY for mTLS instance callers (NEVER virtual keys).
	var ephLease *EphemeralLeaseBinding
	if g.EphemeralLeases != nil && mc.callerKind() == domain.LLMCallerInstance && instanceID != "" {
		l, lerr := g.EphemeralLeases.ResolveEphemeralLease(r.Context(), caller.TenantID, instanceID)
		if lerr != nil {
			p.Logger.ErrorContext(r.Context(), "resolve ephemeral lease", "instance_id", instanceID, "error", lerr)
			fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "ephemeral lease resolver unavailable")
			return
		}
		ephLease = l
	}
	if isRuntimeVerificationLease(mc, ephLease) {
		// Hard-lock runtime_verification instances to the deterministic replay plugin ONLY:
		// zero real routes, zero upstream credentials, zero body capture (D-144 M2).
		res, rerr := g.dispatchRuntimeVerificationReplay(r.Context(), cw, r, proto, path, body, mc, ephLease)
		wrote = res.Wrote
		status = res.StatusCode
		if rerr != nil {
			outcome, errorClass = domain.LLMStatusFailed, domain.LLMErrorUpstreamHTTP
			return
		}
		outcome, errorClass = domain.LLMStatusSucceeded, domain.LLMErrorNone
		rec.gateway.UsageStatus = domain.LLMUsageComplete
		rec.gateway.InputTokens = int64(res.Usage.Input)
		rec.gateway.OutputTokens = int64(res.Usage.Output)
		return
	}
	if ephLease != nil && ephLease.OwnerKind == domain.EphemeralOwnerAgentEval && ephLease.EvalApprovalID != "" && !ephLease.EvalApprovalActive {
		// D-144 M3: immediately block trial requests if #31 eval approval was revoked or digest drifted.
		g.Metrics.RecordInvariantViolation(telemetry.InvariantSubscriptionDriftBlock)
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeProviderPluginNotAllowed,
			"eval subscription plugin approval has been revoked or its digest has changed")
		return
	}
	// 单遍零分配扫描顶层 JSON 字段，供 ReadRequestMeta / measureContextSegments / ReadResponsesState 共享。
	var topBacking [32]wire.TopLevelField
	var topFields []wire.TopLevelField
	topOK := false
	if n, overflow, ok := wire.ScanTopLevelFields(body, topBacking[:]); ok {
		if !overflow {
			topFields = topBacking[:n]
			topOK = true
		} else if obj, ok := wire.ParseTopLevelObject(body); ok {
			topFields = obj.Fields
			topOK = true
		}
	}
	var meta meter.RequestMeta
	if !topOK {
		err = meter.ErrInvalidRequest
	} else {
		meta, err = meter.ReadRequestMetaFromFields(body, topFields)
	}
	if proto == wire.Gemini {
		pathModel, pathAction, ok := wire.ParseGeminiAction(path)
		if err != nil || !ok || pathModel == "" {
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
				"the request must be a JSON object naming a model")
			return
		}
		meta.Model = pathModel
		meta.Stream = pathAction == "streamGenerateContent"
	} else if err != nil || meta.Model == "" {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"the request must be a JSON object naming a model")
		return
	}
	rec.gateway.RequestedModel = meta.Model
	if ephLease != nil && ephLease.OwnerKind == domain.EphemeralOwnerAgentEval &&
		ephLease.RequestedModel != "" && meta.Model != ephLease.RequestedModel {
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePermissionDenied,
			"eval trial is pinned to a different model")
		return
	}
	streamVal := meta.Stream
	rec.gateway.Stream = &streamVal
	rec.gateway.SessionHash = computeSessionHash(g.SessionHMACKey, caller.TenantID, mc.stickyScope(), r.Header, p.now())
	rec.gateway.SystemBytes, rec.gateway.ToolsBytes, rec.gateway.MessagesBytes = measureContextSegmentsFromFields(proto, body, topFields)
	var rs meter.ResponsesState
	if proto == wire.Responses {
		if rs, err = meter.ReadResponsesStateFromFields(body, topFields); err != nil {
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
				"the request must be a JSON object naming a model")
			return
		}
		switch {
		case rs.Conversation:
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported,
				"conversation objects are not supported through the model gateway; use previous_response_id or send the full input")
			return
		case rs.PreviousResponseID != "" && !domain.ValidResponseID(rs.PreviousResponseID):
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationExpired, continuationExpiredMessage)
			return
		}
	}
	continuation = rs.PreviousResponseID != ""

	var rt ModelRoute
	switch {
	case g.Routes == nil || !domain.VirtualKeyAllowsModel(mc.ModelPatterns, meta.Model):
		err = ErrModelRouteNotFound
	case continuation:
		// the bound connection and revision only: no other candidate, never the newest revision
		rt, err = g.continuationRoute(r.Context(), p, mc, meta.Model, rs.PreviousResponseID)
	default:
		rt, err = g.Routes.ResolveModelRoute(r.Context(), caller, meta.Model)
		if err == nil && !domain.VirtualKeyAllowsRouteGroup(mc.RouteGroupIDs, rt.RouteGroupID) {
			rt, err = ModelRoute{}, ErrModelRouteNotFound
		}
	}
	switch {
	case errors.Is(err, ErrContinuationNotFound):
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationExpired, continuationExpiredMessage)
		return
	case errors.Is(err, ErrContinuationRevoked):
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeContinuationRevoked, continuationRevokedMessage)
		return
	case errors.Is(err, ErrContinuationModelMismatch):
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
			"a continuation must name the model of the response it continues")
		return
	case errors.Is(err, ErrModelRouteNotFound):
		fail(http.StatusNotFound, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeNotFound, "the model is not available to this caller")
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "resolve model route", "instance_id", instanceID, "tenant_id", caller.TenantID, "error", err)
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}
	if ephLease != nil && ephLease.OwnerKind == domain.EphemeralOwnerAgentEval &&
		ephLease.RouteGroupID != "" && rt.RouteGroupID != ephLease.RouteGroupID {
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePermissionDenied,
			"eval trial is pinned to a different model route group")
		return
	}
	rec.gateway.RouteGroupID, rec.gateway.RevisionID = rt.RouteGroupID, rt.RevisionID
	if g.Budget != nil {
		dec, berr := g.Budget.CheckAndAcquire(r.Context(), mc)
		if berr != nil {
			p.Logger.ErrorContext(r.Context(), "check model gateway budget", "tenant_id", caller.TenantID, "project_id", caller.ProjectID, "virtual_key_id", mc.VirtualKeyID, "error", berr)
			fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
			return
		}
		if !dec.Allowed {
			p.Logger.InfoContext(r.Context(), "model gateway request rejected by budget guard", "tenant_id", caller.TenantID, "project_id", caller.ProjectID, "virtual_key_id", mc.VirtualKeyID, "reason", dec.Reason)
			if g.Alerts != nil && (dec.Reason == "virtual_key_budget_exceeded" || dec.Reason == "project_budget_exceeded") {
				g.Alerts.EmitAlert(r.Context(), caller.TenantID, notify.AlertPayload{
					EventType:  domain.AlertEventBudgetExceeded,
					Severity:   "critical",
					Title:      "LLM budget limit exceeded",
					Summary:    fmt.Sprintf("Model request %s for model %s was rejected (%s).", rec.gateway.RequestID, meta.Model, dec.Reason),
					Metadata:   map[string]any{"request_id": rec.gateway.RequestID, "project_id": caller.ProjectID, "virtual_key_id": mc.VirtualKeyID, "model": meta.Model, "reason": dec.Reason},
					OccurredAt: p.now().UTC(),
				})
			}
			fail(dec.HTTPStatus, domain.LLMStatusDenied, domain.LLMErrorDenied, dec.ErrCode, dec.Message)
			return
		}
		if dec.ThresholdWarning && g.Alerts != nil {
			g.Alerts.EmitAlert(r.Context(), caller.TenantID, notify.AlertPayload{
				EventType:  domain.AlertEventBudgetThreshold,
				Severity:   "warning",
				Title:      "LLM budget threshold reached",
				Summary:    fmt.Sprintf("LLM spend for %s reached 80%% of configured budget (model %s).", dec.ThresholdScope, meta.Model),
				Metadata:   map[string]any{"scope": dec.ThresholdScope, "project_id": caller.ProjectID, "virtual_key_id": mc.VirtualKeyID, "model": meta.Model},
				OccurredAt: p.now().UTC(),
			})
		}
		if dec.Release != nil {
			defer dec.Release()
		}
	}
	for _, skip := range rt.Skipped {
		p.Logger.InfoContext(r.Context(), "model gateway route member skipped", "instance_id", instanceID, "tenant_id", caller.TenantID,
			"route_group_id", rt.RouteGroupID, "provider_id", skip.ProviderID, "plugin_key", skip.PluginKey, "reason", skip.Reason)
	}

	members := make([]route.Member, len(rt.Members))
	for i, m := range rt.Members {
		members[i] = g.memberLimits(m, rt.AccountLimits)
	}
	stateless := false
	cands := route.Candidates(members, func(m route.Member) bool {
		plugin, plugged := g.Plugins[m.PluginKey]
		if !plugged {
			return false
		}
		up, _ := candidateProtocol(plugin, m.Conversion, proto, m.Protocol)
		if _, hasURL := rt.upstreamURL(m.ProviderID, up); !hasURL {
			return false
		}
		if !continuation {
			return up == proto || translate.Supported(proto, up)
		}
		// Continuation 须同协议直通且插件保证单上游账户亲和，禁止跨协议翻译。
		if up != proto {
			return false
		}
		if !keepsContinuations(plugin, m.SingleUpstreamAccount) {
			stateless = true
			return false
		}
		return true
	})
	for i := range cands {
		// 外部后端（如 Sub2API）可能按协议拒绝同一 Key，因此 403 仅冷却当前协议维度。
		if plugin := g.Plugins[cands[i].PluginKey]; plugin.Manifest().Kind == modelgateway.KindExternalConnector {
			cands[i].ProtocolScope, _ = candidateProtocol(plugin, cands[i].Conversion, proto, cands[i].Protocol)
		}
	}
	if continuation && len(cands) == 0 && stateless {
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationUnsupportedMessage)
		return
	}
	if continuation && len(cands) == 0 {
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodeContinuationRevoked, continuationRevokedMessage)
		return
	}
	isInferencePath := translate.IsInferencePath(proto, path)
	policyModelSlug := rt.ModelSlug
	if policyModelSlug == "" {
		policyModelSlug = meta.Model
	}
	contentRoutingActive := rt.ContentRoutingEnabled && rt.ContentRouting.Active()
	structuredPolicyActive := rt.ContentRoutingEnabled && mgpolicy.AnyNeedsStructuredContentFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	enforcedStructuredPolicyActive := rt.ContentRoutingEnabled && mgpolicy.AnyEnforcedNeedsStructuredContentFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	regexPolicyActive := rt.D129.PolicyRegex && mgpolicy.AnyNeedsRegexFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	enforcedRegexPolicyActive := rt.D129.PolicyRegex && mgpolicy.AnyEnforcedNeedsRegexFor(
		rt.Policies, mc.callerKind(), caller.ProjectID, rt.RouteGroupID, policyModelSlug, string(proto),
	)
	// Enforce-mode structured content policies AND D-129 prompt_regexes guardrails are mutually exclusive with stateful continuation.
	enforcedContentPolicyActive := enforcedStructuredPolicyActive || enforcedRegexPolicyActive
	routePIIMasking := domain.EffectiveRoutePIIMasking(rt.PIIMasking, rt.PIIMaskingOverride, false)
	if continuation && (routePIIMasking || contentRoutingActive || enforcedContentPolicyActive) {
		// PII 脱敏、内容路由及内容/正则检测策略与有状态 continuation 互斥。
		fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationPhase3ConflictMessage)
		return
	}
	recordPolicyMatch := func(m mgpolicy.MatchedPolicy, acts []string) {
		if len(acts) == 0 {
			return
		}
		for _, act := range acts {
			g.Metrics.policyEvaluated(m.Mode, act)
		}
		p.Logger.InfoContext(r.Context(), "model gateway policy matched",
			"tenant_id", caller.TenantID, "route_group_id", rt.RouteGroupID,
			"policy_id", m.PolicyID, "mode", m.Mode, "actions", acts)
	}
	var policyRes mgpolicy.Result
	if len(rt.Policies) > 0 {
		pin := mgpolicy.Input{
			CallerKind:        mc.callerKind(),
			ProjectID:         caller.ProjectID,
			RouteGroupID:      rt.RouteGroupID,
			ModelSlug:         policyModelSlug,
			Protocol:          string(proto),
			Stream:            meta.Stream,
			RequestBytes:      bytesIn,
			NowUTC:            p.now().UTC(),
			AllowRegex:        !continuation && rt.D129.PolicyRegex,
			AllowSystemPrompt: rt.D129.PolicySystemPrompt,
		}
		if !continuation && structuredPolicyActive {
			f, ok := mgpolicy.ExtractFeatures(proto, body)
			if !ok {
				fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeInvalidArgument,
					"the request must be a JSON object naming a model")
				return
			}
			pin.ContentAvailable = true
			pin.HasTools = f.HasTools
			pin.HasImages = f.HasImages
			pin.MessageChars = f.MessageChars
		}
		if !continuation && regexPolicyActive {
			pin.PromptText = mgpolicy.ExtractPromptText(proto, body, 64<<10)
		}
		policyRes = mgpolicy.Evaluate(rt.Policies, pin)
		for _, m := range policyRes.Matched {
			if m.Mode == domain.PolicyModeAuditOnly {
				recordPolicyMatch(m, m.Actions.ActionNames())
			}
		}
		if policyRes.Denied {
			for _, m := range policyRes.Enforced {
				recordPolicyMatch(m, m.Actions.ActionNames())
			}
			fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, errs.CodePolicyDenied,
				"request denied by tenant model gateway policy")
			return
		}
		if continuation && policyRes.RequirePIIRedaction {
			fail(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, errs.CodeContinuationUnsupported, continuationPhase3ConflictMessage)
			return
		}
	}
	if len(cands) == 0 && len(rt.Skipped) > 0 {
		fail(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorPluginDisabled, errs.CodeModelGatewayPluginDisabled,
			"the model gateway plugin serving this model is disabled for this tenant")
		return
	}
	if len(cands) == 0 {
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable, errs.CodeUnavailable,
			"no upstream is available for this model")
		return
	}
	// 仅在放行派发后记录本轮实际生效的非拒绝策略动作。
	for _, m := range policyRes.Enforced {
		eff := m.Actions
		if !isInferencePath {
			eff.CapMaxTokens = nil
			eff.SetReasoningEffort = ""
		}
		if continuation {
			eff.PreferProviderIDs = nil
		}
		recordPolicyMatch(m, eff.ActionNames())
	}
	// 须在 PII 脱敏与 CapMaxTokens 改写前计算粘连键与回合标志，保证跨轮会话粘连一致。
	affinityMode := effectiveAffinityMode(rt.AffinityMode)
	sticky, origIsNewUserTurn := resolveStickyAndTurn(stickyPreprocessInput{
		proto:                proto,
		body:                 body,
		headers:              r.Header,
		caller:               mc,
		revisionID:           rt.RevisionID,
		affinityMode:         affinityMode,
		candCount:            len(cands),
		continuation:         continuation,
		contentRoutingActive: contentRoutingActive,
	})
	origReqTokens := int64(len(body) / 4)

	// PII 脱敏须先于内容路由/决策模型执行，确保决策摘录不含明文敏感信息。
	effectivePIIMasking := domain.EffectiveRoutePIIMasking(rt.PIIMasking, rt.PIIMaskingOverride, policyRes.RequirePIIRedaction)
	reqBody := body
	var piiSess *pii.Session
	if effectivePIIMasking {
		piiSess = p.piiSession(caller.TenantID)
		defer piiSess.Clear()
		if masked, changed := pii.MaskRequestBodyWithConfig(proto, body, piiSess, pii.ConfigFromDomain(rt.PIIConfig)); changed {
			reqBody = masked
			defer clear(masked)
		}
	}
	if isInferencePath && policyRes.CapMaxTokens != nil {
		if capped, changed := mgpolicy.CapMaxTokens(proto, reqBody, *policyRes.CapMaxTokens); changed {
			reqBody = capped
			defer clear(capped)
		}
	}
	if isInferencePath && rt.D129.PolicySystemPrompt && policyRes.InjectSystemPrompt != nil {
		if injected, changed := mgpolicy.ApplySystemPrompt(proto, reqBody, policyRes.InjectSystemPrompt); changed {
			reqBody = injected
			defer clear(injected)
		}
	}

	state := p.routeState(caller.TenantID)
	routePolicy := route.Policy{
		Strategy:          rt.Strategy,
		AffinityMode:      affinityMode,
		SinkMode:          rt.SinkMode,
		FirstTokenTimeout: time.Duration(rt.FirstTokenTimeoutSec) * time.Second,
		Patience:          time.Duration(rt.PatienceSec) * time.Second,
		RequestTokens:     origReqTokens,
		IsNewUserTurn:     origIsNewUserTurn,
	}
	ordered := state.OrderWithPolicy(rt.RevisionID, cands, sticky, routePolicy)
	budget := g.attempts()
	contentAppliedEffort := false
	var contentRouteRes contentRouteOutcome
	if continuation {
		// 有状态 continuation 禁止重试或故障切换，仅尝试绑定候选一次。
		ordered, budget = cands[:1], 1
	} else {
		if isInferencePath && contentRoutingActive {
			var routedBody []byte
			ordered, routedBody, contentRouteRes, contentAppliedEffort = g.applyContentRouting(r.Context(), p, r, proto, mc, rt, ordered, reqBody, routePolicy.RequestTokens)
			if len(routedBody) > 0 && (len(reqBody) == 0 || &routedBody[0] != &reqBody[0]) {
				reqBody = routedBody
				defer clear(routedBody)
			}
		}
		if len(policyRes.PreferProviderIDs) > 0 {
			ordered = mgpolicy.PreferProviders(ordered, policyRes.PreferProviderIDs, routePolicy.RequestTokens, func(c route.Candidate) bool {
				_, resting := state.RestOf(c)
				return resting
			})
		}
	}
	if isInferencePath && policyRes.SetReasoningEffort != "" {
		if rewritten := contentroute.ApplyReasoningEffort(proto, reqBody, policyRes.SetReasoningEffort); len(rewritten) > 0 && (len(reqBody) == 0 || &rewritten[0] != &reqBody[0]) {
			reqBody = rewritten
			defer clear(rewritten)
		}
		contentAppliedEffort = true
	}
	bindable := g.Continuations != nil && proto == wire.Responses && rs.Stored() &&
		isInferencePath && !effectivePIIMasking && !contentRoutingActive && !enforcedContentPolicyActive
	bindCaller := mc.continuationCaller()

	var (
		last               modelgateway.CallResult
		lastUsage          *ModelAttemptUsage
		lastSent           time.Time
		called             int
		lastCalled         route.Candidate
		lastSub            bool
		notPersisted       bool
		failedCands        []route.Candidate
		quotaExhaustedRest []struct {
			cand  route.Candidate
			until time.Time
		}
	)
	dispatchOpts := route.DispatchOptions{
		Budget:            budget,
		Group:             rt.RevisionID,
		Strategy:          rt.Strategy,
		FirstTokenTimeout: routePolicy.FirstTokenTimeout,
		Patience:          routePolicy.Patience,
		RequestTokens:     routePolicy.RequestTokens,
	}
	if continuation {
		dispatchOpts.FirstTokenTimeout = 0
		dispatchOpts.Patience = 0
	}
	evalCaptureActive := g.EvalPayloads != nil &&
		mc.callerKind() == domain.LLMCallerInstance &&
		ephLease != nil &&
		ephLease.OwnerKind == domain.EphemeralOwnerAgentEval &&
		ephLease.TrialID != "" &&
		ephLease.SuiteID != "" &&
		rt.D129.EvalBodyCapture &&
		ephLease.CaptureEnabled

	var respCapture *boundedBodyCapture
	if rt.D129.BodyCapture || evalCaptureActive {
		// Reserve a 4096-byte lookahead beyond BodyCaptureMaxBytes so ScrubPreview can redact secrets straddling the truncation boundary.
		respCapture = &boundedBodyCapture{limit: rt.D129.BodyCaptureMaxBytes + 4096}
		defer func() { clear(respCapture.buf) }()
	}
	out := state.DispatchWithOptions(r.Context(), ordered, dispatchOpts, func(ctx context.Context, c route.Candidate, firstTokenTimeout time.Duration) (bool, error) {
		cred, err := g.loadProbeCredential(ctx, caller.TenantID, c.ProviderID, c.AccountID, rt.ProviderUpdatedAt[c.ProviderID])
		switch {
		case errors.Is(err, ErrCredentialDenied):
			// 凭据已被停用或并发改址版本不匹配时切下一个候选；先前尝试仍保留为 FinalAttempt 供终态事件计费。
			return false, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		case err != nil:
			p.Logger.ErrorContext(ctx, "load model gateway credential", "tenant_id", caller.TenantID,
				"provider_id", c.ProviderID, "account_id", c.AccountID, "error", err)
			return false, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
		plugin := g.Plugins[c.PluginKey]
		upstreamProtocol, direct := candidateProtocol(plugin, c.Conversion, proto, c.Protocol)
		resolved, _ := rt.upstreamURL(c.ProviderID, upstreamProtocol)
		if !credentialAllowedForUpstream(cred, resolved) {
			p.Logger.ErrorContext(ctx, "model gateway credential destination mismatch", "tenant_id", caller.TenantID,
				"provider_id", c.ProviderID, "account_id", c.AccountID)
			return false, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		}
		// 首字节前切换时先关闭上次尝试并落库其用量，避免终态事件覆盖导致漏计。
		if prev := rec.gateway.FinalAttempt; prev != nil {
			prev.Usage = lastUsage
			g.finishAttempt(ctx, p, prev)
			rec.gateway.FinalAttempt, last, lastUsage = nil, modelgateway.CallResult{}, nil
		}
		var matchedPolicyIDs []string
		if len(policyRes.Matched) > 0 {
			matchedPolicyIDs = make([]string, 0, len(policyRes.Matched))
			for _, m := range policyRes.Matched {
				if m.PolicyID != "" {
					matchedPolicyIDs = append(matchedPolicyIDs, m.PolicyID)
				}
			}
		}
		attempt := ModelAttempt{
			AttemptID: ids.New(ids.LLMAttempt), RequestID: rec.gateway.RequestID, AttemptNo: called + 1,
			TenantID: caller.TenantID, ProjectID: caller.ProjectID, UserID: caller.UserID, InstanceID: instanceID,
			CallerKind: mc.callerKind(), VirtualKeyID: mc.VirtualKeyID, TargetScope: targetScope(caller), RouteGroupID: rt.RouteGroupID, RevisionID: rt.RevisionID,
			ProviderID: c.ProviderID, AccountID: c.AccountID, RequestedModel: meta.Model, StartedAt: p.now().UTC(),
			Continuation: continuation, MatchedPolicyIDs: matchedPolicyIDs,
			ContentRouteSource:     contentRouteRes.Source,
			ContentRouteRuleID:     contentRouteRes.RuleID,
			ContentRouteConfidence: contentRouteRes.Confidence,
		}
		if err := g.startAttempt(ctx, p, attempt); err != nil {
			last = modelgateway.CallResult{}
			if ctx.Err() != nil {
				return false, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
			}
			p.Logger.ErrorContext(ctx, "persist model gateway attempt", "tenant_id", caller.TenantID,
				"request_id", attempt.RequestID, "provider_id", c.ProviderID, "account_id", c.AccountID, "error", err)
			notPersisted = true
			return false, modelgateway.NewError(modelgateway.ErrorInternal, 0, errAttemptNotPersisted)
		}
		called, lastCalled = called+1, c
		sent := time.Now()
		lastSent = sent
		if c.Conversion == domain.GatewayConversionBackend && !direct {
			p.Logger.DebugContext(ctx, "external connector does not support client protocol; falling back to OpenGent conversion",
				"plugin_key", c.PluginKey, "provider_id", c.ProviderID, "client_protocol", string(proto),
				"backend_protocol", string(c.Protocol))
		}
		if c.PluginKey == native.PluginKey && resolved.AuthHeader != "" {
			cred.Header = resolved.AuthHeader
		}
		isSubProvider := domain.IsSubscriptionUpstreamProvider(resolved.UpstreamProvider)
		lastSub = isSubProvider
		acctMeta := rt.AccountMeta[c.AccountID]
		if resolved.UpstreamProvider == domain.UpstreamChatGPT && g.SubscriptionOps != nil && c.AccountID != "" &&
			acctMeta.TokenExpiresAt != nil && !acctMeta.TokenExpiresAt.After(p.now().UTC().Add(5*time.Minute)) {
			if freshCred, freshMeta, gone, rerr := g.SubscriptionOps.RefreshChatGPTAccountToken(
				ctx, caller.TenantID, c.ProviderID, c.AccountID, "", chatgpt.RefreshReasonExpiry,
				func(rctx context.Context, prev chatgpt.Credentials, reason string) (chatgpt.Credentials, bool, error) {
					return chatgpt.RefreshToken(rctx, g.savedNativeProbeClient(), g.ChatGPTEndpoints, prev, reason, p.now().UTC())
				},
			); rerr == nil {
				cred = freshCred
				acctMeta = freshMeta
			} else if gone {
				g.emitSubscriptionRevokedAlert(ctx, caller.TenantID, c.ProviderID, c.AccountID, p.now().UTC())
				return false, modelgateway.NewError(modelgateway.ErrorAuth, http.StatusUnauthorized, nil)
			}
		}
		callBody := reqBody
		if isInferencePath && c.ReasoningEffort != "" && !contentAppliedEffort && !continuation {
			if rewritten := contentroute.ApplyReasoningEffort(proto, reqBody, c.ReasoningEffort); len(rewritten) > 0 && (len(reqBody) == 0 || &rewritten[0] != &reqBody[0]) {
				callBody = rewritten
				defer clear(rewritten)
			}
		}
		var dst http.ResponseWriter = cw
		var bw *continuationWriter
		if bindable && upstreamProtocol == wire.Responses && keepsContinuations(plugin, c.SingleUpstreamAccount) {
			bw = &continuationWriter{ResponseWriter: dst, onEnd: func(id string) { g.recordContinuation(ctx, p, bindCaller, rt, c, id) }}
			dst = bw
		}
		var piiRW *pii.ResponseWriter
		if piiSess != nil && piiSess.HasReplacements() {
			piiRW = pii.NewResponseWriter(dst, proto, piiSess)
			dst = piiRW
		}
		// Place captureResponseWriter ABOVE piiRW so D-129 body capture records the PII-masked upstream output, never restored raw PII.
		if respCapture != nil {
			respCapture.reset()
			dst = &captureResponseWriter{ResponseWriter: dst, cap: respCapture}
		}
		var onCredRefresh func(context.Context, []byte)
		if domain.IsMagpiePluginProvider(resolved.UpstreamProvider) && g.CredentialUpdater != nil && c.AccountID != "" {
			tid, pid, aid := caller.TenantID, c.ProviderID, c.AccountID
			cas := AccountCredentialCAS{
				SecretID:         cred.SecretID,
				BoundDestination: cred.BoundDestination,
				SecretUpdatedAt:  cred.SecretUpdatedAt,
			}
			updater := g.CredentialUpdater
			onCredRefresh = func(rctx context.Context, updated []byte) {
				defer clear(updated)
				if uerr := updater.UpdateModelAccountCredential(rctx, tid, pid, aid, cas, updated); uerr != nil {
					p.Logger.WarnContext(rctx, "persist refreshed magpie plugin credential failed",
						"tenant_id", tid, "provider_id", pid, "account_id", aid, "error", uerr)
				}
			}
		}
		callUp := modelgateway.Upstream{
			TenantID: caller.TenantID, AccountID: c.AccountID,
			BaseURL: resolved.URL, PathStyle: resolved.PathStyle, Protocol: upstreamProtocol, Model: c.BackendModel, Credential: cred,
			UpstreamProvider: resolved.UpstreamProvider, CloudConfig: resolved.CloudConfig,
			ExternalAccountRef:  acctMeta.ExternalAccountRef,
			TokenVersion:        acctMeta.TokenVersion,
			PlanType:            acctMeta.PlanType,
			EffortRoundDown:     c.EffortRoundDown,
			OnCredentialRefresh: onCredRefresh,
		}
		callReq := modelgateway.CallRequest{
			Upstream: callUp,
			Protocol: proto, Method: r.Method, Path: path, Query: r.URL.RawQuery, Header: r.Header, Body: callBody, Meta: meta,
			RequestID: attempt.RequestID, AttemptID: attempt.AttemptID, LoopGuard: rt.LoopGuard,
			StreamContinuation: rt.StreamContinuation, FirstTokenTimeout: firstTokenTimeout,
			EchoUpstreamError: rt.D129.UpstreamErrorEcho,
		}
		res, err := plugin.Call(ctx, callReq, dst)
		// Single forced refresh + retry on ChatGPT 401 token_expired before any response bytes were written.
		if err != nil && !res.Wrote && resolved.UpstreamProvider == domain.UpstreamChatGPT &&
			modelgateway.IsTokenExpired(err) && g.SubscriptionOps != nil && c.AccountID != "" {
			staleAccess := ""
			if parsed, perr := chatgpt.ParseCredentials(cred.Value); perr == nil {
				staleAccess = parsed.AccessToken
			}
			freshCred, freshMeta, gone, rerr := g.SubscriptionOps.RefreshChatGPTAccountToken(
				ctx, caller.TenantID, c.ProviderID, c.AccountID, staleAccess, chatgpt.RefreshReasonRecovery,
				func(rctx context.Context, prev chatgpt.Credentials, reason string) (chatgpt.Credentials, bool, error) {
					return chatgpt.RefreshToken(rctx, g.savedNativeProbeClient(), g.ChatGPTEndpoints, prev, reason, p.now().UTC())
				},
			)
			if rerr == nil {
				callReq.Upstream.Credential = freshCred
				callReq.Upstream.ExternalAccountRef = freshMeta.ExternalAccountRef
				callReq.Upstream.TokenVersion = freshMeta.TokenVersion
				callReq.Upstream.PlanType = freshMeta.PlanType
				res, err = plugin.Call(ctx, callReq, dst)
			} else if gone {
				g.emitSubscriptionRevokedAlert(ctx, caller.TenantID, c.ProviderID, c.AccountID, p.now().UTC())
			}
		}
		if err != nil && isSubProvider && modelgateway.IsTokenRevoked(err) && g.SubscriptionOps != nil && c.AccountID != "" {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = g.SubscriptionOps.MarkSubscriptionAccountRevoked(rctx, caller.TenantID, c.ProviderID, c.AccountID, string(errs.CodeUpstreamAccountRevoked))
			rcancel()
			g.emitSubscriptionRevokedAlert(ctx, caller.TenantID, c.ProviderID, c.AccountID, p.now().UTC())
		}
		if len(res.ObservedQuota) > 0 && isSubProvider && c.AccountID != "" {
			now := p.now().UTC()
			for _, w := range res.ObservedQuota {
				if w.UsedPercent >= 100 && !w.HasCredits && !w.Unlimited && !w.Aside && w.ResetsAt != "" {
					if resetAt, perr := time.Parse(time.RFC3339, w.ResetsAt); perr == nil && resetAt.After(now) {
						// Record to apply after DispatchWithOptions so Served(c) on a 200 response does not clear it.
						quotaExhaustedRest = append(quotaExhaustedRest, struct {
							cand  route.Candidate
							until time.Time
						}{cand: c, until: resetAt})
					}
				}
			}
			if g.SubscriptionOps != nil {
				tid, pid, aid := caller.TenantID, c.ProviderID, c.AccountID
				wins := slices.Clone(res.ObservedQuota)
				var credsPtr *bool
				if res.ObservedCreditsActive != nil {
					v := *res.ObservedCreditsActive
					credsPtr = &v
				}
				ops := g.SubscriptionOps
				baseCtx := context.WithoutCancel(ctx)
				go func() {
					qctx, qcancel := context.WithTimeout(baseCtx, 5*time.Second)
					defer qcancel()
					_ = ops.MergeSubscriptionObservedQuota(qctx, tid, pid, aid, wins, credsPtr, now)
				}()
			}
		}
		if piiRW != nil && res.Wrote {
			if ferr := piiRW.Finish(); ferr != nil && err == nil {
				err = modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, ferr)
			}
		}
		if bw != nil && !bw.fired && err == nil && res.Complete {
			g.recordContinuation(ctx, p, bindCaller, rt, c, res.Usage.ResponseID)
		}
		last = res
		if g.Attempts != nil {
			rec.gateway.FinalAttempt = attemptResult(attempt, res, err, sent, cw.first, p.now())
			lastUsage = attemptUsage(res)
			lastUsage.IsSubscription = isSubProvider
			if !isSubProvider && c.Member < len(rt.Prices) {
				lastUsage.Price = rt.Prices[c.Member]
			}
		}
		if err != nil && !res.Wrote && modelgateway.Classify(err).Retryable() {
			failedCands = append(failedCands, c)
		}
		return res.Wrote, err
	})
	for _, qr := range quotaExhaustedRest {
		state.RestUntil(qr.cand, modelgateway.ErrorRateLimited, qr.until, "subscription_quota_exhausted")
	}
	if g.Alerts != nil {
		for _, fc := range failedCands {
			if _, resting := state.RestOf(fc); resting {
				g.Alerts.EmitAlert(r.Context(), caller.TenantID, notify.AlertPayload{
					EventType:  domain.AlertEventProviderCooldown,
					Severity:   "warning",
					Title:      "Model provider entered cooldown",
					Summary:    fmt.Sprintf("Upstream provider %s entered cooldown while serving model %s.", fc.ProviderID, meta.Model),
					Metadata:   map[string]any{"provider_id": fc.ProviderID, "account_id": fc.AccountID, "route_group_id": rt.RouteGroupID, "model": meta.Model},
					OccurredAt: p.now().UTC(),
				})
			}
		}
		if out.Err != nil && !out.Wrote && !continuation && len(ordered) > 0 && modelgateway.Classify(out.Err).Retryable() {
			g.Alerts.EmitAlert(r.Context(), caller.TenantID, notify.AlertPayload{
				EventType:  domain.AlertEventFailoverExhausted,
				Severity:   "critical",
				Title:      "Model Gateway failover exhausted",
				Summary:    fmt.Sprintf("Model request %s for model %s failed after exhausting healthy route candidates.", rec.gateway.RequestID, meta.Model),
				Metadata:   map[string]any{"request_id": rec.gateway.RequestID, "route_group_id": rt.RouteGroupID, "model": meta.Model, "tried": out.Tried},
				OccurredAt: p.now().UTC(),
			})
		}
	}
	attempts, wrote = called, out.Wrote
	switch {
	case called > 0:
		rec.gateway.ProviderID, rec.gateway.AccountID = lastCalled.ProviderID, lastCalled.AccountID
		rec.gateway.IsSubscription = lastSub
		if !lastSub && lastCalled.Member < len(rt.Prices) {
			rec.gateway.Price = rt.Prices[lastCalled.Member]
		}
	case out.Tried > 0 && !notPersisted:
		rec.gateway.ProviderID, rec.gateway.AccountID = out.Last.ProviderID, out.Last.AccountID
	}
	usageOf(&rec.gateway, last)
	if proto == wire.Responses {
		// Responses ID 可从上游读回正文，账本一律只存哈希（含 store=false）。
		rec.gateway.BackendRequestID = domain.ContinuationRef(rec.gateway.BackendRequestID)
	}
	if notPersisted && errors.Is(out.Err, errAttemptNotPersisted) {
		fail(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, errs.CodeUnavailable, "model gateway unavailable")
		return
	}
	outcome, errorClass = llmOutcome(out.Err)
	status = cw.status
	if out.Err != nil && !out.Wrote {
		native.WriteError(cw, proto, out.Err)
		status = cw.status
	}
	var upstreamErrDetail string
	if rt.D129.UpstreamErrorEcho && out.Err != nil {
		var mge *modelgateway.Error
		if errors.As(out.Err, &mge) && mge.Detail != "" {
			upstreamErrDetail = mge.Detail
		}
	}
	var piiRecords []pii.AuditRecord
	if rt.D129.PIIAuditRecords && piiSess != nil && piiSess.HasReplacements() {
		piiRecords = piiSess.AuditRecords()
	}
	if rt.D129.BodyCapture || len(piiRecords) > 0 || upstreamErrDetail != "" {
		pl := &ModelRequestPayload{
			PIIRecords:                     piiRecords,
			UpstreamErrorDetail:            upstreamErrDetail,
			ExpiresAt:                      p.now().UTC().AddDate(0, 0, max(rt.D129.BodyCaptureRetentionDays, 1)),
			PlatformBodyCaptureEpoch:       rt.D129.PlatformBodyCaptureEpoch,
			TenantBodyCaptureEpoch:         rt.D129.TenantBodyCaptureEpoch,
			PlatformPIIAuditEpoch:          rt.D129.PlatformPIIAuditEpoch,
			TenantPIIAuditEpoch:            rt.D129.TenantPIIAuditEpoch,
			PlatformUpstreamErrorEchoEpoch: rt.D129.PlatformUpstreamErrorEchoEpoch,
			TenantUpstreamErrorEchoEpoch:   rt.D129.TenantUpstreamErrorEchoEpoch,
		}
		if rt.D129.BodyCapture {
			// Capture reqBody (post-PII masking when enabled) instead of unmasked raw body.
			pl.RequestBodyPreview, pl.RequestTruncated = native.ScrubPreview(reqBody, rt.D129.BodyCaptureMaxBytes)
			if respCapture != nil {
				pl.ResponseBodyPreview, pl.ResponseTruncated = native.ScrubPreview(respCapture.buf, rt.D129.BodyCaptureMaxBytes)
				if respCapture.truncated {
					pl.ResponseTruncated = true
				}
			}
		}
		rec.gateway.Payload = pl
	}
	if evalCaptureActive {
		reqPreview, _ := native.ScrubPreview(reqBody, rt.D129.BodyCaptureMaxBytes)
		var respPreview string
		if respCapture != nil {
			respPreview, _ = native.ScrubPreview(respCapture.buf, rt.D129.BodyCaptureMaxBytes)
		}
		if _, cerr := g.EvalPayloads.RecordEvalTrialPayload(r.Context(), EvalTrialPayloadEvent{
			TenantID:                   caller.TenantID,
			SuiteID:                    ephLease.SuiteID,
			RunID:                      ephLease.RunID,
			TrialID:                    ephLease.TrialID,
			RequestID:                  rec.gateway.RequestID,
			CallerKind:                 mc.callerKind(),
			RequestBody:                reqPreview,
			ResponseBody:               respPreview,
			PlatformBodyCaptureEpoch:   rt.D129.PlatformBodyCaptureEpoch,
			TenantEvalBodyCaptureEpoch: rt.D129.TenantEvalBodyCaptureEpoch,
			SuiteCaptureEpoch:          ephLease.EvalCaptureEpoch,
			MaxBytes:                   rt.D129.BodyCaptureMaxBytes,
			RetentionDays:              rt.D129.BodyCaptureRetentionDays,
			OccurredAt:                 p.now().UTC(),
		}); cerr != nil {
			p.Logger.WarnContext(r.Context(), "persist eval trial payload failed",
				"tenant_id", caller.TenantID, "trial_id", ephLease.TrialID, "request_id", rec.gateway.RequestID, "error", cerr)
		}
	}
	if out.Err == nil {
		if totalTokens := int64(last.Usage.Input + last.Usage.Output + last.Usage.CacheRead + last.Usage.CacheWrite); totalTokens > 0 {
			state.RecordUsage(out.Last, totalTokens)
		}
		if !last.FirstContentAt.IsZero() && !lastSent.IsZero() {
			ttft := last.FirstContentAt.Sub(lastSent)
			streamDur := time.Since(last.FirstContentAt)
			state.RecordSpeed(out.Last, ttft, int64(last.Usage.Output), streamDur)
		}
		if sticky != "" && !continuation {
			cacheTokens := int64(last.Usage.CacheRead + last.Usage.CacheWrite)
			state.StickWithUsage(sticky, out.Last, cacheTokens)
		}
	}
	if g.Budget != nil {
		totalTokens := rec.gateway.InputTokens + rec.gateway.OutputTokens + rec.gateway.CacheReadTokens + rec.gateway.CacheWriteTokens
		var spentUSD float64
		if !rec.gateway.IsSubscription && rec.gateway.Price != nil {
			if c, cerr := domain.EstimateLLMCost(&rec.gateway.Price.Price, rec.gateway.UsageStatus, domain.LLMTokens{
				Input:        rec.gateway.InputTokens,
				Output:       rec.gateway.OutputTokens,
				CacheRead:    rec.gateway.CacheReadTokens,
				CacheWrite:   rec.gateway.CacheWriteTokens,
				CacheWrite1h: rec.gateway.CacheWrite1hTokens,
			}); cerr == nil && c.Status == domain.LLMCostEstimated && c.Currency == domain.DefaultCostCurrency {
				if v, perr := strconv.ParseFloat(c.Amount, 64); perr == nil && v > 0 {
					spentUSD = v
				}
			}
		}
		if spentUSD > 0 || totalTokens > 0 {
			rec.occurredAt = p.now().UTC()
			if pending, ok := g.Budget.(interface {
				BeginPendingSpend(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64) func(committed bool)
			}); ok {
				finishPendingSpend = pending.BeginPendingSpend(caller.TenantID, caller.ProjectID, mc.VirtualKeyID, rec.occurredAt, spentUSD, totalTokens)
			} else if timed, ok := g.Budget.(interface {
				RecordSpendAt(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64)
			}); ok {
				timed.RecordSpendAt(caller.TenantID, caller.ProjectID, mc.VirtualKeyID, rec.occurredAt, spentUSD, totalTokens)
			} else {
				g.Budget.RecordSpend(caller.TenantID, caller.ProjectID, mc.VirtualKeyID, spentUSD, totalTokens)
			}
		}
	}
}

const (
	continuationExpiredMessage        = "this response cannot be continued through the model gateway (it is unknown, expired or was not stored); start a new conversation"
	continuationRevokedMessage        = "the connection or route that served this conversation is no longer available; start a new conversation"
	continuationUnsupportedMessage    = "this connection does not support continuing stored responses through the model gateway; send the full input or start a new conversation"
	continuationPhase3ConflictMessage = "stateful continuations (previous_response_id) cannot be used when PII masking or content-based routing is enabled; send the full input"
)

func writeEndpointNotFound(w http.ResponseWriter, proto wire.Protocol) {
	wire.WriteError(w, proto, http.StatusNotFound, errs.CodeNotFound, "this endpoint is not available through the model gateway")
}

func (g *ModelGateway) startAttempt(ctx context.Context, p *CredentialProxy, a ModelAttempt) error {
	if g.Attempts == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.usageTimeout())
	defer cancel()
	return g.Attempts.StartAttempt(ctx, a)
}

// 脱离请求取消写终态以记录客户端中止；失败留待周期任务标为 unknown。
func (g *ModelGateway) finishAttempt(ctx context.Context, p *CredentialProxy, r *ModelAttemptResult) {
	if g.Attempts == nil || r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.usageTimeout())
	defer cancel()
	if err := g.Attempts.FinishAttempt(ctx, *r); err != nil {
		p.Logger.WarnContext(ctx, "finish model gateway attempt", "tenant_id", r.TenantID, "request_id", r.RequestID,
			"attempt_id", r.AttemptID, "error", err)
	}
}

func attemptResult(a ModelAttempt, res modelgateway.CallResult, err error, sent, first, now time.Time) *ModelAttemptResult {
	status, class := llmOutcome(err)
	code := res.StatusCode
	var e *modelgateway.Error
	if errors.As(err, &e) && e.StatusCode != 0 {
		code = e.StatusCode
	}
	if code < 100 || code > 599 {
		code = 0
	}
	r := &ModelAttemptResult{
		TenantID: a.TenantID, RequestID: a.RequestID, AttemptID: a.AttemptID, Status: status, ErrorClass: class,
		StatusCode: int32(code), //nolint:gosec // HTTP 状态码在 int32 范围内
		Wrote:      res.Wrote, LatencyMS: max(now.Sub(a.StartedAt).Milliseconds(), 0), FinishedAt: now.UTC(),
		BackendTraceID: modelgateway.CleanTraceID(res.BackendTraceID),
	}
	if res.Wrote && !first.IsZero() {
		r.FirstByteMS = max(first.Sub(sent).Milliseconds(), 0)
	}
	return r
}

func targetScope(up Upstream) string {
	if up.TargetScope == "" {
		return domain.LLMTargetTenant
	}
	return up.TargetScope
}

func (p *CredentialProxy) routeState(tenantID string) *route.State {
	if p.ModelGateway.Registry == nil {
		return route.NewRegistry(route.Options{Clock: p.Clock}).Tenant(tenantID)
	}
	return p.ModelGateway.Registry.Tenant(tenantID)
}

func usageOf(e *ModelRequestEvent, res modelgateway.CallResult) {
	u := attemptUsage(res)
	e.ServedModel, e.BackendRequestID = u.ServedModel, res.Usage.ResponseID
	e.UsageStatus = u.UsageStatus
	e.InputTokens, e.OutputTokens = u.InputTokens, u.OutputTokens
	e.CacheReadTokens, e.CacheWriteTokens = u.CacheReadTokens, u.CacheWriteTokens
	e.CacheWrite1hTokens, e.ReasoningTokens = u.CacheWrite1hTokens, u.ReasoningTokens
	e.WebSearchRequests = u.WebSearchRequests
	e.StopReason = u.StopReason
}

func cleanStopReason(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f {
			return ""
		}
	}
	return s
}

func attemptUsage(res modelgateway.CallResult) *ModelAttemptUsage {
	u := res.Usage
	out := &ModelAttemptUsage{
		ServedModel: u.Served,
		UsageStatus: domain.LLMUsageUnknown,
		StopReason:  cleanStopReason(u.Stop),
	}
	if u.Input+u.Output+u.CacheRead+u.CacheWrite+u.CacheWrite1h+u.Reasoning+u.WebSearchRequests == 0 {
		return out
	}
	out.UsageStatus = domain.LLMUsagePartial
	if res.Complete && !res.StreamFailed {
		out.UsageStatus = domain.LLMUsageComplete
	}
	out.InputTokens, out.OutputTokens = int64(u.Input), int64(u.Output)
	out.CacheReadTokens, out.CacheWriteTokens = int64(u.CacheRead), int64(u.CacheWrite)
	out.CacheWrite1hTokens, out.ReasoningTokens = int64(u.CacheWrite1h), int64(u.Reasoning)
	out.WebSearchRequests = int64(u.WebSearchRequests)
	return out
}

func llmOutcome(err error) (outcome, errorClass string) {
	switch modelgateway.Classify(err) {
	case "":
		return domain.LLMStatusSucceeded, domain.LLMErrorNone
	case modelgateway.ErrorClientAborted:
		return domain.LLMStatusAborted, domain.LLMErrorClientAborted
	case modelgateway.ErrorBadRequest, modelgateway.ErrorUnsupported:
		return domain.LLMStatusFailed, domain.LLMErrorBadRequest
	case modelgateway.ErrorAuth, modelgateway.ErrorRateLimited, modelgateway.ErrorUpstreamHTTP:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamHTTP
	case modelgateway.ErrorUpstreamUnreachable:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamUnreachable
	case modelgateway.ErrorUpstreamStream:
		return domain.LLMStatusFailed, domain.LLMErrorUpstreamStream
	case modelgateway.ErrorLoopDetected:
		return domain.LLMStatusFailed, domain.LLMErrorLoopDetected
	}
	return domain.LLMStatusFailed, domain.LLMErrorInternal
}

type boundedBodyCapture struct {
	limit     int
	buf       []byte
	truncated bool
}

func (c *boundedBodyCapture) reset() {
	clear(c.buf)
	c.buf = c.buf[:0]
	c.truncated = false
}

func (c *boundedBodyCapture) write(p []byte) {
	if c.limit <= 0 {
		c.limit = domain.DefaultBodyCaptureMaxBytes
	}
	rem := c.limit - len(c.buf)
	if rem <= 0 {
		if len(p) > 0 {
			c.truncated = true
		}
		return
	}
	if len(p) > rem {
		c.buf = append(c.buf, p[:rem]...)
		c.truncated = true
		return
	}
	c.buf = append(c.buf, p...)
}

type captureResponseWriter struct {
	http.ResponseWriter
	cap *boundedBodyCapture
}

func (w *captureResponseWriter) Write(p []byte) (int, error) {
	w.cap.write(p)
	return w.ResponseWriter.Write(p)
}

func (w *captureResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *captureResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
