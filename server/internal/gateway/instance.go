package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const (
	AuthorizationHeader  = "X-OpenGent-Authorization"
	ExpectedGrantHeader  = "X-OpenGent-Expected-Grant"
	ExpectedScopesHeader = "X-OpenGent-Expected-Scopes"
	TicketParam          = "og_ticket"
	SessionCookie        = "og_gw"
)

const ForwardPort = 7443

type Route struct {
	InstanceID       string
	TenantID         string
	NodeID           string
	UserID           string
	SessionID        string
	Grant            bool
	GrantID          string
	SessionLabel     string
	AllowedScopes    []string
	AccessKind       string
	Version          domain.ClientVersionEvidence
	RequestVersion   domain.ClientVersionEvidence
	APITokenID       string
	APITokenScopes   []string
	TokenExpires     int64
	Run              RunGeneration
	TunnelGeneration string
	RefreshCookie    bool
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
	ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error)
}

type RunGeneration struct {
	OperationID      string
	RuntimeID        string
	MutationSeq      int64
	PolicyGeneration int64
}

// external: AccessRequest carries non-secret evidence needed for fresh service-side authorization.
type AccessRequest struct {
	Version     domain.ClientVersionEvidence
	Ambiguous   bool
	PreviewPort int
	MCP         bool
	Binding     *Route
}

type accessRequestKey struct{}

func RequestAccess(ctx context.Context) AccessRequest {
	a, _ := ctx.Value(accessRequestKey{}).(AccessRequest)
	return a
}

func WithBinding(ctx context.Context, bound Route) context.Context {
	a := RequestAccess(ctx)
	a.Binding = &bound
	return context.WithValue(ctx, accessRequestKey{}, a)
}

func accessRequest(r *http.Request, port int) *http.Request {
	values := r.Header.Values("X-OpenGent-Client-Version")
	raw := r.Header.Get("X-OpenGent-Client-Version")
	a := AccessRequest{
		Version:     domain.ParseClientVersionEvidence(raw),
		Ambiguous:   len(values) > 1 || strings.Contains(raw, ","),
		PreviewPort: port, MCP: port == 0 && classifyMCPPath(r.URL.Path) != mcpNone,
	}
	return r.WithContext(context.WithValue(r.Context(), accessRequestKey{}, a))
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

type StreamGenerationProvider interface {
	StreamGeneration(nodeID string) string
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
	p := &instanceProxy{
		o:       o,
		ws:      map[string]int{},
		touched: map[string]time.Time{},
		pools:   map[transportGenKey]*instanceTransportPool{},
		cookies: cookieCodec{key: o.CookieKey},
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		Transport:      roundTripperFunc(p.roundTrip),
		FlushInterval:  -1,
		ModifyResponse: p.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			p.corsHeaders(w.Header(), r.Header.Get("Origin"))
			var appErr *errs.Error
			if errors.As(err, &appErr) {
				p.writeError(w, r, appErr)
				return
			}
			if o.Logger != nil {
				o.Logger.WarnContext(r.Context(), "instance proxy", "host", r.Host, "error", err)
			}
			p.writeError(w, r, errs.New(errs.CodeInstanceUnavailable, "the instance did not respond"))
		},
	}
	return p
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type transportGenKey struct {
	run                RunGeneration
	instanceID         string
	tunnelGen          string
	certFP             string
	enableSessionCache bool
	disableKeepAlives  bool
}

type instanceTransportPool struct {
	key          transportGenKey
	serverName   string
	sessionCache tls.ClientSessionCache
	cert         *tls.Certificate
	transport    *http.Transport
	invalidated  atomic.Bool
	lastUsedNano atomic.Int64
}

type instanceProxy struct {
	o       InstanceOptions
	proxy   *httputil.ReverseProxy
	cookies cookieCodec
	mu      sync.Mutex
	ws      map[string]int
	touched map[string]time.Time
	poolMu  sync.Mutex
	pools   map[transportGenKey]*instanceTransportPool
}

const sessionPath = "/_og/session"

// external: OpenSSL 3.x strict hostname validation rejects underscores; accept RFC 1123 ins-<ulid> and map back to ins_<ulid>.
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
	r = accessRequest(r, 0)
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
	route.TunnelGeneration = streamGeneration(p.o.Streams, route)
	if err := recheckRoute(r.Context(), p.o.Authorizer, p.o.Streams, route); err != nil {
		p.writeError(w, r, err)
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
		defer p.touch(route, true)
	}
	proxyCtx, cancel := context.WithCancel(proxyCtx)
	defer cancel()
	go p.monitorWebSocket(proxyCtx, cancel, route)
	clearInstanceCORSHeaders(w.Header())
	w.Header().Del("Vary")
	p.proxy.ServeHTTP(w, r.WithContext(context.WithValue(proxyCtx, routeKey{}, route)))
}

func streamGeneration(streams StreamOpener, route Route) string {
	if gp, ok := streams.(StreamGenerationProvider); ok {
		return gp.StreamGeneration(route.tunnelKey())
	}
	return ""
}

func (r Route) validGrantLabel() bool {
	if !r.Grant {
		return r.GrantID == "" && r.SessionLabel == ""
	}
	if !ids.Valid(ids.BreakGlassGrant, r.GrantID) || strings.ToLower(r.GrantID) != r.GrantID || len(r.AllowedScopes) == 0 {
		return false
	}
	switch r.AccessKind {
	case domain.GrantKindShare:
		return r.SessionLabel == "opengent-share-"+r.GrantID
	case domain.GrantKindBreakGlass:
		return r.SessionLabel == "opengent-break-glass-"+r.GrantID
	}
	return false
}

func recheckRoute(ctx context.Context, a Authorizer, streams StreamOpener, route Route) error {
	checkCtx, cancel := context.WithTimeout(WithBinding(ctx, route), 5*time.Second)
	defer cancel()
	next, err := a.ReauthorizeSession(checkCtx, route.UserID, route.SessionID, route.InstanceID)
	if err != nil {
		return err
	}
	if !route.validGrantLabel() || !route.SameAccess(next) || route.NodeID != next.NodeID || route.Run != next.Run ||
		route.Version != next.Version || route.RequestVersion != next.RequestVersion ||
		route.TokenExpires != next.TokenExpires || route.SessionLabel != next.SessionLabel ||
		route.TunnelGeneration != streamGeneration(streams, route) {
		return errs.New(errs.CodeUnauthenticated, "instance authorization changed")
	}
	return nil
}

func (p *instanceProxy) monitorWebSocket(ctx context.Context, cancel context.CancelFunc, route Route) {
	ticker := time.NewTicker(p.o.WebSocketReauthorizeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := recheckRoute(ctx, p.o.Authorizer, p.o.Streams, route); err != nil {
				cancel()
				if p.o.Logger != nil {
					p.o.Logger.Warn("closing unauthorized instance stream", "instance_id", route.InstanceID, "code", errs.From(err).Code)
				}
				return
			}
			p.touch(route, true)
		}
	}
}

func (p *instanceProxy) authorize(w http.ResponseWriter, r *http.Request, id string, c Credentials) (Route, error) {
	switch {
	case c.AccessToken != "":
		return p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, false)
	case c.Ticket != "" && isWebSocketUpgrade(r):
		return p.o.Authorizer.AuthorizeTicket(r.Context(), c.Ticket, id, false)
	case c.Session != "" && len(p.o.CookieKey) > 0:
		claims, err := p.cookies.decode(c.Session, p.o.Now())
		if err != nil || claims.InstanceID != id || claims.Purpose != "instance" {
			p.clearSessionCookie(w)
			return Route{}, errs.New(errs.CodeUnauthenticated, "invalid or expired gateway session")
		}
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || hasUpgradeRequest(r) || hasUpgradeHeader(r) {
			return Route{}, errs.New(errs.CodePermissionDenied,
				"state-changing requests and WebSocket upgrades need X-OpenGent-Authorization or og_ticket")
		}
		bound := claims.binding()
		route, err := p.o.Authorizer.AuthorizeSession(WithBinding(r.Context(), bound), claims.UserID, claims.SessionID, id, false)
		if err != nil {
			if errs.From(err).Code == errs.CodeUnauthenticated {
				p.clearSessionCookie(w)
			}
			return Route{}, err
		}
		if !bound.SameAccess(route) || bound.Version != route.Version || bound.Run != route.Run || bound.TokenExpires != route.TokenExpires {
			p.clearSessionCookie(w)
			return Route{}, errs.New(errs.CodeUnauthenticated, "gateway authorization changed")
		}
		route.RefreshCookie = claims.Expires-p.o.Now().Unix() < int64(SessionTTL/time.Second)/2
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
	route.TunnelGeneration = streamGeneration(p.o.Streams, route)
	if err := recheckRoute(r.Context(), p.o.Authorizer, p.o.Streams, route); err != nil {
		p.writeError(w, r, err)
		return
	}
	if err := p.setSessionCookie(w, route); err != nil {
		p.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if to := r.URL.Query().Get("return_to"); safeReturnTo(to) {
		http.Redirect(w, r, to, http.StatusFound) //nolint:gosec // safeReturnTo 只放行站内路径
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *instanceProxy) setSessionCookie(w http.ResponseWriter, route Route) error {
	return p.sessionCookie(w.Header(), route)
}

func (p *instanceProxy) sessionCookie(h http.Header, route Route) error {
	exp := p.o.Now().Add(SessionTTL)
	// external: Browsers reject SameSite=None cookies without Secure, so local HTTP development falls back to Lax.
	secure, sameSite := p.o.PublicScheme == "https", http.SameSiteNoneMode
	if !secure {
		sameSite = http.SameSiteLaxMode
	}
	claims, err := claimsForRoute(route, 0, exp)
	if err != nil {
		return errs.Wrap(errs.CodeInternal, "incomplete gateway authorization", err)
	}
	value, err := p.cookies.encode(claims)
	if err != nil {
		return errs.Wrap(errs.CodeInternal, "gateway session could not be issued", err)
	}
	cookie := &http.Cookie{ //nolint:gosec // HttpOnly; Secure follows the public scheme and SameSite is explicit.
		Name: SessionCookie, Path: "/", HttpOnly: true, Secure: secure,
		SameSite: sameSite, MaxAge: int(SessionTTL / time.Second), Expires: exp,
		Value: value,
	}
	h.Add("Set-Cookie", cookie.String())
	return nil
}

func (p *instanceProxy) clearSessionCookie(w http.ResponseWriter) {
	sameSite := http.SameSiteNoneMode
	if p.o.PublicScheme != "https" {
		sameSite = http.SameSiteLaxMode
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // HttpOnly; Secure follows the public scheme and SameSite is explicit.
		Name: SessionCookie, Path: "/", MaxAge: -1, Expires: time.Unix(1, 0),
		HttpOnly: true, Secure: p.o.PublicScheme == "https", SameSite: sameSite,
	})
}

// external: Browsers strip tabs/newlines in redirect URLs, which can turn relative paths into external redirects.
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

// external: RFC 9110 §7.8 defines an upgrade request by a Connection upgrade token plus a non-empty Upgrade header.
func hasUpgradeRequest(r *http.Request) bool {
	return connectionHasUpgrade(r.Header) && len(upgradeTokens(r.Header)) > 0
}

// external: RFC 6455 / RFC 9110 requires WebSocket upgrades to use GET with Connection: upgrade and Upgrade: websocket.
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

func scrubInstanceForwardRequest(in, out *http.Request) {
	stripPrefixedHeaders(out.Header, "X-OpenGent-")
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

func (r Route) SameAccess(b Route) bool {
	return r.InstanceID == b.InstanceID && r.TenantID == b.TenantID && r.UserID == b.UserID &&
		r.SessionID == b.SessionID && r.APITokenID == b.APITokenID && slices.Equal(r.APITokenScopes, b.APITokenScopes) && r.AccessKind == b.AccessKind && r.Grant == b.Grant && r.GrantID == b.GrantID && slices.Equal(r.AllowedScopes, b.AllowedScopes)
}

func injectExpectedGrantHeaders(h http.Header, route Route) {
	if route.Grant {
		h.Set(ExpectedGrantHeader, route.SessionLabel)
		if len(route.AllowedScopes) > 0 {
			h.Set(ExpectedScopesHeader, strings.Join(route.AllowedScopes, " "))
		}
		return
	}
	h.Set(ExpectedGrantHeader, "owner")
}

func stripPrefixedHeaders(h http.Header, prefix string) {
	lowerPrefix := strings.ToLower(prefix)
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), lowerPrefix) {
			delete(h, k)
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
	injectExpectedGrantHeaders(pr.Out.Header, route)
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

func (p *instanceProxy) InvalidateInstance(instanceID string) {
	if instanceID == "" {
		return
	}
	var stale []*instanceTransportPool
	p.poolMu.Lock()
	for key, pool := range p.pools {
		if key.instanceID == instanceID {
			pool.invalidated.Store(true)
			stale = append(stale, pool)
			delete(p.pools, key)
		}
	}
	p.poolMu.Unlock()
	for _, pool := range stale {
		pool.transport.CloseIdleConnections()
	}
}

func (p *instanceProxy) clientCertSnapshot() (*tls.Certificate, string) {
	var cert *tls.Certificate
	if p.o.GetClientCertificate != nil {
		c, err := p.o.GetClientCertificate(&tls.CertificateRequestInfo{})
		if err == nil && c != nil {
			cloned := *c
			cert = &cloned
		}
	} else if len(p.o.ClientCert.Certificate) > 0 {
		cloned := p.o.ClientCert
		cert = &cloned
	}
	if cert == nil || len(cert.Certificate) == 0 || len(cert.Certificate[0]) == 0 {
		return cert, ""
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return cert, hex.EncodeToString(sum[:16])
}

func (p *instanceProxy) transportGenKeyFor(route Route) (transportGenKey, *tls.Certificate) {
	tKey := route.tunnelKey()
	tunnelGen := tKey
	enableCache := true
	disableKeepAlives := false
	if gp, ok := p.o.Streams.(StreamGenerationProvider); ok {
		if gen := gp.StreamGeneration(tKey); gen != "" {
			tunnelGen = tKey + ":" + gen
		} else {
			tunnelGen = tKey + ":peer"
			enableCache = false
			disableKeepAlives = true
		}
	}
	cert, certFP := p.clientCertSnapshot()
	return transportGenKey{
		run:                route.Run,
		instanceID:         route.InstanceID,
		tunnelGen:          tunnelGen,
		certFP:             certFP,
		enableSessionCache: enableCache,
		disableKeepAlives:  disableKeepAlives,
	}, cert
}

func syntheticPoolServerName(key transportGenKey) string {
	identity := fmt.Sprintf("%q|%q|%q|%q|%q|%d|%d", key.instanceID, key.tunnelGen, key.certFP, key.run.OperationID, key.run.RuntimeID, key.run.MutationSeq, key.run.PolicyGeneration)
	h := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("og-%s.%s.internal", hex.EncodeToString(h[:8]), strings.ReplaceAll(key.instanceID, "_", "-"))
}

const instancePoolIdleEvictAfter = 10 * time.Minute

func (p *instanceProxy) poolFor(route Route) *instanceTransportPool {
	key, cert := p.transportGenKeyFor(route)
	nowNano := time.Now().UnixNano()
	var stale []*instanceTransportPool
	p.poolMu.Lock()
	if p.pools == nil {
		p.pools = map[transportGenKey]*instanceTransportPool{}
	}
	for id, candidate := range p.pools {
		rotated := id.instanceID == key.instanceID && (id.certFP != key.certFP || id.tunnelGen != key.tunnelGen)
		if rotated || candidate.invalidated.Load() || time.Duration(nowNano-candidate.lastUsedNano.Load()) > instancePoolIdleEvictAfter {
			candidate.invalidated.Store(true)
			stale = append(stale, candidate)
			delete(p.pools, id)
		}
	}
	if cur := p.pools[key]; cur != nil {
		cur.lastUsedNano.Store(nowNano)
		p.poolMu.Unlock()
		for _, old := range stale {
			old.transport.CloseIdleConnections()
		}
		return cur
	}
	var cache tls.ClientSessionCache
	if key.enableSessionCache {
		cache = tls.NewLRUClientSessionCache(32)
	}
	pool := &instanceTransportPool{
		key:          key,
		serverName:   syntheticPoolServerName(key),
		sessionCache: cache,
		cert:         cert,
	}
	pool.lastUsedNano.Store(nowNano)
	pool.transport = &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return p.dialWithPool(ctx, pool, network, addr)
		},
		ForceAttemptHTTP2:     false,
		DisableKeepAlives:     key.disableKeepAlives,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       5 * time.Minute,
		ResponseHeaderTimeout: 300 * time.Second,
	}
	p.pools[key] = pool
	p.poolMu.Unlock()
	for _, old := range stale {
		old.transport.CloseIdleConnections()
	}
	return pool
}

func (p *instanceProxy) verifyPoolGeneration(pool *instanceTransportPool, route Route) bool {
	if pool == nil {
		return true
	}
	if pool.key.run != route.Run || pool.key.instanceID != route.InstanceID {
		return false
	}
	if pool.invalidated.Load() {
		return false
	}
	if _, curFP := p.clientCertSnapshot(); curFP != pool.key.certFP {
		pool.invalidated.Store(true)
		return false
	}
	if gp, ok := p.o.Streams.(StreamGenerationProvider); ok && !pool.key.disableKeepAlives {
		tKey := route.tunnelKey()
		if tKey+":"+gp.StreamGeneration(tKey) != pool.key.tunnelGen {
			pool.invalidated.Store(true)
			return false
		}
	}
	return true
}

func (p *instanceProxy) roundTrip(req *http.Request) (*http.Response, error) {
	route, ok := req.Context().Value(routeKey{}).(Route)
	if !ok {
		return nil, fmt.Errorf("missing instance route")
	}
	if p.o.Authorizer != nil && streamGeneration(p.o.Streams, route) != route.TunnelGeneration {
		return nil, errTransportGenerationInvalidated
	}
	pool := p.poolFor(route)
	if !p.verifyPoolGeneration(pool, route) || (p.o.Authorizer != nil && streamGeneration(p.o.Streams, route) != route.TunnelGeneration) {
		return nil, errTransportGenerationInvalidated
	}
	resp, err := pool.transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if !p.verifyPoolGeneration(pool, route) {
		pool.transport.CloseIdleConnections()
	}
	return resp, nil
}

var errTransportGenerationInvalidated = errors.New("instance transport generation invalidated")

func (p *instanceProxy) dialWithPool(ctx context.Context, pool *instanceTransportPool, _, _ string) (net.Conn, error) {
	route, ok := ctx.Value(routeKey{}).(Route)
	if !ok {
		return nil, fmt.Errorf("missing instance route")
	}
	if !p.verifyPoolGeneration(pool, route) {
		return nil, errTransportGenerationInvalidated
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := p.o.Streams.OpenStream(octx, route.tunnelKey(), route.InstanceID, ForwardPort)
	if err != nil {
		return nil, fmt.Errorf("open instance forwarding stream: %w", err)
	}
	if !p.verifyPoolGeneration(pool, route) {
		_ = raw.Close()
		return nil, errTransportGenerationInvalidated
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	}
	if pool != nil {
		tlsCfg.ServerName = pool.serverName
		tlsCfg.ClientSessionCache = pool.sessionCache
		if pool.cert != nil {
			tlsCfg.Certificates = []tls.Certificate{*pool.cert}
		}
	} else if p.o.GetClientCertificate != nil {
		tlsCfg.GetClientCertificate = p.o.GetClientCertificate
	} else {
		tlsCfg.Certificates = []tls.Certificate{p.o.ClientCert}
	}
	tc := tls.Client(raw, tlsCfg)
	if err := tc.HandshakeContext(octx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("handshake instance forwarding stream: %w", err)
	}
	if !p.verifyPoolGeneration(pool, route) {
		_ = tc.Close()
		return nil, errTransportGenerationInvalidated
	}
	if p.o.Authorizer != nil {
		if err := recheckRoute(octx, p.o.Authorizer, p.o.Streams, route); err != nil {
			_ = tc.Close()
			return nil, err
		}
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
	if resp.Request != nil {
		ctx := resp.Request.Context()
		if route, ok := ctx.Value(routeKey{}).(Route); ok && route.RefreshCookie && resp.StatusCode < http.StatusBadRequest {
			if err := recheckRoute(ctx, p.o.Authorizer, p.o.Streams, route); err != nil {
				return err
			}
			if err := p.sessionCookie(resp.Header, route); err != nil {
				return err
			}
		}
	}
	resp.Header.Set("X-Content-Type-Options", "nosniff")
	return nil
}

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

const preflightAllowedHeaders = "Authorization, Content-Type, Content-Encoding, DPoP, If-None-Match, If-Modified-Since, Range, " +
	AuthorizationHeader + ", X-OpenGent-Client-Version, X-Requested-With, X-T3-Orchestration-Protocol, traceparent, tracestate, b3"

func (p *instanceProxy) preflight(w http.ResponseWriter, _ *http.Request, origin string) {
	if !p.originAllowed(origin) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h := w.Header()
	p.corsHeaders(h, origin)
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Set("Access-Control-Allow-Headers", preflightAllowedHeaders)
	h.Set("Access-Control-Max-Age", "86400")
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
