package egress

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSniffBytes            = 32 << 10
	HeaderPublicOnly         = "X-OpenGent-Egress-Public-Only"
	HeaderPublicOnlyEnforced = "enforced"
)

type Proxy struct {
	Tables       *Tables
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)
	ResolveAll   func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	Report       Reporter
	Now          func() time.Time
	Logger       *slog.Logger
	SniffTimeout time.Duration
	DialTimeout  time.Duration
	BlockPrivate bool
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

type policyMatcher interface {
	DomainAllowed(host string, port uint16, now time.Time) bool
	AddressAllowed(addr netip.Addr, port uint16, viaDomain bool, now time.Time) bool
	PlatformAddressAllowed(host string, addr netip.Addr, port uint16, now time.Time) bool
}

func (p *Proxy) clientMatcher(conn net.Conn) *flowPolicy {
	from, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return nil
	}
	c, _, ok := p.Tables.Current().lookupMatcher(from.Addr())
	if !ok {
		p.Report.Blocked(BlockEvent{ClientIP: from.Addr(), Reason: ReasonUnknownClient})
		return nil
	}
	return p.Tables.flowPolicy(c)
}

func (p *Proxy) policyFor(c Client, pol Policy) *flowPolicy {
	if p.Tables != nil && c.IP.IsValid() {
		return p.Tables.flowPolicy(c)
	}
	return &flowPolicy{client: c, matcher: pol}
}

func (p *Proxy) handleTransparent(ctx context.Context, conn net.Conn, port uint16) {
	p.transparentWithMatcher(ctx, conn, port, p.clientMatcher(conn))
}

func (p *Proxy) TransparentAs(ctx context.Context, conn net.Conn, port uint16, c Client, pol Policy) {
	p.transparentWithMatcher(ctx, conn, port, p.policyFor(c, pol))
}

func (p *Proxy) transparentWithMatcher(ctx context.Context, conn net.Conn, port uint16, pol *flowPolicy) {
	if pol == nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	host, prefix := sniffHost(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if host == "" {
		p.Report.Blocked(BlockEvent{Client: pol.client, Port: port, Reason: ReasonNoTarget})
		return
	}
	flow, ok := p.connectTarget(ctx, pol, host, port, false)
	if !ok {
		return
	}
	defer flow.close()
	go flow.watch(conn)
	upstream := flow.upstream
	if _, err := upstream.Write(prefix); err != nil {
		return
	}
	pipe(conn, upstream)
}

func (p *Proxy) handleConnect(ctx context.Context, conn net.Conn) {
	p.connectWithMatcher(ctx, conn, p.clientMatcher(conn))
}

// external: Drain CONNECT request headers before writing 403 so unread kernel buffers do not trigger TCP RST.
func (p *Proxy) RejectUnknownConnect(conn net.Conn) {
	if p.SniffTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	}
	br := bufio.NewReaderSize(io.LimitReader(conn, maxSniffBytes), 4096)
	req, err := http.ReadRequest(br)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	_ = req.Body.Close()
	if p.SniffTimeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(p.SniffTimeout))
	}
	_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
	_ = conn.SetWriteDeadline(time.Time{})
}

func (p *Proxy) ConnectAs(ctx context.Context, conn net.Conn, c Client, pol Policy) {
	p.connectWithMatcher(ctx, conn, p.policyFor(c, pol))
}

func (p *Proxy) connectWithMatcher(ctx context.Context, conn net.Conn, pol *flowPolicy) {
	if pol == nil {
		p.RejectUnknownConnect(conn)
		return
	}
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
	publicOnly := slices.ContainsFunc(req.Header.Values(HeaderPublicOnly), func(v string) bool {
		return strings.TrimSpace(v) == "1"
	})
	flow, ok := p.connectTarget(ctx, pol, host, uint16(port), publicOnly)
	if !ok {
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return
	}
	defer flow.close()
	go flow.watch(conn)
	upstream := flow.upstream
	connectOK := "HTTP/1.1 200 Connection Established\r\n\r\n"
	if publicOnly {
		connectOK = "HTTP/1.1 200 Connection Established\r\n" + HeaderPublicOnly + ": " + HeaderPublicOnlyEnforced + "\r\n\r\n"
	}
	if _, err := io.WriteString(conn, connectOK); err != nil {
		return
	}
	if n := br.Buffered(); n > 0 {
		buf, _ := br.Peek(n)
		if _, err := upstream.Write(buf); err != nil {
			return
		}
	}
	pipe(conn, upstream)
}

func isStrictPublicDisallowed(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
	return !a.IsValid() || IsPrivate(a) || ForbiddenAddr(a) || IsLoopbackAddr(a) || IsMetadata(a)
}

func (p *Proxy) connectTarget(ctx context.Context, pol *flowPolicy, host string, port uint16, publicOnly bool) (*activeFlow, bool) {
	c := pol.client
	var addrs []netip.Addr
	viaDomain := false
	if ip, err := netip.ParseAddr(host); err == nil {
		unmapped := ip.Unmap()
		if publicOnly && isStrictPublicDisallowed(unmapped) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: unmapped, Port: port, Reason: ReasonAddressNotAllow})
			return nil, false
		}
		addrs = []netip.Addr{unmapped}
	} else {
		name := NormalizeHost(host)
		if name == "" || !pol.domainAllowed(name, port, p.Now()) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Port: port, Reason: ReasonDomainNotAllow})
			return nil, false
		}
		resolveFn := p.Resolve
		if publicOnly && p.ResolveAll != nil {
			resolveFn = p.ResolveAll
		}
		rctx, cancel := context.WithTimeout(ctx, p.DialTimeout)
		addrs, err = resolveFn(rctx, name)
		cancel()
		if err != nil || len(addrs) == 0 {
			p.Report.Blocked(BlockEvent{Client: c, Host: name, Port: port, Reason: ReasonResolveFailed})
			return nil, false
		}
		host, viaDomain = name, true
	}
	if publicOnly {
		for _, raw := range addrs {
			a := raw.Unmap()
			if isStrictPublicDisallowed(a) {
				p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
				return nil, false
			}
		}
	}
	var lastErr error
	for _, a := range addrs {
		a = a.Unmap()
		if !a.Is4() {
			continue
		}
		flow := &activeFlow{proxy: p, policy: pol, host: host, addr: a, port: port, viaDomain: viaDomain, publicOnly: publicOnly}
		flowCtx, ok := flow.register(ctx)
		if !ok {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
			continue
		}
		dctx, cancel := context.WithTimeout(flowCtx, p.DialTimeout)
		conn, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(a, port).String())
		cancel()
		flow.upstream = conn
		if err == nil && flow.valid() {
			return flow, true
		}
		revoked := flowCtx.Err() != nil
		flow.close()
		if revoked || err == nil {
			return nil, false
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
	if first[0] == 0x16 {
		host := tlsServerName(br)
		return host, rec.Bytes()
	}
	req, err := http.ReadRequest(br)
	if err != nil || req.Method == http.MethodConnect {
		return "", nil
	}
	return req.Host, rec.Bytes()
}

const (
	tlsRecordTypeHandshake  = 0x16
	tlsHandshakeClientHello = 0x01
	tlsExtServerName        = 0x0000
	tlsSNIHostName          = 0x00
	// external: RFC 5246 §6.2.1 / RFC 8446 §5.1 maximum TLS plaintext record length.
	tlsMaxRecordLen      = 16384
	tlsMaxClientHelloLen = maxSniffBytes
	tlsSniffPoolBufSize  = 4096
)

type tlsSniffBuf struct {
	hdr [5]byte
	buf []byte
}

var tlsSniffPool = sync.Pool{
	New: func() any {
		return &tlsSniffBuf{buf: make([]byte, 0, tlsSniffPoolBufSize)}
	},
}

func putTLSSniffBuf(sb *tlsSniffBuf) {
	if cap(sb.buf) > tlsMaxRecordLen {
		sb.buf = make([]byte, 0, tlsSniffPoolBufSize)
	} else {
		sb.buf = sb.buf[:0]
	}
	tlsSniffPool.Put(sb)
}

func readTLSHandshakeRecord(r io.Reader, sb *tlsSniffBuf) bool {
	if _, err := io.ReadFull(r, sb.hdr[:]); err != nil {
		return false
	}
	if sb.hdr[0] != tlsRecordTypeHandshake || sb.hdr[1] != 0x03 || sb.hdr[2] > 0x04 {
		return false
	}
	recLen := int(sb.hdr[3])<<8 | int(sb.hdr[4])
	if recLen == 0 || recLen > tlsMaxRecordLen {
		return false
	}
	oldLen := len(sb.buf)
	if oldLen+recLen > tlsMaxClientHelloLen {
		return false
	}
	if cap(sb.buf) < oldLen+recLen {
		grown := make([]byte, oldLen+recLen)
		copy(grown, sb.buf)
		sb.buf = grown
	} else {
		sb.buf = sb.buf[:oldLen+recLen]
	}
	_, err := io.ReadFull(r, sb.buf[oldLen:])
	return err == nil
}

func tlsServerName(r io.Reader) string {
	sb, _ := tlsSniffPool.Get().(*tlsSniffBuf)
	if sb == nil {
		sb = &tlsSniffBuf{buf: make([]byte, 0, tlsSniffPoolBufSize)}
	}
	sb.buf = sb.buf[:0]
	defer putTLSSniffBuf(sb)

	for len(sb.buf) < 4 {
		if !readTLSHandshakeRecord(r, sb) {
			return ""
		}
	}
	if sb.buf[0] != tlsHandshakeClientHello {
		return ""
	}
	msgLen := int(sb.buf[1])<<16 | int(sb.buf[2])<<8 | int(sb.buf[3])
	if msgLen == 0 || 4+msgLen > tlsMaxClientHelloLen {
		return ""
	}
	for len(sb.buf) < 4+msgLen {
		if !readTLSHandshakeRecord(r, sb) {
			return ""
		}
	}
	sni, ok := parseClientHelloSNI(sb.buf[4 : 4+msgLen])
	if !ok || len(sni) == 0 {
		return ""
	}
	return string(sni)
}

func parseClientHelloSNI(body []byte) ([]byte, bool) {
	if len(body) < 35 {
		return nil, false
	}
	pos := 34
	sidLen := int(body[pos])
	pos++
	if sidLen > 32 || pos+sidLen+2 > len(body) {
		return nil, false
	}
	pos += sidLen

	csLen := int(body[pos])<<8 | int(body[pos+1])
	pos += 2
	if csLen < 2 || csLen%2 != 0 || pos+csLen+1 > len(body) {
		return nil, false
	}
	pos += csLen

	compLen := int(body[pos])
	pos++
	if compLen < 1 || pos+compLen > len(body) {
		return nil, false
	}
	pos += compLen

	if pos == len(body) {
		return nil, true
	}
	if pos+2 > len(body) {
		return nil, false
	}
	extTotalLen := int(body[pos])<<8 | int(body[pos+1])
	pos += 2
	if pos+extTotalLen != len(body) {
		return nil, false
	}

	var sni []byte
	seenSNI := false
	for pos < len(body) {
		if pos+4 > len(body) {
			return nil, false
		}
		extType := uint16(body[pos])<<8 | uint16(body[pos+1])
		extLen := int(body[pos+2])<<8 | int(body[pos+3])
		pos += 4
		if pos+extLen > len(body) {
			return nil, false
		}
		if extType == tlsExtServerName {
			if seenSNI {
				return nil, false
			}
			seenSNI = true
			extData := body[pos : pos+extLen]
			if len(extData) < 2 {
				return nil, false
			}
			listLen := int(extData[0])<<8 | int(extData[1])
			if listLen == 0 || 2+listLen != len(extData) {
				return nil, false
			}
			list := extData[2:]
			for len(list) > 0 {
				if len(list) < 3 {
					return nil, false
				}
				nameType := list[0]
				nameLen := int(list[1])<<8 | int(list[2])
				if nameLen == 0 || 3+nameLen > len(list) {
					return nil, false
				}
				name := list[3 : 3+nameLen]
				list = list[3+nameLen:]
				if nameType != tlsSNIHostName {
					continue
				}
				if len(sni) != 0 || name[len(name)-1] == '.' {
					return nil, false
				}
				sni = name
			}
		}
		pos += extLen
	}
	return sni, true
}

const egressPipeBufSize = 32 << 10

var egressPipeBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, egressPipeBufSize)
		return &b
	},
}

func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		bufp, _ := egressPipeBufPool.Get().(*[]byte)
		if bufp == nil {
			buf := make([]byte, egressPipeBufSize)
			bufp = &buf
		}
		defer egressPipeBufPool.Put(bufp)
		_, _ = io.CopyBuffer(dst, src, *bufp)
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
