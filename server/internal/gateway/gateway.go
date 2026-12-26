package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Options struct {
	Logger         *slog.Logger
	ControlPlane   *url.URL
	InstallDir     string
	DownloadsDir   string
	DesktopObjects DesktopObjects
	WebRoot        string
	AdminRoot      string
	EnvDomain      string
	Instances      http.Handler
	PreviewDomain  string
	Previews       http.Handler
	EnvScheme      string
	EnvPort        int
	AllowedOrigins []string
	ModelKeyHost   string
	ModelKeys      http.Handler
	Registry       *url.URL
	TrustedProxies []*net.IPNet
}

var installFiles = map[string]string{
	"node.sh":                          "install-node.sh",
	"uninstall-node.sh":                "uninstall-node.sh",
	"opengent-node-linux-amd64":        "opengent-node-linux-amd64",
	"opengent-node-linux-arm64":        "opengent-node-linux-arm64",
	"opengent-node-linux-amd64.sha256": "opengent-node-linux-amd64.sha256",
	"opengent-node-linux-arm64.sha256": "opengent-node-linux-arm64.sha256",
	"opengent-operator.tgz":            "opengent-operator.tgz",
}

func NewHandler(o Options) (http.Handler, error) {
	if o.ControlPlane == nil || o.ControlPlane.Host == "" {
		return nil, errors.New("gateway: control plane URL is required")
	}
	if o.EnvDomain != "" {
		o.EnvDomain = normalizeDomainSuffix(o.EnvDomain)
	}
	if o.PreviewDomain != "" {
		o.PreviewDomain = normalizeDomainSuffix(o.PreviewDomain)
	}
	platform := http.NewServeMux()
	platform.Handle("/api/v1/", apiCORS(o.AllowedOrigins, apiProxy(o.ControlPlane, o.TrustedProxies, o.Logger)))
	if o.Registry != nil {
		platform.Handle("/v2/", registryProxy(o.Registry, o.TrustedProxies, o.Logger))
	}
	platform.HandleFunc("GET /install/{file}", o.install)
	platform.HandleFunc("GET /downloads/desktop/{channel}/{file}", o.desktopDownload)
	platform.Handle("/downloads/", readOnly(http.NotFoundHandler()))
	platform.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
	})
	static, hasWeb, err := o.static()
	if err != nil {
		return nil, err
	}
	if o.AdminRoot != "" {
		admin := http.StripPrefix("/admin", spa(http.Dir(o.AdminRoot)))
		platform.Handle("/admin/", readOnly(admin))
		platform.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))
		if !hasWeb {
			static = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					http.NotFound(w, r)
					return
				}
				http.Redirect(w, r, "/admin/", http.StatusFound)
			})
		}
	}
	platform.Handle("/", readOnly(static))

	platformHandler := accessLogWithDemote(o.Logger, o.TrustedProxies, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w.Header())
		if strings.HasPrefix(r.URL.Path, "/downloads/") && path.Clean(r.URL.Path) != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") && hasUnsafeAPIPath(r.URL.Path, r.URL.RawPath) {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		platform.ServeHTTP(w, r)
	}))
	nonPlatform := func(next http.Handler) http.Handler {
		if next == nil {
			next = http.NotFoundHandler()
		}
		return accessLogWithDemote(o.Logger, o.TrustedProxies, false, next)
	}
	modelKeys := nonPlatform(o.ModelKeys)
	previews := nonPlatform(o.Previews)
	instances := nonPlatform(o.Instances)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.ModelKeyHost != "" && o.ModelKeys != nil && sameHost(r.Host, o.ModelKeyHost) {
			modelKeys.ServeHTTP(w, r)
			return
		}
		if o.PreviewDomain != "" && isEnvHost(r.Host, o.PreviewDomain) {
			previews.ServeHTTP(w, r)
			return
		}
		if o.EnvDomain != "" && isEnvHost(r.Host, o.EnvDomain) {
			instances.ServeHTTP(w, r)
			return
		}
		platformHandler.ServeHTTP(w, r)
	}), nil
}

func hasUnsafeAPIPath(cleanPath, rawPath string) bool {
	if strings.ContainsAny(cleanPath, "\\\x00") || strings.ContainsAny(rawPath, "\\\x00") {
		return true
	}
	for _, seg := range strings.Split(cleanPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	if rawPath != "" {
		lower := strings.ToLower(rawPath)
		if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
			return true
		}
		for _, seg := range strings.Split(lower, "/") {
			if seg == "." || seg == ".." || seg == "%2e" || seg == "%2e%2e" || seg == ".%2e" || seg == "%2e." {
				return true
			}
		}
	}
	return false
}

func normalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
}

func normalizeDomainSuffix(domain string) string {
	d := strings.TrimRight(strings.ToLower(strings.TrimSpace(domain)), ".")
	if d == "" {
		return ""
	}
	if !strings.HasPrefix(d, ".") {
		d = "." + d
	}
	return d
}

func sameHost(reqHost, host string) bool {
	a, b := normalizeHost(reqHost), normalizeHost(host)
	return a != "" && a == b
}

func isEnvHost(host, envDomain string) bool {
	suffix := normalizeDomainSuffix(envDomain)
	if suffix == "" {
		return false
	}
	return strings.HasSuffix(normalizeHost(host), suffix)
}

const apiCORSAllowedHeaders = "Authorization, Content-Type, Accept-Language, Idempotency-Key, X-OpenGent-Tenant, " +
	"X-OpenGent-Client, X-OpenGent-Client-Version, traceparent, tracestate"

func apiCORS(allowed []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		ok := origin != "" && slices.Contains(allowed, origin)
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE")
			h.Set("Access-Control-Allow-Headers", apiCORSAllowedHeaders)
			h.Set("Access-Control-Max-Age", "600")
			h.Add("Vary", "Origin")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if ok {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "Retry-After, X-Request-ID, X-OpenGent-Content-Access")
			w.Header().Add("Vary", "Origin")
		}
		next.ServeHTTP(w, r)
	})
}

func setForwardedHeaders(pr *httputil.ProxyRequest, trusted []*net.IPNet) {
	pr.Out.Header.Del("X-Real-Ip")
	pr.Out.Header.Del("Forwarded")
	pr.SetXForwarded()
	if ip := clientIP(pr.In, trusted); ip != "" {
		pr.Out.Header.Set("X-Forwarded-For", ip)
	}
}

func apiProxy(target *url.URL, trusted []*net.IPNet, logger *slog.Logger) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 256
	transport.MaxIdleConnsPerHost = 100
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// external: ReverseProxy sanitizes the query before Rewrite, so preserve parse failures for W1 authorization.
			if instanceContentAccessPath(pr.In.URL) {
				if _, err := url.ParseQuery(pr.In.URL.RawQuery); err != nil {
					query := pr.Out.URL.Query()
					query.Set("expected_access", "")
					pr.Out.URL.RawQuery = query.Encode()
				}
			}
			pr.Out.Host = pr.In.Host
			setForwardedHeaders(pr, trusted)
		},
		FlushInterval: -1,
		BufferPool:    sharedProxyBufferPool,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.WarnContext(r.Context(), "control plane unavailable", "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAVAILABLE","message":"control plane unavailable"}}` + "\n"))
		},
	}
}

func instanceContentAccessPath(u *url.URL) bool {
	escaped := u.EscapedPath()
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return strings.Contains(strings.ToLower(escaped), "content-access")
	}
	clean := strings.ToLower(path.Clean("/" + decoded))
	return strings.HasSuffix(clean, "/content-access")
}

func registryProxy(target *url.URL, trusted []*net.IPNet, logger *slog.Logger) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 256
	transport.MaxIdleConnsPerHost = 100
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			setForwardedHeaders(pr, trusted)
		},
		FlushInterval: -1,
		BufferPool:    sharedProxyBufferPool,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.WarnContext(r.Context(), "registry unavailable", "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAVAILABLE","message":"registry unavailable"}]}` + "\n"))
		},
	}
}

func (o Options) install(w http.ResponseWriter, r *http.Request) {
	name, ok := installFiles[r.PathValue("file")]
	if !ok || o.InstallDir == "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(o.InstallDir, name)) //nolint:gosec // 文件名来自白名单
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasSuffix(name, ".sh"):
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	case strings.HasSuffix(name, ".tgz"):
		w.Header().Set("Content-Type", "application/gzip")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

const placeholder = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>OpenGent</title></head>
<body><h1>OpenGent</h1><p>Platform API is served at <code>/api/v1</code>. Configure <code>http.web_root</code> and <code>http.admin_root</code> to serve the User Web and Admin Web bundles.</p></body></html>
`

func readOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (o Options) static() (http.Handler, bool, error) {
	if o.WebRoot != "" {
		web, err := o.userWeb()
		if err != nil {
			return nil, false, err
		}
		if web != nil {
			return web, true, nil
		}
		o.Logger.Warn("http.web_root has no index.html; serving without the user web", "web_root", o.WebRoot)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/admin/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(placeholder))
	}), false, nil
}

func spa(root http.Dir) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := r.URL.Path
		if rel == "/" || rel == "" {
			w.Header().Set("Cache-Control", "no-cache")
			serveStaticFile(w, r, root, "/index.html")
			return
		}
		if serveStaticFile(w, r, root, rel) {
			return
		}
		if strings.HasPrefix(rel, "/assets/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		serveStaticFile(w, r, root, "/index.html")
	})
}

func setStaticCacheControl(w http.ResponseWriter, rel string) {
	if strings.HasPrefix(rel, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
}

func serveStaticFile(w http.ResponseWriter, r *http.Request, root http.Dir, rel string) bool {
	if r.Header.Get("Range") == "" && !strings.HasSuffix(rel, ".br") && !strings.HasSuffix(rel, ".gz") {
		ae := r.Header.Get("Accept-Encoding")
		for _, enc := range []struct{ name, ext string }{{"br", ".br"}, {"gzip", ".gz"}} {
			if !acceptsEncoding(ae, enc.name) {
				continue
			}
			f, err := root.Open(rel + enc.ext)
			if err != nil {
				continue
			}
			st, serr := f.Stat()
			if serr != nil || st.IsDir() {
				_ = f.Close()
				continue
			}
			setStaticCacheControl(w, rel)
			if ct := mime.TypeByExtension(filepath.Ext(rel)); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Set("Content-Encoding", enc.name)
			w.Header().Add("Vary", "Accept-Encoding")
			http.ServeContent(w, r, filepath.Base(rel), st.ModTime(), f)
			_ = f.Close()
			return true
		}
	}
	f, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	setStaticCacheControl(w, rel)
	w.Header().Add("Vary", "Accept-Encoding")
	http.ServeContent(w, r, filepath.Base(rel), st.ModTime(), f)
	return true
}

func acceptsEncoding(header, target string) bool {
	for part := range strings.SplitSeq(header, ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), target) {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil && q <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

func securityHeaders(h http.Header) {
	h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'")
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		if s.status == 0 {
			s.status = http.StatusOK
		}
		f.Flush()
	}
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack is not supported")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("hijack response connection: %w", err)
	}
	if s.status == 0 {
		s.status = http.StatusSwitchingProtocols
	}
	return conn, rw, nil
}

func isHealthProbePath(p string) bool {
	return p == "/healthz" || p == "/api/v1/healthz" || p == "/api/v1/livez"
}

func hasDotDotSegment(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isStaticAssetPath(p string) bool {
	return (strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/admin/assets/")) &&
		!hasDotDotSegment(p)
}

func accessLogLevel(allowDemote bool, method, p string, status int) slog.Level {
	if status >= http.StatusInternalServerError {
		return slog.LevelWarn
	}
	if status >= http.StatusBadRequest {
		return slog.LevelInfo
	}
	if allowDemote && (method == http.MethodGet || method == http.MethodHead) {
		if isHealthProbePath(p) && status >= http.StatusOK && status < http.StatusMultipleChoices {
			return slog.LevelDebug
		}
		if isStaticAssetPath(p) && status >= http.StatusOK && status < http.StatusBadRequest {
			return slog.LevelDebug
		}
	}
	return slog.LevelInfo
}

func accessLog(logger *slog.Logger, trusted []*net.IPNet, next http.Handler) http.Handler {
	return accessLogWithDemote(logger, trusted, true, next)
}

func accessLogWithDemote(logger *slog.Logger, trusted []*net.IPNet, allowDemote bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		ctx := r.Context()
		level := accessLogLevel(allowDemote, r.Method, r.URL.Path, rec.status)
		if logger == nil || !logger.Enabled(ctx, level) {
			return
		}
		logger.LogAttrs(ctx, level, "access",
			slog.String("host", r.Host),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			slog.Int64("bytes", rec.bytes),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			slog.String("remote", r.RemoteAddr),
			slog.String("client_ip", clientIP(r, trusted)),
		)
	})
}
