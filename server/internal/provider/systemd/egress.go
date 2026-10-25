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

// 实例网络命名空间中的出站入口（与实例主动隧道的出站入口相同的约定，D-061）：DNS 对放行的域名应答 entryIP，实例连到
// entryIP 的 80 / 443 后按 SNI / Host 转发；显式使用代理的工具（Runtime Agent 注册、对象存储）经 127.0.0.1:3128 的
// CONNECT。入口套接字由 Node Agent 在实例的命名空间中创建，连接在 Node Agent 所在的主机命名空间中发起。
var (
	entryDNS     = netip.MustParseAddrPort("127.0.0.53:53")
	entryIP      = netip.MustParseAddr("127.0.0.2")
	entryConnect = netip.MustParseAddrPort("127.0.0.1:3128")
)

// clientKey 是实例在出站策略中的标识地址（不是真实地址：实例在自己的命名空间中，代理按入口归属识别实例）。
func clientKey(slot int) netip.Addr {
	return netip.AddrFrom4([4]byte{127, 77, byte(slot >> 8), byte(slot)}) //nolint:gosec // 槽位小于 65536
}

// HostEgress 为 SSH 目标的实例提供出站入口，规则来自 Node Agent 写入的策略文件（键为 clientKey）。
type HostEgress struct {
	Tables *egress.Tables
	Proxy  *egress.Proxy
	DNS    *egress.DNSServer
	Logger *slog.Logger

	mu      sync.Mutex
	entries map[string]*entrySet
	logs    *blockLog
}

type entrySet struct {
	cancel    context.CancelFunc
	listeners []io.Closer
}

// NewHostEgress 创建出站入口：拦截记录写入内存中的日志（EgressLogs，供 BlockCollector 上报控制面）并同时写入 logger。
func NewHostEgress(logger *slog.Logger) *HostEgress {
	logs := &blockLog{}
	tables := &egress.Tables{}
	report := egress.LogReporter{Logger: slog.New(slog.NewJSONHandler(io.MultiWriter(logs, logWriter{logger}), nil))}
	now := func() time.Time { return time.Now().UTC() }
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	return &HostEgress{
		Tables: tables, Logger: logger, logs: logs, entries: map[string]*entrySet{},
		Proxy: &egress.Proxy{
			Tables: tables,
			Resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			},
			Dial: dialer.DialContext, Report: report, Now: now, Logger: logger,
			SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second,
		},
		DNS: &egress.DNSServer{Tables: tables, ProxyIP: entryIP, TTL: 30, Report: report, Now: now, Logger: logger},
	}
}

// Watch 热加载策略文件，直到 ctx 结束。
func (h *HostEgress) Watch(ctx context.Context, policyFile string) {
	h.Tables.Watch(ctx, policyFile, 2*time.Second, h.Logger)
}

// Start 在实例的命名空间中创建出站入口并开始服务（已在服务时什么也不做）。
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
	go h.serveDNSPackets(ctx, udp, key)
	go h.serveStreams(ctx, dnsTCP, func(conn net.Conn) { h.serveDNSStream(conn, key) })
	for _, t := range []struct {
		l    net.Listener
		port uint16
	}{{t80, 80}, {t443, 443}} {
		port := t.port
		go h.serveStreams(ctx, t.l, func(conn net.Conn) {
			if c, pol, ok := lookup(); ok {
				h.Proxy.TransparentAs(ctx, conn, port, c, pol)
			}
		})
	}
	go h.serveStreams(ctx, tConnect, func(conn net.Conn) {
		if c, pol, ok := lookup(); ok {
			h.Proxy.ConnectAs(ctx, conn, c, pol)
		}
	})
	return nil
}

// Stop 关闭实例的出站入口。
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

func (h *HostEgress) serveStreams(ctx context.Context, l net.Listener, handle func(net.Conn)) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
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
	r := bufio.NewReader(conn)
	for {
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

// EgressLogs 返回 since 之后的拦截记录（JSON 行，与出站代理容器的日志格式相同），实现 nodeagent.EgressLogSource。
func (h *HostEgress) EgressLogs(_ context.Context, since time.Time) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(h.logs.since(since))), nil
}

// blockLog 在内存中保留最近的拦截记录（最多约 1 MiB），按写入时间筛选。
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

// Write 保留最近的日志行，并在超过上限时淘汰最旧的记录。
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

// logWriter 把拦截记录同时写入 Node Agent 的日志（Debug 级别）。
type logWriter struct{ logger *slog.Logger }

// Write 将单条拦截记录转交给 Node Agent 的 Debug 日志。
func (w logWriter) Write(p []byte) (int, error) {
	w.logger.Debug("egress", "line", strings.TrimSpace(string(p)))
	return len(p), nil
}
