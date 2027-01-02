package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type DNSServer struct {
	Tables               *Tables
	ProxyIP              netip.Addr
	ProxyIPFor           func(client netip.Addr) netip.Addr
	TTL                  uint32
	Report               Reporter
	Now                  func() time.Time
	Logger               *slog.Logger
	MaxTCPConns          int
	MaxTCPConnsPerClient int
}

const (
	defaultMaxDNSTCPConns          = 512
	defaultMaxDNSTCPConnsPerClient = 16
	dnsUDPPacketBufSize            = 1500
	dnsResponseBufInitCap          = 512
	dnsResponseBufMaxCap           = 4096
	minDNSUDPWorkers               = 4
	maxDNSUDPWorkers               = 32
	dnsUDPQueuePerWorker           = 64
)

type dnsUDPPacket struct {
	buf  *[]byte
	n    int
	from netip.AddrPort
}

var (
	dnsUDPPacketPool = sync.Pool{
		New: func() any {
			b := make([]byte, dnsUDPPacketBufSize)
			return &b
		},
	}
	dnsRespBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, dnsResponseBufInitCap)
			return &b
		},
	}
)

func getDNSUDPPacketBuf() *[]byte {
	p, _ := dnsUDPPacketPool.Get().(*[]byte)
	if p == nil || len(*p) < dnsUDPPacketBufSize {
		b := make([]byte, dnsUDPPacketBufSize)
		return &b
	}
	*p = (*p)[:dnsUDPPacketBufSize]
	return p
}

func putDNSUDPPacketBuf(p *[]byte) {
	if p == nil || cap(*p) < dnsUDPPacketBufSize || cap(*p) > dnsResponseBufMaxCap {
		return
	}
	*p = (*p)[:dnsUDPPacketBufSize]
	dnsUDPPacketPool.Put(p)
}

func getDNSRespBuf() *[]byte {
	p, _ := dnsRespBufPool.Get().(*[]byte)
	if p == nil {
		b := make([]byte, 0, dnsResponseBufInitCap)
		return &b
	}
	*p = (*p)[:0]
	return p
}

func putDNSRespBuf(p *[]byte) {
	if p == nil || cap(*p) > dnsResponseBufMaxCap {
		return
	}
	*p = (*p)[:0]
	dnsRespBufPool.Put(p)
}

func (s *DNSServer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *DNSServer) Answer(client netip.Addr, req []byte) ([]byte, error) {
	return s.answerInto(client, req, make([]byte, 0, dnsResponseBufInitCap))
}

func (s *DNSServer) answerInto(client netip.Addr, req, dst []byte) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(req)
	if err != nil {
		return nil, fmt.Errorf("parse dns header: %w", err)
	}
	if h.Response {
		return nil, errors.New("not a query")
	}
	q, err := p.Question()
	if err != nil {
		return nil, fmt.Errorf("parse dns question: %w", err)
	}
	resp := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired, RecursionAvailable: true}
	c, pol, known := s.Tables.Current().lookupMatcher(client)
	switch {
	case !known:
		resp.RCode = dnsmessage.RCodeRefused
	case h.OpCode != 0 || q.Class != dnsmessage.ClassINET:
		resp.RCode = dnsmessage.RCodeNotImplemented
	default:
		name := NormalizeHost(q.Name.String())
		if name == "" || !pol.DomainAllowed(name, 0, s.now()) {
			resp.RCode = dnsmessage.RCodeNameError
			if (q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeAAAA) && s.Report != nil {
				s.Report.Blocked(BlockEvent{Client: c, Host: name, Reason: ReasonDNSNotAllowed})
			}
		}
	}
	b := dnsmessage.NewBuilder(dst[:0], resp)
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, fmt.Errorf("start dns questions: %w", err)
	}
	if err := b.Question(q); err != nil {
		return nil, fmt.Errorf("write dns question: %w", err)
	}
	if err := b.StartAnswers(); err != nil {
		return nil, fmt.Errorf("start dns answers: %w", err)
	}
	if resp.RCode == dnsmessage.RCodeSuccess && q.Type == dnsmessage.TypeA {
		proxyIP := s.ProxyIP
		if s.ProxyIPFor != nil {
			proxyIP = s.ProxyIPFor(client)
		}
		if proxyIP.Is4() {
			rh := dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: s.TTL}
			if err := b.AResource(rh, dnsmessage.AResource{A: proxyIP.As4()}); err != nil {
				return nil, fmt.Errorf("write dns answer: %w", err)
			}
		}
	}
	return b.Finish()
}

func (s *DNSServer) ServeUDP(ctx context.Context, conn *net.UDPConn) error {
	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(runCtx, func() {
		_ = conn.Close()
	})
	workers := min(max(runtime.GOMAXPROCS(0)*2, minDNSUDPWorkers), maxDNSUDPWorkers)
	jobs := make(chan dnsUDPPacket, workers*dnsUDPQueuePerWorker)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		stop()
		close(jobs)
		wg.Wait()
	}()
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			respPtr := getDNSRespBuf()
			defer putDNSRespBuf(respPtr)
			for pkt := range jobs {
				if runCtx.Err() != nil {
					putDNSUDPPacketBuf(pkt.buf)
					continue
				}
				out, err := s.answerInto(pkt.from.Addr(), (*pkt.buf)[:pkt.n], (*respPtr)[:0])
				putDNSUDPPacketBuf(pkt.buf)
				if err != nil {
					if s.Logger != nil {
						s.Logger.DebugContext(runCtx, "drop dns query", "client", pkt.from.Addr(), "error", err)
					}
					continue
				}
				_, _ = conn.WriteToUDPAddrPort(out, pkt.from)
				if cap(out) <= dnsResponseBufMaxCap {
					*respPtr = out[:0]
				}
			}
		}()
	}
	for {
		pktBuf := getDNSUDPPacketBuf()
		n, from, err := conn.ReadFromUDPAddrPort(*pktBuf)
		if err != nil {
			putDNSUDPPacketBuf(pktBuf)
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read dns query: %w", err)
		}
		select {
		case jobs <- dnsUDPPacket{buf: pktBuf, n: n, from: from}:
		case <-runCtx.Done():
			putDNSUDPPacketBuf(pktBuf)
			return nil
		}
	}
}

func (s *DNSServer) ServeTCP(ctx context.Context, l net.Listener) error {
	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(runCtx, func() {
		_ = l.Close()
	})
	maxConns := s.MaxTCPConns
	if maxConns <= 0 {
		maxConns = defaultMaxDNSTCPConns
	}
	perClient := s.MaxTCPConnsPerClient
	if perClient <= 0 {
		perClient = defaultMaxDNSTCPConnsPerClient
	}
	slots := make(chan struct{}, maxConns)
	var mu sync.Mutex
	active := map[netip.Addr]int{}
	release := func(client netip.Addr) {
		mu.Lock()
		if active[client]--; active[client] <= 0 {
			delete(active, client)
		}
		mu.Unlock()
		<-slots
	}
	var wg sync.WaitGroup
	defer func() {
		cancel()
		stop()
		_ = l.Close()
		wg.Wait()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("accept dns connection: %w", err)
		}
		client := remoteAddr(conn)
		select {
		case slots <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		mu.Lock()
		if active[client] >= perClient {
			mu.Unlock()
			<-slots
			_ = conn.Close()
			continue
		}
		active[client]++
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer release(client)
			stopClose := context.AfterFunc(runCtx, func() { _ = conn.Close() })
			defer stopClose()
			s.serveTCPConn(conn)
		}()
	}
}

func remoteAddr(conn net.Conn) netip.Addr {
	ap, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

func (s *DNSServer) serveTCPConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	from, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return
	}
	reqPtr := getDNSUDPPacketBuf()
	defer putDNSUDPPacketBuf(reqPtr)
	respPtr := getDNSRespBuf()
	defer putDNSRespBuf(respPtr)
	framePtr := getDNSRespBuf()
	defer putDNSRespBuf(framePtr)
	for {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		msgLen := int(binary.BigEndian.Uint16(size[:]))
		var msg []byte
		if msgLen <= len(*reqPtr) {
			msg = (*reqPtr)[:msgLen]
		} else {
			msg = make([]byte, msgLen)
		}
		if _, err := io.ReadFull(conn, msg); err != nil {
			return
		}
		out, err := s.answerInto(from.Addr(), msg, (*respPtr)[:0])
		if err != nil {
			return
		}
		if len(out) > math.MaxUint16 {
			return
		}
		frame := binary.BigEndian.AppendUint16((*framePtr)[:0], uint16(len(out))) //nolint:gosec // bounded by math.MaxUint16 check above
		frame = append(frame, out...)
		if _, err := conn.Write(frame); err != nil {
			return
		}
		if cap(out) <= dnsResponseBufMaxCap {
			*respPtr = out[:0]
		}
		if cap(frame) <= dnsResponseBufMaxCap {
			*framePtr = frame[:0]
		}
	}
}
