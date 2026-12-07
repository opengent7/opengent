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

// 绝对红线（云元数据/链路本地/未指定/组播）永不放行；保存期检字面量，连接期经 GuardedDialer 检解析结果与重定向。

var ErrForbiddenDestination = policy.ErrForbiddenDestination

func ForbiddenAddr(a netip.Addr) bool { return policy.ForbiddenAddr(a) }

func ForbiddenHost(host string) bool { return policy.ForbiddenHost(host) }

func IsPrivateHost(host string) bool { return policy.IsPrivateHost(host) }

func CheckURL(u *url.URL) error { return policy.CheckURL(u) }

func CheckRawURL(raw string) error { return policy.CheckRawURL(raw) }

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

func DialControlNoLoopback(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrForbiddenDestination, address)
	}
	if ForbiddenAddr(ap.Addr()) || policy.IsLoopbackAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrForbiddenDestination, ap.Addr())
	}
	return nil
}

type Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

// 自行解析域名，任一结果命中禁止地址即整体拒绝（防 DNS 重绑定混入公网 IP），并在 Dialer.Control 复检。
type GuardedDialer struct {
	Dialer        net.Dialer
	Lookup        Lookup
	BlockLoopback bool
	// 拒绝非规范字面量 IP 主机名解析到回环（防 DNS 重绑定），放行运维/测试显式写入的规范字面量回环。
	BlockDNSLoopback bool
	BlockPrivate     bool
}

type blockLoopbackCtxKey struct{}

type allowProxyLoopbackCtxKey struct{}

// 仅规范 ASCII IP 字面量（排除 v4-mapped/zone/过渡前缀）可在 BlockDNSLoopback 下豁免。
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

// 包装 base 副本在请求/重定向前检 ForbiddenHost 并用 GuardedDialer 拨号；经 HTTP 代理时仅预解析检查，代理侧重绑定须由代理拦截。
func GuardTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	return guardTransport(base, lookup, false, false, false)
}

// 与 GuardTransport 相同，但拒绝域名解析至回环地址（防 DNS 重绑定至本地管理端口，仍允许直连回环 IP 字面量用于测试/本地开发）。
func GuardDNSNoLoopbackTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	return guardTransport(base, lookup, false, true, false)
}

const DefaultPublicResponseHeaderTimeout = 30 * time.Second

// 禁环境代理、仅允许公网直连（拒绝红线/回环/私网），未设时应用 DefaultPublicResponseHeaderTimeout。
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
	// Clone 会把 "h2" 写入 ALPN，但替换 DialContext 后标准库不再自动启用 HTTP/2，会导致以 HTTP/1.1 读 HTTP/2 帧报错；此处显式保留。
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

// 发送前校验红线并在拒绝时关闭请求体；直连时须在 net/http IDNA 规范化前标记非规范 ASCII 字面量，防全角/Unicode 绕过。
// 经环境代理转发时不将该标志透传给代理拨号（上游已在 check 中完成校验）。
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

func (t *guardedTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func NewGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     GuardTransport(nil, lookup),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// 拒绝红线及域名解析到回环，禁重定向；允许显式字面量回环（同机模型后端）。
func NewDNSNoLoopbackGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     guardTransport(nil, lookup, false, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func NewDirectDNSNoLoopbackClient(lookup Lookup) *http.Client {
	base, _ := http.DefaultTransport.(*http.Transport)
	direct := base.Clone()
	direct.Proxy = nil
	return &http.Client{
		Transport:     guardTransport(direct, lookup, false, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func NewNoLoopbackGuardedClient(lookup Lookup) *http.Client {
	return &http.Client{
		Transport:     guardTransport(nil, lookup, true, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func NewDirectNoLoopbackClient(lookup Lookup) *http.Client {
	base, _ := http.DefaultTransport.(*http.Transport)
	direct := base.Clone()
	direct.Proxy = nil
	return &http.Client{
		Transport:     guardTransport(direct, lookup, true, true, false),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
