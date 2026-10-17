package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/pki"
)

// ErrCredentialDenied 表示不能为该实例代换该供应商的凭据：证书已被取代、实例不在运行、供应商不存在或不允许实例所在
// 项目使用。代换端点对这些情形一律返回 403，不区分原因。
var ErrCredentialDenied = errors.New("credential substitution denied")

// Upstream 是一次代换的目标：供应商地址与真实认证。Key 是明文，只在本次请求中使用，不得记录。
type Upstream struct {
	TenantID string
	BaseURL  *url.URL
	// Bearer 为 true 时写入 Authorization: Bearer，否则写入 x-api-key（Anthropic 官方地址）。
	Bearer bool
	Key    string
}

// CredentialResolver 按实例证书与路径中的供应商找到代换目标（service 层实现）。
type CredentialResolver interface {
	ResolveCredential(ctx context.Context, instanceID, certSerial, providerID string) (Upstream, error)
}

// InstanceCertRenewer 在续期证书签发前登记新序列号：oldSerial 必须仍是实例的当前证书。
type InstanceCertRenewer interface {
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

// RateLimiter 按键限流（*ratelimit.Memory 满足）。
type RateLimiter interface {
	Allow(key string) (bool, time.Duration)
}

// CredentialProxy 是模型凭据代换端点（需求文档 §6.5；D-057，M2 V2）。只接受实例证书（mTLS，由监听方校验链）：
//
//   - `/p/{provider}/{path...}`：按证书中的实例与路径中的供应商找到真实 Key，剥离实例发来的占位凭据，写入真实认证头，
//     转发到供应商地址。请求与响应正文只流式转发（SSE 立即刷新、WebSocket 升级直通），不记录、不保存、不解析；日志只有
//     实例、供应商、状态码、耗时与字节数。
//   - `POST /v1/certificate`：节点型目标的实例没有隧道，经这里续期实例证书（请求体为 CSR 的 DER）。
//
// 每次请求都重新校验实例与供应商，供应商变更、解绑与实例停止立即生效；真实 Key 不在请求之外缓存。
type CredentialProxy struct {
	Resolver CredentialResolver
	Renewer  InstanceCertRenewer
	CA       *pki.CA
	CertTTL  time.Duration
	// Limiter 按实例限流；为 nil 时不限流。
	Limiter   RateLimiter
	Transport http.RoundTripper
	Logger    *slog.Logger
}

// 代换端点剥离的认证头：实例发来的只是占位凭据。
var placeholderHeaders = []string{"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization"}

// 不转发给供应商的头：平台内部信息与客户端地址。
var internalHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip"}

func (p *CredentialProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		http.Error(w, "instance certificate required", http.StatusUnauthorized)
		return
	}
	leaf := r.TLS.VerifiedChains[0][0]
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
	providerID, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/p/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/p/") || providerID == "" {
		http.NotFound(w, r)
		return
	}
	if p.Limiter != nil {
		if allowed, retry := p.Limiter.Allow(instanceID); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			http.Error(w, "too many model requests from this instance", http.StatusTooManyRequests)
			return
		}
	}
	up, err := p.Resolver.ResolveCredential(r.Context(), instanceID, serial, providerID)
	if errors.Is(err, ErrCredentialDenied) {
		p.Logger.WarnContext(r.Context(), "credential substitution denied", "instance_id", instanceID, "provider_id", providerID)
		http.Error(w, "credential substitution denied", http.StatusForbidden)
		return
	}
	if err != nil {
		p.Logger.ErrorContext(r.Context(), "resolve credential", "instance_id", instanceID, "provider_id", providerID, "error", err)
		http.Error(w, "credential substitution unavailable", http.StatusServiceUnavailable)
		return
	}
	target, ok := joinUnder(up.BaseURL, rest)
	if !ok {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	start := time.Now()
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = target
			pr.Out.URL.RawQuery = r.URL.RawQuery
			pr.Out.Host = target.Host
			for _, h := range append(placeholderHeaders, internalHeaders...) {
				pr.Out.Header.Del(h)
			}
			if up.Bearer {
				pr.Out.Header.Set("Authorization", "Bearer "+up.Key)
			} else {
				pr.Out.Header.Set("X-Api-Key", up.Key)
			}
		},
		// SSE 等流式响应逐块到达实例，不缓冲。
		FlushInterval: -1,
		Transport:     p.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// 错误中可能带目标地址，不含 Key；不把细节返回给实例。
			p.Logger.WarnContext(r.Context(), "model provider unreachable", "instance_id", instanceID, "provider_id", providerID, "error", err)
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: slog.NewLogLogger(p.Logger.Handler(), slog.LevelDebug),
	}
	body := &countingReader{ReadCloser: r.Body}
	r.Body = body
	rp.ServeHTTP(cw, r)
	p.Logger.InfoContext(r.Context(), "model request",
		"instance_id", instanceID, "tenant_id", up.TenantID, "provider_id", providerID, "method", r.Method,
		"status", cw.status, "duration_ms", time.Since(start).Milliseconds(), "bytes_in", body.n, "bytes_out", cw.n)
}

// renew 续期实例证书：先登记新序列号（只有当前证书可以换新、实例未删除），成功后才交出新证书。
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

// joinUnder 把实例请求的路径接在供应商地址之后（例如 https://api.openai.com/v1 + chat/completions），拒绝越出供应商
// 地址路径的写法。
func joinUnder(base *url.URL, rest string) (*url.URL, bool) {
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." || seg == "." {
			return nil, false
		}
	}
	u := *base
	u.Path = strings.TrimSuffix(base.Path, "/") + "/" + rest
	u.RawPath = ""
	u.RawQuery, u.Fragment = "", ""
	return &u, true
}

// countingWriter 记录状态码与响应字节数；Unwrap 让 ReverseProxy 能刷新与升级（http.ResponseController）。
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

type countingReader struct {
	io.ReadCloser
	n int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n += int64(n)
	return n, err
}
