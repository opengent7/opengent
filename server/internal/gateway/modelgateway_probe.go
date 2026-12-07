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

// ConnectionTestPath 是控制面测试模型网关连接（`POST /model-gateway/providers/{id}:test`）时调用的 Gateway 内部端点。它在
// 模型凭据代换监听上（与 `/m/` 同一个 mTLS 监听、同一组插件与凭据解析），只接受控制面的平台组件证书。控制面没有到外部
// 后端的出站路径，也不持有上游凭据；凭据只在 Gateway 的内存中解密使用。
const ConnectionTestPath = "/internal/model-gateway/test"

// ModelDiscoveryPath 是控制面读取连接的上游模型目录（`GET /model-gateway/providers/{id}/upstream-models`）时调用的 Gateway
// 内部端点：与 ConnectionTestPath 同一个监听、同样只接受控制面证书，凭据同样只在 Gateway 内存中使用。
const ModelDiscoveryPath = "/internal/model-gateway/models"

// DetectProtocolsPath 是控制面在保存前后探测自有供应商各协议端点与模型兼容矩阵（`POST /model-gateway/providers:detect-protocols`，
// D-124）时调用的 Gateway 内部端点。
const DetectProtocolsPath = "/internal/model-gateway/detect-protocols"

// FetchModelsPath 是控制面在保存前后拉取自有供应商上游模型列表（`POST /model-gateway/providers:fetch-models`，D-124）时调用的
// Gateway 内部端点。
const FetchModelsPath = "/internal/model-gateway/fetch-models"

// ControlPlaneComponent 是控制面平台组件证书的名称（pki.PlatformURI）。
const ControlPlaneComponent = "control-plane"

// DefaultConnectionTestTimeout 是一次连接测试（ValidateConnection + Health）的上限。
const DefaultConnectionTestTimeout = 10 * time.Second

// DefaultProtocolDetectTimeout 是一次协议探测或逐模型矩阵探测的总耗时上限（D-124）。
const DefaultProtocolDetectTimeout = 20 * time.Second

// MaxProbeModels 是逐模型矩阵探测允许的最大模型数（D-124）。
const MaxProbeModels = 12

// ErrModelConnectionNotFound 表示租户内没有这个连接（含其他租户的连接）。
var ErrModelConnectionNotFound = errors.New("model gateway connection not found")

// ModelConnectionResolver 为连接测试读取连接（service 层实现），在 tenantID 的作用域内查询。
type ModelConnectionResolver interface {
	// ModelConnectionProbe 返回连接的插件、推理地址、探测协议与要用的账户（自有供应商为第一个启用且有凭据的账户，外部连接为
	// 空：凭据在连接上）。不含凭据。不存在时返回 ErrModelConnectionNotFound。
	ModelConnectionProbe(ctx context.Context, tenantID, providerID string) (ModelConnectionProbe, error)
}

// ModelAtomicProbeResolver 在单条 SQL 快照内按供应商配置版本（updated_at）加载并解密凭据，防止并发改址与换钥之间将新凭据发往旧地址（D-124）。
type ModelAtomicProbeResolver interface {
	ModelCredentialAtVersion(ctx context.Context, tenantID, providerID, accountID string, expectedUpdatedAt time.Time) (modelgateway.Credential, error)
}

// ModelConnectionProbe 是测试一个连接所需的配置（不含凭据）。
type ModelConnectionProbe struct {
	PluginKey string
	// External 为 true 时凭据在连接上（推理凭据），否则在账户上。
	External bool
	// Active 为 false 表示连接已停用（不测试）。
	Active bool
	// ProviderUpdatedAt 记录读取本探测配置时供应商行的 updated_at，供原子凭据加载防 TOCTOU（D-124）。
	ProviderUpdatedAt time.Time
	// BaseURL 是推理地址；没有可用地址时为 nil。
	BaseURL *url.URL
	// PathStyle / AuthHeader / ModelsURL / UpstreamProvider / FetchModelsDisabled 是自有供应商的独立路径风格、认证头模式、
	// 模型列表覆盖地址与拉取策略（D-124）。
	PathStyle           string
	AuthHeader          string
	ModelsURL           string
	BaseAPI             string
	UpstreamProvider    string
	ChatBaseURL         string
	ResponsesBaseURL    string
	AnthropicBaseURL    string
	FetchModelsDisabled bool
	// Protocol 是探测使用的协议；外部连接为空时由 connector 使用后端的第一个协议。
	Protocol wire.Protocol
	// AccountID 是自有供应商用于测试的账户；没有可用账户时为空。
	AccountID string
	// ManagementScope 是连接已确认的管理级别（self / dedicated，plan §6.1.1：申请了该级别且最近一次级别探测通过，
	// domain.ConfirmedManagementScope）；为空时只有 inference 级别的管理读取可以执行。
	ManagementScope string
	// RequestedManagementScope 是连接申请的管理级别（management_scope，未经探测确认；none 为空）：只有级别探测使用它。
	RequestedManagementScope string
}

// ConnectionTestRequest 是内部端点（连接测试与模型发现）的请求体：租户与连接 ID（控制面已校验调用者是该租户的管理员）。
type ConnectionTestRequest struct {
	TenantID   string `json:"tenant_id"`
	ProviderID string `json:"provider_id"`
}

// ConnectionTestResult 是一次连接测试的结果：只有结果分类与耗时，不含上游正文、地址与凭据。ErrorClass 取 domain.GatewayTest*。
type ConnectionTestResult struct {
	OK         bool      `json:"ok"`
	ErrorClass string    `json:"error_class,omitempty"`
	LatencyMS  int64     `json:"latency_ms"`
	CheckedAt  time.Time `json:"checked_at"`
}

// ModelDiscoveryResult 是一次模型发现（ModelDiscoveryPath）的结果：上游模型目录中的公开元数据（ID、显示名、上下文长度），
// 最多 modelgateway.MaxUpstreamModels 条，不回显上游原始响应、地址与凭据。失败时 Models 为空、ErrorClass 取与连接测试相同的
// domain.GatewayTest*。
type ModelDiscoveryResult struct {
	Models []modelgateway.UpstreamModel `json:"models"`
	// Truncated 表示上游的模型多于 MaxUpstreamModels，只返回了前面的部分。
	Truncated      bool      `json:"truncated,omitempty"`
	ErrorClass     string    `json:"error_class,omitempty"`
	ContactedHosts []string  `json:"contacted_hosts,omitempty"`
	CheckedAt      time.Time `json:"checked_at"`
}

// ProtocolDetectRequest 是控制面向 Gateway 发起瞬态或已保存供应商协议探测的内部请求体（D-124）。
type ProtocolDetectRequest struct {
	TenantID                string   `json:"tenant_id"`
	ProviderID              string   `json:"provider_id,omitempty"`
	BaseURL                 string   `json:"base_url,omitempty"`
	BaseURLCleared          bool     `json:"base_url_cleared,omitempty"`
	BaseAPI                 string   `json:"base_api,omitempty"`
	ChatBaseURL             string   `json:"chat_base_url,omitempty"`
	ChatBaseURLCleared      bool     `json:"chat_base_url_cleared,omitempty"`
	ResponsesBaseURL        string   `json:"responses_base_url,omitempty"`
	ResponsesBaseURLCleared bool     `json:"responses_base_url_cleared,omitempty"`
	AnthropicBaseURL        string   `json:"anthropic_base_url,omitempty"`
	AnthropicBaseURLCleared bool     `json:"anthropic_base_url_cleared,omitempty"`
	ModelsURL               string   `json:"models_url,omitempty"`
	ModelsURLCleared        bool     `json:"models_url_cleared,omitempty"`
	APIKey                  string   `json:"api_key,omitempty"`
	AuthHeader              string   `json:"auth_header,omitempty"`
	Model                   string   `json:"model,omitempty"`
	Models                  []string `json:"models,omitempty"`
	PerModel                bool     `json:"per_model,omitempty"`
	FetchModelsDisabled     bool     `json:"fetch_models_disabled,omitempty"`
}

// ProtocolProbeItem 是单个协议端点的脱敏探测结果（LatencyMS 仅在 OK 为 true 时返回；不含上游错误正文）。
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

// ModelProtocolProbeRow 是逐模型检测中单个模型对各协议的兼容结果。
type ModelProtocolProbeRow struct {
	Model   string              `json:"model"`
	Results []ProtocolProbeItem `json:"results"`
}

// ProtocolDetectResult 是 DetectProtocolsPath 的响应。
type ProtocolDetectResult struct {
	Results        []ProtocolProbeItem     `json:"results"`
	ModelMatrix    []ModelProtocolProbeRow `json:"model_matrix,omitempty"`
	ContactedHosts []string                `json:"contacted_hosts,omitempty"`
	CheckedAt      time.Time               `json:"checked_at"`
}

// FetchModelsRequest 是控制面向 Gateway 发起瞬态或已保存供应商模型列表拉取的内部请求体（D-124）。
type FetchModelsRequest struct {
	TenantID                string `json:"tenant_id"`
	ProviderID              string `json:"provider_id,omitempty"`
	BaseURL                 string `json:"base_url,omitempty"`
	BaseURLCleared          bool   `json:"base_url_cleared,omitempty"`
	BaseAPI                 string `json:"base_api,omitempty"`
	ChatBaseURL             string `json:"chat_base_url,omitempty"`
	ChatBaseURLCleared      bool   `json:"chat_base_url_cleared,omitempty"`
	ResponsesBaseURL        string `json:"responses_base_url,omitempty"`
	ResponsesBaseURLCleared bool   `json:"responses_base_url_cleared,omitempty"`
	AnthropicBaseURL        string `json:"anthropic_base_url,omitempty"`
	AnthropicBaseURLCleared bool   `json:"anthropic_base_url_cleared,omitempty"`
	ModelsURL               string `json:"models_url,omitempty"`
	ModelsURLCleared        bool   `json:"models_url_cleared,omitempty"`
	APIKey                  string `json:"api_key,omitempty"`
	AuthHeader              string `json:"auth_header,omitempty"`
}

// connectionNotFoundBody 是内部端点在连接不存在时的 404 正文，用来与"Gateway 没有开启模型网关"（普通 404）区分。
const connectionNotFoundBody = `{"error":"connection_not_found"}`

// isControlPlane 判断已通过链校验的证书是否是控制面的平台组件证书。
func isControlPlane(leaf *x509.Certificate) bool {
	name, err := pki.PlatformNameFromCertificate(leaf)
	return err == nil && name == ControlPlaneComponent
}

// serveConnectionTest 处理 ConnectionTestPath：在请求的租户作用域内读取连接（不存在为 404），解密凭据（与 `/m/` 相同的查询与
// Secret Box 用途校验），以超时调用插件的 ValidateConnection 与 Health，返回分类结果。
func (p *CredentialProxy) serveConnectionTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveInternal(w, r, leaf, func(ctx context.Context, g *ModelGateway, mreq ManagementRequest, probe ModelConnectionProbe) any {
		req := mreq.ConnectionTestRequest
		res := g.testConnection(ctx, p, req, probe)
		p.Logger.InfoContext(ctx, "model gateway connection test", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
			"plugin_key", probe.PluginKey, "ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
		return res
	})
}

// serveModelDiscovery 处理 ModelDiscoveryPath：与连接测试相同的连接与凭据解析，以超时调用插件的 ListModels（插件声明了 models
// 能力时），只返回模型的公开元数据。日志只有数量与分类。
func (p *CredentialProxy) serveModelDiscovery(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	p.serveInternal(w, r, leaf, func(ctx context.Context, g *ModelGateway, mreq ManagementRequest, probe ModelConnectionProbe) any {
		req := mreq.ConnectionTestRequest
		res := g.discoverModels(ctx, p, req, probe)
		p.Logger.InfoContext(ctx, "model gateway model discovery", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
			"plugin_key", probe.PluginKey, "models", len(res.Models), "truncated", res.Truncated, "error_class", res.ErrorClass)
		return res
	})
}

// serveInternal 是控制面内部端点的公共部分：模型网关关闭时 404（与未知路径相同）；只接受控制面证书（否则 403）与 POST；
// 请求体是租户与连接 ID（管理端点另有操作与参数，valid 校验它们）；在该租户的作用域内读取连接，不存在（含其他租户的连接）时为
// connectionNotFoundBody 的 404；然后以 run 的结果作为 JSON 响应。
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

// discoverModels 读取一个连接的上游模型目录：停用、插件未注册、没有地址或凭据时不发请求；插件没有声明 models 能力时为
// unsupported；否则在超时内调用 ListModels，截断到 MaxUpstreamModels 条。
func (g *ModelGateway) discoverModels(ctx context.Context, p *CredentialProxy, req ConnectionTestRequest, probe ModelConnectionProbe) ModelDiscoveryResult {
	done := func(class string) ModelDiscoveryResult {
		return ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{}, ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active:
		return done(domain.GatewayTestDisabled)
	case !probe.External && probe.FetchModelsDisabled:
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
	if !probe.External && probe.AuthHeader != "" {
		cred.Header = probe.AuthHeader
	}
	var modelsURL *url.URL
	if probe.ModelsURL != "" {
		modelsURL, _ = url.Parse(probe.ModelsURL)
	}
	if !probe.External && probe.PluginKey == native.PluginKey {
		lister = native.New(native.Options{Client: g.savedNativeProbeClient(), Clock: p.Clock})
	}
	models, err := lister.ListModels(ctx, modelgateway.Upstream{
		BaseURL: probe.BaseURL, PathStyle: probe.PathStyle, ModelsURL: modelsURL, Protocol: probe.Protocol, Credential: cred,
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

// testConnection 测试一个连接：停用、插件未注册、没有地址或凭据时不发请求；否则在超时内先 ValidateConnection（凭据与地址
// 可用），通过后再 Health（2xx 才算健康）。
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
	case !probe.External && probe.FetchModelsDisabled:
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
	if !probe.External && probe.AuthHeader != "" {
		cred.Header = probe.AuthHeader
	}
	var modelsURL *url.URL
	if probe.ModelsURL != "" {
		modelsURL, _ = url.Parse(probe.ModelsURL)
	}
	up := modelgateway.Upstream{
		BaseURL: probe.BaseURL, PathStyle: probe.PathStyle, ModelsURL: modelsURL, Protocol: probe.Protocol, Credential: cred,
	}
	probePlugin := plugin
	if !probe.External && probe.PluginKey == native.PluginKey {
		probePlugin = native.New(native.Options{Client: g.savedNativeProbeClient(), Clock: p.Clock})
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

// testErrorClass maps a plugin error to the test's class: the probe's own deadline is a timeout, the
// plugin's classes keep their names.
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

// isProbeLoopback 复用 egress/policy 的统一回环判定（涵盖 IPv4-mapped、知名与本地 NAT64、6to4 与 v4-compatible）。
func isProbeLoopback(a netip.Addr) bool {
	return policy.IsLoopbackAddr(a)
}

// newProbeHTTPClient 返回禁用环境代理、在拨号阶段同时阻止红线地址与所有回环地址且不跟随重定向的直连客户端。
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

// savedNativeProbeClient 返回已保存自有供应商连接测试与模型发现专用的直连客户端：禁用环境代理、阻止云元数据/链路本地
// 并阻断非字面量主机名经 DNS 解析到回环地址（同时允许集成测试或运维显式配置的字面量回环地址）。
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

// contactRecordingTransport 仅在传输层实际获得网络连接（GotConn）或收到响应时记录主机名；
// DNS 失败或拨号守卫拦截的连接永远不会记入 ContactedHosts。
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

func savedURLSetFromProbe(saved *ModelConnectionProbe) domain.SavedProviderURLSet {
	if saved == nil {
		return domain.SavedProviderURLSet{}
	}
	legacy := ""
	if saved.BaseURL != nil && saved.ChatBaseURL == "" && saved.ResponsesBaseURL == "" && saved.AnthropicBaseURL == "" {
		legacy = saved.BaseURL.String()
	}
	return domain.SavedProviderURLSet{
		UpstreamProvider: saved.UpstreamProvider,
		UpstreamBaseURL:  legacy,
		ChatBaseURL:      saved.ChatBaseURL,
		ResponsesBaseURL: saved.ResponsesBaseURL,
		AnthropicBaseURL: saved.AnthropicBaseURL,
		ModelsURL:        saved.ModelsURL,
	}
}

func (g *ModelGateway) probeTimeout() time.Duration {
	if g.TestTimeout > DefaultProtocolDetectTimeout {
		return g.TestTimeout
	}
	return DefaultProtocolDetectTimeout
}

// serveDetectProtocols handles DetectProtocolsPath: probes Chat / Responses / Anthropic endpoints
// (and optional per-model compatibility matrix) using either saved provider credentials or a
// transient unsaved API key in memory (D-124). Never logs keys or raw upstream bodies.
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
	// Clear transient secret copy on return.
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

// serveFetchModels handles FetchModelsPath: fetches upstream models for a saved or unsaved native
// provider config using the loopback-guarded probe HTTP client (D-124).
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

// effectiveProbePathStyleForURL returns GatewayPathStyleLegacy only when saved is a legacy
// upstream_base_url-only provider AND the specific target URL selected for this probe matches
// saved.BaseURL (ignoring unrelated overrides in unselected fields).
func effectiveProbePathStyleForURL(saved *ModelConnectionProbe, target *url.URL) string {
	if saved == nil || saved.PathStyle != domain.GatewayPathStyleLegacy || saved.BaseURL == nil || target == nil ||
		strings.TrimSpace(saved.ChatBaseURL) != "" || strings.TrimSpace(saved.ResponsesBaseURL) != "" || strings.TrimSpace(saved.AnthropicBaseURL) != "" {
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
	base, chat, responses, anthropic, models bool
}

func mergeSavedURLs(baseURL, chatURL, responsesURL, anthropicURL, modelsURL string, cleared probeClearedURLs, authHeader string, saved *ModelConnectionProbe) (string, string, string, string, string, string) {
	baseURL = strings.TrimSpace(baseURL)
	chatURL = strings.TrimSpace(chatURL)
	responsesURL = strings.TrimSpace(responsesURL)
	anthropicURL = strings.TrimSpace(anthropicURL)
	modelsURL = strings.TrimSpace(modelsURL)
	if saved == nil {
		return baseURL, chatURL, responsesURL, anthropicURL, modelsURL, authHeader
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
	// 任一协议槽位或 base_url 被显式清空时，禁止再把已保存的 saved.BaseURL 回填为通用推导基址，
	// 防止 DeriveProbeBaseURLs 将已清空的协议重新推导回旧地址（D-125）。
	anyProtoCleared := cleared.chat || cleared.responses || cleared.anthropic
	if baseURL == "" && !cleared.base && !anyProtoCleared && saved.BaseURL != nil {
		baseURL = saved.BaseURL.String()
	}
	if modelsURL == "" && !cleared.models {
		modelsURL = saved.ModelsURL
	}
	if authHeader == "" {
		authHeader = saved.AuthHeader
	}
	return baseURL, chatURL, responsesURL, anthropicURL, modelsURL, authHeader
}

// deriveProbeURLs 推导各协议的探测地址，并剔除调用方显式清空的协议槽位，避免从其他存活协议或 base_url 复活已删除端点。
func deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL string, cleared probeClearedURLs) map[wire.Protocol]string {
	derived := native.DeriveProbeBaseURLs(baseURL, chatURL, responsesURL, anthropicURL)
	if cleared.chat && chatURL == "" {
		delete(derived, wire.Chat)
	}
	if cleared.responses && responsesURL == "" {
		delete(derived, wire.Responses)
	}
	if cleared.anthropic && anthropicURL == "" {
		delete(derived, wire.Anthropic)
	}
	return derived
}

func (g *ModelGateway) validateProbeURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	// 始终执行 domain.NormalizeGatewayURL（拒绝云元数据、链路本地、回环等），仅单元测试显式设置 AllowLoopbackProbe 时放行 httptest 地址。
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

func (g *ModelGateway) fetchTransientModels(ctx context.Context, p *CredentialProxy, req FetchModelsRequest, transientKey []byte, saved *ModelConnectionProbe) ModelDiscoveryResult {
	done := func(class string) ModelDiscoveryResult {
		return ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{}, ErrorClass: class, CheckedAt: p.now().UTC()}
	}
	ctx, cancel := context.WithTimeout(ctx, g.testTimeout())
	defer cancel()

	// 在加载或解密任何已保存凭据之前，先校验停用状态、fetch_models 策略与目标地址绑定，杜绝凭据外发到第三方主机。
	if saved != nil && len(transientKey) == 0 {
		if !saved.Active || saved.FetchModelsDisabled {
			return done(domain.GatewayTestDisabled)
		}
		if _, err := domain.ValidateSavedProbeOverrides(
			savedURLSetFromProbe(saved),
			req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
		); err != nil {
			return done(domain.GatewayTestBadRequest)
		}
	}

	cleared := probeClearedURLs{
		base:      req.BaseURLCleared,
		chat:      req.ChatBaseURLCleared,
		responses: req.ResponsesBaseURLCleared,
		anthropic: req.AnthropicBaseURLCleared,
		models:    req.ModelsURLCleared,
	}
	baseURL, chatURL, responsesURL, anthropicURL, modelsURL, authHeader := mergeSavedURLs(
		req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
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
	derived := deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL, cleared)
	preferred := wire.Protocol(req.BaseAPI)
	if preferred == "" && saved != nil && saved.BaseAPI != "" {
		preferred = wire.Protocol(saved.BaseAPI)
	}
	var protoOrder []wire.Protocol
	switch preferred {
	case wire.Anthropic:
		protoOrder = []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses}
	case wire.Responses:
		protoOrder = []wire.Protocol{wire.Responses, wire.Chat, wire.Anthropic}
	default:
		protoOrder = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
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
		return done(domain.GatewayTestNoAddress)
	}
	if saved != nil && len(transientKey) == 0 {
		if primary, ok := savedURLSetFromProbe(saved).PrimaryConfiguredURL(); ok && !domain.SameOriginAndPrefix(chosenURL.String(), primary) {
			return done(domain.GatewayTestBadRequest)
		}
	}

	cred, credErr := g.resolveProbeCredential(ctx, req.TenantID, req.ProviderID, authHeader, transientKey, saved)
	if credErr != "" {
		return done(credErr)
	}

	pathStyle := effectiveProbePathStyleForURL(saved, chosenURL)
	recorder := newContactRecorder()
	probePlugin := native.New(native.Options{Client: wrapClientWithContactRecorder(g.probeHTTPClient(), recorder), Clock: p.Clock})
	models, err := probePlugin.ListModels(ctx, modelgateway.Upstream{
		BaseURL:    chosenURL,
		PathStyle:  pathStyle,
		ModelsURL:  parsedModelsURL,
		Protocol:   chosenProto,
		Credential: cred,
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

	// 复用已保存凭据时，加载凭据前严格校验供应商启用状态与覆盖地址绑定。
	var savedPrimary string
	var hasSavedPrimary bool
	if saved != nil && len(transientKey) == 0 {
		if !saved.Active {
			return failAll(domain.GatewayTestDisabled)
		}
		savedSet := savedURLSetFromProbe(saved)
		if _, err := domain.ValidateSavedProbeOverrides(
			savedSet,
			req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
		); err != nil {
			return failAll(domain.GatewayTestBadRequest)
		}
		savedPrimary, hasSavedPrimary = savedSet.PrimaryConfiguredURL()
	}

	cleared := probeClearedURLs{
		base:      req.BaseURLCleared,
		chat:      req.ChatBaseURLCleared,
		responses: req.ResponsesBaseURLCleared,
		anthropic: req.AnthropicBaseURLCleared,
		models:    req.ModelsURLCleared,
	}
	baseURL, chatURL, responsesURL, anthropicURL, modelsURL, authHeader := mergeSavedURLs(
		req.BaseURL, req.ChatBaseURL, req.ResponsesBaseURL, req.AnthropicBaseURL, req.ModelsURL,
		cleared, req.AuthHeader, saved,
	)
	derived := deriveProbeURLs(baseURL, chatURL, responsesURL, anthropicURL, cleared)
	if len(derived) == 0 {
		return failAll(domain.GatewayTestNoAddress)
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

	recorder := newContactRecorder()
	probePlugin := native.New(native.Options{Client: wrapClientWithContactRecorder(g.probeHTTPClient(), recorder), Clock: p.Clock})

	// Pick probe model: explicit model > first selected model > discovered cheapest/chat model (unless fetch_models=false) > protocol fallback.
	probeModel := strings.TrimSpace(req.Model)
	if probeModel == "" && len(req.Models) > 0 {
		probeModel = strings.TrimSpace(req.Models[0])
	}
	var parsedModelsURL *url.URL
	if modelsURL != "" {
		if u, ok := g.validateProbeURL(modelsURL); ok {
			parsedModelsURL = u
		}
	}
	allowAutoList := !req.FetchModelsDisabled && (saved == nil || !saved.FetchModelsDisabled)
	if probeModel == "" && allowAutoList {
		preferred := wire.Protocol(req.BaseAPI)
		if preferred == "" && saved != nil && saved.BaseAPI != "" {
			preferred = wire.Protocol(saved.BaseAPI)
		}
		var listOrder []wire.Protocol
		switch preferred {
		case wire.Anthropic:
			listOrder = []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses}
		case wire.Responses:
			listOrder = []wire.Protocol{wire.Responses, wire.Chat, wire.Anthropic}
		default:
			listOrder = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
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
				if saved == nil || len(transientKey) > 0 || !hasSavedPrimary || domain.SameOriginAndPrefix(u.String(), savedPrimary) {
					listCtx, listCancel := context.WithTimeout(ctx, 5*time.Second)
					if models, err := probePlugin.ListModels(listCtx, modelgateway.Upstream{
						BaseURL: u, PathStyle: effectiveProbePathStyleForURL(saved, u), ModelsURL: parsedModelsURL, Protocol: listProto, Credential: cred,
					}); err == nil && len(models) > 0 {
						probeModel = pickProbeModel(models)
					}
					listCancel()
				}
			}
		}
	}

	probeOne := func(pctx context.Context, proto wire.Protocol, rawBase, model string) ProtocolProbeItem {
		if model == "" {
			if proto == wire.Anthropic {
				model = "claude-3-5-haiku-latest"
			} else {
				model = "gpt-4o-mini"
			}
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
		if saved != nil && len(transientKey) == 0 && hasSavedPrimary && !domain.SameOriginAndPrefix(u.String(), savedPrimary) {
			return ProtocolProbeItem{
				Protocol:   string(proto),
				BaseURL:    rawBase,
				OK:         false,
				ErrorClass: domain.GatewayTestBadRequest,
				Model:      model,
			}
		}
		r := probePlugin.ProbeProtocol(pctx, modelgateway.Upstream{
			BaseURL:    u,
			PathStyle:  effectiveProbePathStyleForURL(saved, u),
			Protocol:   proto,
			Credential: cred,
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

	// Probe the 3 wire protocols in parallel.
	results := make([]ProtocolProbeItem, len(order))
	var eg errgroup.Group
	eg.SetLimit(3)
	for i, proto := range order {
		eg.Go(func() error {
			results[i] = probeOne(ctx, proto, derived[proto], probeModel)
			return nil
		})
	}
	_ = eg.Wait()
	out.Results = results

	// Optional per-model compatibility matrix (capped at MaxProbeModels = 12).
	if req.PerModel && len(req.Models) > 0 {
		models := req.Models
		if len(models) > MaxProbeModels {
			models = models[:MaxProbeModels]
		}
		// Use suggested working base URLs where available.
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
	}

	out.ContactedHosts = recorder.list()
	out.CheckedAt = p.now().UTC()
	return out
}

// pickProbeModel chooses a fast/lightweight chat-capable model from a discovered model list,
// avoiding embedding/audio/image/rerank/moderation endpoints (matching Magpie's heuristic).
func pickProbeModel(models []modelgateway.UpstreamModel) string {
	skip := []string{"embed", "whisper", "tts", "dall-e", "moderation", "rerank", "audio", "speech", "image", "video", "transcribe"}
	prefer := []string{"mini", "flash", "haiku", "nano", "lite", "fast", "small"}
	var firstUsable string
	for _, m := range models {
		id := strings.ToLower(m.ID)
		isSkip := false
		for _, s := range skip {
			if strings.Contains(id, s) {
				isSkip = true
				break
			}
		}
		if isSkip {
			continue
		}
		if firstUsable == "" {
			firstUsable = m.ID
		}
		for _, p := range prefer {
			if strings.Contains(id, p) {
				return m.ID
			}
		}
	}
	if firstUsable != "" {
		return firstUsable
	}
	return models[0].ID
}
