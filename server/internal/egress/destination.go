package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 平台进程（控制面、Gateway）自己发起的出站连接的绝对红线（AGENTS.md §3.6、需求文档 §8.6.7）：云元数据地址与主机名、链路本地、
// 未指定与组播地址在任何配置下都不能作为目标。回环与私有地址不在这里处理：私有化部署的后端合法地位于内网，各调用方按自己的
// 策略决定（例如模型网关连接另外拒绝回环，OIDC 与 Git 只允许公网）。
//
// 校验分两层：保存时用 ForbiddenHost / CheckURL 拒绝地址字面量（含十进制、八进制、十六进制等旧式 IPv4 写法与 IPv4 映射的 IPv6）
// 与元数据主机名；连接时用 GuardedDialer / GuardTransport 检查解析出的每个地址，域名解析到红线地址（含 DNS 重绑定）与重定向到
// 红线地址都在建立连接前失败。

// ErrForbiddenDestination 表示目标是云元数据、链路本地、未指定或组播地址，任何规则都不能放行。
var ErrForbiddenDestination = errors.New("destination is a cloud metadata, link-local or reserved address and is never allowed")

var (
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// 内嵌 IPv4 的 IPv6 写法：NAT64 知名前缀、6to4 与已废弃的 IPv4 兼容地址。经这些地址可能到达内嵌的 IPv4 地址。
	nat64        = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local   = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	v4Compatible = netip.MustParsePrefix("::/96")
)

// ForbiddenAddr 报告地址是否永远不能作为出站目标：云元数据地址、链路本地单播与组播（169.254.0.0/16、fe80::/10）、组播、
// 未指定与 0.0.0.0/8，以及以 IPv4 映射 / 兼容、NAT64、6to4 形式内嵌这些 IPv4 地址的 IPv6 地址。无效地址视为禁止。
func ForbiddenAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.WithZone("").Unmap()
	if a.Is6() {
		if v4, ok := embeddedIPv4(a); ok && forbiddenUnmapped(v4) {
			return true
		}
	}
	return forbiddenUnmapped(a)
}

func forbiddenUnmapped(a netip.Addr) bool {
	return IsMetadata(a) || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() ||
		(a.Is4() && thisNetwork.Contains(a))
}

func embeddedIPv4(a netip.Addr) (netip.Addr, bool) {
	b := a.As16()
	switch {
	case nat64.Contains(a), v4Compatible.Contains(a) && !a.IsUnspecified() && !a.IsLoopback():
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case nat64Local.Contains(a):
		// RFC 8215 本地 NAT64 前缀常用 /96 长度
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case sixToFour.Contains(a):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

// ForbiddenHost 报告 URL 的主机（u.Hostname()，也接受带方括号与 IPv6 zone 的写法、结尾的点与大小写变化）是否是红线目标：
// 元数据主机名（含其子域名）、红线 IP 字面量，或者按 inet_aton 规则（十进制整数、八进制、十六进制、省略的段）解析为红线地址的
// 数字写法。空主机视为禁止。域名解析后的地址只能在连接时检查（GuardedDialer）。
func ForbiddenHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return true
	}
	if IsMetadataHost(host) {
		return true
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return ForbiddenAddr(a)
	}
	if a, ok := parseLegacyIPv4(host); ok {
		return ForbiddenAddr(a)
	}
	return false
}

// parseLegacyIPv4 按 inet_aton 解析数字写法的 IPv4（1–4 段，每段十进制、0 开头的八进制或 0x 开头的十六进制，最后一段填满余下
// 字节）。部分系统解析器（例如 glibc / macOS 的 getaddrinfo）接受这些写法。
func parseLegacyIPv4(s string) (netip.Addr, bool) {
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		base := 10
		switch {
		case strings.HasPrefix(p, "0x"):
			p, base = p[2:], 16
		case len(p) > 1 && p[0] == '0':
			p, base = p[1:], 8
		}
		if p == "" && base == 16 {
			// "0x" 本身是 0
			p = "0"
		}
		v, err := strconv.ParseUint(p, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[i] = v
	}
	var n uint64
	for i, v := range vals[:len(vals)-1] {
		if v > 0xff {
			return netip.Addr{}, false
		}
		n |= v << (8 * (3 - i))
	}
	last := vals[len(vals)-1]
	if last >= 1<<(8*(5-len(vals))) {
		return netip.Addr{}, false
	}
	n |= last
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(n)) //nolint:gosec // n < 1<<32：每段与最后一段的上限已检查
	return netip.AddrFrom4(b), true
}

// CheckURL 在 u 的主机是红线目标时返回包装了 ErrForbiddenDestination 的错误。
func CheckURL(u *url.URL) error {
	if u == nil || ForbiddenHost(u.Hostname()) {
		return ErrForbiddenDestination
	}
	return nil
}

// CheckRawURL 解析 raw 并调用 CheckURL；解析失败返回解析错误（格式校验由调用方负责）。
func CheckRawURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	return CheckURL(u)
}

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
}

// DialContext 实现 net.Dialer.DialContext 的签名。
func (d *GuardedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if ForbiddenHost(host) {
		return nil, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var candidates []netip.Addr
	for _, a := range addrs {
		if ForbiddenAddr(a) {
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
	d := &GuardedDialer{Dialer: net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}, Lookup: lookup}
	tr.DialContext = d.DialContext
	return &guardedTransport{base: tr, dialer: d}
}

type guardedTransport struct {
	base   *http.Transport
	dialer *GuardedDialer
}

// RoundTrip 在底层传输发送请求前检查出站红线；拒绝时也负责关闭请求体。
func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.check(req); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return t.base.RoundTrip(req)
}

func (t *guardedTransport) check(req *http.Request) error {
	if req.URL == nil {
		return ErrForbiddenDestination
	}
	host := req.URL.Hostname()
	if ForbiddenHost(host) {
		return fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	if t.base.Proxy == nil {
		return nil
	}
	if pu, err := t.base.Proxy(req); err != nil || pu == nil {
		return nil //nolint:nilerr // 代理选择出错时由底层 Transport 报告
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return nil
	}
	addrs, err := t.dialer.resolve(req.Context(), host)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if ForbiddenAddr(a) {
			return fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a)
		}
	}
	return nil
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
