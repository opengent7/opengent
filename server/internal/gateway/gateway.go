// Package gateway 实现 Gateway 的 HTTP 入口（需求文档 §7；M1a 任务 C1–C3）：
//
//   - 平台域名：`/api/v1/*` 反向代理到控制面，`/install/*` 提供节点安装脚本与二进制，`/admin/` 为 Admin Web，
//     其余路径为用户 Web（M3 之前 `/` 跳转到 `/admin/`）；
//   - 实例域名 `{instanceId}.{env_domain}`：经隧道转发到实例内 T3 Runtime（C2），平台层鉴权见 C3。
package gateway

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Options 是 Gateway HTTP 入口的配置。
type Options struct {
	Logger *slog.Logger
	// ControlPlane 是控制面的地址（例如 http://127.0.0.1:8081）。
	ControlPlane *url.URL
	// InstallDir 存放节点安装脚本、二进制及其 .sha256（install-node.sh、uninstall-node.sh、opengent-node-linux-{amd64,arm64}）；
	// 为空表示不提供下载。
	InstallDir string
	// DownloadsDir 存放 desktop/{stable,beta} 下的更新清单与安装包；为空且没有 DesktopObjects 时禁用。
	DownloadsDir string
	// DesktopObjects 非空时更新源优先从对象存储的 platform/downloads/desktop/ 读取（M2 S5），没有的文件回退到 DownloadsDir。
	DesktopObjects DesktopObjects
	// WebRoot 是用户 Web（T3 改造版客户端，OPENGENT_REMOTE=1 构建）的静态资源目录；为空或没有 index.html 时返回占位页。
	WebRoot string
	// AdminRoot 是 Admin Web 构建产物目录，在 /admin/ 下提供；为空表示不提供。
	AdminRoot string
	// EnvDomain 是实例域名的后缀（需求文档 §7.7）；为空表示不提供实例代理。
	EnvDomain string
	// Instances 处理实例域名上的请求（C2）；为 nil 时实例域名返回 404。
	Instances http.Handler
	// PreviewDomain 是端口预览域名后缀（M6 P）；Previews 处理其上的请求。
	PreviewDomain string
	Previews      http.Handler
	// EnvScheme 与 EnvPort 组成实例地址（用于用户 Web 的 CSP）；EnvPort 为 0 表示协议默认端口。
	EnvScheme string
	EnvPort   int
	// AllowedOrigins 是允许跨域调用平台 API 的来源（http.allowed_origins，例如桌面端渲染进程的 t3code://app）。
	AllowedOrigins []string
	// ModelKeyHost 是实例外推理入口（model_gateway.public_url，虚拟 Key，P1）的主机名；Host 为它的请求只交给 ModelKeys，
	// 不经过平台 API、实例代理与静态资源。为空时不提供。
	ModelKeyHost string
	ModelKeys    http.Handler
	// Registry 是平台内置镜像仓库的内部地址（自定义镜像 CI2）；非空时平台域名下的 /v2/ 原样转发到仓库。仓库按控制面
	// 签发的令牌自行鉴权，Gateway 不解析也不改写 Authorization。
	Registry *url.URL
}

// installFiles 是 /install/ 下允许下载的文件：URL 名 → 目录中的文件名。
var installFiles = map[string]string{
	"node.sh":                          "install-node.sh",
	"uninstall-node.sh":                "uninstall-node.sh",
	"opengent-node-linux-amd64":        "opengent-node-linux-amd64",
	"opengent-node-linux-arm64":        "opengent-node-linux-arm64",
	"opengent-node-linux-amd64.sha256": "opengent-node-linux-amd64.sha256",
	"opengent-node-linux-arm64.sha256": "opengent-node-linux-arm64.sha256",
	// K8s / K3s 目标的 Operator Chart（与平台同版本，安装命令用 helm 直接下载，M2 H3）。
	"opengent-operator.tgz": "opengent-operator.tgz",
}

// NewHandler 返回 Gateway 的 HTTP 处理链。
func NewHandler(o Options) (http.Handler, error) {
	if o.ControlPlane == nil || o.ControlPlane.Host == "" {
		return nil, errors.New("gateway: control plane URL is required")
	}
	if o.EnvDomain != "" && !strings.HasPrefix(o.EnvDomain, ".") {
		o.EnvDomain = "." + o.EnvDomain
	}
	if o.PreviewDomain != "" && !strings.HasPrefix(o.PreviewDomain, ".") {
		o.PreviewDomain = "." + o.PreviewDomain
	}
	platform := http.NewServeMux()
	platform.Handle("/api/v1/", apiCORS(o.AllowedOrigins, apiProxy(o.ControlPlane, o.Logger)))
	if o.Registry != nil {
		platform.Handle("/v2/", registryProxy(o.Registry, o.Logger))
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
			// 没有用户 Web 时，平台首页跳转到 Admin Web（M1b 已确认事项 6）。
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

	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.ModelKeyHost != "" && o.ModelKeys != nil && sameHost(r.Host, o.ModelKeyHost) {
			o.ModelKeys.ServeHTTP(w, r)
			return
		}
		if o.PreviewDomain != "" && isEnvHost(r.Host, o.PreviewDomain) {
			if o.Previews == nil {
				http.NotFound(w, r)
				return
			}
			o.Previews.ServeHTTP(w, r)
			return
		}
		if o.EnvDomain != "" && isEnvHost(r.Host, o.EnvDomain) {
			if o.Instances == nil {
				http.NotFound(w, r)
				return
			}
			o.Instances.ServeHTTP(w, r)
			return
		}
		securityHeaders(w.Header())
		// 下载路径不做 ServeMux 的目录规范化重定向，非法路径直接拒绝。
		if strings.HasPrefix(r.URL.Path, "/downloads/") && path.Clean(r.URL.Path) != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		platform.ServeHTTP(w, r)
	})
	return accessLog(o.Logger, h), nil
}

// sameHost 报告请求的 Host（去掉端口）是否就是 host（不区分大小写）。
func sameHost(reqHost, host string) bool {
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	return strings.EqualFold(reqHost, host)
}

// isEnvHost 报告 host 是否是实例域名（去掉端口后以 env_domain 结尾）。
func isEnvHost(host, envDomain string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.HasSuffix(strings.ToLower(host), envDomain)
}

// apiCORSAllowedHeaders 是跨域调用平台 API 时可携带的请求头。
const apiCORSAllowedHeaders = "Authorization, Content-Type, Accept-Language, Idempotency-Key, X-OpenGent-Tenant, " +
	"X-OpenGent-Client, traceparent, tracestate"

// apiCORS 允许白名单来源跨域调用平台 API（桌面端渲染进程的来源与平台地址不同，M3 C3）。只放行 Bearer 访问：
// 不返回 Access-Control-Allow-Credentials，浏览器不会在跨域请求中携带平台 Cookie（Refresh Token）。
// 非白名单来源的预检返回 403，普通请求不带任何 CORS 头。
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
			w.Header().Set("Access-Control-Expose-Headers", "Retry-After, X-Request-ID")
			w.Header().Add("Vary", "Origin")
		}
		next.ServeHTTP(w, r)
	})
}

// apiProxy 把 /api/v1/* 原样转发到控制面。客户端带来的 X-Forwarded-* 被丢弃，由 Gateway 重新设置，
// 控制面只信任来自 Gateway 的转发头（http.trusted_proxies）。
func apiProxy(target *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		FlushInterval: -1, // SSE（事件流）立即刷新
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.WarnContext(r.Context(), "control plane unavailable", "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAVAILABLE","message":"control plane unavailable"}}` + "\n"))
		},
	}
}

// registryProxy 把 /v2/* 转发到平台内置仓库。镜像层可能很大：不限制响应头等待与正文时长，流式转发；Host 保持
// 客户端看到的平台地址（仓库使用相对 URL，上传地址仍指向 Gateway）。
func registryProxy(target *url.URL, logger *slog.Logger) *httputil.ReverseProxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.WarnContext(r.Context(), "registry unavailable", "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAVAILABLE","message":"registry unavailable"}]}` + "\n"))
		},
	}
}

// install 提供节点安装脚本与二进制（需求文档 §8.4.1）；只允许白名单中的文件名。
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
<html lang="zh-CN"><head><meta charset="utf-8"><title>OpenGent</title></head>
<body><h1>OpenGent</h1><p>平台 API 位于 <code>/api/v1</code>。用户 Web 与 Admin Web 将在后续版本提供。</p></body></html>
`

// readOnly 只允许 GET 与 HEAD。
func readOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// static 返回平台首页与静态资源的处理器，以及是否提供用户 Web：WebRoot 中有构建产物时按单页应用提供（用户 Web 的 CSP），
// 否则返回占位页。
func (o Options) static() (http.Handler, bool, error) {
	if o.WebRoot != "" {
		web, err := o.userWeb()
		if err != nil {
			return nil, false, err
		}
		if web != nil {
			return web, true, nil
		}
		// web root 中没有构建产物：按未配置处理（有 Admin Web 时首页跳转到 /admin/）。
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

// spa 提供单页应用的构建产物：存在的文件直接返回，其余路径（前端路由）回退到 index.html。
// Vite 输出到 assets/ 的文件名带内容摘要，可以长期缓存；index.html 每次重新验证，保证发布后加载新版本。
func spa(root http.Dir) http.Handler {
	fs := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// http.Dir 拒绝越出根目录的路径。缺失的构建资源返回 404，而不是回退成 HTML。
		file := r.URL.Path != "/" && isFile(root, r.URL.Path)
		if !file && strings.HasPrefix(r.URL.Path, "/assets/") {
			http.NotFound(w, r)
			return
		}
		if !file {
			w.Header().Set("Cache-Control", "no-cache")
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fs.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fs.ServeHTTP(w, r)
	})
}

func isFile(root http.Dir, name string) bool {
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	return err == nil && !st.IsDir()
}

// securityHeaders 设置平台域名的安全头（需求文档 §7.6）。
func securityHeaders(h http.Header) {
	h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'")
}

// statusRecorder 记录响应状态码与字节数，并透传 Hijack（WebSocket）与 Flush。
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

// WriteHeader 记录最终状态；临时 1xx 响应不替代后续的最终响应。
func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

// Write 累计实际写出的字节数，并记录隐式的 200 响应。
func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

// Unwrap 让 ResponseController 访问底层连接能力。
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Flush 透传流式刷新，并记录刷新时隐式提交的 200 响应。
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		if s.status == 0 {
			s.status = http.StatusOK
		}
		f.Flush()
	}
}

// Hijack 透传 WebSocket 连接接管，只有接管成功才记录升级状态。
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

// accessLog 记录结构化访问日志（需求文档 §7.6）：不记录查询串（可能含 og_ticket 等凭据）。
func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		logger.InfoContext(r.Context(), "access",
			"host", r.Host, "method", r.Method, "path", r.URL.Path, "status", rec.status,
			"bytes", rec.bytes, "duration_ms", time.Since(start).Milliseconds(), "remote", r.RemoteAddr)
	})
}
