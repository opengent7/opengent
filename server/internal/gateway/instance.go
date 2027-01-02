package gateway

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/bits"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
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
	MCPPolicyChecked bool
	hasTunnelGen     bool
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
	bound.MCPPolicyChecked = false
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
	now := time.Now()
	p := &instanceProxy{
		o:             o,
		ws:            map[string]int{},
		epoch:         now,
		epochUnixNano: now.UnixNano(),
		pools:         map[transportGenKey]*instanceTransportPool{},
		poolsByInst:   map[string]map[transportGenKey]*instanceTransportPool{},
		maxGlobal:     instancePoolMaxGlobal,
		cookies:       cookieCodec{key: o.CookieKey},
	}
	p.lastSweepNano.Store(p.epochUnixNano)
	p.monitor = streamMonitor{
		interval:   o.WebSocketReauthorizeInterval,
		authorizer: o.Authorizer,
		streams:    o.Streams,
		logger:     o.Logger,
		logMsg:     "closing unauthorized instance stream",
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		Transport:      roundTripperFunc(p.roundTrip),
		FlushInterval:  -1,
		BufferPool:     sharedProxyBufferPool,
		ModifyResponse: p.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var revoked *streamRevokedError
			if errors.As(context.Cause(r.Context()), &revoked) {
				p.corsHeaders(w.Header(), r.Header.Get("Origin"))
				p.writeError(w, r.WithContext(context.WithoutCancel(r.Context())), errs.From(revoked.err))
				return
			}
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

type reverseProxyBufferPool struct {
	pool sync.Pool
}

func (b *reverseProxyBufferPool) Get() []byte {
	return *b.pool.Get().(*[]byte)
}

func (b *reverseProxyBufferPool) Put(buf []byte) {
	if cap(buf) < 32*1024 {
		return
	}
	buf = buf[:32*1024]
	b.pool.Put(&buf)
}

var sharedProxyBufferPool = &reverseProxyBufferPool{
	pool: sync.Pool{
		New: func() any {
			buf := make([]byte, 32*1024)
			return &buf
		},
	},
}

type cachedClientCert struct {
	cert *tls.Certificate
	leaf []byte
	fp   string
}

const (
	instancePoolMaxGlobal         = 16384
	instancePoolReadShards        = 1024
	instancePoolAccessGranularity = 250 * time.Microsecond

	poolDialStateEvicted    int32 = -1
	poolDialStateEverDialed int32 = 1 << 30
)

type transportGenKey struct {
	run                RunGeneration
	instanceID         string
	tunnelKey          string
	tunnelGen          string
	certFP             string
	enableSessionCache bool
	disableKeepAlives  bool
}

func (k transportGenKey) readHash() uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(k.instanceID); i++ {
		h ^= uint64(k.instanceID[i])
		h *= 1099511628211
	}
	return h ^ (h >> 32)
}

func (k transportGenKey) readShardIndex() uint64 {
	return k.readHash() & (instancePoolReadShards - 1)
}

type instanceReadEntry struct {
	hash uint64
	pool *instanceTransportPool
}

type instanceTransportPool struct {
	key          transportGenKey
	serverName   string
	sessionCache tls.ClientSessionCache
	cert         *tls.Certificate
	transport    *http.Transport
	invalidated  atomic.Bool
	dialState    atomic.Int32
	lastUsedNano atomic.Int64
	accessedNano atomic.Int64
	globalElem   *list.Element
}

func (pool *instanceTransportPool) isEverDialed() bool {
	return pool.dialState.Load() == poolDialStateEverDialed
}

func (pool *instanceTransportPool) beginDial() (tracked, ok bool) {
	for {
		cur := pool.dialState.Load()
		if cur == poolDialStateEverDialed {
			return false, true
		}
		if cur == poolDialStateEvicted || cur >= poolDialStateEverDialed-1 {
			return false, false
		}
		if pool.dialState.CompareAndSwap(cur, cur+1) {
			return true, true
		}
	}
}

func (pool *instanceTransportPool) markDialSucceeded() {
	pool.dialState.Store(poolDialStateEverDialed)
}

func (pool *instanceTransportPool) endDialFailed() bool {
	for {
		cur := pool.dialState.Load()
		if cur == poolDialStateEverDialed || cur == poolDialStateEvicted {
			return false
		}
		if cur <= 1 {
			if pool.dialState.CompareAndSwap(cur, poolDialStateEvicted) {
				return true
			}
			continue
		}
		if pool.dialState.CompareAndSwap(cur, cur-1) {
			return false
		}
	}
}

const (
	touchShardCount          = 64
	touchShardEvictThreshold = 160
	touchShardHardMax        = 4096
	touchShardSweepInterval  = 5 * time.Second
	touchShardSweepBudget    = 32
	touchMaxWorkers          = 64
	touchQueueLimit          = 4096
)

type touchKey struct {
	tenantID   string
	instanceID string
}

type touchShard struct {
	mu        sync.Mutex
	entries   map[touchKey]time.Time
	lastSweep time.Time
	_         [88]byte
}

type touchJob struct {
	tenantID   string
	instanceID string
}

type instanceProxy struct {
	o                     InstanceOptions
	proxy                 *httputil.ReverseProxy
	cookies               cookieCodec
	wsMu                  sync.Mutex
	ws                    map[string]int
	touched               [touchShardCount]touchShard
	touchQMu              sync.Mutex
	touchQ                []touchJob
	touchQHead            int
	touchQCount           int
	touchWorkers          int
	touchBusy             int
	epoch                 time.Time
	epochUnixNano         int64
	readShards            [instancePoolReadShards]atomic.Pointer[[]instanceReadEntry]
	poolMu                sync.RWMutex
	pools                 map[transportGenKey]*instanceTransportPool
	shardPools            [instancePoolReadShards][]instanceReadEntry
	dirtyReadShards       [instancePoolReadShards / 64]uint64
	poolsByInst           map[string]map[transportGenKey]*instanceTransportPool
	globalLRU             list.List
	lastLRUTouchNano      int64
	maxGlobal             int
	lastSweepNano         atomic.Int64
	hasPendingInvalidated atomic.Bool
	certCache             atomic.Pointer[cachedClientCert]
	monitor               streamMonitor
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
	if !route.validGrantLabel() {
		p.writeError(w, r, errs.New(errs.CodeUnauthenticated, "instance authorization changed"))
		return
	}
	route.TunnelGeneration = streamGeneration(p.o.Streams, route)
	route.hasTunnelGen = true
	if shouldTouchInstanceRequest(r) {
		p.touch(route, false)
	}
	proxyCtx, cancelCause := context.WithCancelCause(r.Context())
	defer cancelCause(nil)
	if isWebSocketUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
	}
	defer p.monitor.register(proxyCtx, cancelCause, route)()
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

const routeRecheckTimeout = 5 * time.Second

func recheckRoute(ctx context.Context, a Authorizer, streams StreamOpener, route Route) error {
	return recheckRouteWithDeadline(ctx, a, streams, route, time.Now().Add(routeRecheckTimeout))
}

func recheckRouteWithDeadline(ctx context.Context, a Authorizer, streams StreamOpener, route Route, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	checkCtx, cancel := context.WithDeadline(WithBinding(ctx, route), deadline)
	defer cancel()
	next, err := a.ReauthorizeSession(checkCtx, route.UserID, route.SessionID, route.InstanceID)
	if err != nil {
		return err
	}
	if err := checkCtx.Err(); err != nil {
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
	if !route.validGrantLabel() {
		p.writeError(w, r, errs.New(errs.CodeUnauthenticated, "instance authorization changed"))
		return
	}
	if err := p.sessionCookie(w.Header(), route); err != nil {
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

func shouldTouchInstanceRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	if isWebSocketUpgrade(r) || r.Method == http.MethodOptions || r.Method == http.MethodHead {
		return false
	}
	if isPassiveInstancePath(r.Method, r.URL.Path) {
		return false
	}
	if r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path && isPassiveInstancePath(r.Method, r.URL.RawPath) {
		return false
	}
	return true
}

func isPassiveInstancePath(method, p string) bool {
	if isPassiveNormalizedPath(method, p) {
		return true
	}
	alias := runtimePathAliases.Replace(p)
	for depth := 0; depth < 4; depth++ {
		if isPassiveNormalizedPath(method, alias) {
			return true
		}
		if !strings.Contains(alias, "%") {
			return false
		}
		decoded, err := url.PathUnescape(alias)
		if err != nil {
			return false
		}
		alias = runtimePathAliases.Replace(decoded)
	}
	return isPassiveNormalizedPath(method, alias)
}

func isPassiveNormalizedPath(method, p string) bool {
	clean := strings.ToLower(path.Clean("/" + p))
	under := func(prefix string) bool { return clean == prefix || strings.HasPrefix(clean, prefix+"/") }
	switch {
	case under("/.well-known"):
		return true
	case clean == "/api/auth/session",
		clean == "/api/auth/browser-session",
		under("/api/auth/websocket-ticket"),
		clean == "/oauth/token",
		clean == "/api/preview/tunnel",
		clean == "/api/project-favicon":
		return true
	case method == http.MethodGet && (clean == "/api/orchestration/shell" ||
		under("/api/orchestration/threads") ||
		clean == "/api/projects"):
		return true
	default:
		return false
	}
}

func touchShardIndex(tenantID, instanceID string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := range len(tenantID) {
		h ^= uint64(tenantID[i])
		h *= prime64
	}
	h ^= 0
	h *= prime64
	for i := range len(instanceID) {
		h ^= uint64(instanceID[i])
		h *= prime64
	}
	return h & (touchShardCount - 1)
}

func (s *touchShard) record(key touchKey, now time.Time, force bool) bool {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[touchKey]time.Time)
	}
	if last, ok := s.entries[key]; ok && !force && now.Sub(last) < activityInterval {
		s.mu.Unlock()
		return false
	}
	s.entries[key] = now
	if len(s.entries) > touchShardEvictThreshold {
		elapsed := now.Sub(s.lastSweep)
		if s.lastSweep.IsZero() || elapsed >= touchShardSweepInterval || elapsed < 0 {
			checked := 0
			deleted := 0
			for k, v := range s.entries {
				if now.Sub(v) > activityInterval {
					delete(s.entries, k)
					deleted++
				}
				checked++
				if checked >= touchShardSweepBudget {
					break
				}
			}
			if deleted == 0 || len(s.entries) <= touchShardEvictThreshold {
				s.lastSweep = now
			}
		}
		if len(s.entries) > touchShardHardMax {
			evicted := 0
			for k := range s.entries {
				if k == key {
					continue
				}
				delete(s.entries, k)
				evicted++
				if evicted >= 2 {
					break
				}
			}
		}
	}
	s.mu.Unlock()
	return true
}

func (p *instanceProxy) touch(route Route, force bool) {
	if p.o.Activity == nil || route.TenantID == "" {
		return
	}
	nowFn := p.o.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	key := touchKey{
		tenantID:   route.TenantID,
		instanceID: route.InstanceID,
	}
	shard := &p.touched[touchShardIndex(key.tenantID, key.instanceID)]
	if !shard.record(key, now, force) {
		return
	}
	p.enqueueTouch(touchJob{
		tenantID:   route.TenantID,
		instanceID: route.InstanceID,
	})
}

func (p *instanceProxy) enqueueTouch(job touchJob) {
	p.touchQMu.Lock()
	if p.touchQCount >= touchQueueLimit {
		p.touchQMu.Unlock()
		return
	}
	if p.touchQ == nil {
		p.touchQ = make([]touchJob, touchQueueLimit)
	}
	tail := (p.touchQHead + p.touchQCount) & (touchQueueLimit - 1)
	p.touchQ[tail] = job
	p.touchQCount++
	spawn := false
	if p.touchWorkers == 0 || (p.touchWorkers < touchMaxWorkers && p.touchBusy == p.touchWorkers) {
		p.touchWorkers++
		spawn = true
	}
	p.touchQMu.Unlock()
	if spawn {
		go p.runTouchWorker()
	}
}

func (p *instanceProxy) runTouchWorker() {
	busy := false
	exited := false
	defer func() {
		if exited {
			return
		}
		p.touchQMu.Lock()
		if busy {
			p.touchBusy--
		}
		p.touchWorkers--
		p.touchQMu.Unlock()
	}()
	for {
		p.touchQMu.Lock()
		if busy {
			p.touchBusy--
			busy = false
		}
		if p.touchQCount == 0 {
			p.touchWorkers--
			exited = true
			p.touchQMu.Unlock()
			return
		}
		job := p.touchQ[p.touchQHead]
		p.touchQ[p.touchQHead] = touchJob{}
		p.touchQHead = (p.touchQHead + 1) & (touchQueueLimit - 1)
		p.touchQCount--
		p.touchBusy++
		busy = true
		spawn := false
		if p.touchQCount > 0 && p.touchWorkers < touchMaxWorkers && p.touchBusy == p.touchWorkers {
			p.touchWorkers++
			spawn = true
		}
		p.touchQMu.Unlock()
		if spawn {
			go p.runTouchWorker()
		}

		p.execTouch(job)
	}
}

func (p *instanceProxy) execTouch(job touchJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.o.Activity.TouchActivity(ctx, job.tenantID, job.instanceID); err != nil && p.o.Logger != nil {
		p.o.Logger.Warn("record instance activity", "instance_id", job.instanceID, "error", err)
	}
}

func (p *instanceProxy) acquireWebSocket(id string) (func(), bool) {
	p.wsMu.Lock()
	defer p.wsMu.Unlock()
	if p.ws == nil {
		p.ws = map[string]int{}
	}
	if p.ws[id] >= p.o.MaxWebSockets {
		return nil, false
	}
	p.ws[id]++
	return func() {
		p.wsMu.Lock()
		defer p.wsMu.Unlock()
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

func (p *instanceProxy) markReadShardDirtyLocked(shard uint64) {
	p.dirtyReadShards[shard>>6] |= uint64(1) << (shard & 63)
}

func (p *instanceProxy) removePoolLocked(pool *instanceTransportPool) {
	if pool == nil {
		return
	}
	pool.invalidated.Store(true)
	if p.pools[pool.key] == pool {
		delete(p.pools, pool.key)
		shard := pool.key.readShardIndex()
		bucket := p.shardPools[shard]
		for i, item := range bucket {
			if item.pool == pool {
				last := len(bucket) - 1
				bucket[i] = bucket[last]
				bucket[last] = instanceReadEntry{}
				p.shardPools[shard] = bucket[:last]
				p.markReadShardDirtyLocked(shard)
				break
			}
		}
	}
	if pool.globalElem != nil {
		p.globalLRU.Remove(pool.globalElem)
		pool.globalElem = nil
	}
	if instPools := p.poolsByInst[pool.key.instanceID]; instPools != nil {
		if instPools[pool.key] == pool {
			delete(instPools, pool.key)
		}
		if len(instPools) == 0 {
			delete(p.poolsByInst, pool.key.instanceID)
		}
	}
}

func (p *instanceProxy) publishDirtyShardsLocked() {
	for wordIdx := range p.dirtyReadShards {
		mask := p.dirtyReadShards[wordIdx]
		if mask == 0 {
			continue
		}
		p.dirtyReadShards[wordIdx] = 0
		base := wordIdx * 64
		for mask != 0 {
			bit := bits.TrailingZeros64(mask)
			mask &= mask - 1
			idx := base + bit
			src := p.shardPools[idx]
			if len(src) == 0 {
				p.shardPools[idx] = nil
				p.readShards[idx].Store(nil)
				continue
			}
			cloned := slices.Clone(src)
			p.readShards[idx].Store(&cloned)
		}
	}
}

func (p *instanceProxy) evictPool(pool *instanceTransportPool) {
	if pool == nil {
		return
	}
	p.poolMu.Lock()
	p.removePoolLocked(pool)
	p.publishDirtyShardsLocked()
	p.poolMu.Unlock()
	pool.transport.CloseIdleConnections()
}

func (p *instanceProxy) InvalidateInstance(instanceID string) {
	if instanceID == "" {
		return
	}
	var stale []*instanceTransportPool
	p.poolMu.Lock()
	if instPools := p.poolsByInst[instanceID]; len(instPools) > 0 {
		stale = make([]*instanceTransportPool, 0, len(instPools))
		for _, pool := range instPools {
			stale = append(stale, pool)
		}
		for _, pool := range stale {
			p.removePoolLocked(pool)
		}
		delete(p.poolsByInst, instanceID)
		p.publishDirtyShardsLocked()
	}
	p.poolMu.Unlock()
	for _, pool := range stale {
		pool.transport.CloseIdleConnections()
	}
}

var emptyCertReqInfo tls.CertificateRequestInfo

func loadClientCertSnapshot(getCert func(*tls.CertificateRequestInfo) (*tls.Certificate, error), staticCert *tls.Certificate, cache *atomic.Pointer[cachedClientCert]) (*tls.Certificate, string) {
	var raw *tls.Certificate
	if getCert != nil {
		c, err := getCert(&emptyCertReqInfo)
		if err != nil || c == nil {
			return nil, ""
		}
		raw = c
	} else if len(staticCert.Certificate) > 0 {
		raw = staticCert
	} else {
		return nil, ""
	}
	if len(raw.Certificate) == 0 || len(raw.Certificate[0]) == 0 {
		cloned := *raw
		return &cloned, ""
	}
	leaf := raw.Certificate[0]
	if cached := cache.Load(); cached != nil && bytes.Equal(leaf, cached.leaf) {
		return cached.cert, cached.fp
	}
	cloned := *raw
	leafCopy := bytes.Clone(leaf)
	sum := sha256.Sum256(leafCopy)
	entry := &cachedClientCert{
		cert: &cloned,
		leaf: leafCopy,
		fp:   hex.EncodeToString(sum[:16]),
	}
	cache.Store(entry)
	return entry.cert, entry.fp
}

func (p *instanceProxy) transportGenKeyForWithGen(route Route, gen string, hasStreamGenProvider bool) (transportGenKey, *tls.Certificate) {
	tKey := route.tunnelKey()
	enableCache := true
	disableKeepAlives := false
	tunnelGen := ""
	if hasStreamGenProvider {
		if gen != "" {
			tunnelGen = gen
		} else {
			enableCache = false
			disableKeepAlives = true
		}
	}
	cert, certFP := loadClientCertSnapshot(p.o.GetClientCertificate, &p.o.ClientCert, &p.certCache)
	return transportGenKey{
		run:                route.Run,
		instanceID:         route.InstanceID,
		tunnelKey:          tKey,
		tunnelGen:          tunnelGen,
		certFP:             certFP,
		enableSessionCache: enableCache,
		disableKeepAlives:  disableKeepAlives,
	}, cert
}

func syntheticPoolServerName(key transportGenKey) string {
	tg := key.tunnelKey
	if key.disableKeepAlives {
		tg += ":peer"
	} else if key.tunnelGen != "" {
		tg += ":" + key.tunnelGen
	}
	identity := fmt.Sprintf("%q|%q|%q|%q|%q|%d|%d", key.instanceID, tg, key.certFP, key.run.OperationID, key.run.RuntimeID, key.run.MutationSeq, key.run.PolicyGeneration)
	h := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("og-%s.%s.internal", hex.EncodeToString(h[:8]), strings.ReplaceAll(key.instanceID, "_", "-"))
}

const (
	instancePoolIdleEvictAfter = 10 * time.Minute
	instancePoolSweepInterval  = time.Minute
	instancePoolTouchInterval  = time.Second
)

func (p *instanceProxy) monotonicNowNano() int64 {
	if p.epoch.IsZero() {
		return time.Now().UnixNano()
	}
	return p.epochUnixNano + int64(time.Since(p.epoch))
}

func (p *instanceProxy) monotonicLRUTouchNanoLocked() int64 {
	now := p.monotonicNowNano()
	if now < p.lastLRUTouchNano {
		now = p.lastLRUTouchNano
	}
	p.lastLRUTouchNano = now
	return now
}

func (p *instanceProxy) markPoolInvalidated(pool *instanceTransportPool) {
	pool.invalidated.Store(true)
	p.hasPendingInvalidated.Store(true)
}

func recordInstanceAccessedNanoFast(pool *instanceTransportPool, nowNano int64) {
	for {
		prev := pool.accessedNano.Load()
		if nowNano-prev < int64(instancePoolAccessGranularity) {
			return
		}
		if pool.accessedNano.CompareAndSwap(prev, nowNano) {
			return
		}
	}
}

func recordInstanceAccessedNano(pool *instanceTransportPool, nowNano int64) {
	for {
		prev := pool.accessedNano.Load()
		if nowNano <= prev {
			return
		}
		if pool.accessedNano.CompareAndSwap(prev, nowNano) {
			return
		}
	}
}

func effectiveInstanceLastUsedNano(pool *instanceTransportPool) int64 {
	return max(pool.lastUsedNano.Load(), pool.accessedNano.Load())
}

func (p *instanceProxy) touchPoolFrontLocked(pool *instanceTransportPool, touchNano int64) {
	eff := max(touchNano, pool.accessedNano.Load())
	if eff < p.lastLRUTouchNano {
		eff = p.lastLRUTouchNano
	}
	p.lastLRUTouchNano = eff
	pool.lastUsedNano.Store(eff)
	recordInstanceAccessedNano(pool, eff)
	if pool.globalElem != nil {
		p.globalLRU.MoveToFront(pool.globalElem)
	}
}

type instanceLRUSortEntry struct {
	pool  *instanceTransportPool
	ts    int64
	order int
}

func moveInstanceElemByTimestamp(l *list.List, elem *list.Element, ts int64) int {
	if elem == nil {
		return 0
	}
	if front := l.Front(); front != nil && front != elem {
		if ts >= front.Value.(*instanceTransportPool).lastUsedNano.Load() {
			l.MoveToFront(elem)
			return 0
		}
	}
	steps := 0
	cursor := elem.Prev()
	for cursor != nil && cursor.Value.(*instanceTransportPool).lastUsedNano.Load() <= ts {
		cursor = cursor.Prev()
		steps++
	}
	if cursor == nil {
		l.MoveToFront(elem)
	} else if cursor != elem.Prev() {
		l.MoveAfter(elem, cursor)
	}
	return steps
}

func (p *instanceProxy) promotePoolToTimestampLocked(pool *instanceTransportPool, ts int64) int {
	if ts > p.lastLRUTouchNano {
		p.lastLRUTouchNano = ts
	}
	pool.lastUsedNano.Store(ts)
	recordInstanceAccessedNano(pool, ts)
	return moveInstanceElemByTimestamp(&p.globalLRU, pool.globalElem, ts)
}

func (p *instanceProxy) rebuildGlobalLRULocked(clampMax int64) {
	n := p.globalLRU.Len()
	if n == 0 {
		return
	}
	entries := make([]instanceLRUSortEntry, 0, n)
	maxTS := p.lastLRUTouchNano
	for elem := p.globalLRU.Front(); elem != nil; elem = elem.Next() {
		pool := elem.Value.(*instanceTransportPool)
		last := pool.lastUsedNano.Load()
		ts := max(last, pool.accessedNano.Load())
		if clampMax > 0 && ts > clampMax {
			ts = clampMax
		}
		if ts < last {
			ts = last
		}
		pool.lastUsedNano.Store(ts)
		recordInstanceAccessedNano(pool, ts)
		if ts > maxTS {
			maxTS = ts
		}
		entries = append(entries, instanceLRUSortEntry{pool: pool, ts: ts, order: len(entries)})
	}
	p.lastLRUTouchNano = maxTS

	slices.SortFunc(entries, func(a, b instanceLRUSortEntry) int {
		if c := cmp.Compare(b.ts, a.ts); c != 0 {
			return c
		}
		return cmp.Compare(a.order, b.order)
	})

	p.globalLRU.Init()
	for _, entry := range entries {
		pool := entry.pool
		pool.globalElem = p.globalLRU.PushBack(pool)
	}
}

func (p *instanceProxy) evictLRUVictimLocked(touchNano int64) *instanceTransportPool {
	maxPromotions := p.globalLRU.Len()
	walkBudget := maxPromotions
	walkSteps := 0
	for range maxPromotions {
		back := p.globalLRU.Back()
		if back == nil {
			return nil
		}
		victim := back.Value.(*instanceTransportPool)
		if victim.invalidated.Load() {
			p.removePoolLocked(victim)
			return victim
		}
		last := victim.lastUsedNano.Load()
		acc := victim.accessedNano.Load()
		if acc > touchNano {
			acc = touchNano
		}
		if acc > last {
			if prev := back.Prev(); prev != nil && acc >= prev.Value.(*instanceTransportPool).lastUsedNano.Load() {
				walkSteps += p.promotePoolToTimestampLocked(victim, acc)
				if walkSteps > walkBudget {
					p.rebuildGlobalLRULocked(touchNano)
					break
				}
				continue
			}
		}
		p.removePoolLocked(victim)
		return victim
	}
	back := p.globalLRU.Back()
	if back == nil {
		return nil
	}
	victim := back.Value.(*instanceTransportPool)
	p.removePoolLocked(victim)
	return victim
}

func (p *instanceProxy) poolForWithGen(route Route, gen string, hasStreamGenProvider bool) *instanceTransportPool {
	key, cert := p.transportGenKeyForWithGen(route, gen, hasStreamGenProvider)
	nowNano := p.monotonicNowNano()
	keyHash := key.readHash()
	shard := keyHash & (instancePoolReadShards - 1)

	if bucket := p.readShards[shard].Load(); bucket != nil {
		for _, entry := range *bucket {
			if entry.hash == keyHash {
				cur := entry.pool
				if cur.key == key {
					if !cur.invalidated.Load() {
						last := cur.lastUsedNano.Load()
						if nowNano-last < int64(instancePoolTouchInterval) {
							recordInstanceAccessedNanoFast(cur, nowNano)
							p.maybeSweepIdlePools(nowNano)
							return cur
						}
					}
					break
				}
			}
		}
	}

	var stale []*instanceTransportPool
	p.poolMu.Lock()
	if p.pools == nil {
		p.pools = map[transportGenKey]*instanceTransportPool{}
	}
	if p.poolsByInst == nil {
		p.poolsByInst = map[string]map[transportGenKey]*instanceTransportPool{}
	}
	touchNano := p.monotonicLRUTouchNanoLocked()
	if cur := p.pools[key]; cur != nil {
		if !cur.invalidated.Load() {
			effLast := effectiveInstanceLastUsedNano(cur)
			if time.Duration(touchNano-effLast) <= instancePoolIdleEvictAfter {
				if touchNano-cur.lastUsedNano.Load() >= int64(instancePoolTouchInterval) {
					p.touchPoolFrontLocked(cur, touchNano)
				} else {
					recordInstanceAccessedNano(cur, touchNano)
				}
				p.poolMu.Unlock()
				p.maybeSweepIdlePools(touchNano)
				return cur
			}
		}
		p.removePoolLocked(cur)
		stale = append(stale, cur)
	}
	if instPools := p.poolsByInst[key.instanceID]; len(instPools) > 0 {
		var instStale []*instanceTransportPool
		for id, candidate := range instPools {
			rotated := id.certFP != key.certFP || id.tunnelGen != key.tunnelGen || id.tunnelKey != key.tunnelKey || id.disableKeepAlives != key.disableKeepAlives
			if rotated || candidate.invalidated.Load() || time.Duration(touchNano-effectiveInstanceLastUsedNano(candidate)) > instancePoolIdleEvictAfter {
				instStale = append(instStale, candidate)
			}
		}
		for _, candidate := range instStale {
			p.removePoolLocked(candidate)
			stale = append(stale, candidate)
		}
	}
	maxGlobal := p.maxGlobal
	if maxGlobal <= 0 {
		maxGlobal = instancePoolMaxGlobal
	}
	for len(p.pools) >= maxGlobal {
		victim := p.evictLRUVictimLocked(touchNano)
		if victim == nil {
			break
		}
		stale = append(stale, victim)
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
	pool.lastUsedNano.Store(touchNano)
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
	p.shardPools[shard] = append(p.shardPools[shard], instanceReadEntry{hash: keyHash, pool: pool})
	p.markReadShardDirtyLocked(shard)
	instPools := p.poolsByInst[key.instanceID]
	if instPools == nil {
		instPools = map[transportGenKey]*instanceTransportPool{}
		p.poolsByInst[key.instanceID] = instPools
	}
	instPools[key] = pool
	pool.globalElem = p.globalLRU.PushFront(pool)
	p.publishDirtyShardsLocked()
	p.poolMu.Unlock()
	for _, old := range stale {
		old.transport.CloseIdleConnections()
	}
	p.maybeSweepIdlePools(touchNano)
	return pool
}

func (p *instanceProxy) maybeSweepIdlePools(nowNano int64) {
	last := p.lastSweepNano.Load()
	if last == 0 {
		p.lastSweepNano.CompareAndSwap(0, nowNano)
		return
	}
	if nowNano-last < int64(instancePoolSweepInterval) {
		return
	}
	if !p.lastSweepNano.CompareAndSwap(last, nowNano) {
		return
	}
	if !p.hasPendingInvalidated.Load() {
		p.poolMu.RLock()
		back := p.globalLRU.Back()
		needsSweep := p.hasPendingInvalidated.Load()
		if !needsSweep && back != nil {
			tail := back.Value.(*instanceTransportPool)
			needsSweep = tail.invalidated.Load() ||
				time.Duration(nowNano-tail.lastUsedNano.Load()) > instancePoolIdleEvictAfter
		}
		p.poolMu.RUnlock()
		if !needsSweep {
			return
		}
	}
	var stale []*instanceTransportPool
	p.poolMu.Lock()
	if p.hasPendingInvalidated.Swap(false) {
		walkBudget := p.globalLRU.Len()
		walkSteps := 0
		needsRebuild := false
		for _, candidate := range p.pools {
			if candidate.invalidated.Load() {
				if stale == nil {
					stale = make([]*instanceTransportPool, 0, min(len(p.pools), 16))
				}
				p.removePoolLocked(candidate)
				stale = append(stale, candidate)
				continue
			}
			eff := effectiveInstanceLastUsedNano(candidate)
			if time.Duration(nowNano-eff) > instancePoolIdleEvictAfter {
				if stale == nil {
					stale = make([]*instanceTransportPool, 0, min(len(p.pools), 16))
				}
				p.removePoolLocked(candidate)
				stale = append(stale, candidate)
			} else if time.Duration(nowNano-candidate.lastUsedNano.Load()) > instancePoolIdleEvictAfter {
				if !needsRebuild {
					walkSteps += p.promotePoolToTimestampLocked(candidate, eff)
					if walkSteps > walkBudget {
						needsRebuild = true
					}
				}
			}
		}
		if needsRebuild {
			p.rebuildGlobalLRULocked(0)
		}
	} else {
		maxPromotions := p.globalLRU.Len()
		walkBudget := maxPromotions
		walkSteps := 0
		promotions := 0
		rebuilt := false
		for {
			elem := p.globalLRU.Back()
			if elem == nil {
				break
			}
			candidate := elem.Value.(*instanceTransportPool)
			if candidate.invalidated.Load() {
				if stale == nil {
					stale = make([]*instanceTransportPool, 0, min(len(p.pools), 16))
				}
				p.removePoolLocked(candidate)
				stale = append(stale, candidate)
				continue
			}
			last := candidate.lastUsedNano.Load()
			if time.Duration(nowNano-last) <= instancePoolIdleEvictAfter {
				break
			}
			eff := max(last, candidate.accessedNano.Load())
			if time.Duration(nowNano-eff) <= instancePoolIdleEvictAfter {
				if rebuilt || promotions >= maxPromotions {
					break
				}
				promotions++
				walkSteps += p.promotePoolToTimestampLocked(candidate, eff)
				if walkSteps > walkBudget {
					p.rebuildGlobalLRULocked(0)
					rebuilt = true
				}
				continue
			}
			if stale == nil {
				stale = make([]*instanceTransportPool, 0, min(len(p.pools), 16))
			}
			p.removePoolLocked(candidate)
			stale = append(stale, candidate)
		}
	}
	p.publishDirtyShardsLocked()
	p.poolMu.Unlock()
	for _, old := range stale {
		old.transport.CloseIdleConnections()
	}
}

func (p *instanceProxy) verifyPoolGeneration(pool *instanceTransportPool, route Route) bool {
	if pool.key.run != route.Run || pool.key.instanceID != route.InstanceID {
		return false
	}
	if pool.invalidated.Load() {
		return false
	}
	if _, curFP := loadClientCertSnapshot(p.o.GetClientCertificate, &p.o.ClientCert, &p.certCache); curFP != pool.key.certFP {
		p.markPoolInvalidated(pool)
		return false
	}
	if gp, ok := p.o.Streams.(StreamGenerationProvider); ok && !pool.key.disableKeepAlives {
		tKey := route.tunnelKey()
		if tKey != pool.key.tunnelKey || gp.StreamGeneration(tKey) != pool.key.tunnelGen {
			p.markPoolInvalidated(pool)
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
	_, hasStreamGen := p.o.Streams.(StreamGenerationProvider)
	gen := route.TunnelGeneration
	if !route.hasTunnelGen {
		gen = streamGeneration(p.o.Streams, route)
		if p.o.Authorizer != nil && gen != route.TunnelGeneration {
			return nil, errTransportGenerationInvalidated
		}
	}
	pool := p.poolForWithGen(route, gen, hasStreamGen)
	resp, err := pool.transport.RoundTrip(req)
	if err != nil {
		if pool.invalidated.Load() {
			p.evictPool(pool)
		}
		return nil, err
	}
	if pool.invalidated.Load() {
		p.evictPool(pool)
	}
	return resp, nil
}

var errTransportGenerationInvalidated = errors.New("instance transport generation invalidated")

func (p *instanceProxy) dialWithPool(ctx context.Context, pool *instanceTransportPool, _, _ string) (net.Conn, error) {
	tracked := false
	succeeded := false
	if pool != nil {
		var ok bool
		tracked, ok = pool.beginDial()
		if !ok {
			return nil, errTransportGenerationInvalidated
		}
		defer func() {
			if tracked && !succeeded && pool.endDialFailed() {
				p.evictPool(pool)
			}
		}()
	}
	route, ok := ctx.Value(routeKey{}).(Route)
	if !ok {
		return nil, fmt.Errorf("missing instance route")
	}
	if pool != nil && (pool.invalidated.Load() || pool.key.run != route.Run || pool.key.instanceID != route.InstanceID) {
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
		ServerName:         pool.serverName,
		ClientSessionCache: pool.sessionCache,
	}
	if pool.cert != nil {
		tlsCfg.Certificates = []tls.Certificate{*pool.cert}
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
	if pool != nil {
		pool.markDialSucceeded()
		succeeded = true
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
		var revoked *streamRevokedError
		if errors.As(context.Cause(ctx), &revoked) {
			return revoked
		}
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
	if e.Code == errs.CodeInternal && p.o.Logger != nil {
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
