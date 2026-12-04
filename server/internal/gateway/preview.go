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
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// 端口预览（需求文档 §7.2、§13 风险表，M6 P）：https://{port}-{instanceId}.{preview_domain}/ 转发到实例内
// 127.0.0.1:{port}。预览使用独立域名与独立的 host-only Cookie og_pv（绑定实例、端口与登录会话），只有实例所有者
// 可以访问；受控访问与只读分享不能打开预览。
const (
	// PreviewCookie 是绑定实例、端口与平台会话的预览 Cookie。
	PreviewCookie      = "og_pv"
	previewSessionPath = "/_og/preview-session"
)

// PreviewOptions 是端口预览代理的配置。
type PreviewOptions struct {
	Logger *slog.Logger
	// PreviewDomain 是预览域名后缀（例如 preview.example.com）。
	PreviewDomain string
	Authorizer    Authorizer
	Streams       StreamOpener
	// ClientCert 是访问 Runtime Agent 转发端口的平台组件证书。
	ClientCert tls.Certificate
	// CookieKey 是 og_pv Cookie 的签名密钥（DerivePreviewCookieKey）。
	CookieKey    []byte
	PublicScheme string
	Translator   *i18n.Translator
	Now          func() time.Time
	// WebSocketReauthorizeInterval 是已建立 WebSocket 的平台权限重验间隔；0 使用 30 秒（与实例代理相同）。
	WebSocketReauthorizeInterval time.Duration
}

// DerivePreviewCookieKey 从平台签名密钥种子派生 og_pv 的签名密钥（与 og_gw 分开，Cookie 不能互换使用）。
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
	errs    *instanceProxy // 复用错误响应的格式与本地化
}

// NewPreviewProxy 返回预览域名上的处理器。
func NewPreviewProxy(o PreviewOptions) http.Handler {
	if !strings.HasPrefix(o.PreviewDomain, ".") {
		o.PreviewDomain = "." + o.PreviewDomain
	}
	if o.PublicScheme == "" {
		o.PublicScheme = "https"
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
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite: p.rewrite,
		Transport: &http.Transport{
			DialTLSContext: p.dial, ForceAttemptHTTP2: false, MaxIdleConnsPerHost: 4,
			IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 300 * time.Second,
		},
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			stripResponseCookie(resp.Header, PreviewCookie)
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

// target 从 Host 中取出端口与实例 ID：{port}-{instanceId}.{preview_domain}。
func (p *previewProxy) target(host string) (int, string) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	label, ok := strings.CutSuffix(strings.ToLower(host), p.o.PreviewDomain)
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

// ServeHTTP 校验实例所有者与预览端口，再转发到实例内的服务。
func (p *previewProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	port, id := p.target(r.Host)
	if id == "" {
		p.errs.writeError(w, r, errs.NotFound("preview"))
		return
	}
	creds := credentialsOf(r)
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
	ctx := r.Context()
	if isUpgrade(r) {
		// 与实例 WebSocket 相同：登出、移出项目或实例转移后，已建立的预览连接也要关闭。
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go p.monitorWebSocket(ctx, cancel, route)
	}
	p.proxy.ServeHTTP(w, r.WithContext(context.WithValue(ctx, previewRouteKey{}, previewRoute{Route: route, port: port})))
}

// monitorWebSocket 定期重验预览连接的平台会话与实例归属，失败时取消请求上下文，ReverseProxy 随之关闭上下游连接。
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

// owner 只放行实例所有者：受控访问与只读分享是只读的，不能打开实例内的任意服务。
func owner(route Route, err error) (Route, error) {
	if err != nil {
		return Route{}, err
	}
	if route.Grant {
		return Route{}, errs.NotFound("instance")
	}
	return route, nil
}

// authorize 接受平台请求头（Access Token）或 og_pv Cookie。og_pv 为 SameSite=Lax，但不同实例、端口的预览子域
// 同属一个站点，Lax 挡不住另一个预览页发起的请求；因此凭 Cookie 的状态变更请求与 WebSocket 升级必须同源
// （previewCrossOrigin），GET 等安全方法与平台请求头不受限。
func (p *previewProxy) authorize(w http.ResponseWriter, r *http.Request, id string, port int, c Credentials) (Route, error) {
	if c.AccessToken != "" {
		return owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id))
	}
	if c.Session == "" || len(p.o.CookieKey) == 0 {
		return Route{}, errs.New(errs.CodeUnauthenticated, "open the preview from OpenGent to sign in")
	}
	if previewCrossOrigin(r) {
		return Route{}, errs.New(errs.CodePermissionDenied, "cross-origin requests to a preview are not allowed")
	}
	claims, err := p.cookies.decode(c.Session, p.o.Now())
	if err != nil || claims.InstanceID != id || claims.Port != port {
		return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired preview session")
	}
	route, err := owner(p.o.Authorizer.AuthorizeSession(r.Context(), claims.UserID, claims.SessionID, id))
	if err != nil {
		return Route{}, err
	}
	if time.Unix(claims.Expires, 0).Sub(p.o.Now()) < SessionTTL/2 {
		p.setCookie(w, route, port)
	}
	return route, nil
}

// previewCrossOrigin 判断凭 Cookie 的请求是否来自别的源：只检查状态变更方法与 WebSocket 升级。浏览器总会为这两类
// 请求带上 Sec-Fetch-Site 或 Origin；两者都没有的是非浏览器客户端，不受 CSRF 影响，放行。Origin 只比较主机
// （含端口），公开协议由 TLS 终止决定，Gateway 看不到。
func previewCrossOrigin(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if !isUpgrade(r) {
			return false
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "":
	default:
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host)
}

// session 处理 /_og/preview-session：以一次性票据或 Access Token 建立 og_pv Cookie，然后跳转到 return_to。
func (p *previewProxy) session(w http.ResponseWriter, r *http.Request, id string, port int, c Credentials) {
	var (
		route Route
		err   error
	)
	switch {
	case c.Ticket != "":
		route, err = owner(p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id))
	case c.AccessToken != "":
		route, err = owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id))
	default:
		err = errs.New(errs.CodeUnauthenticated, "platform credentials are required")
	}
	if err != nil {
		p.errs.writeError(w, r, err)
		return
	}
	p.setCookie(w, route, port)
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

// rewrite 转发原始路径；Host 改为 localhost:{port}，避免开发服务器（如 Vite）的主机名检查拒绝外部域名。
func (p *previewProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(previewRouteKey{}).(previewRoute)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID + ":" + strconv.Itoa(route.port)})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = "localhost:" + strconv.Itoa(route.port)
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	pr.Out.Header.Del(AuthorizationHeader)
	// 一次性票据只在 /_og/preview-session 兑换；其他路径上即使带了也不转发给实例内的服务（需求文档 §7.6）。
	q := pr.Out.URL.Query()
	if q.Has(TicketParam) {
		q.Del(TicketParam)
		pr.Out.URL.RawQuery = q.Encode()
	}
	stripCookie(pr.Out.Header, PreviewCookie)
}

// dial 经隧道打开到 Runtime Agent 转发端口的数据流，以 ALPN 声明预览、SNI 给出端口；旧版 Runtime Agent 不协商
// 预览协议时拒绝，避免把预览请求送到 T3。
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
	tc := tls.Client(raw, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.o.ClientCert},
		ServerName: runtimeagent.PreviewServerName(route.port), NextProtos: []string{runtimeagent.PreviewALPN},
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	})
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

// stripResponseCookie 删除上游设置的同名 Cookie，避免实例内的服务伪造 og_pv。
func stripResponseCookie(h http.Header, name string) {
	var kept []string
	for _, v := range h.Values("Set-Cookie") {
		if c, err := http.ParseSetCookie(v); err == nil && c.Name == name {
			continue
		}
		kept = append(kept, v)
	}
	h.Del("Set-Cookie")
	for _, v := range kept {
		h.Add("Set-Cookie", v)
	}
}
