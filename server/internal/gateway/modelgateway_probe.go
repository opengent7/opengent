package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pki"
)

// 控制面内部 mTLS 探测端点，凭据仅在 Gateway 内存解密。
const ConnectionTestPath = "/internal/model-gateway/test"

const ModelDiscoveryPath = "/internal/model-gateway/models"

const DetectProtocolsPath = "/internal/model-gateway/detect-protocols"

const FetchModelsPath = "/internal/model-gateway/fetch-models"

const ControlPlaneComponent = "control-plane"

const DefaultConnectionTestTimeout = 10 * time.Second

const DefaultProtocolDetectTimeout = 20 * time.Second

const MaxProbeModels = 12

var ErrModelConnectionNotFound = errors.New("model gateway connection not found")

type ModelConnectionResolver interface {
	ModelConnectionProbe(ctx context.Context, tenantID, providerID string) (ModelConnectionProbe, error)
}

// 单条 SQL 按 updated_at 原子校验并解密凭据，防并发改址与换钥将新密钥发往旧地址。
type ModelAtomicProbeResolver interface {
	ModelCredentialAtVersion(ctx context.Context, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error)
}

type ModelConnectionProbe struct {
	PluginKey           string
	External            bool
	Active              bool
	ProviderUpdatedAt   time.Time
	BaseURL             *url.URL
	PathStyle           string
	AuthHeader          string
	ModelsURL           string
	BaseAPI             string
	UpstreamProvider    string
	CloudConfig         domain.UpstreamCloudConfig
	PluginDefaultURL    bool
	ChatBaseURL         string
	ResponsesBaseURL    string
	AnthropicBaseURL    string
	GeminiBaseURL       string
	FetchModelsDisabled bool
	Protocol            wire.Protocol
	AccountID           string
	ExternalAccountRef  string
	TokenVersion        int64
	PlanType            string
	ManagementScope     string
	// 未经探测确认的申请管理级别，仅 scope.probe 可用。
	RequestedManagementScope string
}

type ConnectionTestRequest struct {
	TenantID   string `json:"tenant_id"`
	ProviderID string `json:"provider_id"`
}

// 仅含分类与耗时，严禁包含上游正文、地址与凭据。
type ConnectionTestResult struct {
	OK         bool      `json:"ok"`
	ErrorClass string    `json:"error_class,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	CheckedAt  time.Time `json:"checked_at"`
}

type ModelDiscoveryResult struct {
	Models         []modelgateway.UpstreamModel `json:"models"`
	Truncated      bool                         `json:"truncated,omitempty"`
	ErrorClass     string                       `json:"error_class,omitempty"`
	ContactedHosts []string                     `json:"contacted_hosts,omitempty"`
	CheckedAt      time.Time                    `json:"checked_at"`
}

type ProtocolDetectRequest struct {
	TenantID                string                     `json:"tenant_id"`
	ProviderID              string                     `json:"provider_id,omitempty"`
	UpstreamProvider        string                     `json:"upstream_provider,omitempty"`
	UpstreamConfig          domain.UpstreamCloudConfig `json:"upstream_config,omitempty"`
	BaseURL                 string                     `json:"base_url,omitempty"`
	BaseURLCleared          bool                       `json:"base_url_cleared,omitempty"`
	BaseAPI                 string                     `json:"base_api,omitempty"`
	ChatBaseURL             string                     `json:"chat_base_url,omitempty"`
	ChatBaseURLCleared      bool                       `json:"chat_base_url_cleared,omitempty"`
	ResponsesBaseURL        string                     `json:"responses_base_url,omitempty"`
	ResponsesBaseURLCleared bool                       `json:"responses_base_url_cleared,omitempty"`
	AnthropicBaseURL        string                     `json:"anthropic_base_url,omitempty"`
	AnthropicBaseURLCleared bool                       `json:"anthropic_base_url_cleared,omitempty"`
	GeminiBaseURL           string                     `json:"gemini_base_url,omitempty"`
	GeminiBaseURLCleared    bool                       `json:"gemini_base_url_cleared,omitempty"`
	ModelsURL               string                     `json:"models_url,omitempty"`
	ModelsURLCleared        bool                       `json:"models_url_cleared,omitempty"`
	APIKey                  string                     `json:"api_key,omitempty"`
	AuthHeader              string                     `json:"auth_header,omitempty"`
	Model                   string                     `json:"model,omitempty"`
	Models                  []string                   `json:"models,omitempty"`
	PerModel                bool                       `json:"per_model,omitempty"`
	FetchModelsDisabled     bool                       `json:"fetch_models_disabled,omitempty"`
}

type ProtocolProbeItem struct {
	Protocol         string `json:"protocol"`
	BaseURL          string `json:"base_url"`
	SuggestedBaseURL string `json:"suggested_base_url,omitempty"`
	OK               bool   `json:"ok"`
	StatusCode       *int32 `json:"status_code,omitempty"`
	LatencyMS        *int64 `json:"latency_ms,omitempty"`
	ErrorClass       string `json:"error_class,omitempty"`
	Model            string `json:"model,omitempty"`
}

type ModelProtocolProbeRow struct {
	Model   string              `json:"model"`
	Results []ProtocolProbeItem `json:"results"`
}

type ProtocolDetectResult struct {
	Results        []ProtocolProbeItem     `json:"results"`
	ModelMatrix    []ModelProtocolProbeRow `json:"model_matrix,omitempty"`
	ContactedHosts []string                `json:"contacted_hosts,omitempty"`
	CheckedAt      time.Time               `json:"checked_at"`
}

type FetchModelsRequest struct {
	TenantID                string                     `json:"tenant_id"`
	ProviderID              string                     `json:"provider_id,omitempty"`
	UpstreamProvider        string                     `json:"upstream_provider,omitempty"`
	UpstreamConfig          domain.UpstreamCloudConfig `json:"upstream_config,omitempty"`
	BaseURL                 string                     `json:"base_url,omitempty"`
	BaseURLCleared          bool                       `json:"base_url_cleared,omitempty"`
	BaseAPI                 string                     `json:"base_api,omitempty"`
	ChatBaseURL             string                     `json:"chat_base_url,omitempty"`
	ChatBaseURLCleared      bool                       `json:"chat_base_url_cleared,omitempty"`
	ResponsesBaseURL        string                     `json:"responses_base_url,omitempty"`
	ResponsesBaseURLCleared bool                       `json:"responses_base_url_cleared,omitempty"`
	AnthropicBaseURL        string                     `json:"anthropic_base_url,omitempty"`
	AnthropicBaseURLCleared bool                       `json:"anthropic_base_url_cleared,omitempty"`
	GeminiBaseURL           string                     `json:"gemini_base_url,omitempty"`
	GeminiBaseURLCleared    bool                       `json:"gemini_base_url_cleared,omitempty"`
	ModelsURL               string                     `json:"models_url,omitempty"`
	ModelsURLCleared        bool                       `json:"models_url_cleared,omitempty"`
	APIKey                  string                     `json:"api_key,omitempty"`
	AuthHeader              string                     `json:"auth_header,omitempty"`
}

// 用于区分“连接不存在”与“Gateway 未开启模型网关”的普通 404。
const connectionNotFoundBody = `{"error":"connection_not_found"}`

func isControlPlane(leaf *x509.Certificate) bool {
	name, err := pki.PlatformNameFromCertificate(leaf)
	return err == nil && name == ControlPlaneComponent
}

func (p *CredentialProxy) serveConnectionTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveInternal(w, r, leaf, func(ctx context.Context, g *ModelGateway, mreq ManagementRequest, probe ModelConnectionProbe) any {
		req := mreq.ConnectionTestRequest
		res := g.testConnection(ctx, p, req, probe)
		p.Logger.InfoContext(ctx, "model gateway connection test", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
			"plugin_key", probe.PluginKey, "ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
		return res
	})
}

func (p *CredentialProxy) serveModelDiscovery(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveInternal(w, r, leaf, func(ctx context.Context, g *ModelGateway, mreq ManagementRequest, probe ModelConnectionProbe) any {
		req := mreq.ConnectionTestRequest
		res := g.discoverModels(ctx, p, req, probe)
		p.Logger.InfoContext(ctx, "model gateway model discovery", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
			"plugin_key", probe.PluginKey, "models", len(res.Models), "truncated", res.Truncated, "error_class", res.ErrorClass)
		return res
	})
}

func (p *CredentialProxy) serveInternal(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate,
	run func(ctx context.Context, g *ModelGateway, req ManagementRequest, probe ModelConnectionProbe) any,
	valid ...func(ManagementRequest) bool,
) {
	g := p.ModelGateway
	if g == nil || g.Connections == nil || g.Routes == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ManagementRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.TenantID == "" || req.ProviderID == "" {
		http.Error(w, "tenant_id and provider_id are required", http.StatusBadRequest)
		return
	}
	for _, ok := range valid {
		if !ok(req) {
			http.Error(w, "invalid management operation", http.StatusBadRequest)
			return
		}
	}
	probe, err := g.Connections.ModelConnectionProbe(r.Context(), req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrModelConnectionNotFound):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(connectionNotFoundBody))
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "load model gateway connection", "path", r.URL.Path, "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		http.Error(w, "model gateway unavailable", http.StatusServiceUnavailable)
		return
	}
	res := run(r.Context(), g, req, probe)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (g *ModelGateway) discoverModels(ctx context.Context, p *CredentialProxy, req ConnectionTestRequest, probe ModelConnectionProbe) ModelDiscoveryResult {
	done := func(class string) ModelDiscoveryResult {
		return ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{}, ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active:
		return done(domain.GatewayTestDisabled)
	case !probe.External && probe.FetchModelsDisabled && !domain.IsCloudUpstreamProvider(probe.UpstreamProvider):
		return done(domain.GatewayTestUnsupported)
	case !ok:
		return done(domain.GatewayTestPluginUnavailable)
	}
	lister, ok := plugin.(modelgateway.ModelsPlugin)
	switch {
	case !ok || plugin.Manifest().CapabilityStatus(modelgateway.CapabilityModels) != modelgateway.CapabilitySupported:
		return done(domain.GatewayTestUnsupported)
	case probe.BaseURL == nil:
		return done(domain.GatewayTestNoAddress)
	case !probe.External && probe.AccountID == "":
		return done(domain.GatewayTestNoCredential)
	}
	ctx, cancel := context.WithTimeout(ctx, g.testTimeout())
	defer cancel()
	cred, err := g.loadProbeCredential(ctx, req.TenantID, req.ProviderID, probe.AccountID, probe.ProviderUpdatedAt)
	switch {
	case errors.Is(err, ErrCredentialDenied):
		return done(domain.GatewayTestNoCredential)
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway credential for model discovery", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "account_id", probe.AccountID, "error", err)
		return done(domain.GatewayTestInternal)
	}
	if !credentialAllowedForUpstream(cred, ResolvedUpstreamURL{
		URL: probe.BaseURL, UpstreamProvider: probe.UpstreamProvider, CloudConfig: probe.CloudConfig, PluginDefaultURL: probe.PluginDefaultURL,
	}) || !credentialAllowedForCatalog(cred, probe.ModelsURL, probe.UpstreamProvider, probe.CloudConfig) {
		return done(domain.GatewayTestNoCredential)
	}
	if !probe.External && probe.AuthHeader != "" {
		cred.Header = probe.AuthHeader
	}
	var modelsURL *url.URL
	if probe.ModelsURL != "" {
		modelsURL, _ = url.Parse(probe.ModelsURL)
	}
	if !probe.External && probe.PluginKey == native.PluginKey {
		lister = native.New(native.Options{
			Client: g.savedNativeProbeClient(), Clock: p.Clock, MagpieHost: g.MagpiePlugins,
			ChatGPTEndpoints: g.ChatGPTEndpoints, CopilotEndpoints: g.CopilotEndpoints,
		})
	}
	models, err := lister.ListModels(ctx, modelgateway.Upstream{
		TenantID: req.TenantID, AccountID: probe.AccountID,
		BaseURL: probe.BaseURL, PathStyle: probe.PathStyle, ModelsURL: modelsURL, Protocol: probe.Protocol, Credential: cred,
		UpstreamProvider: probe.UpstreamProvider, CloudConfig: probe.CloudConfig,
		ExternalAccountRef: probe.ExternalAccountRef, TokenVersion: probe.TokenVersion, PlanType: probe.PlanType,
	})
	if err != nil {
		return done(testErrorClass(ctx, err))
	}
	res := done("")
	if len(models) > modelgateway.MaxUpstreamModels {
		models, res.Truncated = models[:modelgateway.MaxUpstreamModels], true
	}
	if models != nil {
		res.Models = models
	}
	return res
}

func (g *ModelGateway) testTimeout() time.Duration {
	if g.TestTimeout <= 0 {
		return DefaultConnectionTestTimeout
	}
	return g.TestTimeout
}

func (g *ModelGateway) testConnection(ctx context.Context, p *CredentialProxy, req ConnectionTestRequest, probe ModelConnectionProbe) ConnectionTestResult {
	start := p.now()
	done := func(class string) ConnectionTestResult {
		end := p.now()
		return ConnectionTestResult{
			OK: class == "", ErrorClass: class, LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC(),
		}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active:
		return done(domain.GatewayTestDisabled)
	case !probe.External && probe.FetchModelsDisabled && !domain.IsCloudUpstreamProvider(probe.UpstreamProvider):
		return done(domain.GatewayTestUnsupported)
	case !ok:
		return done(domain.GatewayTestPluginUnavailable)
	case probe.BaseURL == nil:
		return done(domain.GatewayTestNoAddress)
	case !probe.External && probe.AccountID == "":
		return done(domain.GatewayTestNoCredential)
	}
	ctx, cancel := context.WithTimeout(ctx, g.testTimeout())
	defer cancel()
	cred, err := g.loadProbeCredential(ctx, req.TenantID, req.ProviderID, probe.AccountID, probe.ProviderUpdatedAt)
	switch {
	case errors.Is(err, ErrCredentialDenied):
		return done(domain.GatewayTestNoCredential)
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway credential for test", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "account_id", probe.AccountID, "error", err)
		return done(domain.GatewayTestInternal)
	}
	if !credentialAllowedForUpstream(cred, ResolvedUpstreamURL{
		URL: probe.BaseURL, UpstreamProvider: probe.UpstreamProvider, CloudConfig: probe.CloudConfig, PluginDefaultURL: probe.PluginDefaultURL,
	}) || !credentialAllowedForCatalog(cred, probe.ModelsURL, probe.UpstreamProvider, probe.CloudConfig) {
		return done(domain.GatewayTestNoCredential)
	}
	if !probe.External && probe.AuthHeader != "" {
		cred.Header = probe.AuthHeader
	}
	var modelsURL *url.URL
	if probe.ModelsURL != "" {
		modelsURL, _ = url.Parse(probe.ModelsURL)
	}
	var refreshedCredBuf []byte
	defer func() { clear(refreshedCredBuf) }()
	up := modelgateway.Upstream{
		TenantID: req.TenantID, AccountID: probe.AccountID,
		BaseURL: probe.BaseURL, PathStyle: probe.PathStyle, ModelsURL: modelsURL, Protocol: probe.Protocol, Credential: cred,
		UpstreamProvider: probe.UpstreamProvider, CloudConfig: probe.CloudConfig,
		ExternalAccountRef: probe.ExternalAccountRef, TokenVersion: probe.TokenVersion, PlanType: probe.PlanType,
	}
	if !probe.External && domain.IsMagpiePluginProvider(probe.UpstreamProvider) {
		tid, pid, aid := req.TenantID, req.ProviderID, probe.AccountID
		cas := AccountCredentialCAS{
			SecretID:         cred.SecretID,
			BoundDestination: cred.BoundDestination,
			SecretUpdatedAt:  cred.SecretUpdatedAt,
		}
		updater := g.CredentialUpdater
		up.OnCredentialRefresh = func(rctx context.Context, updated []byte) {
			defer clear(updated)
			// Sync the rotated credential into the in-memory probe upstream so Health(ctx, up)
			// does not replay the consumed refresh_token against rotating-token providers.
			clear(refreshedCredBuf)
			refreshedCredBuf = append([]byte(nil), updated...)
			up.Credential.Value = string(refreshedCredBuf)
			if updater != nil && aid != "" {
				if uerr := updater.UpdateModelAccountCredential(rctx, tid, pid, aid, cas, updated); uerr != nil {
					p.Logger.WarnContext(rctx, "persist refreshed magpie plugin credential during probe failed",
						"tenant_id", tid, "provider_id", pid, "account_id", aid, "error", uerr)
				}
			}
		}
	}
	probePlugin := plugin
	if !probe.External && probe.PluginKey == native.PluginKey {
		probePlugin = native.New(native.Options{
			Client: g.savedNativeProbeClient(), Clock: p.Clock, MagpieHost: g.MagpiePlugins,
			ChatGPTEndpoints: g.ChatGPTEndpoints, CopilotEndpoints: g.CopilotEndpoints,
		})
	}
	if err := probePlugin.ValidateConnection(ctx, up); err != nil {
		return done(testErrorClass(ctx, err))
	}
	h, err := probePlugin.Health(ctx, up)
	switch {
	case err != nil:
		return done(testErrorClass(ctx, err))
	case h.Status != modelgateway.HealthOK:
		return done(domain.GatewayTestUnhealthy)
	}
	return done("")
}

func testErrorClass(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return domain.GatewayTestTimeout
	}
	switch modelgateway.Classify(err) {
	case modelgateway.ErrorAuth:
		return domain.GatewayTestAuth
	case modelgateway.ErrorRateLimited:
		return domain.GatewayTestRateLimited
	case modelgateway.ErrorUpstreamHTTP, modelgateway.ErrorUpstreamStream:
		return domain.GatewayTestUpstreamHTTP
	case modelgateway.ErrorUpstreamUnreachable:
		return domain.GatewayTestUpstreamUnreachable
	case modelgateway.ErrorBadRequest:
		return domain.GatewayTestBadRequest
	case modelgateway.ErrorUnsupported:
		return domain.GatewayTestUnsupported
	case modelgateway.ErrorClientAborted:
		return domain.GatewayTestTimeout
	}
	return domain.GatewayTestInternal
}

func isProbeLoopback(a netip.Addr) bool {
	return policy.IsLoopbackAddr(a)
}

func newProbeHTTPClient(lookup egress.Lookup) *http.Client {
	return egress.NewDirectNoLoopbackClient(lookup)
}

func (g *ModelGateway) probeHTTPClient() *http.Client {
	if g.ProbeClient != nil {
		return g.ProbeClient
	}
	g.probeClientOnce.Do(func() {
		g.defaultProbeClient = newProbeHTTPClient(nil)
	})
	return g.defaultProbeClient
}

// 禁代理、禁云元数据，且阻断非字面量域名 DNS 解析到回环（保留运维/测试显式字面量回环）。
func (g *ModelGateway) savedNativeProbeClient() *http.Client {
	if g.SavedNativeProbeClient != nil {
		return g.SavedNativeProbeClient
	}
	g.savedNativeProbeOnce.Do(func() {
		g.defaultSavedNativeProbeClient = egress.NewDirectDNSNoLoopbackClient(nil)
	})
	return g.defaultSavedNativeProbeClient
}

type contactRecorder struct {
	mu    sync.Mutex
	hosts map[string]struct{}
}

func newContactRecorder() *contactRecorder {
	return &contactRecorder{hosts: map[string]struct{}{}}
}

func (r *contactRecorder) add(host string) {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return
	}
	r.mu.Lock()
	r.hosts[h] = struct{}{}
	r.mu.Unlock()
}

func (r *contactRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.hosts) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.hosts))
	for h := range r.hosts {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// 仅在真正建立连接（GotConn）或收到响应时记录主机，DNS 失败/拨号拦截绝不计入 ContactedHosts。
type contactRecordingTransport struct {
	base     http.RoundTripper
	recorder *contactRecorder
}

func (t *contactRecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := ""
	if req.URL != nil {
		host = req.URL.Hostname()
	}
	trace := &httptrace.ClientTrace{
		GotConn: func(_ httptrace.GotConnInfo) {
			t.recorder.add(host)
		},
	}
	resp, err := t.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if resp != nil {
		t.recorder.add(host)
	}
	return resp, err
}

func wrapClientWithContactRecorder(base *http.Client, rec *contactRecorder) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	rt := base.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	clone := *base
	clone.Transport = &contactRecordingTransport{base: rt, recorder: rec}
	return &clone
}

func (g *ModelGateway) probeTimeout() time.Duration {
	if g.TestTimeout > DefaultProtocolDetectTimeout {
		return g.TestTimeout
	}
	return DefaultProtocolDetectTimeout
}

func (p *CredentialProxy) serveDetectProtocols(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g := p.ModelGateway
	if g == nil || g.Routes == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ProtocolDetectRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&req); err != nil || req.TenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	transientKey := []byte(req.APIKey)
	req.APIKey = ""
	defer clear(transientKey)

	var saved *ModelConnectionProbe
	if req.ProviderID != "" {
		if g.Connections == nil {
			http.NotFound(w, r)
			return
		}
		probe, err := g.Connections.ModelConnectionProbe(r.Context(), req.TenantID, req.ProviderID)
		switch {
		case errors.Is(err, ErrModelConnectionNotFound):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(connectionNotFoundBody))
			return
		case err != nil:
			p.Logger.ErrorContext(r.Context(), "load model gateway connection for protocol detect", "tenant_id", req.TenantID, "provider_id", req.ProviderID, "error", err)
			http.Error(w, "model gateway unavailable", http.StatusServiceUnavailable)
			return
		}
		saved = &probe
	}

	res := g.detectProtocols(r.Context(), p, req, transientKey, saved)
	okCount := 0
	for _, it := range res.Results {
		if it.OK {
			okCount++
		}
	}
	p.Logger.InfoContext(r.Context(), "model gateway protocol detect",
		"tenant_id", req.TenantID, "provider_id", req.ProviderID,
		"protocols_ok", okCount, "per_model", req.PerModel, "matrix_rows", len(res.ModelMatrix))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (p *CredentialProxy) serveFetchModels(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	g := p.ModelGateway
	if g == nil || g.Routes == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req FetchModelsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil || req.TenantID == "" {
		http.Error(w, "tenant_id is required", http.StatusBadRequest)
		return
	}
	transientKey := []byte(req.APIKey)
	req.APIKey = ""
	defer clear(transientKey)

	var saved *ModelConnectionProbe
	if req.ProviderID != "" {
		if g.Connections == nil {
			http.NotFound(w, r)
			return
		}
		probe, err := g.Connections.ModelConnectionProbe(r.Context(), req.TenantID, req.ProviderID)
		switch {
		case errors.Is(err, ErrModelConnectionNotFound):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(connectionNotFoundBody))
			return
		case err != nil:
			p.Logger.ErrorContext(r.Context(), "load model gateway connection for fetch models", "tenant_id", req.TenantID, "provider_id", req.ProviderID, "error", err)
			http.Error(w, "model gateway unavailable", http.StatusServiceUnavailable)
			return
		}
		saved = &probe
	}

	res := g.fetchTransientModels(r.Context(), p, req, transientKey, saved)
	p.Logger.InfoContext(r.Context(), "model gateway transient fetch models",
		"tenant_id", req.TenantID, "provider_id", req.ProviderID,
		"models", len(res.Models), "truncated", res.Truncated, "error_class", res.ErrorClass)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (g *ModelGateway) loadProbeCredential(ctx context.Context, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error) {
	if atomicResolver, ok := g.Routes.(ModelAtomicProbeResolver); ok && !expectedUpdatedAt.IsZero() {
		return atomicResolver.ModelCredentialAtVersion(ctx, tenantID, providerID, accountID, expectedUpdatedAt)
	}
	return g.Routes.ModelCredential(ctx, tenantID, providerID, accountID)
}

// 仅旧版单 base_url 供应商且本次探测 URL 命中 saved.BaseURL 时返回 Legacy 路径风格。
func effectiveProbePathStyleForURL(saved *ModelConnectionProbe, target *url.URL) string {
	if saved == nil || saved.PathStyle != domain.GatewayPathStyleLegacy || saved.BaseURL == nil || target == nil ||
		strings.TrimSpace(saved.ChatBaseURL) != "" || strings.TrimSpace(saved.ResponsesBaseURL) != "" || strings.TrimSpace(saved.AnthropicBaseURL) != "" || strings.TrimSpace(saved.GeminiBaseURL) != "" {
		return domain.GatewayPathStyleVersioned
	}
	if strings.EqualFold(target.Scheme, saved.BaseURL.Scheme) &&
		domain.BackendHostKey(target.String()) == domain.BackendHostKey(saved.BaseURL.String()) &&
		strings.TrimRight(target.EscapedPath(), "/") == strings.TrimRight(saved.BaseURL.EscapedPath(), "/") {
		return domain.GatewayPathStyleLegacy
	}
	return domain.GatewayPathStyleVersioned
}

func (g *ModelGateway) resolveProbeCredential(ctx context.Context, tenantID, providerID, authHeader string, transientKey []byte, saved *ModelConnectionProbe) (modelgateway.Credential, string) {
	if len(transientKey) > 0 {
		return modelgateway.Credential{Value: string(transientKey), Header: authHeader}, ""
	}
	if saved == nil {
		return modelgateway.Credential{}, domain.GatewayTestNoCredential
	}
	if !saved.External && saved.AccountID == "" {
		return modelgateway.Credential{}, domain.GatewayTestNoCredential
	}
	cred, err := g.loadProbeCredential(ctx, tenantID, providerID, saved.AccountID, saved.ProviderUpdatedAt)
	if errors.Is(err, ErrCredentialDenied) {
		return modelgateway.Credential{}, domain.GatewayTestNoCredential
	}
	if err != nil {
		return modelgateway.Credential{}, domain.GatewayTestInternal
	}
	if authHeader != "" {
		cred.Header = authHeader
	} else if saved.AuthHeader != "" {
		cred.Header = saved.AuthHeader
	}
	return cred, ""
}

type probeClearedURLs struct {
	base, chat, responses, anthropic, gemini, models bool
}

func mergeSavedURLs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL string, cleared probeClearedURLs, authHeader string, saved *ModelConnectionProbe) (string, string, string, string, string, string, string) {
	baseURL = strings.TrimSpace(baseURL)
	chatURL = strings.TrimSpace(chatURL)
	responsesURL = strings.TrimSpace(responsesURL)
	anthropicURL = strings.TrimSpace(anthropicURL)
	geminiURL = strings.TrimSpace(geminiURL)
	modelsURL = strings.TrimSpace(modelsURL)
	if saved == nil {
		return baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, authHeader
	}
	if chatURL == "" && !cleared.chat {
		chatURL = saved.ChatBaseURL
	}
	if responsesURL == "" && !cleared.responses {
		responsesURL = saved.ResponsesBaseURL
	}
	if anthropicURL == "" && !cleared.anthropic {
		anthropicURL = saved.AnthropicBaseURL
	}
	if geminiURL == "" && !cleared.gemini {
		geminiURL = saved.GeminiBaseURL
	}
	// 任一协议槽位或 base_url 被显式清空时，禁止回填 saved.BaseURL，防止已清空协议被重新推导出旧地址。
	anyProtoCleared := cleared.chat || cleared.responses || cleared.anthropic || cleared.gemini
	if baseURL == "" && !cleared.base && !anyProtoCleared && saved.BaseURL != nil {
		baseURL = saved.BaseURL.String()
	}
	if modelsURL == "" && !cleared.models {
		modelsURL = saved.ModelsURL
	}
	if authHeader == "" {
		authHeader = saved.AuthHeader
	}
	return baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, authHeader
}

func deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL string, cleared probeClearedURLs) map[wire.Protocol]string {
	derived := native.DeriveProbeBaseURLsWithGemini(baseURL, chatURL, responsesURL, anthropicURL, geminiURL)
	if cleared.chat && chatURL == "" {
		delete(derived, wire.Chat)
	}
	if cleared.responses && responsesURL == "" {
		delete(derived, wire.Responses)
	}
	if cleared.anthropic && anthropicURL == "" {
		delete(derived, wire.Anthropic)
	}
	if cleared.gemini && geminiURL == "" {
		delete(derived, wire.Gemini)
	}
	return derived
}

func (g *ModelGateway) validateProbeURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	if !g.AllowLoopbackProbe {
		norm, err := domain.NormalizeGatewayURL(raw)
		if err != nil || norm == "" {
			return nil, false
		}
		raw = norm
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, false
	}
	return u, true
}

func savedProbeAuthorizedDestinations(saved *ModelConnectionProbe) ([]string, bool) {
	if saved == nil {
		return nil, false
	}
	if saved.External {
		if saved.BaseURL == nil {
			return nil, false
		}
		k, ok := domain.CredentialDestinationKey(saved.BaseURL.String())
		if !ok {
			return nil, false
		}
		return []string{k}, true
	}
	set := domain.SavedProviderURLSet{
		UpstreamProvider: saved.UpstreamProvider,
		ChatBaseURL:      saved.ChatBaseURL,
		ResponsesBaseURL: saved.ResponsesBaseURL,
		AnthropicBaseURL: saved.AnthropicBaseURL,
		GeminiBaseURL:    saved.GeminiBaseURL,
		ModelsURL:        saved.ModelsURL,
	}
	if saved.BaseURL != nil && !saved.PluginDefaultURL && set.ChatBaseURL == "" && set.ResponsesBaseURL == "" && set.AnthropicBaseURL == "" && set.GeminiBaseURL == "" {
		set.UpstreamBaseURL = saved.BaseURL.String()
	}
	return domain.NativeProviderDestinationKeys(set, saved.CloudConfig)
}

func savedProbeAllowsTargets(saved *ModelConnectionProbe, targetURLs []string, modelsURL, upstreamProvider string, cloudCfg domain.UpstreamCloudConfig) bool {
	savedDests, ok := savedProbeAuthorizedDestinations(saved)
	if !ok {
		return false
	}
	if upstreamProvider != "" && saved.UpstreamProvider != "" && upstreamProvider != saved.UpstreamProvider {
		return false
	}
	effUp := upstreamProvider
	if effUp == "" {
		effUp = saved.UpstreamProvider
	}
	var proposed []string
	if domain.IsMagpiePluginProvider(effUp) {
		switch {
		case strings.TrimSpace(cloudCfg.PluginID) != "":
			proposed = append(proposed, "magpie-plugin:"+strings.TrimSpace(cloudCfg.PluginID))
		case strings.TrimSpace(cloudCfg.PluginSpec) != "":
			proposed = append(proposed, "magpie-plugin-spec:"+strings.TrimSpace(cloudCfg.PluginSpec))
		default:
			return false
		}
	}
	for _, raw := range targetURLs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if domain.IsMagpiePluginProvider(effUp) {
			if raw == domain.MagpiePluginSentinelBaseURL || (saved.PluginDefaultURL && saved.BaseURL != nil && raw == saved.BaseURL.String()) {
				continue
			}
		}
		k, valid := domain.UpstreamDestinationKey(raw, effUp, cloudCfg)
		if !valid {
			return false
		}
		if !slices.Contains(proposed, k) {
			proposed = append(proposed, k)
		}
	}
	if m := strings.TrimSpace(modelsURL); m != "" {
		if !domain.IsMagpiePluginProvider(effUp) || m != domain.MagpiePluginSentinelBaseURL {
			k, valid := domain.CatalogDestinationKey(m)
			if !valid {
				return false
			}
			if effUp == domain.UpstreamVertex && strings.TrimSpace(cloudCfg.GCPProjectID) != "" {
				k += "/projects/" + strings.TrimSpace(cloudCfg.GCPProjectID)
			}
			if !slices.Contains(proposed, k) {
				proposed = append(proposed, k)
			}
		}
	}
	if domain.IsCloudUpstreamProvider(effUp) {
		if off, offOK := domain.OfficialCloudProviderURL(effUp, cloudCfg); offOK {
			k, valid := domain.UpstreamDestinationKey(off.Raw, effUp, cloudCfg)
			if !valid {
				return false
			}
			if !slices.Contains(proposed, k) {
				proposed = append(proposed, k)
			}
		}
	}
	return domain.AuthorizeCredentialDestinations(savedDests, proposed)
}

func credentialAllowedForUpstream(cred modelgateway.Credential, resolved ResolvedUpstreamURL) bool {
	if strings.TrimSpace(cred.BoundDestination) == "" {
		return true
	}
	if domain.IsSubscriptionUpstreamProvider(resolved.UpstreamProvider) {
		return domain.BoundDestinationAllowsKey(cred.BoundDestination, "subscription:"+resolved.UpstreamProvider)
	}
	if domain.IsMagpiePluginProvider(resolved.UpstreamProvider) {
		var pluginKey string
		switch {
		case strings.TrimSpace(resolved.CloudConfig.PluginID) != "":
			pluginKey = "magpie-plugin:" + strings.TrimSpace(resolved.CloudConfig.PluginID)
		case strings.TrimSpace(resolved.CloudConfig.PluginSpec) != "":
			pluginKey = "magpie-plugin-spec:" + strings.TrimSpace(resolved.CloudConfig.PluginSpec)
		default:
			return false
		}
		if !domain.BoundDestinationAllowsKey(cred.BoundDestination, pluginKey) {
			return false
		}
		if resolved.PluginDefaultURL {
			return true
		}
		if resolved.URL == nil {
			return false
		}
		if strings.TrimSpace(resolved.URL.String()) == domain.MagpiePluginSentinelBaseURL {
			return true
		}
		k, ok := domain.CredentialDestinationKey(resolved.URL.String())
		return ok && domain.BoundDestinationAllowsKey(cred.BoundDestination, k)
	}
	if resolved.URL == nil {
		return false
	}
	k, ok := domain.UpstreamDestinationKey(resolved.URL.String(), resolved.UpstreamProvider, resolved.CloudConfig)
	if !ok {
		return false
	}
	return domain.BoundDestinationAllowsKey(cred.BoundDestination, k)
}

func credentialAllowedForCatalog(cred modelgateway.Credential, modelsURL, upstreamProvider string, cfg domain.UpstreamCloudConfig) bool {
	if strings.TrimSpace(cred.BoundDestination) == "" || strings.TrimSpace(modelsURL) == "" {
		return true
	}
	k, ok := domain.CatalogDestinationKey(modelsURL)
	if !ok {
		return false
	}
	if upstreamProvider == domain.UpstreamVertex && strings.TrimSpace(cfg.GCPProjectID) != "" {
		k += "/projects/" + strings.TrimSpace(cfg.GCPProjectID)
	}
	return domain.BoundDestinationAllowsKey(cred.BoundDestination, k)
}

func resolveProbeCloudConfig(saved *ModelConnectionProbe, reqProvider string, reqCfg domain.UpstreamCloudConfig, hasTransientKey bool) (string, domain.UpstreamCloudConfig, bool) {
	reqProvider = strings.TrimSpace(reqProvider)
	if saved != nil && !hasTransientKey {
		if reqProvider != "" && reqProvider != saved.UpstreamProvider {
			return "", domain.UpstreamCloudConfig{}, false
		}
		up := saved.UpstreamProvider
		cfg := saved.CloudConfig
		if !reqCfg.IsEmpty() {
			norm, err := reqCfg.Normalize(up)
			if err != nil {
				return "", domain.UpstreamCloudConfig{}, false
			}
			cfg = norm
		}
		return up, cfg, true
	}
	up := reqProvider
	if up == "" && saved != nil {
		up = saved.UpstreamProvider
	}
	cfg := reqCfg
	if cfg.IsEmpty() && saved != nil && up == saved.UpstreamProvider {
		cfg = saved.CloudConfig
	}
	if !cfg.IsEmpty() || domain.IsCloudUpstreamProvider(up) {
		norm, err := cfg.Normalize(up)
		if err != nil {
			return "", domain.UpstreamCloudConfig{}, false
		}
		cfg = norm
	}
	return up, cfg, true
}

func (g *ModelGateway) fetchTransientModels(ctx context.Context, p *CredentialProxy, req FetchModelsRequest, transientKey []byte, saved *ModelConnectionProbe) ModelDiscoveryResult {
	done := func(class string) ModelDiscoveryResult {
		return ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{}, ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	ctx, cancel := context.WithTimeout(ctx, g.testTimeout())
	defer cancel()

	upstreamProvider, cloudConfig, cloudOK := resolveProbeCloudConfig(saved, req.UpstreamProvider, req.UpstreamConfig, len(transientKey) > 0)
	if !cloudOK {
		return done(domain.GatewayTestBadRequest)
	}

	if saved != nil && len(transientKey) == 0 {
		if !saved.Active || (saved.FetchModelsDisabled && !domain.IsCloudUpstreamProvider(saved.UpstreamProvider)) {
			return done(domain.GatewayTestDisabled)
		}
	}

	cleared := probeClearedURLs{
		base:      req.BaseURLCleared,
		chat:      req.ChatBaseURLCleared,
		responses: req.ResponsesBaseURLCleared,
		anthropic: req.AnthropicBaseURLCleared,
		gemini:    req.GeminiBaseURLCleared,
		models:    req.ModelsURLCleared,
	}
	baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, authHeader := mergeSavedURLs(
		req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.GeminiBaseURL, req.ModelsURL,
		cleared, req.AuthHeader, saved,
	)
	var parsedModelsURL *url.URL
	if modelsURL != "" {
		u, ok := g.validateProbeURL(modelsURL)
		if !ok {
			return done(domain.GatewayTestBadRequest)
		}
		parsedModelsURL = u
	}
	derived := deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL, cleared)
	preferred := wire.Protocol(req.BaseAPI)
	if preferred == "" && saved != nil && saved.BaseAPI != "" {
		preferred = wire.Protocol(saved.BaseAPI)
	}
	var protoOrder []wire.Protocol
	switch preferred {
	case wire.Anthropic:
		protoOrder = []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini}
	case wire.Responses:
		protoOrder = []wire.Protocol{wire.Responses, wire.Chat, wire.Anthropic, wire.Gemini}
	case wire.Gemini:
		protoOrder = []wire.Protocol{wire.Gemini, wire.Chat, wire.Responses, wire.Anthropic}
	default:
		protoOrder = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini}
	}
	var chosenProto wire.Protocol
	var chosenURL *url.URL
	for _, proto := range protoOrder {
		if raw := derived[proto]; raw != "" {
			if u, ok := g.validateProbeURL(raw); ok {
				chosenProto, chosenURL = proto, u
				break
			}
		}
	}
	if chosenURL == nil {
		if off, ok := domain.OfficialCloudProviderURL(upstreamProvider, cloudConfig); ok {
			if u, valid := g.validateProbeURL(off.Raw); valid {
				chosenProto = preferred
				if chosenProto == "" {
					chosenProto = protoOrder[0]
				}
				chosenURL = u
			}
		}
	}
	if chosenURL == nil {
		return done(domain.GatewayTestNoAddress)
	}

	// D-150: Gateway 侧独立目标绑定防线——复用已存凭据前校验最终目标 URL 与自定义 models_url 均落入原已授权目标集合，
	// 拒绝时零凭据加载、零网络外连。
	if saved != nil && len(transientKey) == 0 {
		if !savedProbeAllowsTargets(saved, []string{chosenURL.String()}, modelsURL, upstreamProvider, cloudConfig) {
			return done(domain.GatewayTestBadRequest)
		}
	}

	cred, credErr := g.resolveProbeCredential(ctx, req.TenantID, req.ProviderID, authHeader, transientKey, saved)
	if credErr != "" {
		return done(credErr)
	}
	if saved != nil && len(transientKey) == 0 {
		isPluginDefault := saved.PluginDefaultURL && saved.BaseURL != nil && chosenURL.String() == saved.BaseURL.String()
		if !credentialAllowedForUpstream(cred, ResolvedUpstreamURL{
			URL: chosenURL, UpstreamProvider: upstreamProvider, CloudConfig: cloudConfig, PluginDefaultURL: isPluginDefault,
		}) || !credentialAllowedForCatalog(cred, modelsURL, upstreamProvider, cloudConfig) {
			return done(domain.GatewayTestNoCredential)
		}
	}

	pathStyle := effectiveProbePathStyleForURL(saved, chosenURL)
	recorder := newContactRecorder()
	probePlugin := native.New(native.Options{Client: wrapClientWithContactRecorder(g.probeHTTPClient(), recorder), Clock: p.Clock})
	models, err := probePlugin.ListModels(ctx, modelgateway.Upstream{
		TenantID:         req.TenantID,
		BaseURL:          chosenURL,
		PathStyle:        pathStyle,
		ModelsURL:        parsedModelsURL,
		Protocol:         chosenProto,
		Credential:       cred,
		UpstreamProvider: upstreamProvider,
		CloudConfig:      cloudConfig,
	})
	contacted := recorder.list()
	if err != nil {
		res := done(testErrorClass(ctx, err))
		res.ContactedHosts = contacted
		return res
	}
	res := done("")
	res.ContactedHosts = contacted
	if len(models) > modelgateway.MaxUpstreamModels {
		models, res.Truncated = models[:modelgateway.MaxUpstreamModels], true
	}
	if models != nil {
		res.Models = models
	}
	return res
}

func (g *ModelGateway) detectProtocols(ctx context.Context, p *CredentialProxy, req ProtocolDetectRequest, transientKey []byte, saved *ModelConnectionProbe) ProtocolDetectResult {
	out := ProtocolDetectResult{
		Results:   make([]ProtocolProbeItem, 0, 3),
		CheckedAt: p.now().UTC(),
	}
	timeout := g.probeTimeout()
	if req.PerModel && len(req.Models) > 0 {
		n := min(len(req.Models), MaxProbeModels)
		if scaled := min(time.Duration(n)*6*time.Second, 60*time.Second); scaled > timeout {
			timeout = scaled
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	order := []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
	failAll := func(class string) ProtocolDetectResult {
		for _, proto := range order {
			out.Results = append(out.Results, ProtocolProbeItem{
				Protocol:   string(proto),
				OK:         false,
				ErrorClass: class,
			})
		}
		return out
	}

	upstreamProvider, cloudConfig, cloudOK := resolveProbeCloudConfig(saved, req.UpstreamProvider, req.UpstreamConfig, len(transientKey) > 0)
	if !cloudOK {
		return failAll(domain.GatewayTestBadRequest)
	}

	if saved != nil && len(transientKey) == 0 {
		if !saved.Active {
			return failAll(domain.GatewayTestDisabled)
		}
	}

	cleared := probeClearedURLs{
		base:      req.BaseURLCleared,
		chat:      req.ChatBaseURLCleared,
		responses: req.ResponsesBaseURLCleared,
		anthropic: req.AnthropicBaseURLCleared,
		gemini:    req.GeminiBaseURLCleared,
		models:    req.ModelsURLCleared,
	}
	baseURL, chatURL, responsesURL, anthropicURL, geminiURL, modelsURL, authHeader := mergeSavedURLs(
		req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.GeminiBaseURL, req.ModelsURL,
		cleared, req.AuthHeader, saved,
	)
	derived := deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL, geminiURL, cleared)
	if derived[wire.Gemini] != "" {
		order = append(order, wire.Gemini)
	}
	if len(derived) == 0 {
		return failAll(domain.GatewayTestNoAddress)
	}

	if saved != nil && len(transientKey) == 0 {
		targetURLs := make([]string, 0, len(derived))
		for _, proto := range order {
			if raw := strings.TrimSpace(derived[proto]); raw != "" {
				targetURLs = append(targetURLs, raw)
			}
		}
		if !savedProbeAllowsTargets(saved, targetURLs, modelsURL, upstreamProvider, cloudConfig) {
			return failAll(domain.GatewayTestBadRequest)
		}
	}

	cred, credErr := g.resolveProbeCredential(ctx, req.TenantID, req.ProviderID, authHeader, transientKey, saved)
	if credErr != "" {
		for _, proto := range order {
			out.Results = append(out.Results, ProtocolProbeItem{
				Protocol:   string(proto),
				BaseURL:    derived[proto],
				OK:         false,
				ErrorClass: credErr,
			})
		}
		return out
	}
	if saved != nil && len(transientKey) == 0 {
		if !credentialAllowedForCatalog(cred, modelsURL, upstreamProvider, cloudConfig) {
			return failAll(domain.GatewayTestNoCredential)
		}
		for _, proto := range order {
			raw := strings.TrimSpace(derived[proto])
			if raw == "" {
				continue
			}
			parsed, ok := g.validateProbeURL(raw)
			isPluginDefault := saved.PluginDefaultURL && saved.BaseURL != nil && ok && parsed.String() == saved.BaseURL.String()
			if !ok || !credentialAllowedForUpstream(cred, ResolvedUpstreamURL{
				URL: parsed, UpstreamProvider: upstreamProvider, CloudConfig: cloudConfig, PluginDefaultURL: isPluginDefault,
			}) {
				return failAll(domain.GatewayTestNoCredential)
			}
		}
	}

	recorder := newContactRecorder()
	probePlugin := native.New(native.Options{Client: wrapClientWithContactRecorder(g.probeHTTPClient(), recorder), Clock: p.Clock})

	pinnedModel := strings.TrimSpace(req.Model)
	var candidatePool []modelgateway.UpstreamModel
	if pinnedModel == "" {
		if len(req.Models) > 0 {
			seen := make(map[string]bool, len(req.Models))
			for _, raw := range req.Models {
				id := strings.TrimSpace(raw)
				if id != "" && !seen[id] {
					seen[id] = true
					candidatePool = append(candidatePool, modelgateway.UpstreamModel{ID: id})
				}
			}
		}
		var parsedModelsURL *url.URL
		if modelsURL != "" {
			if u, ok := g.validateProbeURL(modelsURL); ok {
				parsedModelsURL = u
			}
		}
		allowAutoList := !req.FetchModelsDisabled && (saved == nil || !saved.FetchModelsDisabled)
		if len(candidatePool) == 0 && allowAutoList {
			preferred := wire.Protocol(req.BaseAPI)
			if preferred == "" && saved != nil && saved.BaseAPI != "" {
				preferred = wire.Protocol(saved.BaseAPI)
			}
			var listOrder []wire.Protocol
			switch preferred {
			case wire.Anthropic:
				listOrder = []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini}
			case wire.Responses:
				listOrder = []wire.Protocol{wire.Responses, wire.Chat, wire.Anthropic, wire.Gemini}
			case wire.Gemini:
				listOrder = []wire.Protocol{wire.Gemini, wire.Chat, wire.Responses, wire.Anthropic}
			default:
				listOrder = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini}
			}
			var listProto wire.Protocol
			var listRaw string
			for _, cand := range listOrder {
				if raw := derived[cand]; raw != "" {
					listProto, listRaw = cand, raw
					break
				}
			}
			if listRaw != "" {
				if u, ok := g.validateProbeURL(listRaw); ok {
					listCtx, listCancel := context.WithTimeout(ctx, 5*time.Second)
					if models, err := probePlugin.ListModels(listCtx, modelgateway.Upstream{
						TenantID:         req.TenantID,
						BaseURL:          u,
						PathStyle:        effectiveProbePathStyleForURL(saved, u),
						ModelsURL:        parsedModelsURL,
						Protocol:         listProto,
						Credential:       cred,
						UpstreamProvider: upstreamProvider,
						CloudConfig:      cloudConfig,
					}); err == nil && len(models) > 0 {
						candidatePool = models
					}
					listCancel()
				}
			}
		}
	}

	probeOne := func(pctx context.Context, proto wire.Protocol, rawBase, model string) ProtocolProbeItem {
		if model == "" {
			model = defaultProbeModel(proto)
		}
		u, ok := g.validateProbeURL(rawBase)
		if !ok {
			class := domain.GatewayTestNoAddress
			if strings.TrimSpace(rawBase) != "" {
				class = domain.GatewayTestBadRequest
			}
			return ProtocolProbeItem{
				Protocol:   string(proto),
				BaseURL:    rawBase,
				OK:         false,
				ErrorClass: class,
				Model:      model,
			}
		}
		r := probePlugin.ProbeProtocol(pctx, modelgateway.Upstream{
			TenantID:         req.TenantID,
			BaseURL:          u,
			PathStyle:        effectiveProbePathStyleForURL(saved, u),
			Protocol:         proto,
			Credential:       cred,
			UpstreamProvider: upstreamProvider,
			CloudConfig:      cloudConfig,
		}, model)
		item := ProtocolProbeItem{
			Protocol:         string(proto),
			BaseURL:          r.BaseURL,
			SuggestedBaseURL: r.SuggestedBaseURL,
			OK:               r.OK,
			ErrorClass:       r.ErrorClass,
			Model:            r.Model,
		}
		if r.StatusCode > 0 {
			sc := int32(r.StatusCode) //nolint:gosec // HTTP status code fits in int32
			item.StatusCode = &sc
		}
		if r.OK {
			lat := r.LatencyMS
			item.LatencyMS = &lat
		}
		return item
	}

	results := make([]ProtocolProbeItem, len(order))
	var eg errgroup.Group
	eg.SetLimit(3)
	for i, proto := range order {
		eg.Go(func() error {
			if pinnedModel != "" {
				results[i] = probeOne(ctx, proto, derived[proto], pinnedModel)
				return nil
			}
			cands := pickProbeCandidates(candidatePool, proto, maxAutoProbeCandidates)
			if len(cands) == 0 {
				results[i] = probeOne(ctx, proto, derived[proto], defaultProbeModel(proto))
				return nil
			}
			var first ProtocolProbeItem
			for idx, cand := range cands {
				if idx > 0 && ctx.Err() != nil {
					break
				}
				item := probeOne(ctx, proto, derived[proto], cand)
				if idx == 0 {
					first = item
				}
				if item.OK {
					results[i] = item
					return nil
				}
				if !isModelMismatchProbeFailure(item) {
					results[i] = item
					return nil
				}
			}
			results[i] = first
			return nil
		})
	}
	_ = eg.Wait()
	out.Results = results

	if req.PerModel && len(req.Models) > 0 {
		models := req.Models
		if len(models) > MaxProbeModels {
			models = models[:MaxProbeModels]
		}
		effectiveBase := map[wire.Protocol]string{}
		for _, r := range results {
			proto := wire.Protocol(r.Protocol)
			if r.OK && r.SuggestedBaseURL != "" {
				effectiveBase[proto] = r.SuggestedBaseURL
			} else if r.BaseURL != "" {
				effectiveBase[proto] = r.BaseURL
			}
		}
		matrix := make([]ModelProtocolProbeRow, len(models))
		var meg errgroup.Group
		meg.SetLimit(4)
		for mi, m := range models {
			modelID := strings.TrimSpace(m)
			matrix[mi] = ModelProtocolProbeRow{
				Model:   modelID,
				Results: make([]ProtocolProbeItem, len(order)),
			}
			for pi, proto := range order {
				meg.Go(func() error {
					matrix[mi].Results[pi] = probeOne(ctx, proto, effectiveBase[proto], modelID)
					return nil
				})
			}
		}
		_ = meg.Wait()
		out.ModelMatrix = matrix
		for pi := range order {
			if out.Results[pi].OK {
				continue
			}
			for _, row := range matrix {
				if pi < len(row.Results) && row.Results[pi].OK {
					out.Results[pi] = row.Results[pi]
					break
				}
			}
		}
	}

	out.ContactedHosts = recorder.list()
	out.CheckedAt = p.now().UTC()
	return out
}

const maxAutoProbeCandidates = 4

func defaultProbeModel(proto wire.Protocol) string {
	switch proto {
	case wire.Anthropic:
		return "claude-3-5-haiku-latest"
	case wire.Gemini:
		return "gemini-2.5-flash"
	default:
		return "gpt-4o-mini"
	}
}

// isModelMismatchProbeFailure reports whether a probe failure could be caused by an aggregator
// rejecting a specific model on this protocol (400/404/422), rather than auth, rate limit, or connectivity.
func isModelMismatchProbeFailure(item ProtocolProbeItem) bool {
	if item.OK || item.StatusCode == nil {
		return false
	}
	switch *item.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// pickProbeCandidates selects up to limit chat-capable candidate model IDs tailored for proto,
// prioritizing upstream-declared protocol support, protocol-native families, cheap/fast tiers,
// and diverse model families so fallback probes cover different backends on multi-model aggregators.
func pickProbeCandidates(models []modelgateway.UpstreamModel, proto wire.Protocol, limit int) []string {
	if len(models) == 0 || limit <= 0 {
		return nil
	}
	type ranked struct {
		id         string
		family     string
		protoMatch int // 0=explicitly declared, 1=unknown, 2=explicitly excluded
		nativeRank int // 0=native for proto, 1=other
		cheapRank  int // 0=fast/small tier, 1=standard
		order      int
	}
	var usable []ranked
	for idx, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" || isNonChatProbeModel(id) {
			continue
		}
		protoMatch := 1
		if len(m.SupportedProtocols) > 0 {
			if slices.Contains(m.SupportedProtocols, proto) {
				protoMatch = 0
			} else {
				protoMatch = 2
			}
		}
		nativeRank := 1
		if isNativeModelForProto(id, proto) {
			nativeRank = 0
		}
		cheapRank := 1
		if isCheapTierModel(id) {
			cheapRank = 0
		}
		usable = append(usable, ranked{
			id:         id,
			family:     probeModelFamily(id),
			protoMatch: protoMatch,
			nativeRank: nativeRank,
			cheapRank:  cheapRank,
			order:      idx,
		})
	}
	if len(usable) == 0 {
		if id := strings.TrimSpace(models[0].ID); id != "" {
			return []string{id}
		}
		return nil
	}
	slices.SortStableFunc(usable, func(a, b ranked) int {
		if a.protoMatch != b.protoMatch {
			return a.protoMatch - b.protoMatch
		}
		if a.nativeRank != b.nativeRank {
			return a.nativeRank - b.nativeRank
		}
		if a.cheapRank != b.cheapRank {
			return a.cheapRank - b.cheapRank
		}
		return a.order - b.order
	})

	// Spread picks across distinct model families first so a single family lacking a protocol
	// (e.g. minimax on /v1/responses) immediately falls back to another family (e.g. deepseek/glm/qwen).
	out := make([]string, 0, min(limit, len(usable)))
	picked := make(map[string]bool, limit)
	seenFam := make(map[string]bool, limit)
	for _, r := range usable {
		if r.protoMatch == 2 && len(out) > 0 {
			break
		}
		if seenFam[r.family] {
			continue
		}
		seenFam[r.family] = true
		picked[r.id] = true
		out = append(out, r.id)
		if len(out) >= limit {
			return out
		}
	}
	for _, r := range usable {
		if picked[r.id] {
			continue
		}
		if r.protoMatch == 2 && len(out) > 0 {
			break
		}
		picked[r.id] = true
		out = append(out, r.id)
		if len(out) >= limit {
			return out
		}
	}
	return out
}

func isNonChatProbeModel(id string) bool {
	low := strings.ToLower(id)
	skip := []string{"embed", "whisper", "tts", "dall-e", "moderation", "rerank", "audio", "speech", "image", "video", "transcribe", "-jev", "jev-", "systemone"}
	for _, s := range skip {
		if strings.Contains(low, s) {
			return true
		}
	}
	return false
}

func isNativeModelForProto(id string, proto wire.Protocol) bool {
	low := strings.ToLower(id)
	if i := strings.LastIndex(low, "/"); i >= 0 {
		low = low[i+1:]
	}
	switch proto {
	case wire.Anthropic:
		return strings.HasPrefix(low, "claude")
	case wire.Responses:
		return strings.HasPrefix(low, "gpt-") || strings.HasPrefix(low, "o1") ||
			strings.HasPrefix(low, "o3") || strings.HasPrefix(low, "o4") ||
			strings.HasPrefix(low, "codex") || strings.HasPrefix(low, "chatgpt")
	case wire.Chat:
		return !strings.HasPrefix(low, "claude")
	case wire.Gemini:
		return strings.HasPrefix(low, "gemini")
	default:
		return false
	}
}

// isCheapTierModel matches small/fast tier tokens on delimiter boundaries (avoiding false positives like "minimax" matching "mini").
func isCheapTierModel(id string) bool {
	low := strings.ToLower(id)
	tokens := strings.FieldsFunc(low, func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == '.' || r == ':' || r == ' '
	})
	for _, tok := range tokens {
		switch tok {
		case "mini", "flash", "flashx", "haiku", "nano", "lite", "fast", "small", "turbo":
			return true
		}
	}
	return false
}

func probeModelFamily(id string) string {
	low := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(low, "/"); i >= 0 {
		low = low[i+1:]
	}
	if i := strings.IndexAny(low, "-_.:"); i > 0 {
		return low[:i]
	}
	return low
}
