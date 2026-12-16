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

// 平台层凭据（含 host-only Cookie og_gw），转发到实例前必须一律剥离。
const (
	AuthorizationHeader = "X-OpenGent-Authorization"
	TicketParam         = "og_ticket"
	SessionCookie       = "og_gw"
)

const ForwardPort = 7443

type Route struct {
	InstanceID string
	TenantID   string
	NodeID     string
	UserID     string
	SessionID  string
	// true 表示受控访问/只读分享（非所有者），禁止端口预览。
	Grant bool
}

type Credentials struct {
	AccessToken string
	Ticket      string
	Session     string
}

type Authorizer interface {
	AuthorizeToken(ctx context.Context, token, instanceID string, wake bool) (Route, error)
	AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (Route, error)
	AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, port int, wake bool) (Route, error)
	AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (Route, error)
	// 重验已建立连接，不得触发实例唤醒等副作用。
	ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error)
}

type ActivityRecorder interface {
	TouchActivity(ctx context.Context, tenantID, instanceID string) error
}

const activityInterval = 30 * time.Second

func (r Route) tunnelKey() string {
	if r.NodeID != "" {
		return r.NodeID
	}
	return r.InstanceID
}

type StreamOpener interface {
	OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error)
}

type InstanceOptions struct {
	Logger                       *slog.Logger
	EnvDomain                    string
	Authorizer                   Authorizer
	MCP                          MCPAuthorizer
	Streams                      StreamOpener
	ClientCert                   tls.Certificate
	GetClientCertificate         func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	AllowedOrigins               []string
	PublicScheme                 string
	MaxWebSockets                int
	Translator                   *i18n.Translator
	CookieKey                    []byte
	Now                          func() time.Time
	Activity                     ActivityRecorder
	WebSocketReauthorizeInterval time.Duration
}

type routeKey struct{}

func NewInstanceProxy(o InstanceOptions) http.Handler {
	if o.EnvDomain != "" {
		o.EnvDomain = normalizeDomainSuffix(o.EnvDomain)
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
	p := &instanceProxy{o: o, ws: map[string]int{}, touched: map[string]time.Time{}, revoking: map[string]*revokeState{}, cookies: cookieCodec{key: o.CookieKey}}
	transport := &http.Transport{
		DialTLSContext:        p.dial,
		ForceAttemptHTTP2:     false,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 300 * time.Second,
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: p.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			o.Logger.WarnContext(r.Context(), "instance proxy", "host", r.Host, "error", err)
			p.corsHeaders(w.Header(), r.Header.Get("Origin"))
			p.writeError(w, r, errs.New(errs.CodeInstanceUnavailable, "the instance did not respond"))
		},
	}
	return p
}

type revokeState struct {
	rerun bool
	route Route
}

type instanceProxy struct {
	o        InstanceOptions
	proxy    *httputil.ReverseProxy
	cookies  cookieCodec
	mu       sync.Mutex
	ws       map[string]int
	touched  map[string]time.Time
	revoking map[string]*revokeState
}

const sessionPath = "/_og/session"

// 将 RFC 1123 兼容的 ins-<ulid> 还原为 ins_<ulid>（兼容 OpenSSL 3.x 等严格主机名校验），同时兼容旧下划线形式。
func normalizeInstanceHostID(label string) string {
	if rest, ok := strings.CutPrefix(label, "ins-"); ok {
		return "ins_" + rest
	}
	return label
}

func (p *instanceProxy) instanceID(host string) string {
	suffix := normalizeDomainSuffix(p.o.EnvDomain)
	if suffix == "" {
		return ""
	}
	label, ok := strings.CutSuffix(normalizeHost(host), suffix)
	if !ok {
		return ""
	}
	id := normalizeInstanceHostID(label)
	if !ids.Valid(ids.Instance, id) {
		return ""
	}
	return id
}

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
	if hasUpgradeRequest(r) && !isWebSocketUpgrade(r) {
		p.writeError(w, r, errs.New(errs.CodePermissionDenied, "only GET WebSocket upgrades are allowed"))
		return
	}
	p.touch(route, false)
	proxyCtx := r.Context()
	if isWebSocketUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
		// 定期重验已建立 WS 权限，失效时取消 ctx 使 ReverseProxy 断开上下游。
		var cancel context.CancelFunc
		proxyCtx, cancel = context.WithCancel(proxyCtx)
		defer func() { cancel(); p.touch(route, true) }()
		go p.monitorWebSocket(proxyCtx, cancel, route)
	}
	// 清掉预置 CORS 头，避免与 modifyResponse/ReverseProxy 追加产生重复 Access-Control-Allow-Origin。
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

const runtimeSessionRevokeTimeout = 15 * time.Second

func (p *instanceProxy) revokeRuntimeSessions(route Route) {
	p.mu.Lock()
	if p.revoking == nil {
		p.revoking = map[string]*revokeState{}
	}
	if st := p.revoking[route.InstanceID]; st != nil {
		st.rerun = true
		st.route = route
		p.mu.Unlock()
		return
	}
	p.revoking[route.InstanceID] = &revokeState{route: route}
	p.mu.Unlock()

	go func(current Route) {
		for {
			client := &runtimeagent.Client{
				Cert:                 p.o.ClientCert,
				GetClientCertificate: p.o.GetClientCertificate,
				ReuseConnections:     true,
				Dial: func(ctx context.Context) (net.Conn, error) {
					return p.o.Streams.OpenStream(ctx, current.tunnelKey(), current.InstanceID, runtimeagent.ControlPort)
				},
			}
			ok := false
			for attempt := 1; attempt <= 3; attempt++ {
				ctx, cancel := context.WithTimeout(context.Background(), runtimeSessionRevokeTimeout)
				revoked, err := client.RevokeSessions(ctx)
				cancel()
				if err == nil {
					p.o.Logger.Info("runtime sessions revoked", "instance_id", current.InstanceID, "count", revoked)
					ok = true
					break
				}
				p.o.Logger.Warn("revoke runtime sessions", "instance_id", current.InstanceID, "attempt", attempt, "error", err)
				if attempt < 3 {
					time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
				}
			}
			client.Close()
			if !ok {
				p.o.Logger.Error("runtime sessions could not be revoked", "instance_id", current.InstanceID)
			}
			p.mu.Lock()
			st := p.revoking[current.InstanceID]
			if st != nil && st.rerun {
				st.rerun = false
				current = st.route
				p.mu.Unlock()
				continue
			}
			delete(p.revoking, current.InstanceID)
			p.mu.Unlock()
			return
		}
	}(route)
}

// 仅 GET/HEAD 非升级请求接受 og_gw Cookie 防 CSRF；og_ticket 仅限标准 GET WS 升级一次性使用。
// 普通实例入口属客户端已保存环境的被动访问，一律传 wake=false，防止后台重连把刚休眠的实例重新唤醒。
func (p *instanceProxy) authorize(w http.ResponseWriter, r *http.Request, id string, c Credentials) (Route, error) {
	switch {
	case c.AccessToken != "":
		return p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, false)
	case c.Ticket != "" && isWebSocketUpgrade(r):
		return p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id, false)
	case c.Session != "" && len(p.o.CookieKey) > 0:
		claims, err := p.cookies.decode(c.Session, p.o.Now())
		if err != nil || claims.InstanceID != id {
			return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired gateway session")
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || hasUpgradeRequest(r) || hasUpgradeHeader(r) {
			return Route{}, errs.New(errs.CodePermissionDenied,
				"state-changing requests and WebSocket upgrades need X-OpenGent-Authorization or og_ticket")
		}
		route, err := p.o.Authorizer.AuthorizeSession(r.Context(), claims.UserID, claims.SessionID, id, false)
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
		route, err = p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, false)
	case c.Ticket != "":
		route, err = p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id, false)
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
	// 浏览器拒绝非 Secure 的 SameSite=None，本地 http 开发退回 Lax。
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

// 仅允许站内路径防开放跳转；拒绝制表符/换行，防止浏览器剥离后构造外链。
func safeReturnTo(to string) bool {
	return strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") && !strings.ContainsAny(to, "\\\t\r\n")
}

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

func connectionHasUpgrade(h http.Header) bool {
	for _, v := range h.Values("Connection") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.Trim(part, " \t"), "upgrade") {
				return true
			}
		}
	}
	return false
}

func upgradeTokens(h http.Header) []string {
	var tokens []string
	for _, v := range h.Values("Upgrade") {
		for _, part := range strings.Split(v, ",") {
			if tok := strings.Trim(part, " \t"); tok != "" {
				tokens = append(tokens, tok)
			}
		}
	}
	return tokens
}

func hasUpgradeHeader(r *http.Request) bool {
	return len(upgradeTokens(r.Header)) > 0
}

// RFC 9110 §7.8：仅当 Connection 含 upgrade 令牌且 Upgrade 非空时构成协议升级请求。
func hasUpgradeRequest(r *http.Request) bool {
	return connectionHasUpgrade(r.Header) && len(upgradeTokens(r.Header)) > 0
}

// RFC 6455 / RFC 9110：标准 WebSocket 升级必须为 GET，Connection 含 upgrade，且 Upgrade 仅为 websocket。
func isWebSocketUpgrade(r *http.Request) bool {
	if r.Method != http.MethodGet || !connectionHasUpgrade(r.Header) {
		return false
	}
	tokens := upgradeTokens(r.Header)
	return len(tokens) == 1 && strings.EqualFold(tokens[0], "websocket")
}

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
	if len(p.touched) > 10000 {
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

// scrubInstanceForwardRequest enforces the shared Gateway-to-instance credential
// scrubbing contract across both instanceProxy and previewProxy:
//   - strips X-OpenGent-Authorization, any client-supplied X-OpenGent-Trial* headers (D-144),
//   - removes og_ticket from query parameters,
//   - strips non-WebSocket Upgrade headers,
//   - strips platform cookies og_gw and og_pv while keeping app cookies intact.
func scrubInstanceForwardRequest(in, out *http.Request) {
	out.Header.Del(AuthorizationHeader)
	stripPrefixedHeaders(out.Header, "X-OpenGent-Trial")
	q := out.URL.Query()
	if q.Has(TicketParam) {
		q.Del(TicketParam)
		out.URL.RawQuery = q.Encode()
	}
	if !isWebSocketUpgrade(in) {
		out.Header.Del("Upgrade")
	}
	stripCookie(out.Header, SessionCookie)
	stripCookie(out.Header, PreviewCookie)
}

func stripPrefixedHeaders(h http.Header, prefix string) {
	lowerPrefix := strings.ToLower(prefix)
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), lowerPrefix) {
			h.Del(k)
		}
	}
}

func (p *instanceProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(routeKey{}).(Route)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = pr.In.Host
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	scrubInstanceForwardRequest(pr.In, pr.Out)
}

func stripCookie(h http.Header, name string) {
	cookies := (&http.Request{Header: h}).Cookies()
	h.Del("Cookie")
	var kept []string
	for _, c := range cookies {
		if !strings.EqualFold(c.Name, name) {
			kept = append(kept, c.String())
		}
	}
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// Runtime Agent 证书自签名，实例身份由隧道路径保证。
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
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	}
	if p.o.GetClientCertificate != nil {
		tlsCfg.GetClientCertificate = p.o.GetClientCertificate
	} else {
		tlsCfg.Certificates = []tls.Certificate{p.o.ClientCert}
	}
	tc := tls.Client(raw, tlsCfg)
	if err := tc.HandshakeContext(octx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("handshake instance forwarding stream: %w", err)
	}
	return tc, nil
}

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

// Prevents Runtime from widening the Gateway's origin policy.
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

// Prevents instance Runtime from overwriting the host-only og_gw / og_pv cookies.
func stripGatewayCookie(h http.Header) {
	stripResponseCookie(h, SessionCookie)
	stripResponseCookie(h, PreviewCookie)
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

// Must stay a superset of T3 Runtime's browserApiCorsAllowedHeaders (t3code/apps/server/src/httpCors.ts)
// plus OpenGent's X-OpenGent-Authorization header, because Gateway answers instance OPTIONS preflights directly.
const preflightAllowedHeaders = "Authorization, Content-Type, Content-Encoding, DPoP, If-None-Match, If-Modified-Since, " +
	AuthorizationHeader + ", X-Requested-With, X-T3-Orchestration-Protocol, traceparent, tracestate, b3"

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

func (p *instanceProxy) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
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
