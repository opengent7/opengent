package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pki"
)

// ConnectionTestPath 是控制面测试模型网关连接（`POST /model-gateway/providers/{id}:test`）时调用的 Gateway 内部端点。它在
// 模型凭据代换监听上（与 `/m/` 同一个 mTLS 监听、同一组插件与凭据解析），只接受控制面的平台组件证书。控制面没有到外部
// 后端的出站路径，也不持有上游凭据；凭据只在 Gateway 的内存中解密使用。
const ConnectionTestPath = "/internal/model-gateway/test"

// ControlPlaneComponent 是控制面平台组件证书的名称（pki.PlatformURI）。
const ControlPlaneComponent = "control-plane"

// DefaultConnectionTestTimeout 是一次连接测试（ValidateConnection + Health）的上限。
const DefaultConnectionTestTimeout = 10 * time.Second

// ErrModelConnectionNotFound 表示租户内没有这个连接（含其他租户的连接）。
var ErrModelConnectionNotFound = errors.New("model gateway connection not found")

// ModelConnectionResolver 为连接测试读取连接（service 层实现），在 tenantID 的作用域内查询。
type ModelConnectionResolver interface {
	// ModelConnectionProbe 返回连接的插件、推理地址、探测协议与要用的账户（自有供应商为第一个启用且有凭据的账户，外部连接为
	// 空：凭据在连接上）。不含凭据。不存在时返回 ErrModelConnectionNotFound。
	ModelConnectionProbe(ctx context.Context, tenantID, providerID string) (ModelConnectionProbe, error)
}

// ModelConnectionProbe 是测试一个连接所需的配置（不含凭据）。
type ModelConnectionProbe struct {
	PluginKey string
	// External 为 true 时凭据在连接上（推理凭据），否则在账户上。
	External bool
	// Active 为 false 表示连接已停用（不测试）。
	Active bool
	// BaseURL 是推理地址；没有可用地址时为 nil。
	BaseURL *url.URL
	// Protocol 是探测使用的协议；外部连接为空时由 connector 使用后端的第一个协议。
	Protocol wire.Protocol
	// AccountID 是自有供应商用于测试的账户；没有可用账户时为空。
	AccountID string
}

// ConnectionTestRequest 是内部端点的请求体：租户与连接 ID（控制面已校验调用者是该租户的管理员）。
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

// connectionNotFoundBody 是内部端点在连接不存在时的 404 正文，用来与"Gateway 没有开启模型网关"（普通 404）区分。
const connectionNotFoundBody = `{"error":"connection_not_found"}`

// isControlPlane 判断已通过链校验的证书是否是控制面的平台组件证书。
func isControlPlane(leaf *x509.Certificate) bool {
	name, err := pki.PlatformNameFromCertificate(leaf)
	return err == nil && name == ControlPlaneComponent
}

// serveConnectionTest 处理 ConnectionTestPath：只接受控制面证书与 POST；在请求的租户作用域内读取连接（不存在为 404），
// 解密凭据（与 `/m/` 相同的查询与 Secret Box 用途校验），以超时调用插件的 ValidateConnection 与 Health，返回分类结果。
func (p *CredentialProxy) serveConnectionTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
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
	var req ConnectionTestRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.TenantID == "" || req.ProviderID == "" {
		http.Error(w, "tenant_id and provider_id are required", http.StatusBadRequest)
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
		p.Logger.ErrorContext(r.Context(), "load model gateway connection for test", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "error", err)
		http.Error(w, "model gateway unavailable", http.StatusServiceUnavailable)
		return
	}
	res := g.testConnection(r.Context(), p, req, probe)
	p.Logger.InfoContext(r.Context(), "model gateway connection test", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
		"plugin_key", probe.PluginKey, "ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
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
	case !ok:
		return done(domain.GatewayTestPluginUnavailable)
	case probe.BaseURL == nil:
		return done(domain.GatewayTestNoAddress)
	case !probe.External && probe.AccountID == "":
		return done(domain.GatewayTestNoCredential)
	}
	ctx, cancel := context.WithTimeout(ctx, g.testTimeout())
	defer cancel()
	cred, err := g.Routes.ModelCredential(ctx, req.TenantID, req.ProviderID, probe.AccountID)
	switch {
	case errors.Is(err, ErrCredentialDenied):
		return done(domain.GatewayTestNoCredential)
	case err != nil:
		p.Logger.ErrorContext(ctx, "load model gateway credential for test", "tenant_id", req.TenantID,
			"provider_id", req.ProviderID, "account_id", probe.AccountID, "error", err)
		return done(domain.GatewayTestInternal)
	}
	up := modelgateway.Upstream{BaseURL: probe.BaseURL, Protocol: probe.Protocol, Credential: cred}
	if err := plugin.ValidateConnection(ctx, up); err != nil {
		return done(testErrorClass(ctx, err))
	}
	h, err := plugin.Health(ctx, up)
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
