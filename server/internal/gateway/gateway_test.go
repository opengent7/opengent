package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/objectstore"
)

type seen struct {
	Path, Host, XFF, RealIP, Forwarded, Proto, Query string
}

func newGateway(t *testing.T, mutate func(*Options)) (http.Handler, *bytes.Buffer) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(seen{
			Path: r.URL.Path, Host: r.Host, XFF: r.Header.Get("X-Forwarded-For"),
			RealIP: r.Header.Get("X-Real-Ip"), Forwarded: r.Header.Get("Forwarded"),
			Proto: r.Header.Get("X-Forwarded-Proto"), Query: r.URL.RawQuery,
		})
	}))
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	var logs bytes.Buffer
	o := Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil)), ControlPlane: u}
	if mutate != nil {
		mutate(&o)
	}
	h, err := NewHandler(o)
	if err != nil {
		t.Fatal(err)
	}
	return h, &logs
}

func serve(h http.Handler, method, target string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "203.0.113.7:40000"
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAPIProxy(t *testing.T) {
	h, logs := newGateway(t, nil)
	rec := serve(h, http.MethodGet, "https://opengent.test/api/v1/projects?page_size=5", func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "10.0.0.1")
		r.Header.Set("X-Real-Ip", "10.0.0.2")
		r.Header.Set("Forwarded", "for=10.0.0.3")
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var got seen
	_ = json.NewDecoder(rec.Body).Decode(&got)
	if got.Path != "/api/v1/projects" || got.Query != "page_size=5" || got.Host != "opengent.test" || got.XFF != "203.0.113.7" || got.RealIP != "" || got.Forwarded != "" {
		t.Fatalf("upstream saw %+v", got)
	}
	if rec.Header().Get("Strict-Transport-Security") == "" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("security headers missing: %v", rec.Header())
	}
	if !strings.Contains(logs.String(), `"path":"/api/v1/projects"`) || strings.Contains(logs.String(), "page_size") {
		t.Fatalf("access log must record the path without the query: %s", logs.String())
	}
}

func TestAPIProxyControlPlaneDown(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1")
	h, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: u})
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(h, http.MethodGet, "/api/v1/healthz", nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "UNAVAILABLE") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAPIProxyResponseHeaderTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	p := apiProxy(u, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	transport := p.Transport.(*http.Transport)
	transport.ResponseHeaderTimeout = 50 * time.Millisecond
	t.Cleanup(transport.CloseIdleConnections)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	start := time.Now()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || time.Since(start) >= time.Second {
		t.Fatalf("got status %d after %s", rec.Code, time.Since(start))
	}
}

func TestAPIProxyResponseHeaderTimeoutAllowsSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	t.Cleanup(upstream.Close)
	u, _ := url.Parse(upstream.URL)
	p := apiProxy(u, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	transport := p.Transport.(*http.Transport)
	transport.ResponseHeaderTimeout = 50 * time.Millisecond
	t.Cleanup(transport.CloseIdleConnections)

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/events", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "data: first\n\ndata: second\n\n" {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
}

func TestInstallFiles(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "install-node.sh"), []byte("#!/bin/sh\necho install\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "opengent-node-linux-amd64"), []byte("ELF"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "opengent-node-linux-amd64.sha256"), []byte("hash"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "opengent-operator.tgz"), []byte("chart"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("nope"), 0o600)
	h, _ := newGateway(t, func(o *Options) { o.InstallDir = dir })

	rec := serve(h, http.MethodGet, "/install/node.sh", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "echo install") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/x-shellscript") {
		t.Fatalf("node.sh: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve(h, http.MethodGet, "/install/opengent-node-linux-amd64", nil); rec.Code != http.StatusOK || rec.Body.String() != "ELF" {
		t.Fatalf("binary: %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/install/opengent-node-linux-amd64.sha256", nil); rec.Code != http.StatusOK || rec.Body.String() != "hash" {
		t.Fatalf("checksum: %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/install/opengent-operator.tgz", nil); rec.Code != http.StatusOK || rec.Body.String() != "chart" ||
		rec.Header().Get("Content-Type") != "application/gzip" {
		t.Fatalf("operator chart: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, p := range []string{"/install/secret.txt", "/install/install-node.sh", "/install/opengent-node-linux-arm64", "/install/..%2fsecret.txt"} {
		if rec := serve(h, http.MethodGet, p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", p, rec.Code)
		}
	}
}

func TestStaticPlaceholder(t *testing.T) {
	h, _ := newGateway(t, nil)
	for _, p := range []string{"/", "/admin/"} {
		rec := serve(h, http.MethodGet, p, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "OpenGent") {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if rec := serve(h, http.MethodGet, "/nothing-here", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path: %d", rec.Code)
	}
}

func TestStaticWebRoot(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>app</html>"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "app.js"), []byte("console.log(1)"), 0o600)
	h, _ := newGateway(t, func(o *Options) { o.WebRoot = dir })
	if rec := serve(h, http.MethodGet, "/app.js", nil); rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
		t.Fatalf("asset: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve(h, http.MethodGet, "/projects/prj_1", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "app") {
		t.Fatalf("spa fallback: %d %q", rec.Code, rec.Body.String())
	}
}

func TestAdminWeb(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "assets"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>admin</html>"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "boot.js"), []byte("boot()"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "assets", "index-abc123.js"), []byte("app()"), 0o600)
	h, _ := newGateway(t, func(o *Options) { o.AdminRoot = dir })

	if rec := serve(h, http.MethodGet, "/", nil); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("/: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serve(h, http.MethodGet, "/admin", nil); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("/admin: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, p := range []string{"/admin/", "/admin/t/acme/projects", "/admin/login"} {
		rec := serve(h, http.MethodGet, p, nil)
		if rec.Code != http.StatusOK || rec.Body.String() != "<html>admin</html>" || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %d %q %q", p, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("%s: security headers missing", p)
		}
	}
	rec := serve(h, http.MethodGet, "/admin/assets/index-abc123.js", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "app()" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("hashed asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := serve(h, http.MethodGet, "/admin/boot.js", nil); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("public file: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, p := range []string{"/admin/assets/missing.js", "/elsewhere"} {
		if rec := serve(h, http.MethodGet, p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", p, rec.Code)
		}
	}
	if rec := serve(h, http.MethodGet, "/admin/../etc/passwd", nil); rec.Code == http.StatusOK {
		t.Fatalf("path traversal served: %q", rec.Body.String())
	}
	if rec := serve(h, http.MethodPost, "/admin/", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/api/v1/x", nil); rec.Code != http.StatusOK {
		t.Fatalf("api: %d", rec.Code)
	}
}

func TestEnvDomainRouting(t *testing.T) {
	var hit string
	inst := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = r.Host; w.WriteHeader(http.StatusTeapot) })
	h, _ := newGateway(t, func(o *Options) { o.EnvDomain = "env.opengent.test"; o.Instances = inst })
	rec := serve(h, http.MethodGet, "https://ins_01abc.env.opengent.test/api/rpc", nil)
	if rec.Code != http.StatusTeapot || hit != "ins_01abc.env.opengent.test" {
		t.Fatalf("instance host must go to the instance proxy: %d %q", rec.Code, hit)
	}
	if rec := serve(h, http.MethodGet, "https://ins_01abc.env.opengent.test:443/api/v1/projects", nil); rec.Code != http.StatusTeapot {
		t.Fatalf("instance host must not reach the control plane: %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "https://opengent.test/api/v1/x", nil); rec.Code != http.StatusOK {
		t.Fatalf("platform host: %d", rec.Code)
	}
	h2, _ := newGateway(t, func(o *Options) { o.EnvDomain = "env.opengent.test" })
	if rec := serve(h2, http.MethodGet, "https://ins_01abc.env.opengent.test/", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("instance proxy disabled: %d", rec.Code)
	}
}

func TestCanceledInstanceRequestIsNotAnError(t *testing.T) {
	var logs bytes.Buffer
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)), EnvDomain: "env.test", Authorizer: cancelAuthorizer{},
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "http://ins_01abc.env.test/", nil).WithContext(ctx)
	req.Header.Set("X-OpenGent-Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if strings.Contains(logs.String(), "ERROR") || rec.Body.Len() != 0 {
		t.Fatalf("a canceled request must not be logged or answered: %q %q", logs.String(), rec.Body.String())
	}
}

type cancelAuthorizer struct{}

func (cancelAuthorizer) AuthorizeToken(ctx context.Context, _, _ string, _ bool) (Route, error) {
	return Route{}, ctx.Err()
}

func (cancelAuthorizer) AuthorizeTicket(ctx context.Context, _, _ string, _ bool) (Route, error) {
	return Route{}, ctx.Err()
}

func (cancelAuthorizer) AuthorizePreviewTicket(ctx context.Context, _, _ string, _ int, _ bool) (Route, error) {
	return Route{}, ctx.Err()
}

func (cancelAuthorizer) AuthorizeSession(ctx context.Context, _, _, _ string, _ bool) (Route, error) {
	return Route{}, ctx.Err()
}

func (cancelAuthorizer) ReauthorizeSession(ctx context.Context, _, _, _ string) (Route, error) {
	return Route{}, ctx.Err()
}

func TestAPICORS(t *testing.T) {
	h, _ := newGateway(t, func(o *Options) { o.AllowedOrigins = []string{"t3code://app"} })
	preflight := func(origin string) *httptest.ResponseRecorder {
		return serve(h, http.MethodOptions, "https://opengent.test/api/v1/me", func(r *http.Request) {
			r.Header.Set("Origin", origin)
			r.Header.Set("Access-Control-Request-Method", "GET")
			r.Header.Set("Access-Control-Request-Headers", "authorization,x-opengent-tenant")
		})
	}
	rec := preflight("t3code://app")
	if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "t3code://app" ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "X-OpenGent-Tenant") {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("credentials must not be allowed: %v", rec.Header())
	}
	if rec := preflight("https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("preflight from an unknown origin: %d", rec.Code)
	}

	get := func(origin string) *httptest.ResponseRecorder {
		return serve(h, http.MethodGet, "https://opengent.test/api/v1/me", func(r *http.Request) { r.Header.Set("Origin", origin) })
	}
	if rec := get("t3code://app"); rec.Code != http.StatusOK || len(rec.Header().Values("Access-Control-Allow-Origin")) != 1 ||
		rec.Header().Get("Access-Control-Allow-Origin") != "t3code://app" {
		t.Fatalf("allowed origin: %d %v", rec.Code, rec.Header())
	}
	if rec := get("https://evil.example"); rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unknown origin got CORS headers: %v", rec.Header())
	}
}

func TestUserWeb(t *testing.T) {
	root := t.TempDir()
	html := "<!doctype html><html><head><script>window.theme='dark'</script>" +
		`<script type="module" src="/assets/index.js"></script></head><body></body></html>`
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := newGateway(t, func(o *Options) {
		o.WebRoot = root
		o.EnvDomain = "env.example.com"
		o.EnvScheme = "https"
		o.AdminRoot = t.TempDir()
	})
	rec := serve(h, http.MethodGet, "https://opengent.test/", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "window.theme") {
		t.Fatalf("user web: %d %s", rec.Code, rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	sum := sha256.Sum256([]byte("window.theme='dark'"))
	for _, want := range []string{
		"script-src 'self' 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "' 'wasm-unsafe-eval'",
		"connect-src 'self' https://*.env.example.com wss://*.env.example.com",
		"frame-ancestors 'none'",
		"object-src 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("inline scripts must be allowed by hash only: %s", csp)
	}
	if rec := serve(h, http.MethodGet, "https://opengent.test/settings/general", nil); rec.Code != http.StatusOK {
		t.Fatalf("deep link: %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "https://opengent.test/api/v1/me", nil); rec.Header().Get("Content-Security-Policy") != "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'" {
		t.Fatalf("API CSP: %s", rec.Header().Get("Content-Security-Policy"))
	}
}

func TestUserWebWithoutBuild(t *testing.T) {
	h, _ := newGateway(t, func(o *Options) {
		o.WebRoot = t.TempDir()
		o.AdminRoot = t.TempDir()
	})
	if rec := serve(h, http.MethodGet, "https://opengent.test/", nil); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("without a user web build the home page goes to Admin Web: %d %v", rec.Code, rec.Header())
	}
}

func TestInstanceSources(t *testing.T) {
	cases := []struct {
		scheme string
		port   int
		want   []string
	}{
		{"https", 0, []string{"https://*.env.example.com", "wss://*.env.example.com"}},
		{"https", 443, []string{"https://*.env.example.com", "wss://*.env.example.com"}},
		{"http", 8080, []string{"http://*.env.example.com:8080", "ws://*.env.example.com:8080"}},
	}
	for _, c := range cases {
		got := instanceSources(c.scheme, ".env.example.com", c.port)
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s:%d = %v, want %v", c.scheme, c.port, got, c.want)
		}
	}
	if instanceSources("https", "", 0) != nil {
		t.Error("no env domain, no instance sources")
	}
}

func TestDesktopDownloads(t *testing.T) {
	dir := t.TempDir()
	for _, channel := range []string{"stable", "beta"} {
		base := filepath.Join(dir, "desktop", channel)
		if err := os.MkdirAll(base, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"latest-mac.yml", "latest-linux.yml", "latest.yml", "OpenGent-1.2.3-arm64.dmg", "OpenGent-1.2.3.exe.blockmap"} {
			if err := os.WriteFile(filepath.Join(base, name), []byte(channel+":"+name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "desktop", "stable", "escape.dmg")); err != nil {
		t.Fatal(err)
	}
	cp, _ := url.Parse("http://control-plane.test")
	h, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp, DownloadsDir: dir, EnvDomain: "env.opengent.test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{"stable", "beta"} {
		for _, name := range []string{"latest-mac.yml", "latest-linux.yml", "latest.yml", "OpenGent-1.2.3-arm64.dmg", "OpenGent-1.2.3.exe.blockmap"} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(channel+"/"+name+"/"+method, func(t *testing.T) {
					r := serve(h, method, "https://opengent.test/downloads/desktop/"+channel+"/"+name, nil)
					cache := "public, max-age=31536000, immutable"
					if strings.HasSuffix(name, ".yml") {
						cache = "no-cache"
					}
					if r.Code != http.StatusOK || r.Header().Get("Cache-Control") != cache || r.Header().Get("Content-Length") == "" {
						t.Fatalf("response: %d %v", r.Code, r.Header())
					}
					if r.Header().Get("Content-Security-Policy") == "" || r.Header().Get("X-Content-Type-Options") != "nosniff" || r.Header().Get("X-Frame-Options") != "DENY" || r.Header().Get("Strict-Transport-Security") == "" {
						t.Fatalf("security headers: %v", r.Header())
					}
					if method == http.MethodHead && r.Body.Len() != 0 || method == http.MethodGet && r.Body.String() != channel+":"+name {
						t.Fatalf("body: %q", r.Body.String())
					}
				})
			}
		}
	}
	for _, path := range []string{
		"nightly/latest.yml", "stable/missing.dmg", "stable/.env", "stable/%2e%2e", "stable/a%2fb", "stable/a%5cb", "stable/a%00b", "stable/a%20b", "stable/sub/file.dmg", "stable/../latest.yml", "stable/./latest.yml", "stable//latest.yml", "stable/escape.dmg", "stable/", "stable",
	} {
		r := serve(h, http.MethodGet, "https://opengent.test/downloads/desktop/"+path, nil)
		if r.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", path, r.Code)
		}
	}
	r := serve(h, http.MethodPost, "https://opengent.test/downloads/desktop/stable/latest.yml", nil)
	if r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", r.Code)
	}
	r = serve(h, http.MethodGet, "https://ins_1.env.opengent.test/downloads/desktop/stable/latest.yml", nil)
	if r.Code != http.StatusNotFound {
		t.Fatalf("instance host: %d", r.Code)
	}
	r = serve(h, http.MethodGet, "https://opengent.test/downloads/desktop/stable/OpenGent-1.2.3-arm64.dmg", func(r *http.Request) { r.Header.Set("Range", "bytes=0-5") })
	if r.Code != http.StatusPartialContent || r.Body.String() != "stable" {
		t.Fatalf("range: %d %q", r.Code, r.Body.String())
	}
	disabled, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp})
	if err != nil {
		t.Fatal(err)
	}
	if r := serve(disabled, http.MethodGet, "/downloads/desktop/stable/latest.yml", nil); r.Code != http.StatusNotFound {
		t.Fatalf("disabled: %d", r.Code)
	}
}

type fakeDesktopObjects struct {
	objects map[string]string
	fail    bool
}

type seekCloser struct{ *strings.Reader }

func (seekCloser) Close() error { return nil }

func (f fakeDesktopObjects) Get(_ context.Context, _ objectstore.Scope, key string) (io.ReadCloser, objectstore.ObjectInfo, error) {
	if f.fail {
		return nil, objectstore.ObjectInfo{}, errors.New("connection refused")
	}
	v, ok := f.objects[key]
	if !ok {
		return nil, objectstore.ObjectInfo{}, objectstore.ErrNotFound
	}
	return seekCloser{strings.NewReader(v)}, objectstore.ObjectInfo{Key: key, Size: int64(len(v)), LastModified: time.Unix(1_790_000_000, 0)}, nil
}

func TestDesktopDownloadsFromObjectStorage(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "desktop", "stable"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "desktop", "stable", "OpenGent-1.0.0.dmg"), []byte("from-disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	objects := fakeDesktopObjects{objects: map[string]string{
		"platform/downloads/desktop/stable/latest-mac.yml":     "version: 1.2.3",
		"platform/downloads/desktop/stable/OpenGent-1.2.3.dmg": "object-installer",
	}}
	cp, _ := url.Parse("http://control-plane.test")
	newHandler := func(o DesktopObjects, downloads string) http.Handler {
		h, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp, DownloadsDir: downloads, DesktopObjects: o})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := newHandler(objects, dir)
	get := func(h http.Handler, name string, mutate func(*http.Request)) *httptest.ResponseRecorder {
		return serve(h, http.MethodGet, "https://opengent.test/downloads/desktop/stable/"+name, mutate)
	}
	if r := get(h, "latest-mac.yml", nil); r.Code != http.StatusOK || r.Body.String() != "version: 1.2.3" || r.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest from object storage: %d %q %v", r.Code, r.Body.String(), r.Header())
	}
	r := get(h, "OpenGent-1.2.3.dmg", func(r *http.Request) { r.Header.Set("Range", "bytes=0-5") })
	if r.Code != http.StatusPartialContent || r.Body.String() != "object" || r.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("range from object storage: %d %q", r.Code, r.Body.String())
	}
	if r := get(h, "OpenGent-1.0.0.dmg", nil); r.Code != http.StatusOK || r.Body.String() != "from-disk" {
		t.Fatalf("fallback to the local directory: %d %q", r.Code, r.Body.String())
	}
	if r := get(newHandler(objects, ""), "OpenGent-1.0.0.dmg", nil); r.Code != http.StatusNotFound || strings.Contains(r.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("missing everywhere: %d %v", r.Code, r.Header())
	}
	if r := get(newHandler(fakeDesktopObjects{fail: true}, dir), "OpenGent-1.0.0.dmg", nil); r.Code != http.StatusBadGateway {
		t.Fatalf("object storage failure must not silently fall back: %d", r.Code)
	}
}

func TestRegistryProxy(t *testing.T) {
	var got string
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path + " " + r.Host + " " + r.Header.Get("Authorization")
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer reg.Close()
	ru, _ := url.Parse(reg.URL)
	cp, _ := url.Parse("http://127.0.0.1:1")
	h, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp, Registry: ru})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPatch, "http://platform.test/v2/opengent/t-x/a/blobs/uploads/u1", strings.NewReader("layer"))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || got != "PATCH /v2/opengent/t-x/a/blobs/uploads/u1 platform.test Bearer tok" ||
		rec.Header().Get("Docker-Distribution-Api-Version") == "" {
		t.Fatalf("proxied: %d %q", rec.Code, got)
	}
	none, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	none.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://platform.test/v2/", nil))
	if rec.Code == http.StatusAccepted || got != "PATCH /v2/opengent/t-x/a/blobs/uploads/u1 platform.test Bearer tok" {
		t.Fatalf("without registry: %d", rec.Code)
	}
}

func TestCORSExposesContentAccessHeader(t *testing.T) {
	h, _ := newGateway(t, func(o *Options) {
		o.AllowedOrigins = []string{"app://opengent"}
	})
	rec := serve(h, http.MethodGet, "https://opengent.test/api/v1/instances/ins_1/content-access", func(r *http.Request) {
		r.Header.Set("Origin", "app://opengent")
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if exposed := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(exposed, "X-OpenGent-Content-Access") {
		t.Fatalf("Access-Control-Expose-Headers = %q, want X-OpenGent-Content-Access", exposed)
	}
}

func TestAPIProxyTrustedProxies(t *testing.T) {
	_, proxyHost, _ := net.ParseCIDR("163.61.30.153/32")
	_, proxyNet, _ := net.ParseCIDR("10.0.0.0/8")
	h, logs := newGateway(t, func(o *Options) {
		o.TrustedProxies = []*net.IPNet{proxyHost, proxyNet}
	})
	cases := []struct {
		name      string
		remote    string
		xff       []string
		realIP    string
		forwarded string
		wantXFF   string
	}{
		{
			name:      "untrusted peer ignores spoofed forwarding headers",
			remote:    "203.0.113.7:40000",
			xff:       []string{"1.2.3.4"},
			realIP:    "5.6.7.8",
			forwarded: "for=9.9.9.9",
			wantXFF:   "203.0.113.7",
		},
		{
			name:      "trusted proxy extracts single client IP and strips X-Real-Ip and Forwarded",
			remote:    "163.61.30.153:54321",
			xff:       []string{"198.51.100.25"},
			realIP:    "5.6.7.8",
			forwarded: "for=9.9.9.9",
			wantXFF:   "198.51.100.25",
		},
		{
			name:    "trusted proxy ignores spoofed leftmost XFF hop",
			remote:  "163.61.30.153:54321",
			xff:     []string{"1.2.3.4, 198.51.100.25"},
			wantXFF: "198.51.100.25",
		},
		{
			name:    "multi-hop trusted proxy chain skips all trusted hops from right to left",
			remote:  "10.1.2.3:54321",
			xff:     []string{"1.2.3.4, 198.51.100.25, 163.61.30.153"},
			wantXFF: "198.51.100.25",
		},
		{
			name:    "multiple XFF headers use rightmost untrusted hop",
			remote:  "163.61.30.153:54321",
			xff:     []string{"1.2.3.4", "198.51.100.26"},
			wantXFF: "198.51.100.26",
		},
		{
			name:    "malformed rightmost XFF from trusted proxy fails closed to peer IP",
			remote:  "163.61.30.153:54321",
			xff:     []string{"198.51.100.25, not-an-ip"},
			wantXFF: "163.61.30.153",
		},
		{
			name:    "missing XFF from trusted proxy falls back to peer IP",
			remote:  "163.61.30.153:54321",
			wantXFF: "163.61.30.153",
		},
		{
			name:    "canonicalizes IPv6 and IPv4-mapped IPv6 addresses",
			remote:  "163.61.30.153:54321",
			xff:     []string{"2001:0db8::0001"},
			wantXFF: "2001:db8::1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			req := httptest.NewRequest(http.MethodGet, "https://opengent.test/api/v1/projects", nil)
			req.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if tc.realIP != "" {
				req.Header.Set("X-Real-Ip", tc.realIP)
			}
			if tc.forwarded != "" {
				req.Header.Set("Forwarded", tc.forwarded)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			var got seen
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got.XFF != tc.wantXFF || got.RealIP != "" || got.Forwarded != "" {
				t.Fatalf("upstream saw XFF=%q RealIP=%q Forwarded=%q, want XFF=%q and empty RealIP/Forwarded",
					got.XFF, got.RealIP, got.Forwarded, tc.wantXFF)
			}
			if !strings.Contains(logs.String(), `"client_ip":"`+tc.wantXFF+`"`) {
				t.Fatalf("access log missing client_ip=%q: %s", tc.wantXFF, logs.String())
			}
		})
	}
}

func TestRegistryProxyTrustedProxies(t *testing.T) {
	var gotXFF, gotRealIP, gotForwarded string
	reg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotXFF = r.Header.Get("X-Forwarded-For")
		gotRealIP = r.Header.Get("X-Real-Ip")
		gotForwarded = r.Header.Get("Forwarded")
		w.WriteHeader(http.StatusOK)
	}))
	defer reg.Close()
	ru, _ := url.Parse(reg.URL)
	cp, _ := url.Parse("http://127.0.0.1:1")
	_, proxyHost, _ := net.ParseCIDR("163.61.30.153/32")
	h, err := NewHandler(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp, Registry: ru,
		TrustedProxies: []*net.IPNet{proxyHost},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://platform.test/v2/", nil)
	req.RemoteAddr = "163.61.30.153:44321"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.88")
	req.Header.Set("X-Real-Ip", "5.6.7.8")
	req.Header.Set("Forwarded", "for=9.9.9.9")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || gotXFF != "198.51.100.88" || gotRealIP != "" || gotForwarded != "" {
		t.Fatalf("registry proxy forwarded XFF=%q RealIP=%q Forwarded=%q status=%d", gotXFF, gotRealIP, gotForwarded, rec.Code)
	}
}
