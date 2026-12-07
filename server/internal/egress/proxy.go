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

const maxSniffBytes = 32 << 10

type Proxy struct {
	Tables *Tables
	// 必须使用上游 DNS，不可走实例 DNS。
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	Report       Reporter
	Now          func() time.Time
	Logger       *slog.Logger
	SniffTimeout time.Duration
	DialTimeout  time.Duration
}

func (p *Proxy) ServeTransparent(ctx context.Context, l net.Listener, port uint16) error {
	return p.serve(ctx, l, func(ctx context.Context, conn net.Conn) { p.handleTransparent(ctx, conn, port) })
}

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

// 调用方负责关闭 conn。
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

// 调用方负责关闭 conn。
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
	// CONNECT 之后客户端可能已预先发出管道化数据，须原样转发。
	if n := br.Buffered(); n > 0 {
		buf, _ := br.Peek(n)
		if _, err := upstream.Write(buf); err != nil {
			return
		}
	}
	pipe(conn, upstream)
}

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
		// 仅拨号 IPv4（DNS 应答已强制 IPv4，代理出口亦按 IPv4 规划）。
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
	// ReadRequest 只读到头尾；已缓冲的请求体在 rec 中一并补发。
	return req.Host, rec.Bytes()
}

var errSniffed = errors.New("sniffed")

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

type readOnlyConn struct{ r io.Reader }

func (c readOnlyConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (readOnlyConn) Write(b []byte) (int, error) { return len(b), nil }

func (readOnlyConn) Close() error { return nil }

func (readOnlyConn) LocalAddr() net.Addr { return nil }

func (readOnlyConn) RemoteAddr() net.Addr { return nil }

func (readOnlyConn) SetDeadline(time.Time) error { return nil }

func (readOnlyConn) SetReadDeadline(time.Time) error { return nil }

func (readOnlyConn) SetWriteDeadline(time.Time) error { return nil }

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
