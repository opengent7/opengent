package runtimeagent

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"

	"golang.org/x/net/dns/dnsmessage"
)

// DefaultConnectAddr 是出站入口的 HTTP CONNECT 地址（显式使用代理的工具与 Runtime Agent 自身访问对象存储时使用）。
const DefaultConnectAddr = "127.0.0.1:3128"

// EgressEntryConfig 是实例主动隧道的出站入口（D-061）：实例内只做引流，连接一律经隧道交给持有会话的 Gateway，
// 规则在那里执行。沙箱驱动把实例的 DNS 设为 DNSAddr，并只放行 Gateway。
type EgressEntryConfig struct {
	// DNSAddr 是回环上的 DNS（UDP 与 TCP），默认 127.0.0.53:53：所有 A 查询应答 TransparentIP，AAAA 返回空结果
	// 以强制 IPv4（与节点型目标的 DNS 引流一致），其余类型返回空结果。
	DNSAddr string
	// TransparentIP 是 DNS 应答的地址，默认 127.0.0.2；在其上按 Ports 监听，按 SNI / Host 转发。
	TransparentIP string
	// Ports 把目标端口映射到监听端口（默认 80→80、443→443；测试中可映射到高位端口）。
	Ports map[uint16]uint16
	// ConnectAddr 是 HTTP CONNECT 入口，默认 127.0.0.1:3128（显式使用代理的工具与 Runtime Agent 自身）。
	ConnectAddr string
	// ConnectOnly 只运行 HTTP CONNECT 入口，不运行回环 DNS 与透明入口（M7-6，egress=platform：Agent 进程直连互联网，只有
	// Runtime Agent 自身访问对象存储时仍经隧道）。
	ConnectOnly bool
	// Open 经隧道打开一条出站流（tunnel.Agent.OpenEgress）。
	Open   func(ctx context.Context, mode string) (net.Conn, error)
	Logger *slog.Logger
}

func (c *EgressEntryConfig) defaults() {
	if c.DNSAddr == "" {
		c.DNSAddr = "127.0.0.53:53"
	}
	if c.TransparentIP == "" {
		c.TransparentIP = "127.0.0.2"
	}
	if c.Ports == nil {
		c.Ports = map[uint16]uint16{80: 80, 443: 443}
	}
	if c.ConnectAddr == "" {
		c.ConnectAddr = DefaultConnectAddr
	}
}

// RunEgressEntry 运行出站入口直到 ctx 结束。某个入口无法监听（例如沙箱不允许绑定低端口）时记录错误并继续运行
// 其余入口；全部无法监听时返回错误。
func RunEgressEntry(ctx context.Context, cfg EgressEntryConfig) error {
	cfg.defaults()
	answer, err := netip.ParseAddr(cfg.TransparentIP)
	if err != nil || !answer.Is4() {
		return fmt.Errorf("invalid transparent address %q", cfg.TransparentIP)
	}
	var wg sync.WaitGroup
	started := 0
	serve := func(name string, l net.Listener, mode func() string) {
		started++
		wg.Add(1)
		go func() {
			defer wg.Done()
			stop := context.AfterFunc(ctx, func() { _ = l.Close() })
			defer stop()
			for {
				conn, err := l.Accept()
				if err != nil {
					if ctx.Err() == nil {
						cfg.Logger.WarnContext(ctx, "egress entry stopped", "entry", name, "error", err)
					}
					return
				}
				go cfg.forward(ctx, conn, mode())
			}
		}()
	}
	listen := func(name, addr string) net.Listener {
		var lc net.ListenConfig
		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			cfg.Logger.ErrorContext(ctx, "egress entry unavailable", "entry", name, "addr", addr, "error", err)
			return nil
		}
		return l
	}
	if cfg.ConnectOnly {
		if l := listen("connect", cfg.ConnectAddr); l != nil {
			serve("connect", l, func() string { return "connect" })
		}
		if started == 0 {
			return errors.New("no egress entry could listen")
		}
		cfg.Logger.InfoContext(ctx, "egress entry listening (connect only)", "connect", cfg.ConnectAddr)
		wg.Wait()
		return nil
	}
	for port, lport := range cfg.Ports {
		addr := net.JoinHostPort(cfg.TransparentIP, strconv.Itoa(int(lport)))
		if l := listen("transparent", addr); l != nil {
			mode := "transparent:" + strconv.Itoa(int(port))
			serve("transparent", l, func() string { return mode })
		}
	}
	if l := listen("connect", cfg.ConnectAddr); l != nil {
		serve("connect", l, func() string { return "connect" })
	}
	var lc net.ListenConfig
	if pc, err := lc.ListenPacket(ctx, "udp", cfg.DNSAddr); err != nil {
		cfg.Logger.ErrorContext(ctx, "egress dns unavailable", "addr", cfg.DNSAddr, "error", err)
	} else {
		started++
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveDNSPackets(ctx, pc, answer)
		}()
	}
	if l := listen("dns", cfg.DNSAddr); l != nil {
		started++
		wg.Add(1)
		go func() {
			defer wg.Done()
			serveDNSStreams(ctx, l, answer)
		}()
	}
	if started == 0 {
		return errors.New("no egress entry could listen")
	}
	cfg.Logger.InfoContext(ctx, "egress entry listening", "dns", cfg.DNSAddr, "transparent", cfg.TransparentIP, "connect", cfg.ConnectAddr)
	wg.Wait()
	return nil
}

// forward 经隧道转发一条连接；隧道不可用时直接关闭（实例看到连接被重置，与被拒绝相同）。
func (c *EgressEntryConfig) forward(ctx context.Context, conn net.Conn, mode string) {
	defer func() { _ = conn.Close() }()
	upstream, err := c.Open(ctx, mode)
	if err != nil {
		c.Logger.DebugContext(ctx, "open egress stream", "mode", mode, "error", err)
		return
	}
	defer func() { _ = upstream.Close() }()
	// 关闭监听器不会关闭已经接受的连接；取消时必须解除两个方向的阻塞读写。
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = upstream.Close()
	})
	defer stop()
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
	go cp(upstream, conn)
	go cp(conn, upstream)
	wg.Wait()
}

func serveDNSPackets(ctx context.Context, pc net.PacketConn, answer netip.Addr) {
	stop := context.AfterFunc(ctx, func() { _ = pc.Close() })
	defer stop()
	buf := make([]byte, 1500)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if out, err := dnsAnswer(buf[:n], answer); err == nil {
			_, _ = pc.WriteTo(out, from)
		}
	}
}

func serveDNSStreams(ctx context.Context, l net.Listener, answer netip.Addr) {
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = conn.Close() }()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			for {
				var size [2]byte
				if _, err := io.ReadFull(conn, size[:]); err != nil {
					return
				}
				msg := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(conn, msg); err != nil {
					return
				}
				out, err := dnsAnswer(msg, answer)
				if err != nil {
					return
				}
				frame := binary.BigEndian.AppendUint16(nil, uint16(len(out))) //nolint:gosec // 应答远小于 64 KiB
				if _, err := conn.Write(append(frame, out...)); err != nil {
					return
				}
			}
		}()
	}
}

// dnsAnswer 应答一个 DNS 查询：A 记录一律是出站入口的地址（是否放行由平台判定，被拒绝的连接在平台侧记录）。
func dnsAnswer(req []byte, answer netip.Addr) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(req)
	if err != nil {
		return nil, err
	}
	if h.Response {
		return nil, errors.New("not a query")
	}
	q, err := p.Question()
	if err != nil {
		return nil, err
	}
	resp := dnsmessage.Header{ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired, RecursionAvailable: true}
	if h.OpCode != 0 || q.Class != dnsmessage.ClassINET {
		resp.RCode = dnsmessage.RCodeNotImplemented
	}
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), resp)
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	if resp.RCode == dnsmessage.RCodeSuccess && q.Type == dnsmessage.TypeA {
		rh := dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 30}
		if err := b.AResource(rh, dnsmessage.AResource{A: answer.As4()}); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}
