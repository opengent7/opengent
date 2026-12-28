package gateway

import (
	"bytes"
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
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
	"sync/atomic"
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

const (
	previewPoolMaxPerInstance = 64
	previewPoolMaxGlobal      = 1024
)

type previewInstGenSig struct {
	run               RunGeneration
	tunnelKey         string
	tunnelGen         string
	certFP            string
	disableKeepAlives bool
}

type previewInstPortKey struct {
	instanceID string
	port       int
}

type previewTransportGenKey struct {
	run                RunGeneration
	instanceID         string
	port               int
	tunnelKey          string
	tunnelGen          string
	certFP             string
	enableSessionCache bool
	disableKeepAlives  bool
}

func (k previewTransportGenKey) instGenSig() previewInstGenSig {
	return previewInstGenSig{
		run:               k.run,
		tunnelKey:         k.tunnelKey,
		tunnelGen:         k.tunnelGen,
		certFP:            k.certFP,
		disableKeepAlives: k.disableKeepAlives,
	}
}

func (k previewTransportGenKey) instPortKey() previewInstPortKey {
	return previewInstPortKey{instanceID: k.instanceID, port: k.port}
}

type previewInstPoolSet struct {
	genSig previewInstGenSig
	pools  map[previewTransportGenKey]*previewTransportPool
	lru    list.List
}

type previewTransportPool struct {
	key          previewTransportGenKey
	transport    *http.Transport
	sessionCache tls.ClientSessionCache
	cert         *tls.Certificate
	invalidated  atomic.Bool
	everDialed   atomic.Bool
	lastUsedNano atomic.Int64
	globalElem   *list.Element
	instElem     *list.Element
}

type previewProxy struct {
	o               PreviewOptions
	proxy           *httputil.ReverseProxy
	cookies         cookieCodec
	errs            *instanceProxy
	mu              sync.Mutex
	ws              map[string]int
	poolMu          sync.RWMutex
	pools           map[previewTransportGenKey]*previewTransportPool
	poolsByInstPort map[previewInstPortKey]*previewTransportPool
	poolsByInst     map[string]*previewInstPoolSet
	globalLRU       list.List
	maxPerInst      int
	maxGlobal       int
	certCache       atomic.Pointer[cachedClientCert]
	lastSweepNano   atomic.Int64
	monitor         streamMonitor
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
		o:               o,
		cookies:         cookieCodec{key: o.CookieKey},
		errs:            &instanceProxy{o: InstanceOptions{Logger: o.Logger, Translator: o.Translator}},
		ws:              map[string]int{},
		pools:           map[previewTransportGenKey]*previewTransportPool{},
		poolsByInstPort: map[previewInstPortKey]*previewTransportPool{},
		poolsByInst:     map[string]*previewInstPoolSet{},
		maxPerInst:      previewPoolMaxPerInstance,
		maxGlobal:       previewPoolMaxGlobal,
		monitor: streamMonitor{
			interval:   o.WebSocketReauthorizeInterval,
			authorizer: o.Authorizer,
			streams:    o.Streams,
			logger:     o.Logger,
			logMsg:     "closing unauthorized preview stream",
		},
	}
	p.lastSweepNano.Store(time.Now().UnixNano())
	p.proxy = &httputil.ReverseProxy{
		Rewrite:       p.rewrite,
		Transport:     roundTripperFunc(p.roundTrip),
		FlushInterval: -1,
		BufferPool:    sharedProxyBufferPool,
		ModifyResponse: func(resp *http.Response) error {
			stripGatewayCookie(resp.Header)
			if resp.Request != nil {
				ctx := resp.Request.Context()
				var revoked *streamRevokedError
				if errors.As(context.Cause(ctx), &revoked) {
					return revoked
				}
				if route, ok := ctx.Value(previewRouteKey{}).(previewRoute); ok && route.RefreshCookie && resp.StatusCode < http.StatusBadRequest {
					if err := recheckRoute(ctx, p.o.Authorizer, p.o.Streams, route.Route); err != nil {
						p.InvalidateInstance(route.InstanceID)
						return err
					}
					if err := p.sessionCookie(resp.Header, route.Route, route.port); err != nil {
						return err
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
			var revoked *streamRevokedError
			if errors.As(context.Cause(r.Context()), &revoked) {
				if route, ok := r.Context().Value(previewRouteKey{}).(previewRoute); ok {
					p.InvalidateInstance(route.InstanceID)
				}
				p.errs.writeError(w, r.WithContext(context.WithoutCancel(r.Context())), errs.From(revoked.err))
				return
			}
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
		p.InvalidateInstance(id)
		p.errs.writeError(w, r, errs.New(errs.CodeUnauthenticated, "instance authorization changed"))
		return
	}
	route.TunnelGeneration = streamGeneration(p.o.Streams, route)
	route.hasTunnelGen = true
	ctx, cancelCause := context.WithCancelCause(r.Context())
	defer cancelCause(nil)
	if isWebSocketUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.errs.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
	}
	defer p.monitor.register(ctx, cancelCause, route)()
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
		route, err := owner(p.o.Authorizer.AuthorizeToken(r.Context(), c.AccessToken, id, true))
		if err != nil {
			p.InvalidateInstance(id)
			return Route{}, err
		}
		return route, nil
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
		p.InvalidateInstance(id)
		if errs.From(err).Code == errs.CodeUnauthenticated {
			p.clearCookie(w)
		}
		return Route{}, err
	}
	if !bound.SameAccess(route) || bound.Version != route.Version || bound.Run != route.Run || bound.TokenExpires != route.TokenExpires {
		p.InvalidateInstance(id)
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

func (p *previewProxy) removePoolLocked(pool *previewTransportPool) {
	if pool == nil {
		return
	}
	pool.invalidated.Store(true)
	if p.pools[pool.key] == pool {
		delete(p.pools, pool.key)
	}
	pk := pool.key.instPortKey()
	if p.poolsByInstPort[pk] == pool {
		delete(p.poolsByInstPort, pk)
	}
	if pool.globalElem != nil {
		p.globalLRU.Remove(pool.globalElem)
		pool.globalElem = nil
	}
	if instSet := p.poolsByInst[pool.key.instanceID]; instSet != nil {
		if instSet.pools[pool.key] == pool {
			delete(instSet.pools, pool.key)
		}
		if pool.instElem != nil {
			instSet.lru.Remove(pool.instElem)
			pool.instElem = nil
		}
		if len(instSet.pools) == 0 {
			delete(p.poolsByInst, pool.key.instanceID)
		}
	}
}

func (p *previewProxy) evictPool(pool *previewTransportPool) {
	if pool == nil {
		return
	}
	p.poolMu.Lock()
	p.removePoolLocked(pool)
	p.poolMu.Unlock()
	pool.transport.CloseIdleConnections()
}

func (p *previewProxy) InvalidateInstance(instanceID string) {
	if instanceID == "" {
		return
	}
	var stale []*previewTransportPool
	p.poolMu.Lock()
	if instSet := p.poolsByInst[instanceID]; instSet != nil && len(instSet.pools) > 0 {
		stale = make([]*previewTransportPool, 0, len(instSet.pools))
		for _, pool := range instSet.pools {
			stale = append(stale, pool)
		}
		for _, pool := range stale {
			p.removePoolLocked(pool)
		}
		delete(p.poolsByInst, instanceID)
	}
	p.poolMu.Unlock()
	for _, pool := range stale {
		pool.transport.CloseIdleConnections()
	}
}

func (p *previewProxy) clientCertSnapshot() (*tls.Certificate, string) {
	var raw *tls.Certificate
	if p.o.GetClientCertificate != nil {
		c, err := p.o.GetClientCertificate(&emptyCertReqInfo)
		if err != nil || c == nil {
			return nil, ""
		}
		raw = c
	} else if len(p.o.ClientCert.Certificate) > 0 {
		raw = &p.o.ClientCert
	} else {
		return nil, ""
	}
	if len(raw.Certificate) == 0 || len(raw.Certificate[0]) == 0 {
		cloned := *raw
		return &cloned, ""
	}
	leaf := raw.Certificate[0]
	if cached := p.certCache.Load(); cached != nil && bytes.Equal(leaf, cached.leaf) {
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
	p.certCache.Store(entry)
	return entry.cert, entry.fp
}

func (p *previewProxy) transportGenKeyForWithGen(route previewRoute, gen string, hasStreamGenProvider bool) (previewTransportGenKey, *tls.Certificate) {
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
	cert, certFP := p.clientCertSnapshot()
	return previewTransportGenKey{
		run:                route.Run,
		instanceID:         route.InstanceID,
		port:               route.port,
		tunnelKey:          tKey,
		tunnelGen:          tunnelGen,
		certFP:             certFP,
		enableSessionCache: enableCache,
		disableKeepAlives:  disableKeepAlives,
	}, cert
}

func (p *previewProxy) poolFor(route previewRoute) *previewTransportPool {
	gp, ok := p.o.Streams.(StreamGenerationProvider)
	var gen string
	if ok {
		gen = gp.StreamGeneration(route.tunnelKey())
	}
	return p.poolForWithGen(route, gen, ok)
}

func (p *previewProxy) poolForWithGen(route previewRoute, gen string, hasStreamGenProvider bool) *previewTransportPool {
	key, cert := p.transportGenKeyForWithGen(route, gen, hasStreamGenProvider)
	nowNano := time.Now().UnixNano()

	var stale []*previewTransportPool
	p.poolMu.Lock()
	if cur := p.pools[key]; cur != nil && !cur.invalidated.Load() {
		last := cur.lastUsedNano.Load()
		if time.Duration(nowNano-last) <= instancePoolIdleEvictAfter {
			if nowNano-last >= int64(instancePoolTouchInterval) {
				cur.lastUsedNano.Store(nowNano)
			}
			if cur.globalElem != nil {
				p.globalLRU.MoveToFront(cur.globalElem)
			}
			if instSet := p.poolsByInst[key.instanceID]; instSet != nil && cur.instElem != nil {
				instSet.lru.MoveToFront(cur.instElem)
			}
			p.poolMu.Unlock()
			p.maybeSweepIdlePools(nowNano)
			return cur
		}
	}
	if p.pools == nil {
		p.pools = map[previewTransportGenKey]*previewTransportPool{}
	}
	if p.poolsByInstPort == nil {
		p.poolsByInstPort = map[previewInstPortKey]*previewTransportPool{}
	}
	if p.poolsByInst == nil {
		p.poolsByInst = map[string]*previewInstPoolSet{}
	}
	maxPerInst := p.maxPerInst
	if maxPerInst <= 0 {
		maxPerInst = previewPoolMaxPerInstance
	}
	maxGlobal := p.maxGlobal
	if maxGlobal <= 0 {
		maxGlobal = previewPoolMaxGlobal
	}
	sig := key.instGenSig()
	if instSet := p.poolsByInst[key.instanceID]; instSet != nil {
		if instSet.genSig != sig {
			for _, candidate := range instSet.pools {
				stale = append(stale, candidate)
			}
			for _, candidate := range stale {
				p.removePoolLocked(candidate)
			}
		} else if existing := p.poolsByInstPort[key.instPortKey()]; existing != nil && existing.key != key {
			p.removePoolLocked(existing)
			stale = append(stale, existing)
		}
	}
	if cur := p.pools[key]; cur != nil && !cur.invalidated.Load() {
		if time.Duration(nowNano-cur.lastUsedNano.Load()) > instancePoolIdleEvictAfter {
			p.removePoolLocked(cur)
			stale = append(stale, cur)
		} else {
			cur.lastUsedNano.Store(nowNano)
			if cur.globalElem != nil {
				p.globalLRU.MoveToFront(cur.globalElem)
			}
			if instSet := p.poolsByInst[key.instanceID]; instSet != nil && cur.instElem != nil {
				instSet.lru.MoveToFront(cur.instElem)
			}
			p.poolMu.Unlock()
			for _, old := range stale {
				old.transport.CloseIdleConnections()
			}
			p.maybeSweepIdlePools(nowNano)
			return cur
		}
	}
	instSet := p.poolsByInst[key.instanceID]
	if instSet == nil {
		instSet = &previewInstPoolSet{
			genSig: sig,
			pools:  map[previewTransportGenKey]*previewTransportPool{},
		}
		p.poolsByInst[key.instanceID] = instSet
	} else {
		instSet.genSig = sig
	}
	for len(instSet.pools) >= maxPerInst {
		back := instSet.lru.Back()
		if back == nil {
			break
		}
		victim := back.Value.(*previewTransportPool)
		p.removePoolLocked(victim)
		stale = append(stale, victim)
	}
	for len(p.pools) >= maxGlobal {
		back := p.globalLRU.Back()
		if back == nil {
			break
		}
		victim := back.Value.(*previewTransportPool)
		p.removePoolLocked(victim)
		stale = append(stale, victim)
	}
	if p.poolsByInst[key.instanceID] == nil {
		instSet = &previewInstPoolSet{
			genSig: sig,
			pools:  map[previewTransportGenKey]*previewTransportPool{},
		}
		p.poolsByInst[key.instanceID] = instSet
	}
	var cache tls.ClientSessionCache
	if key.enableSessionCache {
		cache = tls.NewLRUClientSessionCache(32)
	}
	pool := &previewTransportPool{
		key:          key,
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
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       5 * time.Minute,
		ResponseHeaderTimeout: 300 * time.Second,
	}
	p.pools[key] = pool
	p.poolsByInstPort[key.instPortKey()] = pool
	instSet.pools[key] = pool
	pool.instElem = instSet.lru.PushFront(pool)
	pool.globalElem = p.globalLRU.PushFront(pool)
	p.poolMu.Unlock()
	for _, old := range stale {
		old.transport.CloseIdleConnections()
	}
	p.maybeSweepIdlePools(nowNano)
	return pool
}

func (p *previewProxy) maybeSweepIdlePools(nowNano int64) {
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
	var stale []*previewTransportPool
	p.poolMu.Lock()
	for _, candidate := range p.pools {
		if candidate.invalidated.Load() || time.Duration(nowNano-candidate.lastUsedNano.Load()) > instancePoolIdleEvictAfter {
			stale = append(stale, candidate)
		}
	}
	for _, candidate := range stale {
		p.removePoolLocked(candidate)
	}
	p.poolMu.Unlock()
	for _, old := range stale {
		old.transport.CloseIdleConnections()
	}
}

func (p *previewProxy) verifyPoolGeneration(pool *previewTransportPool, route previewRoute) bool {
	if pool.key.run != route.Run || pool.key.instanceID != route.InstanceID || pool.key.port != route.port {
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
		if tKey != pool.key.tunnelKey || gp.StreamGeneration(tKey) != pool.key.tunnelGen {
			pool.invalidated.Store(true)
			return false
		}
	}
	return true
}

func (p *previewProxy) roundTrip(req *http.Request) (*http.Response, error) {
	route, ok := req.Context().Value(previewRouteKey{}).(previewRoute)
	if !ok {
		return nil, fmt.Errorf("missing preview route")
	}
	_, hasStreamGen := p.o.Streams.(StreamGenerationProvider)
	gen := route.TunnelGeneration
	if !route.hasTunnelGen {
		gen = streamGeneration(p.o.Streams, route.Route)
		if p.o.Authorizer != nil && gen != route.TunnelGeneration {
			return nil, errTransportGenerationInvalidated
		}
	}
	pool := p.poolForWithGen(route, gen, hasStreamGen)
	if !p.verifyPoolGeneration(pool, route) {
		p.evictPool(pool)
		return nil, errTransportGenerationInvalidated
	}
	if p.o.Authorizer != nil {
		if err := recheckRoute(req.Context(), p.o.Authorizer, p.o.Streams, route.Route); err != nil {
			p.InvalidateInstance(route.InstanceID)
			return nil, err
		}
	}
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

func (p *previewProxy) dialWithPool(ctx context.Context, pool *previewTransportPool, _, _ string) (conn net.Conn, err error) {
	defer func() {
		if err != nil && pool != nil && !pool.everDialed.Load() {
			p.evictPool(pool)
		}
	}()
	route, ok := ctx.Value(previewRouteKey{}).(previewRoute)
	if !ok {
		return nil, fmt.Errorf("missing preview route")
	}
	if pool != nil && (pool.invalidated.Load() || pool.key.run != route.Run || pool.key.instanceID != route.InstanceID || pool.key.port != route.port) {
		return nil, errTransportGenerationInvalidated
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := p.o.Streams.OpenStream(octx, route.tunnelKey(), route.InstanceID, ForwardPort)
	if err != nil {
		return nil, fmt.Errorf("open preview forwarding stream: %w", err)
	}
	if pool != nil && !p.verifyPoolGeneration(pool, route) {
		_ = raw.Close()
		return nil, errTransportGenerationInvalidated
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		ServerName:         runtimeagent.PreviewServerName(route.port),
		NextProtos:         []string{runtimeagent.PreviewALPN},
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	}
	if pool != nil {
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
		return nil, fmt.Errorf("handshake preview forwarding stream: %w", err)
	}
	if pool != nil && !p.verifyPoolGeneration(pool, route) {
		_ = tc.Close()
		return nil, errTransportGenerationInvalidated
	}
	if tc.ConnectionState().NegotiatedProtocol != runtimeagent.PreviewALPN {
		_ = tc.Close()
		return nil, fmt.Errorf("the instance runtime does not support port previews; upgrade the instance")
	}
	if p.o.Authorizer != nil {
		if err := recheckRoute(octx, p.o.Authorizer, p.o.Streams, route.Route); err != nil {
			_ = tc.Close()
			p.InvalidateInstance(route.InstanceID)
			return nil, err
		}
	}
	if pool != nil {
		pool.everDialed.Store(true)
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
