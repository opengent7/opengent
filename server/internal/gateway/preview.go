package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

const (
	PreviewCookie      = "og_pv"
	previewSessionPath = "/_og/preview-session"
)

type PreviewOptions struct {
	Logger                       *slog.Logger
	PreviewDomain                string
	Authorizer                   Authorizer
	Streams                      StreamOpener
	ClientCert                   tls.Certificate
	GetClientCertificate         func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	CookieKey                    []byte
	PublicScheme                 string
	Translator                   *i18n.Translator
	Now                          func() time.Time
	MaxWebSockets                int
	WebSocketReauthorizeInterval time.Duration
}

// 与 og_gw 独立派生，防止两类 Cookie 互换使用。
func DerivePreviewCookieKey(seed []byte) []byte {
	h := hmac.New(sha256.New, seed)
	_, _ = h.Write([]byte("opengent/gateway/og_pv/v1"))
	return h.Sum(nil)
}

type previewRouteKey struct{}

type previewRoute struct {
	Route
	port int
}

type previewProxy struct {
	o       PreviewOptions
	proxy   *httputil.ReverseProxy
	cookies cookieCodec
	errs    *instanceProxy
	mu      sync.Mutex
	ws      map[string]int
}

func NewPreviewProxy(o PreviewOptions) http.Handler {
	if o.PreviewDomain != "" {
		o.PreviewDomain = normalizeDomainSuffix(o.PreviewDomain)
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
	p := &previewProxy{
		o: o, cookies: cookieCodec{key: o.CookieKey},
		errs: &instanceProxy{o: InstanceOptions{Logger: o.Logger, Translator: o.Translator}},
		ws:   map[string]int{},
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite: p.rewrite,
		Transport: &http.Transport{
			DialTLSContext: p.dial, ForceAttemptHTTP2: false, MaxIdleConns: 128, MaxIdleConnsPerHost: 16,
			IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 300 * time.Second,
		},
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			stripResponseCookie(resp.Header, PreviewCookie)
			stripResponseCookie(resp.Header, SessionCookie)
			// 禁止预览内应用通过带凭据的跨源 CORS 响应向其他预览子域或站点暴露受保护响应。
			if resp.Request != nil && !previewRequestSameOrigin(resp.Request, p.o.PublicScheme) {
				resp.Header.Del("Access-Control-Allow-Credentials")
				resp.Header.Del("Access-Control-Allow-Origin")
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			o.Logger.DebugContext(r.Context(), "preview proxy", "host", r.Host, "error", err)
			p.errs.writeError(w, r, errs.New(errs.CodeInstanceUnavailable, "nothing is listening on this port in the instance"))
		},
	}
	return p
}

func (p *previewProxy) target(host string) (int, string) {
	suffix := normalizeDomainSuffix(p.o.PreviewDomain)
	if suffix == "" {
		return 0, ""
	}
	label, ok := strings.CutSuffix(normalizeHost(host), suffix)
	if !ok {
		return 0, ""
	}
	portText, rawID, ok := strings.Cut(label, "-")
	id := normalizeInstanceHostID(rawID)
	if !ok || !ids.Valid(ids.Instance, id) {
		return 0, ""
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < runtimeagent.MinPreviewPort || port > runtimeagent.MaxPreviewPort {
		return 0, ""
	}
	return port, id
}

func (p *previewProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	port, id := p.target(r.Host)
	if id == "" {
		p.errs.writeError(w, r, errs.NotFound("preview"))
		return
	}
	creds := credentialsOf(r)
	creds.Session = ""
	if c, err := r.Cookie(PreviewCookie); err == nil {
		creds.Session = c.Value
	}
	if r.URL.Path == previewSessionPath {
		p.session(w, r, id, port, creds)
		return
	}
	route, err := p.authorize(w, r, id, port, creds)
	if err != nil {
		p.errs.writeError(w, r, err)
		return
	}
	if hasUpgradeRequest(r) && !isWebSocketUpgrade(r) {
		p.errs.writeError(w, r, errs.New(errs.CodePermissionDenied, "only GET WebSocket upgrades are allowed"))
		return
	}
	ctx := r.Context()
	if isWebSocketUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.errs.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go p.monitorWebSocket(ctx, cancel, route)
	}
	p.proxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, previewRouteKey{}, previewRoute{Route: route, port: port})))
}

func (p *previewProxy) acquireWebSocket(id string) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ws[id] >= p.o.MaxWebSockets {
		return nil, false
	}
	p.ws[id]++
	return func() {
		p.mu.Lock()
		p.ws[id]--
		if p.ws[id] <= 0 {
			delete(p.ws, id)
		}
		p.mu.Unlock()
	}, true
}

func (p *previewProxy) monitorWebSocket(ctx context.Context, cancel context.CancelFunc, route Route) {
	ticker := time.NewTicker(p.o.WebSocketReauthorizeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checkCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			_, err := owner(p.o.Authorizer.ReauthorizeSession(checkCtx, route.UserID, route.SessionID, route.InstanceID))
			stop()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				p.o.Logger.WarnContext(ctx, "closing unauthorized preview websocket", "instance_id", route.InstanceID,
					"user_id", route.UserID, "code", errs.From(err).Code)
				cancel()
				return
			}
		}
	}
}

// 仅放行所有者：受控访问与只读分享禁止打开端口预览。
func owner(route Route, err error) (Route, error) {
	if err != nil {
		return Route{}, err
	}
	if route.Grant {
		return Route{}, errs.NotFound("instance")
	}
	return route, nil
}

// 不同实例/端口预览子域同属一站点，SameSite=Lax 无法防跨子域 CSRF，
// 故凭 og_pv Cookie 的状态变更与 WS 升级必须通过 previewCrossOrigin 同源校验。
func (p *previewProxy) authorize(w http.ResponseWriter, r *http.Request, id string, port int, c Credentials) (Route, error) {
	if c.AccessToken != "" {
		return owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, true))
	}
	if c.Session == "" || len(p.o.CookieKey) == 0 {
		return Route{}, errs.New(errs.CodeUnauthenticated, "open the preview from OpenGent to sign in")
	}
	if previewCrossOriginForScheme(r, p.o.PublicScheme) {
		return Route{}, errs.New(errs.CodePermissionDenied, "cross-origin requests to a preview are not allowed")
	}
	claims, err := p.cookies.decode(c.Session, p.o.Now())
	if err != nil || claims.InstanceID != id || claims.Port != port {
		return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired preview session")
	}
	route, err := owner(p.o.Authorizer.AuthorizeSession(r.Context(), claims.UserID, claims.SessionID, id, true))
	if err != nil {
		return Route{}, err
	}
	if time.Unix(claims.Expires, 0).Sub(p.o.Now()) < SessionTTL/2 {
		p.setCookie(w, route, port)
	}
	return route, nil
}

// 仅校验变更方法与协议升级；缺 Sec-Fetch-Site 与 Origin 视为非浏览器放行；Origin 必须校验协议与主机。
func previewCrossOrigin(r *http.Request) bool {
	scheme := "https"
	if r.TLS == nil && strings.EqualFold(r.URL.Scheme, "http") {
		scheme = "http"
	}
	return previewCrossOriginForScheme(r, scheme)
}

func previewCrossOriginForScheme(r *http.Request, expectedScheme string) bool {
	isCORS := strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "cors")
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if !hasUpgradeRequest(r) && !hasUpgradeHeader(r) && !isCORS {
			return false
		}
	}
	return !previewRequestSameOrigin(r, expectedScheme)
}

func previewRequestSameOrigin(r *http.Request, expectedScheme string) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if expectedScheme == "" {
		expectedScheme = "https"
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, expectedScheme) {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (p *previewProxy) session(w http.ResponseWriter, r *http.Request, id string, port int, c Credentials) {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || len(p.o.CookieKey) == 0 {
		p.errs.writeError(w, r, errs.NotFound("endpoint"))
		return
	}
	var (
		route Route
		err   error
	)
	switch {
	case c.Ticket != "":
		route, err = owner(p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id, true))
	case c.AccessToken != "":
		route, err = owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, true))
	default:
		err = errs.New(errs.CodeUnauthenticated, "platform credentials are required")
	}
	if err != nil {
		p.errs.writeError(w, r, err)
		return
	}
	p.setCookie(w, route, port)
	w.Header().Set("Cache-Control", "no-store")
	to := r.URL.Query().Get("return_to")
	if !safeReturnTo(to) {
		to = "/"
	}
	http.Redirect(w, r, to, http.StatusFound) //nolint:gosec // safeReturnTo 只放行站内路径
}

func (p *previewProxy) setCookie(w http.ResponseWriter, route Route, port int) {
	exp := p.o.Now().Add(SessionTTL)
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // HttpOnly、SameSite=Lax；Secure 只在公开协议为 http（本地开发）时关闭
		Name:  PreviewCookie,
		Value: p.cookies.encode(sessionClaims{InstanceID: route.InstanceID, UserID: route.UserID, SessionID: route.SessionID, Port: port, Expires: exp.Unix()}),
		Path:  "/", Expires: exp, HttpOnly: true, Secure: p.o.PublicScheme == "https", SameSite: http.SameSiteLaxMode,
	})
}

// Host 改为 localhost:{port}，避免 Vite 等开发服务器拒绝外部域名。
func (p *previewProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(previewRouteKey{}).(previewRoute)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID + ":" + strconv.Itoa(route.port)})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = "localhost:" + strconv.Itoa(route.port)
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	pr.Out.Header.Del(AuthorizationHeader)
	// 任意路径上携带的 og_ticket 均须剥离，不转发给实例内服务。
	q := pr.Out.URL.Query()
	if q.Has(TicketParam) {
		q.Del(TicketParam)
		pr.Out.URL.RawQuery = q.Encode()
	}
	if !isWebSocketUpgrade(pr.In) {
		pr.Out.Header.Del("Upgrade")
	}
	stripCookie(pr.Out.Header, PreviewCookie)
	stripCookie(pr.Out.Header, SessionCookie)
}

// 以 ALPN 声明预览、SNI 传端口；旧版 Runtime Agent 不协商预览协议时拒绝，防误送到 T3。
func (p *previewProxy) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	route, ok := ctx.Value(previewRouteKey{}).(previewRoute)
	if !ok {
		return nil, fmt.Errorf("missing preview route")
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := p.o.Streams.OpenStream(octx, route.tunnelKey(), route.InstanceID, ForwardPort)
	if err != nil {
		return nil, fmt.Errorf("open preview forwarding stream: %w", err)
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         runtimeagent.PreviewServerName(route.port),
		NextProtos:         []string{runtimeagent.PreviewALPN},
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
		return nil, fmt.Errorf("handshake preview forwarding stream: %w", err)
	}
	if tc.ConnectionState().NegotiatedProtocol != runtimeagent.PreviewALPN {
		_ = tc.Close()
		return nil, fmt.Errorf("the instance runtime does not support port previews; upgrade the instance")
	}
	return tc, nil
}

// 防止实例内服务覆盖伪造 og_pv / og_gw Cookie；解析失败时按 RFC 6265 §5.2 失败关闭。
func stripResponseCookie(h http.Header, name string) {
	values := h.Values("Set-Cookie")
	if len(values) == 0 {
		return
	}
	var kept []string
	for _, v := range values {
		if setCookieMatches(v, name) {
			continue
		}
		kept = append(kept, v)
	}
	h.Del("Set-Cookie")
	for _, v := range kept {
		h.Add("Set-Cookie", v)
	}
}

func setCookieMatches(v, name string) bool {
	if c, err := http.ParseSetCookie(v); err == nil {
		return strings.EqualFold(c.Name, name)
	}
	pair, _, _ := strings.Cut(v, ";")
	rawName, _, hasEq := strings.Cut(pair, "=")
	if !hasEq {
		return true
	}
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" || strings.EqualFold(trimmed, name) {
		return true
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] <= 0x20 || trimmed[i] >= 0x7f {
			return true
		}
	}
	return false
}
