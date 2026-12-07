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

const DefaultConnectAddr = "127.0.0.1:3128"

type EgressEntryConfig struct {
	// 回环 DNS（默认 127.0.0.53:53）：A 应答 TransparentIP，AAAA/其余返空强制 IPv4。
	DNSAddr       string
	TransparentIP string
	Ports         map[uint16]uint16
	ConnectAddr   string
	ConnectOnly   bool
	Open          func(ctx context.Context, mode string) (net.Conn, error)
	Logger        *slog.Logger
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

// 沙箱可能禁绑低端口：单个入口失败记日志继续，全部失败才返回错误。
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
