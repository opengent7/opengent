package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
)

// ModelProviderTestPath 是控制面测试模型供应商（`POST /model-providers/{id}:test`，需求文档 §10.2.9"状态（连通性测试）"）时调用的
// Gateway 内部端点。与模型网关连接测试同一个监听、同样只接受控制面的平台组件证书：控制面没有到供应商的出站路径，也不持有
// 真实 Key；Key 只在 Gateway 内存中解密，用于一次只读的模型列表请求，响应正文不读取、不回显。
const ModelProviderTestPath = "/internal/model-providers/test"

// ErrModelProviderNotFound 表示租户内没有这个模型供应商（含其他租户的供应商）。
var ErrModelProviderNotFound = errors.New("model provider not found")

// ModelProviderProbeResolver 为供应商测试读取供应商的地址与真实 Key（service 层实现），在 tenantID 的作用域内查询；不存在时返回
// ErrModelProviderNotFound。返回的 Upstream 只有 BaseURL、Bearer 与 Key 有意义；providerType 为 domain.ModelProvider*。
type ModelProviderProbeResolver interface {
	ModelProviderProbe(ctx context.Context, tenantID, providerID string) (up Upstream, providerType string, err error)
}

// providerProbeAddressAllowed 拒绝链路本地（含云元数据 169.254.169.254）、未指定、组播地址与元数据主机名（AGENTS.md §3.6）。
// 回环与私有地址与代换路径 `/p/` 一样允许（私有化部署的内网供应商）。
func providerProbeAddressAllowed(u *url.URL) bool {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "metadata" || host == "metadata.google.internal" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil &&
		(ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
			ip.Equal(net.ParseIP("fd00:ec2::254"))) {
		return false
	}
	return true
}

// serveModelProviderTest 处理 ModelProviderTestPath：只接受控制面证书与 POST，请求体为租户与供应商 ID；供应商不存在时为
// connectionNotFoundBody 的 404；否则返回 ConnectionTestResult（分类同模型网关连接测试）。
func (p *CredentialProxy) serveModelProviderTest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	if p.Providers == nil {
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
	up, typ, err := p.Providers.ModelProviderProbe(r.Context(), req.TenantID, req.ProviderID)
	var res ConnectionTestResult
	switch {
	case errors.Is(err, ErrModelProviderNotFound):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(connectionNotFoundBody))
		return
	case err != nil:
		p.Logger.ErrorContext(r.Context(), "load model provider for test", "tenant_id", req.TenantID, "provider_id", req.ProviderID, "error", err)
		res = ConnectionTestResult{ErrorClass: domain.GatewayTestInternal, CheckedAt: p.now().UTC()}
	default:
		res = p.probeModelProvider(r.Context(), up, typ)
	}
	p.Logger.InfoContext(r.Context(), "model provider test", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
		"ok", res.OK, "error_class", res.ErrorClass, "latency_ms", res.LatencyMS)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// probeModelProvider 以真实 Key 请求供应商的模型列表（Anthropic `GET {base}/v1/models`，OpenAI 兼容 `GET {base}/models`），
// 认证头与代换路径相同（Bearer 或 x-api-key）。2xx 为正常，401 / 403 为 auth，429 为 rate_limited，其他状态为 upstream_http；
// 不跟随重定向，不读取响应正文。
func (p *CredentialProxy) probeModelProvider(ctx context.Context, up Upstream, providerType string) ConnectionTestResult {
	start := p.now()
	done := func(class string) ConnectionTestResult {
		end := p.now()
		return ConnectionTestResult{OK: class == "", ErrorClass: class, LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC()}
	}
	if up.BaseURL == nil || !providerProbeAddressAllowed(up.BaseURL) {
		return done(domain.GatewayTestNoAddress)
	}
	if up.Key == "" {
		return done(domain.GatewayTestNoCredential)
	}
	target := *up.BaseURL
	if providerType == domain.ModelProviderAnthropic {
		target.Path = strings.TrimRight(target.Path, "/") + "/v1/models"
	} else {
		target.Path = strings.TrimRight(target.Path, "/") + "/models"
	}
	target.RawPath = ""
	ctx, cancel := context.WithTimeout(ctx, DefaultConnectionTestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return done(domain.GatewayTestNoAddress)
	}
	if up.Bearer {
		req.Header.Set("Authorization", "Bearer "+up.Key)
	} else {
		req.Header.Set("X-Api-Key", up.Key)
	}
	if providerType == domain.ModelProviderAnthropic {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	client := &http.Client{
		Transport:     p.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return done(domain.GatewayTestTimeout)
		}
		return done(domain.GatewayTestUpstreamUnreachable)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return done("")
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return done(domain.GatewayTestAuth)
	case resp.StatusCode == http.StatusTooManyRequests:
		return done(domain.GatewayTestRateLimited)
	}
	return done(domain.GatewayTestUpstreamHTTP)
}
