package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

// 控制面内部 mTLS 探测端点：Key 仅内存解密，响应正文限量丢弃且不回显。
const ModelProviderTestPath = "/internal/model-providers/test"

var ErrModelProviderNotFound = errors.New("model provider not found")

type ModelProviderProbeResolver interface {
	ModelProviderProbe(ctx context.Context, tenantID, providerID string) (up Upstream, providerType string, err error)
}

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

func (p *CredentialProxy) probeModelProvider(ctx context.Context, up Upstream, providerType string) ConnectionTestResult {
	start := p.now()
	done := func(class string) ConnectionTestResult {
		end := p.now()
		return ConnectionTestResult{OK: class == "", ErrorClass: class, LatencyMS: max(end.Sub(start).Milliseconds(), 0), CheckedAt: end.UTC()}
	}
	// 阻断红线地址（云元数据/链路本地），回环与内网地址同 /p/ 允许以支持私有化部署。
	if up.BaseURL == nil || egress.CheckURL(up.BaseURL) != nil {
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
