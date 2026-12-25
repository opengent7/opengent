package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"errors"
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
			DisableKeepAlives: true, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 300 * time.Second,
		},
		FlushInterval: -1,
		BufferPool:    sharedProxyBufferPool,
		ModifyResponse: func(resp *http.Response) error {
			stripGatewayCookie(resp.Header)
			if resp.Request != nil {
				ctx := resp.Request.Context()
				if route, ok := ctx.Value(previewRouteKey{}).(previewRoute); ok {
					if route.RefreshCookie && resp.StatusCode < http.StatusBadRequest {
						if err := recheckRoute(ctx, p.o.Authorizer, p.o.Streams, route.Route); err != nil {
							return err
						}
						if err := p.sessionCookie(resp.Header, route.Route, route.port); err != nil {
							return err
						}
					}
					if !route.monitored && p.o.Authorizer != nil && resp.Body != nil && isEventStreamHeader(resp.Header.Get("Content-Type")) {
						mctx, stop := context.WithCancel(ctx)
						body := resp.Body
						go p.monitorWebSocket(mctx, func() {
							stop()
							_ = body.Close()
						}, route.Route)
						resp.Body = &monitoredReadCloser{ReadCloser: body, stop: stop}
					}
				}
			}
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
			var appErr *errs.Error
			if errors.As(err, &appErr) {
				p.errs.writeError(w, r, appErr)
				return
			}
			if o.Logger != nil {
				o.Logger.DebugContext(r.Context(), "preview proxy", "host", r.Host, "error", err)
			}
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
	r = accessRequest(r, port)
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
	if !route.validGrantLabel() {
		p.errs.writeError(w, r, errs.New(errs.CodeUnauthenticated, "instance authorization changed"))
		return
	}
	route.authorizedAt = time.Now()
	route.TunnelGeneration = streamGeneration(p.o.Streams, route)
	route.hasTunnelGen = true
	ctx := r.Context()
	wsUpgrade := isWebSocketUpgrade(r)
	if wsUpgrade {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.errs.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
	}
	if wsUpgrade || isEventStreamRequest(r) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		route.monitored = true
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
			err := recheckRoute(ctx, p.o.Authorizer, p.o.Streams, route)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				p.o.Logger.WarnContext(ctx, "closing unauthorized preview stream", "instance_id", route.InstanceID,
					"user_id", route.UserID, "code", errs.From(err).Code)
				cancel()
				return
			}
		}
	}
}

func owner(route Route, err error) (Route, error) {
	if err != nil {
		return Route{}, err
	}
	if route.Grant {
		return Route{}, errs.NotFound("instance")
	}
	return route, nil
}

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
		p.clearCookie(w)
		return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired preview session")
	}
	bound := claims.binding()
	route, err := p.o.Authorizer.AuthorizeSession(WithBinding(r.Context(), bound), claims.UserID, claims.SessionID, id, true)
	if err != nil {
		if errs.From(err).Code == errs.CodeUnauthenticated {
			p.clearCookie(w)
		}
		return Route{}, err
	}
	if !bound.SameAccess(route) || bound.Version != route.Version || bound.Run != route.Run || bound.TokenExpires != route.TokenExpires {
		p.clearCookie(w)
		return Route{}, errs.New(errs.CodeUnauthenticated, "gateway authorization changed")
	}
	route.RefreshCookie = claims.Expires-p.o.Now().Unix() < int64(SessionTTL/time.Second)/2
	return route, nil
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
		route, err = owner(p.o.Authorizer.AuthorizePreviewTicket(r.Context(), c.Ticket, id, port, true))
	case c.AccessToken != "":
		route, err = owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, true))
	default:
		err = errs.New(errs.CodeUnauthenticated, "platform credentials are required")
	}
	if err != nil {
		p.errs.writeError(w, r, err)
		return
	}
	if !route.validGrantLabel() {
		p.errs.writeError(w, r, errs.New(errs.CodeUnauthenticated, "instance authorization changed"))
		return
	}
	if err := p.setCookie(w, route, port); err != nil {
		p.errs.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	to := r.URL.Query().Get("return_to")
	if !safeReturnTo(to) {
		to = "/"
	}
	http.Redirect(w, r, to, http.StatusFound) //nolint:gosec // safeReturnTo 只放行站内路径
}

func (p *previewProxy) setCookie(w http.ResponseWriter, route Route, port int) error {
	return p.sessionCookie(w.Header(), route, port)
}

func (p *previewProxy) sessionCookie(h http.Header, route Route, port int) error {
	exp := p.o.Now().Add(SessionTTL)
	claims, err := claimsForRoute(route, port, exp)
	if err != nil {
		return errs.Wrap(errs.CodeInternal, "incomplete gateway authorization", err)
	}
	value, err := p.cookies.encode(claims)
	if err != nil {
		return errs.Wrap(errs.CodeInternal, "preview session could not be issued", err)
	}
	cookie := &http.Cookie{ //nolint:gosec // HttpOnly; Secure follows the public scheme and SameSite is explicit.
		Name:  PreviewCookie,
		Value: value,
		Path:  "/", Expires: exp, HttpOnly: true, Secure: p.o.PublicScheme == "https", SameSite: http.SameSiteLaxMode,
	}
	h.Add("Set-Cookie", cookie.String())
	return nil
}

func (p *previewProxy) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // HttpOnly; Secure follows the public scheme and SameSite is explicit.
		Name: PreviewCookie, Path: "/", MaxAge: -1, Expires: time.Unix(1, 0),
		HttpOnly: true, Secure: p.o.PublicScheme == "https", SameSite: http.SameSiteLaxMode,
	})
}

// external: Dev servers such as Vite reject requests whose Host header is an external domain.
func (p *previewProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(previewRouteKey{}).(previewRoute)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID + ":" + strconv.Itoa(route.port)})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = "localhost:" + strconv.Itoa(route.port)
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	scrubInstanceForwardRequest(pr.In, pr.Out)
}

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
	if p.o.Authorizer != nil && (route.authorizedAt.IsZero() || time.Since(route.authorizedAt) >= min(time.Second, p.o.WebSocketReauthorizeInterval)) {
		if err := recheckRoute(octx, p.o.Authorizer, p.o.Streams, route.Route); err != nil {
			_ = tc.Close()
			return nil, err
		}
	}
	return tc, nil
}

// external: Fail closed per RFC 6265 §5.2 when Set-Cookie parsing fails so instance responses cannot overwrite og_pv/og_gw.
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
