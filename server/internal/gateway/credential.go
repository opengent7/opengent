package gateway

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

var ErrCredentialDenied = errors.New("credential substitution denied")

type Upstream struct {
	TenantID    string
	ProjectID   string
	UserID      string
	TargetScope string
	ProviderID  string
	BaseURL     *url.URL
	Bearer      bool
	Key         string
}

type UsageSink interface {
	RecordModelRequest(ctx context.Context, event ModelRequestEvent) error
}

type ModelRequestPayload struct {
	RequestBodyPreview             string
	ResponseBodyPreview            string
	RequestTruncated               bool
	ResponseTruncated              bool
	PIIRecords                     []pii.AuditRecord
	UpstreamErrorDetail            string
	ExpiresAt                      time.Time
	PlatformBodyCaptureEpoch       int64
	TenantBodyCaptureEpoch         int64
	PlatformPIIAuditEpoch          int64
	TenantPIIAuditEpoch            int64
	PlatformUpstreamErrorEchoEpoch int64
	TenantUpstreamErrorEchoEpoch   int64
}

type ModelRequestEvent struct {
	RequestID      string
	TenantID       string
	ProjectID      string
	UserID         string
	InstanceID     string
	CallerKind     string
	VirtualKeyID   string
	TargetScope    string
	ProviderID     string
	Status         string
	ErrorClass     string
	Method         string
	ProtocolPath   string
	StatusCode     int32
	LatencyMS      int64
	BytesIn        int64
	BytesOut       int64
	SessionHash    string
	SystemBytes    *int64
	ToolsBytes     *int64
	MessagesBytes  *int64
	ClientAborted  bool
	OccurredAt     time.Time
	ClientProtocol string
	FirstByteMS    int64
	HasFirstByte   bool

	RouteGroupID       string
	RevisionID         string
	AccountID          string
	RequestedModel     string
	ServedModel        string
	BackendRequestID   string
	UsageStatus        string
	InputTokens        int64
	OutputTokens       int64
	CacheReadTokens    int64
	CacheWriteTokens   int64
	CacheWrite1hTokens int64
	ReasoningTokens    int64
	WebSearchRequests  int64
	StopReason         string
	Stream             *bool
	Price              *ModelPriceSnapshot
	IsSubscription     bool
	FinalAttempt       *ModelAttemptResult
	Payload            *ModelRequestPayload
}

type CredentialCaller struct {
	InstanceID string
	CertSerial string
}

type BatchCredentialCallerResolver interface {
	ResolveCallers(ctx context.Context, callers []CredentialCaller) (map[CredentialCaller]bool, error)
}

type CredentialResolver interface {
	ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (Upstream, error)
	ResolveCaller(ctx context.Context, instanceID, certSerial string) (Upstream, error)
}

type InstanceCertRenewer interface {
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

type RateLimiter interface {
	Allow(key string) (bool, time.Duration)
}

type CredentialProxy struct {
	Resolver         CredentialResolver
	Renewer          InstanceCertRenewer
	CA               *pki.CA
	CertTTL          time.Duration
	Limiter          RateLimiter
	Transport        http.RoundTripper
	Logger           *slog.Logger
	Usage            UsageSink
	UsageTimeout     time.Duration
	Clock            clock.Clock
	ModelGateway     *ModelGateway
	Providers        ModelProviderProbeResolver
	MCPProxy         MCPProxyResolver
	MCPUsage         MCPProxyUsageSink
	MCPProber        MCPProbeResolver
	MCPTransport     http.RoundTripper
	SSEEndpointKey   []byte
	AllowLoopbackMCP bool

	mcpRLAuditMu sync.Mutex
	mcpRLAudit   map[string]time.Time

	watchMu            sync.RWMutex
	watches            map[credentialIdentity]*credentialWatch
	revocationStop     chan struct{}
	revocationCancel   context.CancelFunc
	closed             bool
	recheckSemOnce     sync.Once
	recheckSem         chan struct{}
	recheckInterval    time.Duration
	mcpSSEProbeTimeout time.Duration

	errLogOnce sync.Once
	errLog     *log.Logger
}

func (p *CredentialProxy) proxyErrorLog() *log.Logger {
	p.errLogOnce.Do(func() {
		if p.Logger != nil {
			p.errLog = slog.NewLogLogger(p.Logger.Handler(), slog.LevelDebug)
		}
	})
	return p.errLog
}

func (p *CredentialProxy) Clone() *CredentialProxy {
	if p == nil {
		return nil
	}
	return &CredentialProxy{
		Resolver:           p.Resolver,
		Renewer:            p.Renewer,
		CA:                 p.CA,
		CertTTL:            p.CertTTL,
		Limiter:            p.Limiter,
		Transport:          p.Transport,
		Logger:             p.Logger,
		Usage:              p.Usage,
		UsageTimeout:       p.UsageTimeout,
		Clock:              p.Clock,
		ModelGateway:       p.ModelGateway,
		Providers:          p.Providers,
		MCPProxy:           p.MCPProxy,
		MCPUsage:           p.MCPUsage,
		MCPProber:          p.MCPProber,
		MCPTransport:       p.MCPTransport,
		SSEEndpointKey:     p.SSEEndpointKey,
		AllowLoopbackMCP:   p.AllowLoopbackMCP,
		recheckInterval:    p.recheckInterval,
		mcpSSEProbeTimeout: p.mcpSSEProbeTimeout,
	}
}

func (p *CredentialProxy) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	p.watchMu.Lock()
	p.closed = true
	watches := p.watches
	p.watches = nil
	p.stopRevocationLoopLocked()
	p.watchMu.Unlock()
	for _, watch := range watches {
		watch.stop()
	}
	var errsList []error
	if closer, ok := p.Resolver.(interface{ Close() error }); ok && closer != nil {
		if err := closer.Close(); err != nil {
			errsList = append(errsList, err)
		}
	}
	if err := p.ModelGateway.Close(ctx); err != nil {
		errsList = append(errsList, err)
	}
	return errors.Join(errsList...)
}

const forbiddenProviderAddress = "model provider address is not allowed: cloud metadata and link-local destinations are blocked; ask a tenant admin to change the provider's base URL"

var placeholderHeaders = []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "Proxy-Authorization"}

var internalHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "X-OpenGent-Authorization"}

var strippedProxyHeaders = append(slices.Clone(placeholderHeaders), internalHeaders...)

func (p *CredentialProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		http.Error(w, "instance certificate required", http.StatusUnauthorized)
		return
	}
	leaf := r.TLS.VerifiedChains[0][0]
	if r.URL.Path == ConnectionTestPath {
		p.serveConnectionTest(w, r, leaf)
		return
	}
	if r.URL.Path == ModelDiscoveryPath {
		p.serveModelDiscovery(w, r, leaf)
		return
	}
	if r.URL.Path == DetectProtocolsPath {
		p.serveDetectProtocols(w, r, leaf)
		return
	}
	if r.URL.Path == FetchModelsPath {
		p.serveFetchModels(w, r, leaf)
		return
	}
	if r.URL.Path == RouteHealthPath {
		p.serveRouteHealth(w, r, leaf)
		return
	}
	if r.URL.Path == RouteHealthBatchPath {
		p.serveRouteHealthBatch(w, r, leaf)
		return
	}
	if r.URL.Path == RouteResetCooldownPath {
		p.serveRouteResetCooldown(w, r, leaf)
		return
	}
	if r.URL.Path == PIITestPath {
		p.servePIITest(w, r, leaf)
		return
	}
	if r.URL.Path == ManagementPath {
		p.serveManagement(w, r, leaf)
		return
	}
	if r.URL.Path == ModelProviderTestPath {
		p.serveModelProviderTest(w, r, leaf)
		return
	}
	if r.URL.Path == MCPProxyTestPath {
		p.serveMCPServerTest(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginInstallPath {
		p.serveProviderPluginInstall(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginInspectPath {
		p.serveProviderPluginInspect(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginOAuthStartPath {
		p.serveProviderPluginOAuthStart(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginOAuthFinishPath {
		p.serveProviderPluginOAuthFinish(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginAPIKeyPath {
		p.serveProviderPluginAPIKey(w, r, leaf)
		return
	}
	if r.URL.Path == ProviderPluginEvictPath {
		p.serveProviderPluginEvict(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionStartDevicePath {
		p.serveSubscriptionStartDevice(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionPollDevicePath {
		p.serveSubscriptionPollDevice(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionExchangeCodePath {
		p.serveSubscriptionExchangeCode(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionRefreshTokenPath {
		p.serveSubscriptionRefreshToken(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionFetchUsagePath {
		p.serveSubscriptionFetchUsage(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionRevokeTokenPath {
		p.serveSubscriptionRevokeToken(w, r, leaf)
		return
	}
	if r.URL.Path == SubscriptionEvictSessionPath {
		p.serveSubscriptionEvictSession(w, r, leaf)
		return
	}
	instanceID, err := pki.InstanceIDFromCertificate(leaf)
	if err != nil {
		http.Error(w, "instance certificate required", http.StatusForbidden)
		return
	}
	serial := leaf.SerialNumber.Text(16)
	if r.URL.Path == "/v1/certificate" {
		p.renew(w, r, instanceID, serial)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/m/") || strings.HasPrefix(r.URL.Path, "/mcp/") || strings.HasPrefix(r.URL.Path, "/p/") {
		if !time.Now().Before(leaf.NotAfter) {
			http.Error(w, "instance certificate expired", http.StatusForbidden)
			return
		}
		ctx, release := p.watchCredential(r.Context(), credentialIdentity{instanceID, serial}, leaf.NotAfter)
		defer release()
		if ctx.Err() != nil {
			http.Error(w, "credential proxy unavailable", http.StatusServiceUnavailable)
			return
		}
		r = r.WithContext(ctx)
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/m/"); ok && p.ModelGateway != nil {
		p.serveModelGateway(w, r, instanceID, serial, rest)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/mcp/"); ok && p.MCPProxy != nil {
		p.serveMCPProxy(w, r, instanceID, serial, rest)
		return
	}
	providerID, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/p/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/p/") || providerID == "" {
		http.NotFound(w, r)
		return
	}
	if !p.allow(w, instanceID, "") {
		return
	}
	start := time.Now()
	up, err := p.Resolver.ResolveCredential(r.Context(), instanceID, serial, providerID)
	path := domain.LLMProtocolPath(rest)
	rec := modelRequest{proxy: p, r: r, up: up, instanceID: instanceID, path: path, start: start}
	rec.gateway.ClientProtocol = domain.LLMClientProtocolForPath(path)
	if errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(r.Context(), "credential substitution denied", "instance_id", instanceID, "provider_id", providerID)
		http.Error(w, "credential substitution denied", http.StatusForbidden)
		rec.record(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, 0, 0)
		return
	}
	if err != nil {
		p.Logger.ErrorContext(r.Context(), "resolve credential", "instance_id", instanceID, "provider_id", providerID, "error", err)
		http.Error(w, "credential substitution unavailable", http.StatusServiceUnavailable)
		rec.record(http.StatusServiceUnavailable, domain.LLMStatusFailed, domain.LLMErrorInternal, 0, 0)
		return
	}
	if egress.CheckURL(up.BaseURL) != nil {
		p.Logger.WarnContext(r.Context(), "model provider address is not allowed", "instance_id", instanceID, "provider_id", providerID)
		http.Error(w, forbiddenProviderAddress, http.StatusForbidden)
		rec.record(http.StatusForbidden, domain.LLMStatusDenied, domain.LLMErrorDenied, 0, 0)
		return
	}
	if raw := strings.ToLower(r.URL.RawPath); strings.ContainsAny(raw, "\\\x00") || strings.Contains(raw, "%5c") || strings.Contains(raw, "%00") {
		http.Error(w, "invalid path", http.StatusBadRequest)
		rec.record(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, 0, 0)
		return
	}
	target, ok := joinUnder(up.BaseURL, rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		rec.record(http.StatusBadRequest, domain.LLMStatusFailed, domain.LLMErrorBadRequest, 0, 0)
		return
	}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	proxyFailed, forbidden := false, false
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			cleanedQuery := pr.Out.URL.RawQuery
			u := *target
			u.RawQuery = cleanedQuery
			pr.Out.URL = &u
			pr.Out.Host = target.Host
			for _, h := range strippedProxyHeaders {
				pr.Out.Header.Del(h)
			}
			if up.Bearer {
				pr.Out.Header.Set("Authorization", "Bearer "+up.Key)
			} else {
				pr.Out.Header.Set("X-Api-Key", up.Key)
			}
		},
		FlushInterval: -1,
		BufferPool:    sharedProxyBufferPool,
		Transport:     p.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, egress.ErrForbiddenDestination) {
				p.Logger.WarnContext(r.Context(), "model provider address resolves to a forbidden destination",
					"instance_id", instanceID, "provider_id", providerID, "host", target.Host, "error", sanitizeProxyError(err))
				forbidden = true
				cw.Header().Set("Content-Type", "text/plain; charset=utf-8")
				cw.Header().Set("X-Content-Type-Options", "nosniff")
				cw.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(cw, forbiddenProviderAddress+"\n")
				return
			}
			proxyFailed = true
			p.Logger.WarnContext(r.Context(), "model provider unreachable",
				"instance_id", instanceID, "provider_id", providerID, "host", target.Host, "error", sanitizeProxyError(err))
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: p.proxyErrorLog(),
	}
	body := &countingReader{ReadCloser: r.Body}
	r.Body = body
	defer func() {
		v := recover()
		clientGone := r.Context().Err() != nil
		outcome, errorClass := domain.LLMOutcome(cw.status, proxyFailed, v != nil, clientGone)
		if forbidden {
			outcome, errorClass = domain.LLMStatusDenied, domain.LLMErrorDenied
		}
		if !proxyFailed && !forbidden {
			rec.firstByte = cw.first
		}
		rec.record(cw.status, outcome, errorClass, body.n.Load(), cw.n)
		p.Logger.InfoContext(r.Context(), "model request",
			"instance_id", instanceID, "tenant_id", up.TenantID, "provider_id", providerID, "method", r.Method,
			"status", cw.status, "outcome", outcome, "duration_ms", time.Since(rec.start).Milliseconds(),
			"bytes_in", body.n.Load(), "bytes_out", cw.n)
		if v != nil {
			panic(v)
		}
	}()
	rp.ServeHTTP(cw, r)
}

func (p *CredentialProxy) allow(w http.ResponseWriter, instanceID string, proto wire.Protocol) bool {
	if p.Limiter == nil {
		return true
	}
	allowed, retry := p.Limiter.Allow(instanceID)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	const msg = "too many model requests from this instance"
	if proto == "" {
		http.Error(w, msg, http.StatusTooManyRequests)
	} else {
		wire.WriteError(w, proto, http.StatusTooManyRequests, errs.CodeRateLimited, msg)
	}
	return false
}

type modelRequest struct {
	proxy      *CredentialProxy
	r          *http.Request
	up         Upstream
	instanceID string
	path       string
	start      time.Time
	firstByte  time.Time
	occurredAt time.Time
	gateway    ModelRequestEvent
}

func (m modelRequest) record(statusCode int, outcome, errorClass string, bytesIn, bytesOut int64) bool {
	p := m.proxy
	if p.Usage == nil || m.up.TenantID == "" || m.up.ProjectID == "" || m.up.UserID == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.r.Context()), p.usageTimeout())
	defer cancel()
	now := m.occurredAt
	if now.IsZero() {
		now = p.now()
	}
	scope := m.up.TargetScope
	if scope == "" {
		scope = domain.LLMTargetTenant
	}
	requestID := m.gateway.RequestID
	if requestID == "" {
		requestID = ids.New(ids.ModelRequest)
	}
	e := ModelRequestEvent{
		RequestID: requestID, TenantID: m.up.TenantID, ProjectID: m.up.ProjectID, UserID: m.up.UserID,
		InstanceID: m.instanceID, TargetScope: scope, ProviderID: m.up.ProviderID,
		Status: outcome, ErrorClass: errorClass, Method: domain.LLMMethod(m.r.Method), ProtocolPath: m.path,
		StatusCode: int32(statusCode), //nolint:gosec // HTTP 状态码在 int32 范围内
		LatencyMS:  time.Since(m.start).Milliseconds(), BytesIn: bytesIn, BytesOut: bytesOut,
		ClientAborted: outcome == domain.LLMStatusAborted, OccurredAt: now.UTC(),
	}
	g := m.gateway
	e.RouteGroupID, e.RevisionID, e.AccountID = g.RouteGroupID, g.RevisionID, g.AccountID
	e.RequestedModel, e.ServedModel, e.BackendRequestID = g.RequestedModel, g.ServedModel, g.BackendRequestID
	e.UsageStatus, e.InputTokens, e.OutputTokens = g.UsageStatus, g.InputTokens, g.OutputTokens
	e.CacheReadTokens, e.CacheWriteTokens, e.WebSearchRequests = g.CacheReadTokens, g.CacheWriteTokens, g.WebSearchRequests
	e.CacheWrite1hTokens, e.ReasoningTokens = g.CacheWrite1hTokens, g.ReasoningTokens
	e.StopReason, e.Stream = g.StopReason, g.Stream
	if g.ProviderID != "" {
		e.ProviderID = g.ProviderID
	}
	e.Price, e.IsSubscription, e.FinalAttempt, e.Payload = g.Price, g.IsSubscription, g.FinalAttempt, g.Payload
	e.SessionHash = g.SessionHash
	e.SystemBytes, e.ToolsBytes, e.MessagesBytes = g.SystemBytes, g.ToolsBytes, g.MessagesBytes
	e.CallerKind, e.VirtualKeyID = g.CallerKind, g.VirtualKeyID
	e.ClientProtocol = g.ClientProtocol
	if !m.firstByte.IsZero() {
		e.FirstByteMS, e.HasFirstByte = max(m.firstByte.Sub(m.start).Milliseconds(), 0), true
	}
	if err := p.Usage.RecordModelRequest(ctx, e); err != nil {
		p.Logger.WarnContext(ctx, "record model request", "instance_id", m.instanceID, "request_id", e.RequestID, "error", err)
		return false
	}
	return true
}

func (p *CredentialProxy) usageTimeout() time.Duration {
	if p.UsageTimeout <= 0 {
		return 5 * time.Second
	}
	return p.UsageTimeout
}

func (p *CredentialProxy) now() time.Time {
	if p.Clock != nil {
		return p.Clock.Now()
	}
	return time.Now()
}

func (p *CredentialProxy) renew(w http.ResponseWriter, r *http.Request, instanceID, serial string) {
	if r.Method != http.MethodPost || p.CA == nil || p.Renewer == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	csr, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		http.Error(w, "invalid CSR", http.StatusBadRequest)
		return
	}
	cert, err := p.CA.SignInstance(csr, instanceID, p.CertTTL)
	if err != nil {
		http.Error(w, "invalid CSR", http.StatusBadRequest)
		return
	}
	if err := p.Renewer.InstanceCertificateRenewed(r.Context(), instanceID, serial, cert.SerialNumber.Text(16)); err != nil {
		p.Logger.WarnContext(r.Context(), "instance certificate renewal rejected", "instance_id", instanceID, "error", err)
		http.Error(w, "certificate renewal rejected", http.StatusForbidden)
		return
	}
	p.Logger.InfoContext(r.Context(), "instance certificate renewed", "instance_id", instanceID, "expires_at", cert.NotAfter)
	w.Header().Set("Content-Type", "application/pkix-cert")
	_, _ = w.Write(cert.Raw)
}

func sanitizeProxyError(err error) string {
	if err == nil {
		return ""
	}
	var op string
	var ue *url.Error
	for errors.As(err, &ue) {
		if op == "" {
			op = ue.Op
		}
		if ue.Err == nil {
			return op
		}
		err = ue.Err
	}
	if op != "" {
		return op + ": " + err.Error()
	}
	return err.Error()
}

func joinUnder(base *url.URL, rest string) (*url.URL, bool) {
	if base == nil {
		return nil, false
	}
	if strings.HasPrefix(rest, "/") || strings.ContainsAny(rest, "\\\x00") {
		return nil, false
	}
	lower := strings.ToLower(rest)
	if strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return nil, false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			return nil, false
		}
	}
	u := *base
	u.User = nil
	u.Path = strings.TrimSuffix(base.Path, "/") + "/" + rest
	if strings.HasPrefix(u.Path, "//") {
		return nil, false
	}
	u.RawPath = ""
	u.RawQuery, u.Fragment = "", ""
	return &u, true
}

type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
	first  time.Time
}

func (c *countingWriter) WriteHeader(code int) {
	c.mark()
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) mark() {
	if c.first.IsZero() {
		c.first = time.Now()
	}
}

func (c *countingWriter) Write(b []byte) (int, error) {
	c.mark()
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

type countingReader struct {
	io.ReadCloser
	n atomic.Int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n.Add(int64(n))
	return n, err
}
