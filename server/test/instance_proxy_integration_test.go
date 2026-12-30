//go:build integration

package test

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

const (
	envDomain     = "env.opengent.test"
	previewDomain = "preview.opengent.test"
)

func startFakeForward(t *testing.T, np *nodePlatform) string {
	addr, _ := startClosableFakeForward(t, np)
	return addr
}

func startClosableFakeForward(t *testing.T, np *nodePlatform) (string, func()) {
	t.Helper()
	var (
		mu    sync.Mutex
		conns = map[net.Conn]struct{}{}
	)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			hj, _ := w.(http.Hijacker)
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			mu.Lock()
			conns[conn] = struct{}{}
			mu.Unlock()
			defer func() {
				mu.Lock()
				delete(conns, conn)
				mu.Unlock()
				_ = conn.Close()
			}()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			_, _ = io.Copy(conn, rw)
			return
		}
		cookies := []string{}
		for _, c := range r.Cookies() {
			cookies = append(cookies, c.Name+"="+c.Value)
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Header.Get("Range") != "" {
			w.Header().Set("Access-Control-Expose-Headers", "etag, content-range")
			w.Header().Set("Content-Range", "bytes 512-1023/1024")
			w.WriteHeader(http.StatusPartialContent)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path": r.URL.Path, "query": r.URL.RawQuery, "host": r.Host, "authorization": r.Header.Get("Authorization"),
			"platform_auth": r.Header.Get("X-OpenGent-Authorization"), "range": r.Header.Get("Range"), "cookies": cookies,
			"proto": r.Header.Get("X-Forwarded-Proto"), "xff": r.Header.Get("X-Forwarded-For"),
			"sni": r.TLS.ServerName, "alpn": r.TLS.NegotiatedProtocol, "forwarded_host": r.Header.Get("X-Forwarded-Host"),
		})
	}))
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: np.built.CA.Pool(),
		NextProtos: []string{runtimeagent.PreviewALPN, "http/1.1"},
	}
	srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
		runtimeagent.PreviewALPN: func(_ *http.Server, c *tls.Conn, h http.Handler) {
			_ = (&http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}).Serve(&oneConnListener{conn: c})
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	closeActive := func() {
		mu.Lock()
		defer mu.Unlock()
		for conn := range conns {
			_ = conn.Close()
		}
	}
	return srv.Listener.Addr().String(), closeActive
}

func startGateway(t *testing.T, lp *lifecyclePlatform) *httptest.Server {
	return startGatewayWithReauthorizeInterval(t, lp, 0)
}

func startGatewayWithReauthorizeInterval(t *testing.T, lp *lifecyclePlatform, interval time.Duration) *httptest.Server {
	t.Helper()
	cfg := &config.Gateway{
		HTTP: config.GatewayHTTP{
			ControlPlaneURL: "http://127.0.0.1:1", EnvDomain: envDomain, PreviewDomain: previewDomain, PublicScheme: "https",
			AllowedOrigins: []string{"https://opengent.test", "t3code://app"},
		},
		Auth: config.GatewayAuth{SigningKey: testConfig().Auth.SigningKey},
	}
	h, err := gatewayapp.GatewayHandler(cfg, gatewayapp.GatewayDeps{
		DB: db, Hub: lp.hub, CA: lp.built.CA, WebSocketReauthorizeInterval: interval,
	}, discard)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func gwRequest(t *testing.T, srv *httptest.Server, method, host, path string, header map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	req.Host = host
	for k, v := range header {
		req.Header.Set(k, v)
	}
	cl := *srv.Client()
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp, body
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestInstanceProxy(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.forward = startFakeForward(t, lp.nodePlatform)
	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "proxied", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	gw := startGateway(t, lp)
	host := id + "." + envDomain
	platform := func(token string) map[string]string {
		return map[string]string{"X-OpenGent-Authorization": "Bearer " + token}
	}

	hdr := platform(w.memberA)
	hdr["Authorization"] = "Bearer t3-session"
	hdr["Cookie"] = "og_gw=platform-cookie; t3_pref=dark"
	resp, body := gwRequest(t, gw, http.MethodGet, host, "/api/orchestration?og_ticket=tkt&x=1", hdr)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner request: %d %v", resp.StatusCode, body)
	}
	cookies, _ := body["cookies"].([]any)
	if body["path"] != "/api/orchestration" || body["query"] != "x=1" || body["host"] != host || body["authorization"] != "Bearer t3-session" ||
		body["platform_auth"] != "" || len(cookies) != 1 || cookies[0] != "t3_pref=dark" || body["proto"] != "https" {
		t.Fatalf("runtime saw platform credentials or a rewritten request: %v", body)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("instance responses must carry nosniff")
	}
	eventually(t, "last_active_at recorded", func() bool { return lp.instance(w.memberA, id).str("last_active_at") != "" })

	for name, token := range map[string]string{"tenant admin": w.adminA, "super admin": w.super, "other tenant": w.memberB, "auditor": w.auditorA} {
		if resp, body := gwRequest(t, gw, http.MethodGet, host, "/", platform(token)); resp.StatusCode != http.StatusNotFound || errCode(body) != "NOT_FOUND" {
			t.Fatalf("%s must not enter the instance: %d %v", name, resp.StatusCode, body)
		}
	}
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/", nil); resp.StatusCode != http.StatusUnauthorized || errCode(body) != "UNAUTHENTICATED" {
		t.Fatalf("no credentials: %d %v", resp.StatusCode, body)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", platform("forged")); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged token: %d", resp.StatusCode)
	}
	if resp, _ := gwRequest(t, gw, http.MethodGet, "ins_nonexistent."+envDomain, "/", platform(w.memberA)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown instance: %d", resp.StatusCode)
	}

	headerTokens := func(values []string) map[string]bool {
		out := map[string]bool{}
		for _, raw := range values {
			for tok := range strings.SplitSeq(raw, ",") {
				if trimmed := strings.ToLower(strings.TrimSpace(tok)); trimmed != "" {
					out[trimmed] = true
				}
			}
		}
		return out
	}

	pre := map[string]string{"Origin": "t3code://app", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-opengent-authorization, range"}
	resp, _ = gwRequest(t, gw, http.MethodOptions, host, "/api/rpc", pre)
	allowedTokens := headerTokens(resp.Header.Values("Access-Control-Allow-Headers"))
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "t3code://app" ||
		!allowedTokens["x-opengent-authorization"] {
		t.Fatalf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	for _, h := range []string{"traceparent", "b3", "x-t3-orchestration-protocol", "dpop", "range"} {
		if !allowedTokens[h] {
			t.Fatalf("preflight must allow exact token %s: %v", h, resp.Header.Values("Access-Control-Allow-Headers"))
		}
	}
	pre["Origin"] = "https://evil.example"
	if resp, _ := gwRequest(t, gw, http.MethodOptions, host, "/api/rpc", pre); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("preflight from an unknown origin: %d", resp.StatusCode)
	}
	hdr = platform(w.memberA)
	hdr["Origin"] = "https://opengent.test"
	if resp, _ := gwRequest(t, gw, http.MethodGet, host, "/", hdr); resp.Header.Get("Access-Control-Allow-Origin") != "https://opengent.test" ||
		len(resp.Header.Values("Access-Control-Allow-Origin")) != 1 ||
		len(resp.Header.Values("Access-Control-Allow-Credentials")) != 1 ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("cors headers must replace the runtime's wildcard: %v", resp.Header)
	}
	hdr = platform(w.memberA)
	hdr["Origin"] = "https://opengent.test"
	hdr["Range"] = "bytes=-512"
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/api/fs/read", hdr); resp.StatusCode != http.StatusPartialContent ||
		body["range"] != "bytes=-512" ||
		resp.Header.Get("Access-Control-Allow-Origin") != "https://opengent.test" ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "true" ||
		resp.Header.Get("Content-Range") != "bytes 512-1023/1024" ||
		!headerTokens(resp.Header.Values("Access-Control-Expose-Headers"))["etag"] ||
		!headerTokens(resp.Header.Values("Access-Control-Expose-Headers"))["content-range"] {
		t.Fatalf("range proxy must forward Range and preserve Content-Range + Expose-Headers: status=%d hdr=%v body=%v", resp.StatusCode, resp.Header, body)
	}

	conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: "+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nX-OpenGent-Authorization: Bearer "+w.memberA+"\r\n\r\n")
	br := bufio.NewReader(conn)
	line, _ := br.ReadString('\n')
	if !strings.Contains(line, "101") {
		t.Fatalf("websocket upgrade: %q", line)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	_, _ = io.WriteString(conn, "ping-through-the-tunnel")
	buf := make([]byte, len("ping-through-the-tunnel"))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping-through-the-tunnel" {
		t.Fatalf("websocket echo: %q %v", buf, err)
	}

	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/", platform(w.memberA)); resp.StatusCode != http.StatusConflict || errCode(body) != "INSTANCE_STOPPED" {
		t.Fatalf("stopped instance: %d %v", resp.StatusCode, body)
	}
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+mustUserID(t, c, w.memberA), nil, bearer(w.adminA), h), http.StatusNoContent, "")
	if resp, body := gwRequest(t, gw, http.MethodGet, host, "/", platform(w.memberA)); resp.StatusCode != http.StatusForbidden || errCode(body) != "PERMISSION_DENIED" {
		t.Fatalf("removed member: %d %v", resp.StatusCode, body)
	}
}

type oneConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	mu   sync.Mutex
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.done == nil {
		l.done = make(chan struct{})
	}
	done := l.done
	l.mu.Unlock()
	var c net.Conn
	l.once.Do(func() { c = &closeNotifyConn{Conn: l.conn, done: done} })
	if c != nil {
		return c, nil
	}
	<-done
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error { return nil }

func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *closeNotifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

func expectConnClosed(t *testing.T, conn net.Conn, r *bufio.Reader, wait time.Duration, msg string) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(wait))
	var ne net.Error
	if _, err := r.ReadByte(); err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("%s: %v", msg, err)
	}
}
