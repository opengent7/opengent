package gateway

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 平台层凭据（需求文档 §7.3），转发到实例前一律移除。
const (
	AuthorizationHeader = "X-OpenGent-Authorization"
	TicketParam         = "og_ticket"
	SessionCookie       = "og_gw"
)

// ForwardPort 是实例内 Runtime Agent 的转发端口（mTLS，转发到回环上的 T3 Runtime）。
const ForwardPort = 7443

// Route 是通过授权的实例访问。
type Route struct {
	InstanceID string
	NodeID     string
	UserID     string
}

// Credentials 是请求携带的平台层凭据。
type Credentials struct {
	// AccessToken 来自 X-OpenGent-Authorization: Bearer。
	AccessToken string
	// Ticket 是 WebSocket 升级用的一次性票据（og_ticket）。
	Ticket string
	// Session 是 og_gw Cookie 的值。
	Session string
}

// Authorizer 校验平台层凭据与实例归属。
type Authorizer interface {
	Authorize(ctx context.Context, c Credentials, instanceID string) (Route, error)
}

// StreamOpener 打开到实例端口的数据流（tunnel.Hub）。
type StreamOpener interface {
	OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error)
}

// InstanceOptions 是实例代理的配置。
type InstanceOptions struct {
	Logger     *slog.Logger
	EnvDomain  string
	Authorizer Authorizer
	Streams    StreamOpener
	// ClientCert 是访问 Runtime Agent 转发端口的平台组件证书。
	ClientCert tls.Certificate
	// AllowedOrigins 是允许跨域访问实例的来源（用户 Web 的平台地址、桌面端自定义协议源，需求文档 §7.3）。
	AllowedOrigins []string
	// PublicScheme 写入 X-Forwarded-Proto，默认 https（Gateway 通常位于 TLS 终止之后）。
	PublicScheme string
	// MaxWebSockets 是每个实例的并发 WebSocket 上限，默认 20（需求文档 §7.6）。
	MaxWebSockets int
	// Translator 本地化错误信息；为 nil 时使用默认文案。
	Translator *i18n.Translator
}

type routeKey struct{}

// NewInstanceProxy 返回实例域名上的处理器：CORS 预检 → 平台层鉴权 → 经隧道原样转发到实例内 T3 Runtime。
func NewInstanceProxy(o InstanceOptions) http.Handler {
	if !strings.HasPrefix(o.EnvDomain, ".") {
		o.EnvDomain = "." + o.EnvDomain
	}
	if o.PublicScheme == "" {
		o.PublicScheme = "https"
	}
	if o.MaxWebSockets <= 0 {
		o.MaxWebSockets = 20
	}
	p := &instanceProxy{o: o, ws: map[string]int{}}
	transport := &http.Transport{
		DialTLSContext:        p.dial,
		ForceAttemptHTTP2:     false,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 300 * time.Second, // 需求文档 §7.6：HTTP 默认 300 秒
	}
	p.proxy = &httputil.ReverseProxy{
		Rewrite:        p.rewrite,
		Transport:      transport,
		FlushInterval:  -1,
		ModifyResponse: p.modifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			o.Logger.WarnContext(r.Context(), "instance proxy", "host", r.Host, "error", err)
			p.writeError(w, r, errs.New(errs.CodeInstanceUnavailable, "the instance did not respond"))
		},
	}
	return p
}

type instanceProxy struct {
	o     InstanceOptions
	proxy *httputil.ReverseProxy
	mu    sync.Mutex
	ws    map[string]int
}

// instanceID 从 Host 中取出实例 ID：{instanceId}.{env_domain}。
func (p *instanceProxy) instanceID(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	id := strings.TrimSuffix(strings.ToLower(host), p.o.EnvDomain)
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
	creds := credentialsOf(r)
	if creds == (Credentials{}) {
		p.writeError(w, r, errs.New(errs.CodeUnauthenticated, "platform credentials are required"))
		return
	}
	route, err := p.o.Authorizer.Authorize(r.Context(), creds, id)
	if err != nil {
		p.writeError(w, r, err)
		return
	}
	if isUpgrade(r) {
		release, ok := p.acquireWebSocket(id)
		if !ok {
			p.writeError(w, r, errs.New(errs.CodeRateLimited, "too many connections to this instance").
				WithDetails(map[string]any{"limit": p.o.MaxWebSockets}))
			return
		}
		defer release()
	}
	p.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeKey{}, route)))
}

// credentialsOf 取出请求中的平台层凭据。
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

func isUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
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

// rewrite 原样转发：不改写路径与 Host，覆盖设置 X-Forwarded-*，并移除全部平台层凭据（需求文档 §7.6）。
func (p *instanceProxy) rewrite(pr *httputil.ProxyRequest) {
	route, _ := pr.In.Context().Value(routeKey{}).(Route)
	pr.SetURL(&url.URL{Scheme: "https", Host: route.InstanceID})
	pr.Out.URL.Path, pr.Out.URL.RawPath = pr.In.URL.Path, pr.In.URL.RawPath
	pr.Out.Host = pr.In.Host
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Proto", p.o.PublicScheme)
	pr.Out.Header.Del(AuthorizationHeader)
	q := pr.Out.URL.Query()
	if q.Has(TicketParam) {
		q.Del(TicketParam)
		pr.Out.URL.RawQuery = q.Encode()
	}
	stripCookie(pr.Out.Header, SessionCookie)
}

// stripCookie 从 Cookie 头中移除指定名称的 Cookie，保留其他 Cookie。
func stripCookie(h http.Header, name string) {
	cookies := (&http.Request{Header: h}).Cookies()
	h.Del("Cookie")
	var kept []string
	for _, c := range cookies {
		if c.Name != name {
			kept = append(kept, c.Name+"="+c.Value)
		}
	}
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// dial 经隧道打开到实例转发端口的数据流，并以平台组件证书完成 mTLS（D-020：Runtime Agent 证书自签名，
// 实例身份由隧道路径保证）。
func (p *instanceProxy) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	route, ok := ctx.Value(routeKey{}).(Route)
	if !ok {
		return nil, fmt.Errorf("missing instance route")
	}
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := p.o.Streams.OpenStream(octx, route.NodeID, route.InstanceID, ForwardPort)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.o.ClientCert},
		InsecureSkipVerify: true, //nolint:gosec // D-020：实例身份由隧道路径保证
	})
	if err := tc.HandshakeContext(octx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return tc, nil
}

// modifyResponse 合并 CORS 头并为实例响应补齐 nosniff（需求文档 §7.7）。
func (p *instanceProxy) modifyResponse(resp *http.Response) error {
	p.corsHeaders(resp.Header, resp.Request.Header.Get("Origin"))
	resp.Header.Set("X-Content-Type-Options", "nosniff")
	return nil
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

// preflight 处理 CORS 预检（需求文档 §7.3 第 4 条）：只对白名单来源放行，允许平台层凭据头。
func (p *instanceProxy) preflight(w http.ResponseWriter, _ *http.Request, origin string) {
	if !p.originAllowed(origin) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h := w.Header()
	p.corsHeaders(h, origin)
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, DPoP, "+AuthorizationHeader+", X-Requested-With")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// writeError 以统一错误格式响应（需求文档 §7.4）；启动中的实例附带 Retry-After。
func (p *instanceProxy) writeError(w http.ResponseWriter, r *http.Request, err error) {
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
