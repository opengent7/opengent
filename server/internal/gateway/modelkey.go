package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// 统一 401，不区分失败原因，防枚举 Key 或租户。
var ErrVirtualKeyDenied = errors.New("virtual key denied")

type VirtualKeyAuthenticator interface {
	AuthenticateVirtualKey(ctx context.Context, token string) (ModelCaller, error)
	TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error
}

type ModelKeyEntry struct {
	// 须与代换监听共用同一 ModelGateway 以共享租户路由状态。
	Proxy          *CredentialProxy
	Keys           VirtualKeyAuthenticator
	TouchEvery     time.Duration
	IPLimiter      RateLimiter
	Failures       FailureLimiter
	TrustedProxies []*net.IPNet

	mu      sync.Mutex
	touched map[string]time.Time
}

var modelKeyStripHeaders = []string{
	"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "Proxy-Authorization", "Cookie",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

func (e *ModelKeyEntry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	rest, ok := strings.CutPrefix(r.URL.Path, "/m/")
	p := e.Proxy
	if !ok || p == nil || p.ModelGateway == nil || e.Keys == nil {
		http.NotFound(w, r)
		return
	}
	seg, path, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !wire.AllowedEndpoint(proto, r.Method, path) {
		p.ModelGateway.Metrics.endpointBlocked(p.Logger, proto, r.Method, path, entryVirtualKey, "")
		writeEndpointNotFound(w, proto)
		return
	}
	start := time.Now()
	ip := clientIP(r, e.TrustedProxies)
	if e.IPLimiter != nil {
		if ok, retry := e.IPLimiter.Allow("ip:" + ip); !ok {
			writeKeyRateLimited(w, proto, retry)
			return
		}
	}
	if e.Failures != nil {
		if blocked, retry := e.Failures.Blocked(ip); blocked {
			writeKeyRateLimited(w, proto, retry)
			return
		}
	}
	token := virtualKeyFrom(r)
	// 剥离全部平台身份头、Cookie、?key= 与客户端凭据，仅凭虚拟 Key 鉴权且不转发给上游。
	stripModelKeyHeaders(r.Header)
	stripModelKeyQuery(r)
	caller, err := e.Keys.AuthenticateVirtualKey(r.Context(), token)
	if err != nil {
		if !errors.Is(err, ErrVirtualKeyDenied) {
			p.Logger.ErrorContext(r.Context(), "authenticate model virtual key", "error", err)
			wire.WriteError(w, proto, http.StatusServiceUnavailable, errs.CodeUnavailable, "model gateway unavailable")
			return
		}
		if e.Failures != nil {
			e.Failures.Allow(ip)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="opengent-model-gateway"`)
		wire.WriteError(w, proto, http.StatusUnauthorized, errs.CodeUnauthenticated, "invalid model API key")
		return
	}
	if !p.allow(w, "mvk:"+caller.VirtualKeyID, proto) {
		return
	}
	e.touch(r.Context(), caller.TenantID, caller.VirtualKeyID)
	p.dispatchModel(w, r, proto, path, caller, nil, start)
}

type FailureLimiter interface {
	Allow(key string) (bool, time.Duration)
	Blocked(key string) (bool, time.Duration)
}

func writeKeyRateLimited(w http.ResponseWriter, proto wire.Protocol, retry time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	wire.WriteError(w, proto, http.StatusTooManyRequests, errs.CodeRateLimited, "too many model requests from this client")
}

// 对端为可信代理时从右向左取首个不可信 XFF 地址，防止客户端伪造左侧 XFF；并统一规范化 IP 字符串。
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.TrimSpace(host)
	peerIP := net.ParseIP(host)
	if peerIP != nil {
		host = peerIP.String()
	}
	isTrusted := func(ip net.IP) bool {
		if ip == nil {
			return false
		}
		for _, n := range trusted {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
	if len(trusted) == 0 || !isTrusted(peerIP) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hops = append(hops, h)
			}
		}
	}
	var firstIP net.IP
	for i := len(hops) - 1; i >= 0; i-- {
		ip := net.ParseIP(hops[i])
		if ip == nil {
			return host
		}
		firstIP = ip
		if !isTrusted(ip) {
			return ip.String()
		}
	}
	if firstIP != nil {
		return firstIP.String()
	}
	return host
}

func virtualKeyFrom(r *http.Request) string {
	h := r.Header
	if scheme, token, ok := strings.Cut(h.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	if k := strings.TrimSpace(h.Get("X-Api-Key")); k != "" {
		return k
	}
	if k := strings.TrimSpace(h.Get("X-Goog-Api-Key")); k != "" {
		return k
	}
	if r.URL != nil && r.URL.RawQuery != "" {
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	return ""
}

func stripModelKeyQuery(r *http.Request) {
	if r.URL == nil || r.URL.RawQuery == "" {
		return
	}
	parts := strings.FieldsFunc(r.URL.RawQuery, func(c rune) bool { return c == '&' || c == ';' })
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		rawKey, _, _ := strings.Cut(part, "=")
		lowerRaw := strings.ToLower(strings.TrimSpace(rawKey))
		if lowerRaw == "key" || lowerRaw == "api_key" {
			continue
		}
		if unescaped, err := url.QueryUnescape(rawKey); err == nil {
			lowerUnescaped := strings.ToLower(strings.TrimSpace(unescaped))
			if lowerUnescaped == "key" || lowerUnescaped == "api_key" {
				continue
			}
		}
		kept = append(kept, part)
	}
	r.URL.RawQuery = strings.Join(kept, "&")
}

func stripModelKeyHeaders(h http.Header) {
	for _, k := range modelKeyStripHeaders {
		h.Del(k)
	}
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-opengent-") {
			delete(h, k)
		}
	}
}

func (e *ModelKeyEntry) touch(ctx context.Context, tenantID, keyID string) {
	every := e.TouchEvery
	if every <= 0 {
		every = time.Minute
	}
	now := e.Proxy.now()
	e.mu.Lock()
	if e.touched == nil || len(e.touched) > 100_000 {
		e.touched = map[string]time.Time{}
	}
	if last, ok := e.touched[keyID]; ok && now.Sub(last) < every {
		e.mu.Unlock()
		return
	}
	e.touched[keyID] = now
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	go func() {
		defer cancel()
		if err := e.Keys.TouchVirtualKey(ctx, tenantID, keyID, now.UTC()); err != nil {
			e.Proxy.Logger.DebugContext(ctx, "touch model virtual key", "tenant_id", tenantID, "virtual_key_id", keyID, "error", err)
		}
	}()
}
