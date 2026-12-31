package systemd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/netns"
)

var (
	entryDNS     = netip.MustParseAddrPort("127.0.0.53:53")
	entryIP      = netip.MustParseAddr("127.0.0.2")
	entryConnect = netip.MustParseAddrPort("127.0.0.1:3128")
)

func clientKey(slot int) netip.Addr {
	return netip.AddrFrom4([4]byte{127, 77, byte(slot >> 8), byte(slot)}) //nolint:gosec // 槽位小于 65536
}

const (
	defaultHostEgressMaxConns               = 512
	defaultHostEgressMaxConnsPerInstance    = 64
	defaultHostEgressMaxDNSConns            = 512
	defaultHostEgressMaxDNSConnsPerInstance = 16
	defaultHostEgressDNSTCPDeadline         = 10 * time.Second
)

type HostEgress struct {
	Tables *egress.Tables
	Proxy  *egress.Proxy
	DNS    *egress.DNSServer
	Logger *slog.Logger

	MaxConns               int
	MaxConnsPerInstance    int
	MaxDNSConns            int
	MaxDNSConnsPerInstance int
	DNSTCPDeadline         time.Duration

	mu          sync.Mutex
	entries     map[string]*entrySet
	logs        *blockLog
	proxyLimit  *connLimiter
	dnsTCPLimit *connLimiter
}

type connLimiter struct {
	mu      sync.Mutex
	max     int
	perInst int
	total   int
	active  map[string]int
}

func newConnLimiter(maxTotal, perInstance int) *connLimiter {
	return &connLimiter{
		max:     maxTotal,
		perInst: perInstance,
		active:  map[string]int{},
	}
}

func (l *connLimiter) acquire(instanceID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.max || l.active[instanceID] >= l.perInst {
		return false
	}
	l.total++
	l.active[instanceID]++
	return true
}

func (l *connLimiter) release(instanceID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total > 0 {
		l.total--
	}
	if n := l.active[instanceID] - 1; n <= 0 {
		delete(l.active, instanceID)
	} else {
		l.active[instanceID] = n
	}
}

func (h *HostEgress) ensureLimitersLocked() (*connLimiter, *connLimiter) {
	if h.proxyLimit == nil {
		maxC := h.MaxConns
		if maxC <= 0 {
			maxC = defaultHostEgressMaxConns
		}
		perI := h.MaxConnsPerInstance
		if perI <= 0 {
			perI = defaultHostEgressMaxConnsPerInstance
		}
		h.proxyLimit = newConnLimiter(maxC, perI)
	}
	if h.dnsTCPLimit == nil {
		maxC := h.MaxDNSConns
		if maxC <= 0 {
			maxC = defaultHostEgressMaxDNSConns
		}
		perI := h.MaxDNSConnsPerInstance
		if perI <= 0 {
			perI = defaultHostEgressMaxDNSConnsPerInstance
		}
		h.dnsTCPLimit = newConnLimiter(maxC, perI)
	}
	return h.proxyLimit, h.dnsTCPLimit
}

type entrySet struct {
	cancel    context.CancelFunc
	listeners []io.Closer
}

func NewHostEgress(logger *slog.Logger) *HostEgress {
	return newHostEgressWithResolver(logger, net.DefaultResolver)
}

func newHostEgressWithResolver(logger *slog.Logger, resolver *net.Resolver) *HostEgress {
	logs := &blockLog{}
	tables := &egress.Tables{}
	report := egress.LogReporter{Logger: slog.New(slog.NewJSONHandler(io.MultiWriter(logs, logWriter{logger}), nil))}
	now := func() time.Time { return time.Now().UTC() }
	dialer := &net.Dialer{KeepAlive: 30 * time.Second, Control: egress.DialControlNoLoopback}
	return &HostEgress{
		Tables: tables, Logger: logger, logs: logs, entries: map[string]*entrySet{},
		Proxy: &egress.Proxy{
			Tables: tables,
			Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return resolver.LookupNetIP(ctx, "ip4", host)
			},
			ResolveAll: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return resolver.LookupNetIP(ctx, "ip", host)
			},
			Dial: dialer.DialContext, Report: report, Now: now, Logger: logger,
			SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second,
		},
		DNS: &egress.DNSServer{Tables: tables, ProxyIP: entryIP, TTL: 30, Report: report, Now: now, Logger: logger},
	}
}

func (h *HostEgress) Watch(ctx context.Context, policyFile string) {
	h.Tables.Watch(ctx, policyFile, 250*time.Millisecond, h.Logger)
}

func (h *HostEgress) Start(instanceID, ns string, key netip.Addr) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.entries[instanceID]; ok {
		return nil
	}
	var (
		udp            net.PacketConn
		dnsTCP, t80    net.Listener
		t443, tConnect net.Listener
	)
	err := netns.Do(ns, func() error {
		var err error
		var lc net.ListenConfig
		ctx := context.Background()
		if udp, err = lc.ListenPacket(ctx, "udp", entryDNS.String()); err != nil {
			return err
		}
		if dnsTCP, err = lc.Listen(ctx, "tcp", entryDNS.String()); err != nil {
			return err
		}
		if t80, err = lc.Listen(ctx, "tcp", netip.AddrPortFrom(entryIP, 80).String()); err != nil {
			return err
		}
		if t443, err = lc.Listen(ctx, "tcp", netip.AddrPortFrom(entryIP, 443).String()); err != nil {
			return err
		}
		tConnect, err = lc.Listen(ctx, "tcp", entryConnect.String())
		return err
	})
	closers := []io.Closer{}
	for _, c := range []io.Closer{udp, dnsTCP, t80, t443, tConnect} {
		if c != nil {
			closers = append(closers, c)
		}
	}
	if err != nil {
		for _, c := range closers {
			_ = c.Close()
		}
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.entries[instanceID] = &entrySet{cancel: cancel, listeners: closers}
	lookup := func() (egress.Client, egress.Policy, bool) {
		c, pol, ok := h.Tables.Current().Lookup(key)
		if !ok {
			h.Proxy.Report.Blocked(egress.BlockEvent{ClientIP: key, Reason: egress.ReasonUnknownClient})
		}
		return c, pol, ok
	}
	proxyLim, dnsLim := h.ensureLimitersLocked()
	go h.serveDNSPackets(ctx, udp, key)
	go h.serveStreams(ctx, instanceID, dnsLim, dnsTCP, func(conn net.Conn) { h.serveDNSStream(conn, key) })
	for _, t := range []struct {
		l    net.Listener
		port uint16
	}{{t80, 80}, {t443, 443}} {
		port := t.port
		go h.serveStreams(ctx, instanceID, proxyLim, t.l, func(conn net.Conn) {
			if c, pol, ok := lookup(); ok {
				h.Proxy.TransparentAs(ctx, conn, port, c, pol)
			}
		})
	}
	go h.serveStreams(ctx, instanceID, proxyLim, tConnect, func(conn net.Conn) {
		if c, pol, ok := lookup(); ok {
			h.Proxy.ConnectAs(ctx, conn, c, pol)
			return
		}
		h.Proxy.RejectUnknownConnect(conn)
	})
	return nil
}

func (h *HostEgress) Stop(instanceID string) {
	h.mu.Lock()
	e := h.entries[instanceID]
	delete(h.entries, instanceID)
	h.mu.Unlock()
	if e == nil {
		return
	}
	e.cancel()
	for _, c := range e.listeners {
		_ = c.Close()
	}
}

func (h *HostEgress) serveStreams(ctx context.Context, instanceID string, lim *connLimiter, l net.Listener, handle func(net.Conn)) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		if !lim.acquire(instanceID) {
			_ = conn.Close()
			continue
		}
		go func() {
			defer lim.release(instanceID)
			defer func() { _ = conn.Close() }()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			handle(conn)
		}()
	}
}

func (h *HostEgress) serveDNSPackets(ctx context.Context, pc net.PacketConn, key netip.Addr) {
	stop := context.AfterFunc(ctx, func() { _ = pc.Close() })
	defer stop()
	buf := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if out, err := h.DNS.Answer(key, buf[:n]); err == nil {
			_, _ = pc.WriteTo(out, from)
		}
	}
}

func (h *HostEgress) serveDNSStream(conn net.Conn, key netip.Addr) {
	deadline := h.DNSTCPDeadline
	if deadline <= 0 {
		deadline = defaultHostEgressDNSTCPDeadline
	}
	r := bufio.NewReader(conn)
	for {
		_ = conn.SetDeadline(time.Now().Add(deadline))
		var size [2]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return
		}
		msg := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(r, msg); err != nil {
			return
		}
		out, err := h.DNS.Answer(key, msg)
		if err != nil {
			return
		}
		frame := binary.BigEndian.AppendUint16(nil, uint16(len(out))) //nolint:gosec // 应答远小于 64 KiB
		if _, err := conn.Write(append(frame, out...)); err != nil {
			return
		}
	}
}

func (h *HostEgress) EgressLogs(_ context.Context, since time.Time) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(h.logs.since(since))), nil
}

type blockLog struct {
	mu    sync.Mutex
	lines []timedLine
	size  int
}

type timedLine struct {
	at   time.Time
	line []byte
}

const blockLogLimit = 1 << 20

func (b *blockLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range bytes.SplitAfter(p, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		cp := append([]byte(nil), line...)
		b.lines = append(b.lines, timedLine{at: time.Now(), line: cp})
		b.size += len(cp)
	}
	for b.size > blockLogLimit && len(b.lines) > 0 {
		b.size -= len(b.lines[0].line)
		b.lines = b.lines[1:]
	}
	return len(p), nil
}

func (b *blockLog) since(t time.Time) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out bytes.Buffer
	for _, l := range b.lines {
		if !l.at.Before(t) {
			out.Write(l.line)
		}
	}
	return out.Bytes()
}

type logWriter struct{ logger *slog.Logger }

func (w logWriter) Write(p []byte) (int, error) {
	w.logger.Debug("egress", "line", strings.TrimSpace(string(p)))
	return len(p), nil
}
