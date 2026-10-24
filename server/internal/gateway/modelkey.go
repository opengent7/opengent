package gateway

import (
	"context"
	"errors"
	"net/http"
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

	mu      sync.Mutex
	touched map[string]time.Time
}

// modelKeyStripHeaders 是入口在鉴权后从请求中移除的头：调用方凭据与客户端地址，OpenGent 的身份头另按前缀移除。
var modelKeyStripHeaders = []string{
	"Authorization", "X-Api-Key", "Api-Key", "Proxy-Authorization", "Cookie",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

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
	start := time.Now()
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
