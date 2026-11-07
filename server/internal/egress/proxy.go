package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// maxSniffBytes 是判定目标域名时最多读取的字节数（TLS ClientHello 或 HTTP 请求头）。
const maxSniffBytes = 32 << 10

// Proxy 转发实例的出站连接（需求文档 §8.6.7"SNI / Host 判定"）：实例按 DNS 应答连到代理的某个端口，代理从
// TLS SNI 或 HTTP Host 取目标域名，核对规则后自行解析域名并转发到同一端口。另提供 HTTP CONNECT 端口，
// 供显式使用代理的工具访问非 HTTP 协议（按域名或 IP / CIDR + 端口规则）。
type Proxy struct {
	Tables *Tables
	// Resolve 解析真实地址（使用上游 DNS，不使用实例的 DNS）。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial 连接目标。
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	Report       Reporter
	Now          func() time.Time
	Logger       *slog.Logger
	SniffTimeout time.Duration
	DialTimeout  time.Duration
}

// ServeTransparent 在 l 上接受实例连接；port 是该监听对应的目标端口。
func (p *Proxy) ServeTransparent(ctx context.Context, l net.Listener, port uint16) error {
	return p.serve(ctx, l, func(ctx context.Context, conn net.Conn) { p.handleTransparent(ctx, conn, port) })
}

// ServeConnect 在 l 上接受 HTTP CONNECT 请求。
func (p *Proxy) ServeConnect(ctx context.Context, l net.Listener) error {
	return p.serve(ctx, l, func(ctx context.Context, conn net.Conn) { p.handleConnect(ctx, conn) })
}

func (p *Proxy) serve(ctx context.Context, l net.Listener, handle func(context.Context, net.Conn)) error {
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var activeMu sync.Mutex
	active := make(map[net.Conn]struct{})
	closeActive := func() {
		activeMu.Lock()
		conns := make([]net.Conn, 0, len(active))
		for conn := range active {
			conns = append(conns, conn)
		}
		activeMu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	stop := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			_ = l.Close()
			closeActive()
		case <-stop:
		}
	}()
	defer func() {
		cancel()
		close(stop)
		_ = l.Close()
		closeActive()
		wg.Wait()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return fmt.Errorf("accept: %w", err)
		}
		activeMu.Lock()
		if runCtx.Err() != nil {
			activeMu.Unlock()
			_ = conn.Close()
			continue
		}
		active[conn] = struct{}{}
		activeMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				activeMu.Lock()
				delete(active, conn)
				activeMu.Unlock()
			}()
			defer func() { _ = conn.Close() }()
			handle(runCtx, conn)
		}()
	}
}

// client 按来源地址识别实例；未知来源记录拦截并返回 false。
func (p *Proxy) client(conn net.Conn) (Client, Policy, bool) {
	from, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return Client{}, Policy{}, false
	}
	c, pol, ok := p.Tables.Current().Lookup(from.Addr())
	if !ok {
		p.Report.Blocked(BlockEvent{ClientIP: from.Addr(), Reason: ReasonUnknownClient})
	}
	return c, pol, ok
}

func (p *Proxy) handleTransparent(ctx context.Context, conn net.Conn, port uint16) {
	c, pol, ok := p.client(conn)
	if !ok {
		return
	}
	p.TransparentAs(ctx, conn, port, c, pol)
}

// TransparentAs 按 SNI / Host 转发一条已知实例的连接（实例主动隧道的出站，D-061：身份来自证书，不按来源地址识别）。
// port 是实例连接的目标端口。调用方负责关闭 conn。
func (p *Proxy) TransparentAs(ctx context.Context, conn net.Conn, port uint16, c Client, pol Policy) {
	_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	host, prefix := sniffHost(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if host == "" {
		p.Report.Blocked(BlockEvent{Client: c, Port: port, Reason: ReasonNoTarget})
		return
	}
	upstream, ok := p.connectTarget(ctx, c, pol, host, port)
	if !ok {
		return
	}
	defer func() { _ = upstream.Close() }()
	stopClose := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stopClose()
	if _, err := upstream.Write(prefix); err != nil {
		return
	}
	pipe(conn, upstream)
}

func (p *Proxy) handleConnect(ctx context.Context, conn net.Conn) {
	c, pol, ok := p.client(conn)
	if !ok {
		return
	}
	p.ConnectAs(ctx, conn, c, pol)
}

// ConnectAs 处理一条已知实例的 HTTP CONNECT 连接（实例主动隧道的出站，D-061）。调用方负责关闭 conn。
func (p *Proxy) ConnectAs(ctx context.Context, conn net.Conn, c Client, pol Policy) {
	_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	br := bufio.NewReaderSize(io.LimitReader(conn, maxSniffBytes), 4096)
	req, err := http.ReadRequest(br)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	if req.Method != http.MethodConnect {
		_, _ = io.WriteString(conn, "HTTP/1.1 405 Method Not Allowed\r\nConnection: close\r\n\r\n")
		return
	}
	host, portStr, err := net.SplitHostPort(req.Host)
	port, perr := strconv.ParseUint(portStr, 10, 16)
	if err != nil || perr != nil || port == 0 {
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
		return
	}
	upstream, ok := p.connectTarget(ctx, c, pol, host, uint16(port))
	if !ok {
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return
	}
	defer func() { _ = upstream.Close() }()
	stopClose := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stopClose()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	// CONNECT 请求之后客户端可能已经发出的数据。
	if n := br.Buffered(); n > 0 {
		buf, _ := br.Peek(n)
		if _, err := upstream.Write(buf); err != nil {
			return
		}
	}
	pipe(conn, upstream)
}

// connectTarget 核对规则、解析并连接目标。host 可以是域名或 IP 字面量。
func (p *Proxy) connectTarget(ctx context.Context, c Client, pol Policy, host string, port uint16) (net.Conn, bool) {
	now := p.Now()
	var addrs []netip.Addr
	viaDomain := false
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip.Unmap()}
	} else {
		name := NormalizeHost(host)
		if name == "" || !pol.DomainAllowed(name, port, now) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Port: port, Reason: ReasonDomainNotAllow})
			return nil, false
		}
		rctx, cancel := context.WithTimeout(ctx, p.DialTimeout)
		addrs, err = p.Resolve(rctx, name)
		cancel()
		if err != nil || len(addrs) == 0 {
			p.Report.Blocked(BlockEvent{Client: c, Host: name, Port: port, Reason: ReasonResolveFailed})
			return nil, false
		}
		host, viaDomain = name, true
	}
	var lastErr error
	for _, a := range addrs {
		a = a.Unmap()
		// 只用 IPv4（DNS 应答已强制 IPv4，代理的外网出口也按 IPv4 规划）。
		if !a.Is4() {
			continue
		}
		if !pol.AddressAllowed(a, port, viaDomain, now) && (!viaDomain || !pol.PlatformAddressAllowed(host, a, port, now)) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, p.DialTimeout)
		conn, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(a, port).String())
		cancel()
		if err == nil {
			return conn, true
		}
		lastErr = err
	}
	if lastErr != nil {
		p.Logger.DebugContext(ctx, "egress dial failed", "instance_id", c.InstanceID, "host", host, "port", port, "error", lastErr)
	}
	return nil, false
}

// sniffHost 从连接开头的 TLS ClientHello（SNI）或 HTTP 请求（Host）取得目标域名，并返回已读取的字节
// （转发时原样补发给目标）。都不是时返回空字符串。
func sniffHost(conn net.Conn) (string, []byte) {
	var rec bytes.Buffer
	br := bufio.NewReaderSize(io.TeeReader(io.LimitReader(conn, maxSniffBytes), &rec), 4096)
	first, err := br.Peek(1)
	if err != nil {
		return "", nil
	}
	if first[0] == 0x16 { // TLS handshake 记录
		host := tlsServerName(br)
		return host, rec.Bytes()
	}
	req, err := http.ReadRequest(br)
	if err != nil || req.Method == http.MethodConnect {
		return "", nil
	}
	// http.ReadRequest 只读到请求头结束；已缓冲的请求体在 rec 中，一并补发。
	return req.Host, rec.Bytes()
}

var errSniffed = errors.New("sniffed")

// tlsServerName 用 crypto/tls 解析 ClientHello 取 SNI，随后中止握手（不向客户端写任何数据）。
func tlsServerName(r io.Reader) string {
	var name string
	_ = tls.Server(readOnlyConn{r: r}, &tls.Config{
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			name = h.ServerName
			return nil, errSniffed
		},
		MinVersion: tls.VersionTLS12,
	}).Handshake()
	return name
}

// readOnlyConn 只用于解析 ClientHello：读取来自缓冲，写入被丢弃。
type readOnlyConn struct{ r io.Reader }

// Read 从受字节数限制的缓冲读取 ClientHello。
func (c readOnlyConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// Write 丢弃 TLS 握手输出，防止窥探过程改变原连接。
func (readOnlyConn) Write(b []byte) (int, error) { return len(b), nil }

// Close 不关闭底层连接，其生命周期由代理转发流程管理。
func (readOnlyConn) Close() error { return nil }

// LocalAddr 返回 nil，因为窥探握手不依赖本地地址。
func (readOnlyConn) LocalAddr() net.Addr { return nil }

// RemoteAddr 返回 nil，因为窥探握手不依赖对端地址。
func (readOnlyConn) RemoteAddr() net.Addr { return nil }

// SetDeadline 不覆盖代理在原连接上设置的窥探期限。
func (readOnlyConn) SetDeadline(time.Time) error { return nil }

// SetReadDeadline 保留代理在原连接上设置的读取期限。
func (readOnlyConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline 不设置写期限，因为握手输出直接丢弃。
func (readOnlyConn) SetWriteDeadline(time.Time) error { return nil }

// pipe 双向复制，任一方向结束后半关闭对端写方向，两个方向都结束后返回。
func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}
