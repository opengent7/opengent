package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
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
)

func (s *DNSServer) Answer(client netip.Addr, req []byte) ([]byte, error) {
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
	name := NormalizeHost(q.Name.String())
	switch {
	case !known:
		resp.RCode = dnsmessage.RCodeRefused
	case h.OpCode != 0 || q.Class != dnsmessage.ClassINET:
		resp.RCode = dnsmessage.RCodeNotImplemented
	case name == "" || !pol.DomainAllowed(name, 0, s.Now()):
		resp.RCode = dnsmessage.RCodeNameError
		if q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeAAAA {
			s.Report.Blocked(BlockEvent{Client: c, Host: name, Reason: ReasonDNSNotAllowed})
		}
	}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), resp)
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
	proxyIP := s.ProxyIP
	if s.ProxyIPFor != nil {
		proxyIP = s.ProxyIPFor(client)
	}
	if resp.RCode == dnsmessage.RCodeSuccess && q.Type == dnsmessage.TypeA && proxyIP.Is4() {
		rh := dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: s.TTL}
		if err := b.AResource(rh, dnsmessage.AResource{A: proxyIP.As4()}); err != nil {
			return nil, fmt.Errorf("write dns answer: %w", err)
		}
	}
	return b.Finish()
}

func (s *DNSServer) ServeUDP(ctx context.Context, conn *net.UDPConn) error {
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stop()
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read dns query: %w", err)
		}
		out, err := s.Answer(from.Addr(), buf[:n])
		if err != nil {
			s.Logger.DebugContext(ctx, "drop dns query", "client", from.Addr(), "error", err)
			continue
		}
		_, _ = conn.WriteToUDPAddrPort(out, from)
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
	for {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		msg := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, msg); err != nil {
			return
		}
		out, err := s.Answer(from.Addr(), msg)
		if err != nil {
			return
		}
		frame := binary.BigEndian.AppendUint16(nil, uint16(len(out))) //nolint:gosec // 应答远小于 64 KiB
		if _, err := conn.Write(append(frame, out...)); err != nil {
			return
		}
	}
}
