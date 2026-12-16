package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

// rfc6265BrowserCookieName implements the permissive RFC 6265 §5.2 browser Set-Cookie name parser.
// Any Set-Cookie header that a browser would store under a protected cookie name MUST be stripped by Gateway.
func rfc6265BrowserCookieName(raw string) (string, bool) {
	pair, _, _ := strings.Cut(raw, ";")
	name, _, hasEq := strings.Cut(pair, "=")
	if !hasEq {
		return "", false
	}
	trimmed := strings.Trim(name, " \t")
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

type stubStreamOpener struct {
	addr string
}

func (s stubStreamOpener) OpenStream(ctx context.Context, _, _ string, _ uint32) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", s.addr)
}

type stubRouteAuthorizer struct {
	route       Route
	ticketCalls int
	tokenCalls  int
	sessCalls   int
	wakeFlags   []bool
	mu          sync.Mutex
}

func (a *stubRouteAuthorizer) AuthorizeToken(_ context.Context, token, instanceID string, wake bool) (Route, error) {
	a.mu.Lock()
	a.tokenCalls++
	a.wakeFlags = append(a.wakeFlags, wake)
	a.mu.Unlock()
	if token != "valid-access-token" {
		return Route{}, errs.New(errs.CodeUnauthenticated, "bad token")
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *stubRouteAuthorizer) AuthorizeTicket(_ context.Context, ticket, instanceID string, wake bool) (Route, error) {
	a.mu.Lock()
	a.ticketCalls++
	a.wakeFlags = append(a.wakeFlags, wake)
	a.mu.Unlock()
	if ticket != "ogt_valid_ticket" {
		return Route{}, errs.New(errs.CodeUnauthenticated, "bad ticket")
	}
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *stubRouteAuthorizer) AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, _ int, wake bool) (Route, error) {
	return a.AuthorizeTicket(ctx, ticket, instanceID, wake)
}

func (a *stubRouteAuthorizer) AuthorizeSession(_ context.Context, _, _, instanceID string, wake bool) (Route, error) {
	a.mu.Lock()
	a.sessCalls++
	a.wakeFlags = append(a.wakeFlags, wake)
	a.mu.Unlock()
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

func (a *stubRouteAuthorizer) ReauthorizeSession(_ context.Context, _, _, instanceID string) (Route, error) {
	r := a.route
	r.InstanceID = instanceID
	return r, nil
}

type plainConn struct{ net.Conn }

type handshakeListener struct{ net.Listener }

func (l handshakeListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tc, ok := c.(*tls.Conn); ok {
		if err := tc.Handshake(); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return plainConn{Conn: c}, nil
}

func startTLSBackend(t *testing.T, alpn []string, handler http.Handler) (string, tls.Certificate) {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("Test Gateway Invariants CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := ca.IssueServer([]string{"localhost"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	clientCert := instanceCert(t, ca, ids.New(ids.Instance))

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(rawLn, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		NextProtos:   alpn,
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(handshakeListener{Listener: tlsLn}) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = tlsLn.Close()
	})
	return rawLn.Addr().String(), clientCert
}

// Differential wire-security verifier for Set-Cookie stripping and request credential scrubbing
// exercising real httputil.ReverseProxy over TLS 1.3 on BOTH NewInstanceProxy and NewPreviewProxy.
func TestFormalGatewayWireCookieAndCredentialInvariants(t *testing.T) {
	instID := ids.New(ids.Instance)
	envHost := instID + ".env.example.com"
	previewHost := "5173-" + instID + ".preview.example.com"
	now := time.Unix(1_800_000_000, 0)
	gwKey := DeriveCookieKey([]byte("gateway-invariant-seed-0123456789"))
	pvKey := DerivePreviewCookieKey([]byte("gateway-invariant-seed-0123456789"))
	gwCookie := cookieCodec{key: gwKey}.encode(sessionClaims{
		InstanceID: instID, UserID: "usr_owner", SessionID: "ses_1", Expires: now.Add(SessionTTL).Unix(),
	})
	pvCookie := cookieCodec{key: pvKey}.encode(sessionClaims{
		InstanceID: instID, UserID: "usr_owner", SessionID: "ses_1", Port: 5173, Expires: now.Add(SessionTTL).Unix(),
	})

	adversarialSetCookies := []string{
		"og_gw=forged; Path=/",
		"OG_GW=forged; Path=/",
		"og_gw = forged; Domain=env.example.com; Path=/",
		"\tog_gw\t=forged; Path=/",
		"og_gw=forged with spaces; Path=/",
		`og_gw="unclosed; Path=/`,
		"og_gw=forged; Max-Age=notanumber",
		"og_pv=forged; Path=/",
		"OG_PV=forged; Path=/",
		"  og_pv = forged; Path=/",
		"og_pv=forged value with space; Path=/",
		`og_pv="unclosed; Path=/`,
		"=nameless; Path=/",
		"; og_pv=smuggled",
		"og_pv",
		"og_gw",
		"t3=ok; Path=/",
		"app_session=hello world; Path=/",
	}

	type observedReq struct {
		platformAuth string
		query        string
		cookieHeader string
		upgradeHdr   string
	}
	var mu sync.Mutex
	var lastSeen observedReq

	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastSeen = observedReq{
			platformAuth: r.Header.Get(AuthorizationHeader),
			query:        r.URL.RawQuery,
			cookieHeader: strings.Join(r.Header.Values("Cookie"), "; "),
			upgradeHdr:   r.Header.Get("Upgrade"),
		}
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		for _, sc := range adversarialSetCookies {
			w.Header().Add("Set-Cookie", sc)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})

	instAddr, clientCert := startTLSBackend(t, []string{"http/1.1"}, backend)
	prevAddr, _ := startTLSBackend(t, []string{runtimeagent.PreviewALPN}, backend)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authzStub := &stubRouteAuthorizer{route: Route{TenantID: "tnt_1", UserID: "usr_owner", SessionID: "ses_1"}}

	instProxy := NewInstanceProxy(InstanceOptions{
		Logger:         logger,
		EnvDomain:      "env.example.com",
		Authorizer:     authzStub,
		Streams:        stubStreamOpener{addr: instAddr},
		ClientCert:     clientCert,
		AllowedOrigins: []string{"https://app.example.com"},
		PublicScheme:   "https",
		CookieKey:      gwKey,
		Now:            func() time.Time { return now },
	})
	prevProxy := NewPreviewProxy(PreviewOptions{
		Logger:        logger,
		PreviewDomain: "preview.example.com",
		Authorizer:    authzStub,
		Streams:       stubStreamOpener{addr: prevAddr},
		ClientCert:    clientCert,
		PublicScheme:  "https",
		CookieKey:     pvKey,
		Now:           func() time.Time { return now },
	})

	for _, tc := range []struct {
		name    string
		handler http.Handler
		host    string
		cookie  string
	}{
		{"instanceProxy", instProxy, envHost, "og_gw=" + gwCookie + "; og_pv=" + pvCookie + "; app=1"},
		{"previewProxy", prevProxy, previewHost, "og_pv=" + pvCookie + "; og_gw=" + gwCookie + "; app=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/page?keep=1&og_ticket=ogt_secret_ticket", nil)
			req.Header.Set("Origin", "https://evil.example.com")
			req.Header.Set("Cookie", tc.cookie)
			req.Header.Set(AuthorizationHeader, "Bearer valid-access-token")
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}

			mu.Lock()
			got := lastSeen
			mu.Unlock()
			if got.platformAuth != "" {
				t.Errorf("upstream received %s = %q", AuthorizationHeader, got.platformAuth)
			}
			if strings.Contains(got.query, "og_ticket") || got.query != "keep=1" {
				t.Errorf("upstream query = %q, want keep=1 without og_ticket", got.query)
			}
			if strings.Contains(got.cookieHeader, "og_gw") || strings.Contains(got.cookieHeader, "og_pv") {
				t.Errorf("upstream Cookie header leaked gateway cookies: %q", got.cookieHeader)
			}
			if !strings.Contains(got.cookieHeader, "app=1") {
				t.Errorf("upstream Cookie header lost benign cookie: %q", got.cookieHeader)
			}
			if got.upgradeHdr != "" {
				t.Errorf("upstream received unexpected Upgrade header: %q", got.upgradeHdr)
			}

			// Differential oracle check on every Set-Cookie returned to the browser.
			var sawT3, sawAppSession bool
			for _, sc := range rec.Header().Values("Set-Cookie") {
				if name, ok := rfc6265BrowserCookieName(sc); ok {
					if strings.EqualFold(name, SessionCookie) || strings.EqualFold(name, PreviewCookie) {
						t.Errorf("Set-Cookie fail-open violation: browser oracle parses %q as %q", sc, name)
					}
				}
				if sc == "t3=ok; Path=/" {
					sawT3 = true
				}
				if sc == "app_session=hello world; Path=/" {
					sawAppSession = true
				}
			}
			if !sawT3 || !sawAppSession {
				t.Errorf("benign cookies were unexpectedly stripped: got %v", rec.Header().Values("Set-Cookie"))
			}
			if tc.name == "instanceProxy" && rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("disallowed origin leaked ACAO=%q", rec.Header().Get("Access-Control-Allow-Origin"))
			}
		})
	}
}

// Exhaustive upgrade matrix over Method × Connection × Upgrade verifying RFC 9110, D-038,
// og_ticket redemption, non-WebSocket upgrade rejection, /mcp ban, and previewCrossOrigin.
func TestFormalGatewayUpgradeAndPreviewSecurityMatrix(t *testing.T) {
	instID := ids.New(ids.Instance)
	envHost := instID + ".env.example.com"
	previewHost := "5173-" + instID + ".preview.example.com"
	now := time.Unix(1_800_000_000, 0)
	gwKey := DeriveCookieKey([]byte("upgrade-matrix-seed-0123456789abc"))
	pvKey := DerivePreviewCookieKey([]byte("upgrade-matrix-seed-0123456789abc"))
	gwCookie := cookieCodec{key: gwKey}.encode(sessionClaims{
		InstanceID: instID, UserID: "usr_owner", SessionID: "ses_1", Expires: now.Add(SessionTTL).Unix(),
	})

	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch}
	connections := []string{"", "keep-alive", "Upgrade", "keep-alive, upgrade", "UPGRADE"}
	upgrades := []string{"", "websocket", "WebSocket", "h2c", "websocket, h2c", "TLS/1.2"}

	var upstreamHits int
	var hitsMu sync.Mutex
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsMu.Lock()
		upstreamHits++
		hitsMu.Unlock()
		if isWebSocketUpgrade(r) {
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = rw.Flush()
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	instAddr, clientCert := startTLSBackend(t, []string{"http/1.1"}, backend)
	prevAddr, _ := startTLSBackend(t, []string{runtimeagent.PreviewALPN}, backend)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	authzStub := &stubRouteAuthorizer{route: Route{TenantID: "tnt_1", UserID: "usr_owner", SessionID: "ses_1"}}
	mcpStub := fakeMCPAuthorizer{allowed: true, routes: map[string]Route{"ogt_mcp": {InstanceID: instID, TenantID: "tnt_1", UserID: "usr_owner"}}}
	instProxy := NewInstanceProxy(InstanceOptions{
		Logger:       logger,
		EnvDomain:    "env.example.com",
		Authorizer:   authzStub,
		MCP:          mcpStub,
		Streams:      stubStreamOpener{addr: instAddr},
		ClientCert:   clientCert,
		PublicScheme: "https",
		CookieKey:    gwKey,
		Now:          func() time.Time { return now },
	})
	prevProxy := NewPreviewProxy(PreviewOptions{
		Logger:        logger,
		PreviewDomain: "preview.example.com",
		Authorizer:    authzStub,
		Streams:       stubStreamOpener{addr: prevAddr},
		ClientCert:    clientCert,
		PublicScheme:  "https",
		CookieKey:     pvKey,
		Now:           func() time.Time { return now },
	})

	for _, method := range methods {
		for _, connHdr := range connections {
			for _, upgHdr := range upgrades {
				makeReq := func(host, path string) *http.Request {
					r := httptest.NewRequest(method, "https://"+host+path, nil)
					if connHdr != "" {
						r.Header.Set("Connection", connHdr)
					}
					if upgHdr != "" {
						r.Header.Set("Upgrade", upgHdr)
					}
					return r
				}

				r := makeReq(envHost, "/api")
				wantWS := method == http.MethodGet &&
					(connHdr == "Upgrade" || connHdr == "keep-alive, upgrade" || connHdr == "UPGRADE") &&
					(upgHdr == "websocket" || upgHdr == "WebSocket")
				wantHasUpgradeReq := (connHdr == "Upgrade" || connHdr == "keep-alive, upgrade" || connHdr == "UPGRADE") && upgHdr != ""
				wantHasUpgradeHdr := upgHdr != ""

				if got := isWebSocketUpgrade(r); got != wantWS {
					t.Fatalf("isWebSocketUpgrade(%s, Conn=%q, Upg=%q) = %v, want %v", method, connHdr, upgHdr, got, wantWS)
				}
				if got := hasUpgradeRequest(r); got != wantHasUpgradeReq {
					t.Fatalf("hasUpgradeRequest(%s, Conn=%q, Upg=%q) = %v, want %v", method, connHdr, upgHdr, got, wantHasUpgradeReq)
				}

				// Invariant A: og_ticket MUST ONLY redeem on true GET WebSocket upgrades.
				ip := instProxy.(*instanceProxy)
				_, ticketErr := ip.authorize(httptest.NewRecorder(), r, instID, Credentials{Ticket: "ogt_valid_ticket"})
				if (ticketErr == nil) != wantWS {
					t.Errorf("og_ticket authorize(%s, Conn=%q, Upg=%q): err=%v, wantAllow=%v", method, connHdr, upgHdr, ticketErr, wantWS)
				}

				// Invariant B: D-038 og_gw cookie MUST deny all writes AND all upgrade requests/headers.
				wantCookieAllow := (method == http.MethodGet || method == http.MethodHead) && !wantHasUpgradeReq && !wantHasUpgradeHdr
				_, sessErr := ip.authorize(httptest.NewRecorder(), r, instID, Credentials{Session: gwCookie})
				if (sessErr == nil) != wantCookieAllow {
					t.Errorf("og_gw authorize(%s, Conn=%q, Upg=%q): err=%v, wantAllow=%v", method, connHdr, upgHdr, sessErr, wantCookieAllow)
				}

				// Invariant C: Non-WebSocket protocol upgrades (e.g. h2c, POST+Upgrade:websocket, multi-token)
				// MUST be blocked before reaching upstream even with valid AccessToken on BOTH instance and preview proxies.
				if wantHasUpgradeReq && !wantWS {
					hitsMu.Lock()
					before := upstreamHits
					hitsMu.Unlock()

					for _, target := range []struct {
						name string
						h    http.Handler
						host string
					}{
						{"instance", instProxy, envHost},
						{"preview", prevProxy, previewHost},
					} {
						req := makeReq(target.host, "/api")
						req.Header.Set(AuthorizationHeader, "Bearer valid-access-token")
						rec := httptest.NewRecorder()
						target.h.ServeHTTP(rec, req)
						if rec.Code != http.StatusForbidden {
							t.Errorf("%s non-WS upgrade(%s, Conn=%q, Upg=%q) status = %d, want 403", target.name, method, connHdr, upgHdr, rec.Code)
						}
					}

					hitsMu.Lock()
					after := upstreamHits
					hitsMu.Unlock()
					if after != before {
						t.Errorf("non-WS upgrade(%s, Conn=%q, Upg=%q) reached upstream!", method, connHdr, upgHdr)
					}
				}

				// Invariant D: /mcp MUST reject EVERY upgrade request or Upgrade header with 404.
				if wantHasUpgradeReq || wantHasUpgradeHdr {
					mcpReq := makeReq(envHost, "/mcp")
					_, mcpErr := ip.authorizeMCP(httptest.NewRecorder(), mcpReq, instID, Credentials{AccessToken: "valid-access-token"}, mcpEndpoint)
					if errs.From(mcpErr).Code != errs.CodeNotFound {
						t.Errorf("/mcp upgrade(%s, Conn=%q, Upg=%q) code = %q, want NOT_FOUND", method, connHdr, upgHdr, errs.From(mcpErr).Code)
					}
				}
			}
		}
	}

	// Invariant E: previewCrossOriginForScheme verifies scheme, host, and origin syntax.
	for _, tc := range []struct {
		name   string
		scheme string
		origin string
		want   bool // true = cross-origin (blocked)
	}{
		{"matching https origin", "https", "https://" + previewHost, false},
		{"downgraded http origin on https proxy", "https", "http://" + previewHost, true},
		{"javascript scheme smuggling", "https", "javascript://" + previewHost, true},
		{"ws scheme smuggling", "https", "ws://" + previewHost, true},
		{"userinfo in origin", "https", "https://user@" + previewHost, true},
		{"path in origin", "https", "https://" + previewHost + "/evil", true},
		{"query in origin", "https", "https://" + previewHost + "?a=1", true},
		{"fragment in origin", "https", "https://" + previewHost + "#x", true},
		{"trailing dot mismatch", "https", "https://" + previewHost + ".", true},
		{"opaque null origin", "https", "null", true},
		{"local http dev matching http", "http", "http://" + previewHost, false},
		{"local http dev rejecting https", "http", "https://" + previewHost, true},
	} {
		t.Run("previewOrigin/"+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "https://"+previewHost+"/save", nil)
			r.Header.Set("Origin", tc.origin)
			if got := previewCrossOriginForScheme(r, tc.scheme); got != tc.want {
				t.Fatalf("previewCrossOriginForScheme(origin=%q, scheme=%q) = %v, want %v", tc.origin, tc.scheme, got, tc.want)
			}
		})
	}

	// Invariant F: previewProxy.session enforces GET/HEAD, guards empty CookieKey, and sets Cache-Control: no-store.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "https://"+previewHost+previewSessionPath+"?og_ticket=ogt_valid_ticket", nil)
		rec := httptest.NewRecorder()
		prevProxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("preview session %s status = %d, want 404", method, rec.Code)
		}
	}
	noKeyPreview := NewPreviewProxy(PreviewOptions{
		Logger: logger, PreviewDomain: "preview.example.com", Authorizer: authzStub, PublicScheme: "https",
	})
	rec := httptest.NewRecorder()
	noKeyPreview.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://"+previewHost+previewSessionPath+"?og_ticket=ogt_valid_ticket", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("preview session without CookieKey status = %d, want 404", rec.Code)
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec = httptest.NewRecorder()
		prevProxy.ServeHTTP(rec, httptest.NewRequest(method, "https://"+previewHost+previewSessionPath+"?og_ticket=ogt_valid_ticket", nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("preview session %s: status=%d cache-control=%q", method, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
}

// Host routing invariant: FQDN trailing dot(s), uppercase, and port suffixes MUST route to their
// respective isolated proxy and NEVER fall through to the Control Plane.
func TestFormalGatewayHostRoutingTrailingDotAndCaseInvariants(t *testing.T) {
	var cpHits, instHits, prevHits, mkHits int
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cpHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer cp.Close()
	cpURL, _ := url.Parse(cp.URL)

	h, err := NewHandler(Options{
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ControlPlane:  cpURL,
		EnvDomain:     "Env.Example.COM.",
		Instances:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { instHits++; w.WriteHeader(http.StatusTeapot) }),
		PreviewDomain: "Preview.Example.COM.",
		Previews:      http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { prevHits++; w.WriteHeader(http.StatusAccepted) }),
		ModelKeyHost:  "LLM.Example.COM.",
		ModelKeys:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { mkHits++; w.WriteHeader(http.StatusCreated) }),
	})
	if err != nil {
		t.Fatal(err)
	}

	instID := ids.New(ids.Instance)
	for _, host := range []string{
		instID + ".env.example.com",
		instID + ".env.example.com.",
		instID + ".env.example.com..",
		strings.ToUpper(instID) + ".ENV.EXAMPLE.COM.",
		instID + ".env.example.com.:443",
		strings.Replace(instID, "_", "-", 1) + ".ENV.EXAMPLE.COM.:8443",
	} {
		rec := serve(h, http.MethodGet, "https://"+host+"/api/v1/projects", nil)
		if rec.Code != http.StatusTeapot {
			t.Errorf("env host %q fell through: status=%d, want 418", host, rec.Code)
		}
		ip := &instanceProxy{o: InstanceOptions{EnvDomain: "Env.Example.COM."}}
		if got := ip.instanceID(host); got != instID {
			t.Errorf("instanceID(%q) = %q, want %q", host, got, instID)
		}
	}

	for _, host := range []string{
		"5173-" + instID + ".preview.example.com",
		"5173-" + instID + ".preview.example.com.",
		"5173-" + strings.ToUpper(instID) + ".PREVIEW.EXAMPLE.COM.:443",
		"5173-" + strings.Replace(instID, "_", "-", 1) + ".preview.example.com.",
	} {
		rec := serve(h, http.MethodGet, "https://"+host+"/api/v1/projects", nil)
		if rec.Code != http.StatusAccepted {
			t.Errorf("preview host %q fell through: status=%d, want 202", host, rec.Code)
		}
		pp := &previewProxy{o: PreviewOptions{PreviewDomain: "Preview.Example.COM."}}
		if port, id := pp.target(host); port != 5173 || id != instID {
			t.Errorf("preview target(%q) = (%d, %q), want (5173, %q)", host, port, id, instID)
		}
	}

	for _, host := range []string{"llm.example.com", "llm.example.com.", "LLM.EXAMPLE.COM.:443"} {
		rec := serve(h, http.MethodGet, "https://"+host+"/api/v1/projects", nil)
		if rec.Code != http.StatusCreated {
			t.Errorf("model key host %q fell through: status=%d, want 201", host, rec.Code)
		}
	}

	if cpHits != 0 {
		t.Fatalf("control plane received %d requests from isolated domains", cpHits)
	}
	if instHits != 6 || prevHits != 4 || mkHits != 3 {
		t.Fatalf("unexpected hit counts: inst=%d prev=%d mk=%d", instHits, prevHits, mkHits)
	}
}

// Path confinement, query cleaning, base.User scrubbing, and error-log scrubbing invariants for /p/.
func TestFormalCredentialProxyPathQueryAndLogInvariants(t *testing.T) {
	baseWithUser, _ := url.Parse("https://secret-user:secret-pass@api.example.com/v1")
	u, ok := joinUnder(baseWithUser, "chat/completions")
	if !ok {
		t.Fatal("joinUnder rejected valid relative path")
	}
	if u.User != nil {
		t.Fatalf("joinUnder failed to clear base.User: %v", u.User)
	}
	if u.Path != "/v1/chat/completions" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatalf("joinUnder unexpected URL: %s", u.String())
	}

	rootBase, _ := url.Parse("https://api.example.com")
	for _, bad := range []string{
		"../secret",
		"a/../b",
		"./x",
		"a\\b",
		"a%5cb",
		"a%5Cb",
		"a\x00b",
		"a%00b",
		"/leading-slash",
		"//evil.example.com/p",
	} {
		if got, ok := joinUnder(baseWithUser, bad); ok {
			t.Errorf("joinUnder(baseWithUser, %q) unexpectedly succeeded: %s", bad, got)
		}
		if got, ok := joinUnder(rootBase, bad); ok {
			t.Errorf("joinUnder(rootBase, %q) unexpectedly succeeded: %s", bad, got)
		}
	}
	if _, ok := joinUnder(nil, "chat"); ok {
		t.Error("joinUnder(nil, ...) unexpectedly succeeded")
	}

	// Real ReverseProxy wire verification: semicolon query params cleaned, backslash rejected,
	// and unreachable upstream logs scrub full URL / query secrets.
	gotQuery := make(chan string, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery <- r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	e := newCredEnv(t, upstream, true)

	// Send raw HTTP request over TLS with semicolon-polluted query string and verify ReverseProxy cleans it.
	rawConn, err := tls.Dial("tcp", e.srv.Listener.Addr().String(), e.client.Transport.(*http.Transport).TLSClientConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rawConn.Close() }()
	_ = rawConn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(rawConn, "GET /p/mdp_1/chat/completions?stream=true&a=1;injected=2 HTTP/1.1\r\nHost: credentials.test\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(rawConn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("semicolon query request status = %d", resp.StatusCode)
	}
	q := <-gotQuery
	if strings.Contains(q, ";") || strings.Contains(q, "injected") || !strings.Contains(q, "stream=true") {
		t.Fatalf("upstream received uncleaned query %q (expected stream=true without semicolon param)", q)
	}

	// Verify encoded backslash (%5c) and NUL (%00) are rejected with 400 and never reach upstream.
	for _, rawPath := range []string{"/p/mdp_1/a%5cb", "/p/mdp_1/a%5Cb", "/p/mdp_1/a%00b", "/p/mdp_1//evil"} {
		conn, err := tls.Dial("tcp", e.srv.Listener.Addr().String(), e.client.Transport.(*http.Transport).TLSClientConfig)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.WriteString(conn, "GET "+rawPath+" HTTP/1.1\r\nHost: credentials.test\r\nConnection: close\r\n\r\n")
		r, err := http.ReadResponse(bufio.NewReader(conn), nil)
		_ = conn.Close()
		if err != nil {
			t.Fatalf("%s: read response: %v", rawPath, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", rawPath, r.StatusCode)
		}
	}

	// Verify unreachable upstream error logs NEVER leak query string or full URL.
	closedUpstream := httptest.NewTLSServer(http.NotFoundHandler())
	closedUpstream.Close()
	e2 := newCredEnv(t, closedUpstream, true)
	const secretQueryVal = "super-sensitive-query-secret-999"
	resp2, err := e2.client.Get(e2.srv.URL + "/p/mdp_1/chat/completions?api_key=" + secretQueryVal)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusBadGateway {
		t.Fatalf("closed upstream status = %d, want 502", resp2.StatusCode)
	}
	eventually(t, func() bool { return strings.Contains(e2.logs.String(), "model provider unreachable") })
	logs := e2.logs.String()
	if strings.Contains(logs, secretQueryVal) || strings.Contains(logs, "chat/completions") {
		t.Fatalf("unreachable error log leaked URL or query string:\n%s", logs)
	}
	if !bytes.Contains([]byte(logs), []byte("host=")) {
		t.Fatalf("unreachable error log missing sanitized host:\n%s", logs)
	}
}

// TestInstanceAndPreviewStripIdenticalPlatformCredentials 校验实例转发与预览转发两条独立路径
// 对平台凭据（X-OpenGent-Authorization、og_ticket、og_gw、og_pv）执行完全等价的剥离契约，
// 同时保留业务请求头、业务 Cookie 与业务查询参数。
func TestInstanceAndPreviewStripIdenticalPlatformCredentials(t *testing.T) {
	instID := ids.New(ids.Instance)
	instP := &instanceProxy{o: InstanceOptions{PublicScheme: "https"}}
	prevP := &previewProxy{o: PreviewOptions{PublicScheme: "https"}}

	cases := []struct {
		name           string
		rawURL         string
		cookies        string
		platformAuth   string
		customAuth     string
		wantQuery      string
		wantCookiePart string
	}{
		{
			name:           "strips all platform credentials while preserving user auth and app cookies",
			rawURL:         "/api/v1/items?og_ticket=secret_ticket_1&keep=yes&foo=bar",
			cookies:        "og_gw=secret_gw; og_pv=secret_pv; app_session=keep_me",
			platformAuth:   "Bearer platform-jwt-secret",
			customAuth:     "Bearer app-user-token",
			wantQuery:      "foo=bar&keep=yes",
			wantCookiePart: "app_session=keep_me",
		},
		{
			name:           "case-insensitive cookie names and duplicate og_ticket params are all stripped",
			rawURL:         "/ws?og_ticket=t1&og_ticket=t2&tab=1",
			cookies:        "OG_GW=upper_gw; Og_Pv=mixed_pv; theme=dark",
			platformAuth:   "Bearer platform-jwt-2",
			customAuth:     "",
			wantQuery:      "tab=1",
			wantCookiePart: "theme=dark",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buildReq := func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "https://env.example.com"+tc.rawURL, nil)
				r.Header.Set(AuthorizationHeader, tc.platformAuth)
				r.Header.Set("X-OpenGent-Trial-Id", "spoofed_trial_1")
				r.Header.Set("X-OpenGent-Trial-Run", "spoofed_run_1")
				if tc.customAuth != "" {
					r.Header.Set("Authorization", tc.customAuth)
				}
				r.Header.Set("Cookie", tc.cookies)
				return r
			}

			inInst := buildReq()
			inInst = inInst.WithContext(context.WithValue(inInst.Context(), routeKey{}, Route{InstanceID: instID}))
			prInst := &httputil.ProxyRequest{In: inInst, Out: inInst.Clone(inInst.Context())}
			instP.rewrite(prInst)

			inPrev := buildReq()
			inPrev = inPrev.WithContext(context.WithValue(inPrev.Context(), previewRouteKey{}, previewRoute{
				Route: Route{InstanceID: instID},
				port:  5173,
			}))
			prPrev := &httputil.ProxyRequest{In: inPrev, Out: inPrev.Clone(inPrev.Context())}
			prevP.rewrite(prPrev)

			for label, out := range map[string]*http.Request{"instance": prInst.Out, "preview": prPrev.Out} {
				if got := out.Header.Get(AuthorizationHeader); got != "" {
					t.Errorf("%s: leaked %s=%q", label, AuthorizationHeader, got)
				}
				if got := out.Header.Get("X-OpenGent-Trial-Id"); got != "" {
					t.Errorf("%s: leaked X-OpenGent-Trial-Id=%q", label, got)
				}
				if got := out.Header.Get("X-OpenGent-Trial-Run"); got != "" {
					t.Errorf("%s: leaked X-OpenGent-Trial-Run=%q", label, got)
				}
				if out.URL.Query().Has(TicketParam) {
					t.Errorf("%s: leaked %s in query %q", label, TicketParam, out.URL.RawQuery)
				}
				if out.URL.RawQuery != tc.wantQuery {
					t.Errorf("%s: query = %q, want %q", label, out.URL.RawQuery, tc.wantQuery)
				}
				if got := out.Header.Get("Authorization"); got != tc.customAuth {
					t.Errorf("%s: Authorization = %q, want %q", label, got, tc.customAuth)
				}
				cookieHdr := out.Header.Get("Cookie")
				if strings.Contains(strings.ToLower(cookieHdr), strings.ToLower(SessionCookie)+"=") ||
					strings.Contains(strings.ToLower(cookieHdr), strings.ToLower(PreviewCookie)+"=") {
					t.Errorf("%s: leaked platform cookie in %q", label, cookieHdr)
				}
				if !strings.Contains(cookieHdr, tc.wantCookiePart) {
					t.Errorf("%s: lost app cookie %q in %q", label, tc.wantCookiePart, cookieHdr)
				}
			}

			// Verify both paths produce identical stripped credential state.
			if prInst.Out.Header.Get("Cookie") != prPrev.Out.Header.Get("Cookie") {
				t.Errorf("cookie parity mismatch: instance=%q preview=%q",
					prInst.Out.Header.Get("Cookie"), prPrev.Out.Header.Get("Cookie"))
			}
			if prInst.Out.URL.RawQuery != prPrev.Out.URL.RawQuery {
				t.Errorf("query parity mismatch: instance=%q preview=%q",
					prInst.Out.URL.RawQuery, prPrev.Out.URL.RawQuery)
			}
		})
	}
}
