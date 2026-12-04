package gateway

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// 平台层凭据（需求文档 §7.3），转发到实例前一律移除。
const (
	// AuthorizationHeader 携带平台访问令牌，转发到实例前必须删除。
	AuthorizationHeader = "X-OpenGent-Authorization"
	// TicketParam 是一次性访问票据的查询参数，转发到实例前必须删除。
	TicketParam = "og_ticket"
	// SessionCookie 是绑定实例与平台会话的 host-only Cookie。
	SessionCookie = "og_gw"
)

// ForwardPort 是实例内 Runtime Agent 的转发端口（mTLS，转发到回环上的 T3 Runtime）。
const ForwardPort = 7443

// Route 是通过授权的实例访问。
type Route struct {
	InstanceID string
	TenantID   string
	NodeID     string
	UserID     string
	// SessionID 是凭据所属的平台登录会话（写入 og_gw Cookie）。
	SessionID string
	// Grant 表示经受控访问或只读分享进入（不是所有者），只读，不能打开端口预览。
	Grant bool
}

// Credentials 是请求携带的平台层凭据。
type Credentials struct {
	// AccessToken 来自 X-OpenGent-Authorization: Bearer。
	AccessToken string
	// Ticket 是 WebSocket 升级用的一次性票据（og_ticket）。
	Ticket string
	// Session 是 og_gw Cookie 的值。
	Session string
}

// Authorizer 校验平台层凭据与实例归属（需求文档 §7.3）。
type Authorizer interface {
	// AuthorizeToken 校验 X-OpenGent-Authorization 中的平台 Access Token。
	AuthorizeToken(ctx context.Context, token, instanceID string) (Route, error)
	// AuthorizeTicket 兑换一次性票据（og_ticket），只能使用一次。
	AuthorizeTicket(ctx context.Context, ticket, instanceID string) (Route, error)
	// AuthorizeSession 校验 og_gw Cookie 中记录的登录会话仍然有效。
	AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error)
	// ReauthorizeSession 重验已建立连接，不触发实例唤醒等访问副作用。
	ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error)
}

// ActivityRecorder 记录实例最近一次被访问的时间（空闲判定的条件 1，需求文档 §5.3.1）。
type ActivityRecorder interface {
	TouchActivity(ctx context.Context, tenantID, instanceID string) error
}

// activityInterval 是记录访问时间的最短间隔：同一实例的请求在该间隔内只写一次；WebSocket 连接期间按该间隔持续记录。
const activityInterval = 30 * time.Second

// tunnelKey 是到达实例所经隧道的会话键：放置在节点上的实例经节点隧道；没有节点的实例（沙箱平台等 API 型目标）经
// 实例主动隧道，会话键是实例 ID（需求文档 §8.8.3）。
func (r Route) tunnelKey() string {
	if r.NodeID != "" {
		return r.NodeID
	}
	return r.InstanceID
}

// StreamOpener 打开到实例端口的数据流（tunnel.Hub）。
type StreamOpener interface {
	OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error)
}

// InstanceOptions 是实例代理的配置。
type InstanceOptions struct {
	Logger     *slog.Logger
	EnvDomain  string
	Authorizer Authorizer
	// MCP 是 MCP 端点的额外授权（M6 M，D-073）；为 nil 时 MCP 路径一律 404。
	MCP     MCPAuthorizer
	Streams StreamOpener
	// ClientCert 是访问 Runtime Agent 转发端口的平台组件证书。
	ClientCert tls.Certificate
	// AllowedOrigins 是允许跨域访问实例的来源（用户 Web 的平台地址、桌面端自定义协议源，需求文档 §7.3）。
	AllowedOrigins []string
	// PublicScheme 写入 X-Forwarded-Proto，默认 https（Gateway 通常位于 TLS 终止之后）。
	PublicScheme string
	// MaxWebSockets 是每个实例的并发 WebSocket 上限，默认 20（需求文档 §7.6）。
	MaxWebSockets int
	// Translator 本地化错误信息；为 nil 时使用默认文案。
	Translator *i18n.Translator
	// CookieKey 是 og_gw Cookie 的签名密钥（DeriveCookieKey）；为空时不签发也不接受 Cookie。
	CookieKey []byte
	// Now 返回当前时间，默认 time.Now（测试可替换）。
	Now func() time.Time
	// Activity 记录实例的访问时间；为 nil 时不记录。
	Activity ActivityRecorder
	// WebSocketReauthorizeInterval 是已建立 WebSocket 的平台权限重验间隔；0 使用 30 秒。
	WebSocketReauthorizeInterval time.Duration
}

type routeKey struct{}

// NewInstanceProxy 返回实例域名上的处理器：CORS 预检 → 平台层鉴权 → 经隧道原样转发到实例内 T3 Runtime。
func NewInstanceProxy(o InstanceOptions) http.Handler {
	if !strings.HasPrefix(o.EnvDomain, ".") {
		o.EnvDomain = "." + o.EnvDomain
	}
	if o.PublicScheme == "" {
		o.PublicScheme = "https"
	}
	if o.MaxWebSockets <= 0 {
		o.MaxWebSockets = 20
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.WebSocketReauthorizeInterval <= 0 {
		o.WebSocketReauthorizeInterval = activityInterval
	}
	p := &instanceProxy{o: o, ws: map[string]int{}, touched: map[string]time.Time{}, cookies: cookieCodec{key: o.CookieKey}}
	transport := &http.Transport{
		DialTLSContext:        p.dial,
		ForceAttemptHTTP2:     false,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 300 * time.Second, // 需求文档 §7.6：HTTP 默认 300 秒
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: p.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return // 客户端已断开（例如页面跳转取消了请求），不记录也不响应
			}
			o.Logger.WarnContext(r.Context(), "instance proxy", "host", r.Host, "error", err)
			p.corsHeaders(w.Header(), r.Header.Get("Origin"))
			p.writeError(w, r, errs.New(errs.CodeInstanceUnavailable, "the instance did not respond"))
		},
	}
	return p
}

type instanceProxy struct {
	o       InstanceOptions
	proxy   *httputil.ReverseProxy
	cookies cookieCodec
	mu      sync.Mutex
	ws      map[string]int
	// touched 是每个实例最近一次记录访问时间的时刻（节流）。
	touched map[string]time.Time
}

// sessionPath 是 Gateway 在实例域名上的自有端点：用 Access Token 或一次性票据建立 og_gw Cookie，不转发。
const sessionPath = "/_og/session"

// normalizeInstanceHostID 把 RFC 1123 兼容的连字符形式（ins-<ulid>）还原为内部实例 ID（ins_<ulid>），
// 同时兼容历史下划线形式（ins_<ulid>），使严格校验 RFC 1123 主机名的 TLS 客户端（如 OpenSSL 3.x / Python）可经通配符证书访问。
func normalizeInstanceHostID(label string) string {
	if rest, ok := strings.CutPrefix(label, "ins-"); ok {
		return "ins_" + rest
	}
	return label
}

// instanceID 从 Host 中取出实例 ID：{instanceId}.{env_domain}（同时接受 ins_<ulid> 与 ins-<ulid>）。
func (p *instanceProxy) instanceID(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	id := normalizeInstanceHostID(strings.TrimSuffix(strings.ToLower(host), p.o.EnvDomain))
	if !ids.Valid(ids.Instance, id) {
		return ""
	}
	return id
}

// ServeHTTP 先校验实例访问权限，再转发到已授权实例的 Runtime。
func (p *instanceProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := p.instanceID(r.Host)
	if id == "" {
		p.writeError(w, r, errs.NotFound("instance"))
		return
	}
	origin := r.Header.Get("Origin")
	if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
		p.preflight(w, r, origin)
		return
	}
	p.corsHeaders(w.Header(), origin)
	creds := credentialsOf(r)
	if r.URL.Path == sessionPath {
		p.session(w, r, id, creds)
		return
	}
	var (
		route Route
		err   error
	)
	if kind := classifyMCPPath(r.URL.Path); kind != mcpNone {
		route, err = p.authorizeMCP(w, r, id, creds, kind)
	} else {
		route, err = p.authorize(w, r, id, creds)
	}
	if err != nil {
		p.writeError(w, r, err)
		return
	}
	p.touch(route, false)
	proxyCtx := r.Context()
	if isUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
		// 已建立连接仍要重验平台会话与实例归属；取消请求上下文会让 ReverseProxy 关闭上下游连接。
		var cancel context.CancelFunc
		proxyCtx, cancel = context.WithCancel(proxyCtx)
		defer func() { cancel(); p.touch(route, true) }()
		go p.monitorWebSocket(proxyCtx, cancel, route)
	}
	// 转发的响应由 modifyResponse 设置 CORS 头；ReverseProxy 会把响应头追加到 w 上，
	// 先清掉上面为 Gateway 自身响应预设的值，避免浏览器拒绝重复的 Access-Control-Allow-Origin。
	clearInstanceCORSHeaders(w.Header())
	w.Header().Del("Vary")
	p.proxy.ServeHTTP(w, r.WithContext(context.WithValue(proxyCtx, routeKey{}, route)))
}

func (p *instanceProxy) monitorWebSocket(ctx context.Context, cancel context.CancelFunc, route Route) {
	ticker := time.NewTicker(p.o.WebSocketReauthorizeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checkCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			_, err := p.o.Authorizer.ReauthorizeSession(checkCtx, route.UserID, route.SessionID, route.InstanceID)
			stop()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				code := errs.From(err).Code
				p.o.Logger.WarnContext(ctx, "closing unauthorized instance websocket", "instance_id", route.InstanceID, "user_id", route.UserID, "code", code)
				cancel()
				if revokesRuntimeSessions(code) {
					p.revokeRuntimeSessions(route)
				}
				return
			}
			p.touch(route, true)
		}
	}
}

func revokesRuntimeSessions(code errs.Code) bool {
	switch code {
	case errs.CodeUnauthenticated, errs.CodePermissionDenied, errs.CodeNotFound, errs.CodeAccountDisabled,
		errs.CodePasswordChangeRequired, errs.CodeTenantSuspended:
		return true
	}
	return false
}

// revokeRuntimeSessions 吊销实例内全部 T3 会话。调用幂等；失败时做三次有界重试并留下最终错误日志。
func (p *instanceProxy) revokeRuntimeSessions(route Route) {
	go func() {
		client := &runtimeagent.Client{Cert: p.o.ClientCert, Dial: func(ctx context.Context) (net.Conn, error) {
			return p.o.Streams.OpenStream(ctx, route.tunnelKey(), route.InstanceID, runtimeagent.ControlPort)
		}}
		for attempt := 1; attempt <= 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			revoked, err := client.RevokeSessions(ctx)
			cancel()
			if err == nil {
				p.o.Logger.Info("runtime sessions revoked", "instance_id", route.InstanceID, "count", revoked)
				return
			}
			p.o.Logger.Warn("revoke runtime sessions", "instance_id", route.InstanceID, "attempt", attempt, "error", err)
			if attempt < 3 {
				time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
			}
		}
		p.o.Logger.Error("runtime sessions could not be revoked", "instance_id", route.InstanceID)
	}()
}

// authorize 按优先级校验平台层凭据（需求文档 §7.3、§7.7）：
//  1. X-OpenGent-Authorization：任何请求；
//  2. og_ticket：只用于 WebSocket 升级，兑换后失效；
//  3. og_gw Cookie：必须绑定本实例，只允许读取资源（GET / HEAD，不含 WebSocket 升级）；状态变更请求与 WebSocket
//     升级必须带平台请求头或票据（需求文档 §7.7，D-038）。剩余有效期不足一半时续期。
func (p *instanceProxy) authorize(w http.ResponseWriter, r *http.Request, id string, c Credentials) (Route, error) {
	switch {
	case c.AccessToken != "":
		return p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id)
	case c.Ticket != "" && isUpgrade(r):
		return p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id)
	case c.Session != "" && len(p.o.CookieKey) > 0:
		claims, err := p.cookies.decode(c.Session, p.o.Now())
		if err != nil || claims.InstanceID != id {
			return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired gateway session")
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || isUpgrade(r) {
			return Route{}, errs.New(errs.CodePermissionDenied,
				"state-changing requests and WebSocket upgrades need X-OpenGent-Authorization or og_ticket")
		}
		route, err := p.o.Authorizer.AuthorizeSession(r.Context(), claims.UserID, claims.SessionID, id)
		if err != nil {
			return Route{}, err
		}
		if time.Unix(claims.Expires, 0).Sub(p.o.Now()) < SessionTTL/2 {
			p.setSessionCookie(w, route)
		}
		return route, nil
	}
	return Route{}, errs.New(errs.CodeUnauthenticated, "platform credentials are required")
}

// session 处理 /_og/session：以 Access Token 或一次性票据建立 og_gw Cookie（host-only，绑定实例与登录会话），
// 然后跳转到 return_to（站内路径）或返回 204。
func (p *instanceProxy) session(w http.ResponseWriter, r *http.Request, id string, c Credentials) {
	if r.Method != http.MethodGet || len(p.o.CookieKey) == 0 {
		p.writeError(w, r, errs.NotFound("endpoint"))
		return
	}
	var (
		route Route
		err   error
	)
	switch {
	case c.AccessToken != "":
		route, err = p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id)
	case c.Ticket != "":
		route, err = p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id)
	default:
		err = errs.New(errs.CodeUnauthenticated, "a gateway ticket or access token is required")
	}
	if err != nil {
		p.writeError(w, r, err)
		return
	}
	p.setSessionCookie(w, route)
	w.Header().Set("Cache-Control", "no-store")
	if to := r.URL.Query().Get("return_to"); safeReturnTo(to) {
		http.Redirect(w, r, to, http.StatusFound) //nolint:gosec // safeReturnTo 只放行站内路径
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *instanceProxy) setSessionCookie(w http.ResponseWriter, route Route) {
	exp := p.o.Now().Add(SessionTTL)
	// 浏览器拒绝不带 Secure 的 SameSite=None Cookie；公开协议为 http（只用于本地开发）时退回 Lax，同源访问不受影响。
	secure, sameSite := p.o.PublicScheme == "https", http.SameSiteNoneMode
	if !secure {
		sameSite = http.SameSiteLaxMode
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // HttpOnly；Secure 只在公开协议为 http（本地开发）时关闭
		Name: SessionCookie, Path: "/", HttpOnly: true, Secure: secure,
		SameSite: sameSite, MaxAge: int(SessionTTL / time.Second), Expires: exp,
		Value: p.cookies.encode(sessionClaims{
			InstanceID: route.InstanceID, UserID: route.UserID, SessionID: route.SessionID, Expires: exp.Unix(),
		}),
	})
}

// safeReturnTo 只接受站内路径，防止开放跳转。浏览器会移除 URL 中的制表符与换行，必须在跳转前拒绝。
func safeReturnTo(to string) bool {
	return strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") && !strings.ContainsAny(to, "\\\t\r\n")
}

// credentialsOf 取出请求中的平台层凭据。
func credentialsOf(r *http.Request) Credentials {
	var c Credentials
	if v, ok := strings.CutPrefix(r.Header.Get(AuthorizationHeader), "Bearer "); ok {
		c.AccessToken = strings.TrimSpace(v)
	}
	c.Ticket = r.URL.Query().Get(TicketParam)
	if ck, err := r.Cookie(SessionCookie); err == nil {
		c.Session = ck.Value
	}
	return c
}

func isUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// touch 异步记录实例的访问时间；force 为 false 时同一实例在 activityInterval 内只记录一次。
func (p *instanceProxy) touch(route Route, force bool) {
	if p.o.Activity == nil || route.TenantID == "" {
		return
	}
	now := p.o.Now()
	p.mu.Lock()
	if last, ok := p.touched[route.InstanceID]; ok && !force && now.Sub(last) < activityInterval {
		p.mu.Unlock()
		return
	}
	p.touched[route.InstanceID] = now
	if len(p.touched) > 10000 { // 防止长期运行时无限增长：清理过期的记录
		for k, v := range p.touched {
			if now.Sub(v) > activityInterval {
				delete(p.touched, k)
			}
		}
	}
	p.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := p.o.Activity.TouchActivity(ctx, route.TenantID, route.InstanceID); err != nil {
			p.o.Logger.Warn("record instance activity", "instance_id", route.InstanceID, "error", err)
		}
	}()
}

func (p *instanceProxy) acquireWebSocket(id string) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ws[id] >= p.o.MaxWebSockets {
		return nil, false
	}
	p.ws[id]++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ws[id]--; p.ws[id] <= 0 {
			delete(p.ws, id)
		}
	}, true
}

// rewrite 原样转发：不改写路径与 Host，覆盖设置 X-Forwarded-*，并移除全部平台层凭据（需求文档 §7.6）。
func (p *instanceProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(routeKey{}).(Route)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = pr.In.Host
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	pr.Out.Header.Del(AuthorizationHeader)
	q := pr.Out.URL.Query()
	if q.Has(TicketParam) {
		q.Del(TicketParam)
		pr.Out.URL.RawQuery = q.Encode()
	}
	stripCookie(pr.Out.Header, SessionCookie)
}

// stripCookie 从 Cookie 头中移除指定名称的 Cookie，保留其他 Cookie。
func stripCookie(h http.Header, name string) {
	cookies := (&http.Request{Header: h}).Cookies()
	h.Del("Cookie")
	var kept []string
	for _, c := range cookies {
		if c.Name != name {
			kept = append(kept, c.String())
		}
	}
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// dial 经隧道打开到实例转发端口的数据流，并以平台组件证书完成 mTLS（D-020：Runtime Agent 证书自签名，
// 实例身份由隧道路径保证）。
func (p *instanceProxy) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	route, ok := ctx.Value(routeKey{}).(Route)
	if !ok {
		return nil, fmt.Errorf("missing instance route")
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := p.o.Streams.OpenStream(octx, route.tunnelKey(), route.InstanceID, ForwardPort)
	if err != nil {
		return nil, fmt.Errorf("open instance forwarding stream: %w", err)
	}
	tc := tls.Client(raw, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.o.ClientCert},
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	})
	if err := tc.HandshakeContext(octx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("handshake instance forwarding stream: %w", err)
	}
	return tc, nil
}

// modifyResponse 合并 CORS 头并为实例响应补齐 nosniff（需求文档 §7.7）。
func (p *instanceProxy) modifyResponse(resp *http.Response) error {
	clearInstanceCORSHeaders(resp.Header)
	origin := ""
	if resp.Request != nil {
		origin = resp.Request.Header.Get("Origin")
	}
	p.corsHeaders(resp.Header, origin)
	stripGatewayCookie(resp.Header)
	resp.Header.Set("X-Content-Type-Options", "nosniff")
	return nil
}

// clearInstanceCORSHeaders prevents Runtime from widening the Gateway's origin policy.
func clearInstanceCORSHeaders(h http.Header) {
	for _, name := range []string{
		"Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials",
		"Access-Control-Allow-Headers",
		"Access-Control-Allow-Methods",
		"Access-Control-Allow-Private-Network",
		"Access-Control-Max-Age",
	} {
		h.Del(name)
	}
}

// stripGatewayCookie prevents an instance Runtime from setting the Gateway's host-only session cookie.
func stripGatewayCookie(h http.Header) {
	values := h.Values("Set-Cookie")
	if len(values) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, value := range values {
		name, _, ok := strings.Cut(strings.TrimSpace(value), "=")
		if ok && strings.TrimSpace(name) == SessionCookie {
			continue
		}
		h.Add("Set-Cookie", value)
	}
}

func (p *instanceProxy) originAllowed(origin string) bool {
	return origin != "" && slices.Contains(p.o.AllowedOrigins, origin)
}

func (p *instanceProxy) corsHeaders(h http.Header, origin string) {
	if !p.originAllowed(origin) {
		return
	}
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Add("Vary", "Origin")
}

// preflightAllowedHeaders 是跨域请求可携带的请求头：平台层凭据头，以及 T3 Runtime 自身对浏览器放行的请求头
// （T3 会话凭据、DPoP、链路追踪 traceparent / tracestate / b3、编排协议版本）。改造版客户端从平台地址跨域访问实例时会发送这些头。
const preflightAllowedHeaders = "Authorization, Content-Type, DPoP, " + AuthorizationHeader +
	", X-Requested-With, X-T3-Orchestration-Protocol, traceparent, tracestate, b3"

// preflight 处理 CORS 预检（需求文档 §7.3 第 4 条）：只对白名单来源放行，允许平台层凭据头。
func (p *instanceProxy) preflight(w http.ResponseWriter, _ *http.Request, origin string) {
	if !p.originAllowed(origin) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h := w.Header()
	p.corsHeaders(h, origin)
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Set("Access-Control-Allow-Headers", preflightAllowedHeaders)
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// writeError 以统一错误格式响应（需求文档 §7.4）；启动中的实例附带 Retry-After。
func (p *instanceProxy) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // 客户端已断开，鉴权查询因此被取消：不是服务端错误
	}
	e := errs.From(err)
	if e.Code == errs.CodeInternal {
		p.o.Logger.ErrorContext(r.Context(), "instance access", "host", r.Host, "error", err)
	}
	msg := e.Message
	if p.o.Translator != nil {
		if m, ok := p.o.Translator.T("error."+string(e.Code), nil, r.Header.Get("Accept-Language")); ok {
			msg = m
		}
	}
	if e.Code == errs.CodeInstanceWaking {
		w.Header().Set("Retry-After", "3")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status())
	body := e.ToBody("")
	body.Error.Message = msg
	_ = json.NewEncoder(w).Encode(body)
}
