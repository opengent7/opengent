package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// ErrVirtualKeyDenied 表示虚拟 Key 认证失败：格式错误、未知 Key、secret 错误、过期、吊销、策略关闭、成员 / 项目 / 绑定实例
// 不可用。入口对这些情形一律返回同一个 401，不区分原因（plan §5.3：不泄露 Key 或租户是否存在）。
var ErrVirtualKeyDenied = errors.New("virtual key denied")

// VirtualKeyAuthenticator 认证虚拟 Key（service 层实现，plan §5.3 的两段鉴权）。
type VirtualKeyAuthenticator interface {
	// AuthenticateVirtualKey 校验令牌并返回调用方：第一段只在平台作用域内按 Key ID 定位租户，第二段在该租户作用域内重读
	// Key 并恒定时间比较哈希、检查全部状态。认证失败时返回 ErrVirtualKeyDenied（其他错误是基础设施故障）。
	AuthenticateVirtualKey(ctx context.Context, token string) (ModelCaller, error)
	// TouchVirtualKey 在租户作用域内更新 Key 的最近使用时间（入口异步、节流调用）。
	TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error
}

// ModelKeyEntry 是实例外调用方的模型网关推理入口（P1，plan §4.3、§5.3）：只在 Gateway HTTP 监听上、Host 为
// model_gateway.public_url 的主机时提供，与平台 API、实例代理与代换监听分开。只有 `/m/{protocol}/…`，以虚拟 Key
// （`Authorization: Bearer ogvk.…` 或 `x-api-key`）鉴权；之后的路由、凭据解密、尝试与账本与实例的 `/m/` 相同
// （CredentialProxy.dispatchModel），只在 Key 所属租户的作用域内进行，账本的 caller_kind 为 virtual_key。
type ModelKeyEntry struct {
	// Proxy 提供模型网关（ModelGateway，与代换监听共用同一个实例以共享按租户的路由状态）、账本（Usage）、日志与时钟；
	// Proxy.Limiter 按 Key 限流。
	Proxy *CredentialProxy
	Keys  VirtualKeyAuthenticator
	// TouchEvery 是 last_used_at 的最小更新间隔（默认 1 分钟）。
	TouchEvery time.Duration
	// IPLimiter 在鉴权之前按客户端 IP 限流（model_gateway.public_ip_rate_limit）；为 nil 时不限。
	IPLimiter RateLimiter
	// Failures 按客户端 IP 计数鉴权失败（model_gateway.public_auth_failure_limit）：用完后该 IP 的请求在窗口结束前
	// 不再查库，一律 429。为 nil 时不限。
	Failures FailureLimiter
	// TrustedProxies 是推理入口前的可信反向代理：只有来自它们的请求才采信 X-Forwarded-For。
	TrustedProxies []*net.IPNet

	mu      sync.Mutex
	touched map[string]time.Time
}

// modelKeyStripHeaders 是入口在鉴权后从请求中移除的头：调用方凭据与客户端地址，OpenGent 的身份头另按前缀移除。
var modelKeyStripHeaders = []string{
	"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization", "Cookie",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

// ServeHTTP 对公开推理请求限流、认证虚拟 Key，并移除调用方凭据后派发。
func (e *ModelKeyEntry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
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
	// 鉴权之前的防护：未认证的请求也会让鉴权查库（平台作用域定位、租户作用域校验），按客户端 IP 限流，鉴权失败过多的 IP
	// 在窗口内直接 429。两者对任何 Key 都相同，不透露 Key 或租户是否存在。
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
	token := virtualKeyFrom(r.Header)
	// 鉴权依据只有令牌：OpenGent 的身份头（X-OpenGent-Tenant、X-OpenGent-Authorization 等）、Cookie 与客户端凭据一律剥离，
	// 不参与鉴权，也不会转发给上游。
	stripModelKeyHeaders(r.Header)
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

// FailureLimiter 按键计数失败（Allow 记一次失败），Blocked 只检查是否已用完额度（*ratelimit.Memory 满足）。
type FailureLimiter interface {
	Allow(key string) (bool, time.Duration)
	Blocked(key string) (bool, time.Duration)
}

func writeKeyRateLimited(w http.ResponseWriter, proto wire.Protocol, retry time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	wire.WriteError(w, proto, http.StatusTooManyRequests, errs.CodeRateLimited, "too many model requests from this client")
}

// clientIP 是请求的客户端 IP：连接的对端地址；对端是可信代理时取 X-Forwarded-For 中从右往左第一个不可信的地址（都可信时
// 取最左侧的地址）。客户端自己伪造的 X-Forwarded-For 只能出现在可信代理追加的地址左侧，不会被采信。
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	isTrusted := func(s string) bool {
		ip := net.ParseIP(strings.TrimSpace(s))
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
	if len(trusted) == 0 || !isTrusted(host) {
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
	for i := len(hops) - 1; i >= 0; i-- {
		if net.ParseIP(hops[i]) == nil {
			return host
		}
		if !isTrusted(hops[i]) {
			return hops[i]
		}
	}
	if len(hops) > 0 {
		return hops[0]
	}
	return host
}

// virtualKeyFrom 取请求的虚拟 Key：`Authorization: Bearer …`（OpenAI 风格客户端）优先，其次 `x-api-key`（Anthropic 风格）。
func virtualKeyFrom(h http.Header) string {
	if scheme, token, ok := strings.Cut(h.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	return strings.TrimSpace(h.Get("X-Api-Key"))
}

func stripModelKeyHeaders(h http.Header) {
	for _, k := range modelKeyStripHeaders {
		h.Del(k)
	}
	for k := range h {
		if strings.HasPrefix(k, "X-Opengent-") {
			delete(h, k)
		}
	}
}

// touch 异步更新 Key 的最近使用时间：每个 Key 在 TouchEvery 内最多一次，写入脱离请求取消、有超时，失败只记 Debug。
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
