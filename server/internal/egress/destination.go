package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/egress/policy"
)

// 平台进程（控制面、Gateway）自己发起的出站连接的绝对红线（AGENTS.md §3.6、需求文档 §8.6.7）：云元数据地址与主机名、链路本地、
// 未指定与组播地址在任何配置下都不能作为目标。回环与私有地址不在这里处理：私有化部署的后端合法地位于内网，各调用方按自己的
// 策略决定（例如模型网关连接另外拒绝回环，OIDC 与 Git 只允许公网）。
//
// 校验分两层：保存时用 ForbiddenHost / CheckURL 拒绝地址字面量（含十进制、八进制、十六进制等旧式 IPv4 写法与 IPv4 映射的 IPv6）
// 与元数据主机名；连接时用 GuardedDialer / GuardTransport 检查解析出的每个地址，域名解析到红线地址（含 DNS 重绑定）与重定向到
// 红线地址都在建立连接前失败。

// ErrForbiddenDestination 表示目标是云元数据、链路本地、未指定或组播地址，任何规则都不能放行。
var ErrForbiddenDestination = policy.ErrForbiddenDestination

// ForbiddenAddr 报告地址是否永远不能作为出站目标。
func ForbiddenAddr(a netip.Addr) bool { return policy.ForbiddenAddr(a) }

// ForbiddenHost 报告主机名或 IP 字面量是否是红线目标。
func ForbiddenHost(host string) bool { return policy.ForbiddenHost(host) }

// IsPrivateHost 报告主机名或 IP 字面量是否是回环或私有/内网目标（含 localhost、旧式数字 IPv4 与全角 Unicode 写法）。
func IsPrivateHost(host string) bool { return policy.IsPrivateHost(host) }

// CheckURL 在 u 的主机是红线目标时返回 ErrForbiddenDestination。
func CheckURL(u *url.URL) error { return policy.CheckURL(u) }

// CheckRawURL 解析 raw 并检查其主机是否是红线目标。
func CheckRawURL(raw string) error { return policy.CheckRawURL(raw) }

// DialControl 是 net.Dialer.Control：在 connect 之前检查实际连接的地址（已解析），红线地址返回 ErrForbiddenDestination。
func DialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrForbiddenDestination, address)
	}
	if ForbiddenAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrForbiddenDestination, ap.Addr())
	}
	return nil
}

// Lookup 解析主机名（测试中替换，例如模拟解析到 169.254.169.254 的域名）。
type Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

// GuardedDialer 只连接非红线地址：主机名由本拨号器解析，任一解析结果是红线地址时整体拒绝（不尝试其余地址，避免重绑定时
// 混入公网地址绕过），然后直接连接已检查的 IP；Dialer.Control 再在 connect 前检查一次。
type GuardedDialer struct {
	// Dialer 是底层拨号器（超时、KeepAlive）；其 Control 会在红线检查之后调用。
	Dialer net.Dialer
	// Lookup 为 nil 时用 net.DefaultResolver。
	Lookup Lookup
	// BlockLoopback 为 true 时，除云元数据与链路本地红线外，同时拒绝所有回环地址（含字面量与 DNS 解析结果，以及 NAT64 / 6to4 / v4-compatible）。
	BlockLoopback bool
	// BlockDNSLoopback 为 true 时，拒绝所有非字面量 IP 的主机名（含 localhost、*.localhost 与数字写法）及其 DNS 解析出的任何回环地址，
	// 防 DNS 重绑定至本机回环；同时允许运维或集成测试已显式写入数据库的字面量回环 IP（公共 API 保存层仍拒绝字面量回环）。
	BlockDNSLoopback bool
	// BlockPrivate 为 true 时，除云元数据、链路本地与回环地址外，同时拒绝所有私有与保留网段（RFC1918 / ULA / CGNAT 等，policy.IsPrivate），
	// 用于远程 MCP Gateway 代理与连通性探测等严格面向公网目标的通道（D-126）。
	BlockPrivate bool
}

type blockLoopbackCtxKey struct{}

type allowProxyLoopbackCtxKey struct{}

// isDirectLiteralIP reports whether host is a canonical ASCII IP literal (excluding IPv4-mapped IPv6,
// IPv6 zones, and transition prefixes embedding loopback). Under BlockDNSLoopback, only canonical IP
// literals explicitly saved in trusted ops/test config are exempted from loopback blocking.
func isDirectLiteralIP(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" || a.Is4In6() {
		return false
	}
	if a.Is6() && !a.IsLoopback() && policy.IsLoopbackAddr(a) {
		return false
	}
	return true
}

func (d *GuardedDialer) shouldBlockLoopback(ctx context.Context, host string) bool {
	if d.BlockLoopback {
		return true
	}
	if ctx.Value(allowProxyLoopbackCtxKey{}) == true {
		return false
	}
	if ctx.Value(blockLoopbackCtxKey{}) == true {
		return true
	}
	if !d.BlockDNSLoopback {
		return false
	}
	return !isDirectLiteralIP(host)
}

// DialContext 实现 net.Dialer.DialContext 的签名。
func (d *GuardedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	blockLoopback := d.BlockPrivate || d.shouldBlockLoopback(ctx, host)
	if ForbiddenHost(host) || (blockLoopback && policy.IsLoopbackHost(host)) {
		return nil, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var candidates []netip.Addr
	for _, a := range addrs {
		if ForbiddenAddr(a) || (blockLoopback && policy.IsLoopbackAddr(a)) || (d.BlockPrivate && policy.IsPrivate(a)) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a)
		}
		switch {
		case strings.HasSuffix(network, "4") && !a.Unmap().Is4(), strings.HasSuffix(network, "6") && a.Unmap().Is4():
			continue
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return nil, &net.DNSError{Err: "no suitable address", Name: host, IsNotFound: true}
	}
	dialer := d.Dialer
	next := dialer.Control
	dialer.Control = func(network, address string, c syscall.RawConn) error {
		if err := DialControl(network, address, c); err != nil {
			return err
		}
		if blockLoopback {
			if ap, perr := netip.ParseAddrPort(address); perr != nil || policy.IsLoopbackAddr(ap.Addr()) {
				return fmt.Errorf("%w: loopback address %s", ErrForbiddenDestination, address)
			}
		}
		if d.BlockPrivate {
			if ap, perr := netip.ParseAddrPort(address); perr != nil || policy.IsPrivate(ap.Addr()) {
				return fmt.Errorf("%w: private address %s", ErrForbiddenDestination, address)
			}
		}
		if next != nil {
			return next(network, address, c)
		}
		return nil
	}
	var firstErr error
	for _, a := range candidates {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}

func (d *GuardedDialer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	if d.Lookup != nil {
		return d.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// GuardTransport 返回 base 的副本作为 RoundTripper：每个请求（含跟随的重定向）先按 ForbiddenHost 检查目标主机，拨号经
// GuardedDialer（lookup 为 nil 时用系统解析器）。base 为 nil 时用 http.DefaultTransport 的副本。经 HTTP 代理（Proxy，例如
// HTTPS_PROXY 环境变量）访问时连接的是代理：发出请求前先自行解析目标域名并检查，代理再次解析时的重绑定只能由代理自己的
// 出站规则拦截。
func GuardTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	return guardTransport(base, lookup, false, false, false)
}

// DefaultPublicResponseHeaderTimeout 是 GuardPublicTransport 在调用方未显式设置 ResponseHeaderTimeout 时使用的默认等待响应头上限。
// 仅限制等待上游返回响应头的时间，不影响已建立的 SSE / 流式正文长连接（D-126）。
const DefaultPublicResponseHeaderTimeout = 30 * time.Second

// GuardPublicTransport 返回禁用环境代理（Proxy=nil）、严格拦截云元数据 / 链路本地 / 回环以及所有私有与保留网段
// （含字面量 IP 与 DNS 重绑定）的直连 RoundTripper，用于远程 MCP Gateway 代理与连通性探测（D-126）。
// 若 base 未设置 ResponseHeaderTimeout，自动应用 DefaultPublicResponseHeaderTimeout，防止上游无响应头导致处理协程无限挂起。
func GuardPublicTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	if base == nil {
		base, _ = http.DefaultTransport.(*http.Transport)
	}
	direct := base.Clone()
	direct.Proxy = nil
	if direct.ResponseHeaderTimeout == 0 {
		direct.ResponseHeaderTimeout = DefaultPublicResponseHeaderTimeout
	}
	return guardTransport(direct, lookup, true, true, true)
}

func guardTransport(base *http.Transport, lookup Lookup, blockLoopback, blockDNSLoopback, blockPrivate bool) http.RoundTripper {
	if base == nil {
		base, _ = http.DefaultTransport.(*http.Transport)
	}
	tr := base.Clone()
	// Clone 会先让 base 按默认规则启用 HTTP/2，副本的 TLS 配置因此在 ALPN 中带 "h2"；但副本下面换了 DialContext，按标准库规则
	// 不再自动启用 HTTP/2，服务器选择 h2 后就会以 HTTP/1.1 读取 HTTP/2 帧（"malformed HTTP response"）。base 启用了 HTTP/2
	// 时在副本中显式保留。
	if tr.TLSClientConfig != nil && slices.Contains(tr.TLSClientConfig.NextProtos, "h2") {
		tr.ForceAttemptHTTP2 = true
	}
	d := &GuardedDialer{
		Dialer:           net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second},
		Lookup:           lookup,
		BlockLoopback:    blockLoopback,
		BlockDNSLoopback: blockDNSLoopback,
		BlockPrivate:     blockPrivate,
	}
	tr.DialContext = d.DialContext
	return &guardedTransport{base: tr, dialer: d, blockLoopback: blockLoopback, blockDNSLoopback: blockDNSLoopback, blockPrivate: blockPrivate}
}

type guardedTransport struct {
	base             *http.Transport
	dialer           *GuardedDialer
	blockLoopback    bool
	blockDNSLoopback bool
	blockPrivate     bool
}

// RoundTrip 在底层传输发送请求前检查出站红线；拒绝时也负责关闭请求体。
// 直连时在 net/http 执行 IDNA 规范化之前标记非严格 ASCII 字面量 IP 的请求，避免全角/Unicode 写法在拨号前被归一化为回环字面量；
// 经运维配置的环境 HTTP 代理转发时，上游目标及其 DNS 解析结果已在 check 中完成完整红线与回环校验，不再将上游标志误用到代理拨号上。
func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	viaProxy, err := t.check(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	if viaProxy {
		if !t.blockLoopback && t.blockDNSLoopback {
			req = req.WithContext(context.WithValue(req.Context(), allowProxyLoopbackCtxKey{}, true))
		}
	} else if req.URL != nil && (t.blockLoopback || t.blockDNSLoopback) {
		if t.blockLoopback || !isDirectLiteralIP(req.URL.Hostname()) {
			req = req.WithContext(context.WithValue(req.Context(), blockLoopbackCtxKey{}, true))
		}
	}
	return t.base.RoundTrip(req)
}

func (t *guardedTransport) check(req *http.Request) (bool, error) {
	if req.URL == nil {
		return false, ErrForbiddenDestination
	}
	host := req.URL.Hostname()
	isLit := isDirectLiteralIP(host)
	blockLoopback := t.blockPrivate || t.blockLoopback || (t.blockDNSLoopback && !isLit)
	if ForbiddenHost(host) || (blockLoopback && policy.IsLoopbackHost(host)) {
		return false, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	if t.blockPrivate && policy.IsPrivateHost(host) {
		return false, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	if t.base.Proxy == nil {
		return false, nil
	}
	if pu, err := t.base.Proxy(req); err != nil || pu == nil {
		return false, nil //nolint:nilerr // 代理选择出错时由底层 Transport 报告
	}
	if isLit {
		return true, nil
	}
	addrs, err := t.dialer.resolve(req.Context(), host)
	if err != nil {
		return false, err
	}
	for _, a := range addrs {
		if ForbiddenAddr(a) || ((t.blockLoopback || t.blockDNSLoopback || t.blockPrivate) && policy.IsLoopbackAddr(a)) || (t.blockPrivate && policy.IsPrivate(a)) {
			return false, fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a)
		}
	}
	return true, nil
}

// CloseIdleConnections 关闭底层 Transport 的空闲连接。
func (t *guardedTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

// NewGuardedClient 返回经 GuardTransport 访问、不跟随重定向的 HTTP 客户端（不设 Timeout，期限由调用方的 ctx 决定）。
func NewGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     GuardTransport(nil, lookup),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NewDNSNoLoopbackGuardedClient 返回拒绝云元数据 / 链路本地地址、并阻断所有非 IP 字面量主机名（含 localhost 与 DNS 重绑定）
// 解析到回环地址、不跟随重定向的 HTTP 客户端，适用于模型网关推理与外部后端连接（允许显式配置的字面量回环 IP）。
func NewDNSNoLoopbackGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     guardTransport(nil, lookup, false, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NewDirectDNSNoLoopbackClient 返回禁用环境代理（Proxy=nil）、在拨号阶段拒绝云元数据 / 链路本地地址并阻断所有非字面量主机名
// 解析到回环地址且禁止重定向的直连 HTTP 客户端，用于已保存自有供应商的连接测试与模型发现探测。
func NewDirectDNSNoLoopbackClient(lookup Lookup) *http.Client {
	base, _ := http.DefaultTransport.(*http.Transport)
	direct := base.Clone()
	direct.Proxy = nil
	return &http.Client{
		Transport:     guardTransport(direct, lookup, false, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NewNoLoopbackGuardedClient 返回同时拒绝云元数据 / 链路本地与回环地址（含经环境代理时的预解析检查）、不跟随重定向的 HTTP 客户端。
func NewNoLoopbackGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     guardTransport(nil, lookup, true, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NewDirectNoLoopbackClient 返回禁用环境代理（Proxy=nil）、在拨号阶段同时拦截红线地址与所有回环地址（含 NAT64 / 6to4 /
// v4-compatible）且禁止重定向的直连 HTTP 客户端，专用于未保存 / 瞬态探测以防环境代理绕过拨号守卫。
func NewDirectNoLoopbackClient(lookup Lookup) *http.Client {
	base, _ := http.DefaultTransport.(*http.Transport)
	direct := base.Clone()
	direct.Proxy = nil
	return &http.Client{
		Transport:     guardTransport(direct, lookup, true, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
