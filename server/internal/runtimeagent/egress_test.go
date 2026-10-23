package runtimeagent

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return uint16(l.Addr().(*net.TCPAddr).Port) //nolint:gosec // 端口号
}

func TestEgressEntryForwardsEverythingThroughTheTunnel(t *testing.T) {
	// 假隧道：回显出站方式，然后回显数据。
	modes := make(chan string, 4)
	open := func(_ context.Context, mode string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer func() { _ = b.Close() }()
			modes <- mode
			_, _ = io.WriteString(b, mode+"\n")
			_, _ = io.Copy(b, b)
		}()
		return a, nil
	}
	https, connect, dns := freePort(t), freePort(t), freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunEgressEntry(ctx, EgressEntryConfig{
			DNSAddr: "127.0.0.1:" + strconv.Itoa(int(dns)), TransparentIP: "127.0.0.1", Ports: map[uint16]uint16{443: https},
			ConnectAddr: "127.0.0.1:" + strconv.Itoa(int(connect)), Open: open, Logger: slog.New(slog.DiscardHandler),
		})
	}()
	t.Cleanup(func() { cancel(); <-done })

	dial := func(port uint16) net.Conn {
		t.Helper()
		var conn net.Conn
		var err error
		for range 50 {
			if conn, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port))); err == nil {
				return conn
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal(err)
		return nil
	}
	for port, want := range map[uint16]string{https: "transparent:443", connect: "connect"} {
		conn := dial(port)
		_, _ = io.WriteString(conn, "hello\n")
		r := bufio.NewReader(conn)
		first, _ := r.ReadString('\n')
		second, _ := r.ReadString('\n')
		_ = conn.Close()
		if first != want+"\n" || second != "hello\n" {
			t.Fatalf("port %d: %q %q", port, first, second)
		}
	}

	// DNS：A 记录应答入口地址，AAAA 为空。
	query := func(typ dnsmessage.Type) dnsmessage.Message {
		t.Helper()
		b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, RecursionDesired: true})
		_ = b.StartQuestions()
		_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName("github.com."), Type: typ, Class: dnsmessage.ClassINET})
		req, _ := b.Finish()
		conn, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(int(dns)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = conn.Write(req)
		buf := make([]byte, 512)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		var m dnsmessage.Message
		if err := m.Unpack(buf[:n]); err != nil {
			t.Fatal(err)
		}
		return m
	}
	a := query(dnsmessage.TypeA)
	if len(a.Answers) != 1 || netip.AddrFrom4(a.Answers[0].Body.(*dnsmessage.AResource).A) != netip.MustParseAddr("127.0.0.1") || a.ID != 7 {
		t.Fatalf("A answer: %+v", a)
	}
	if aaaa := query(dnsmessage.TypeAAAA); len(aaaa.Answers) != 0 || aaaa.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("AAAA answer: %+v", aaaa)
	}
}

// TestEgressEntryConnectOnly：egress=platform（M7-6）只运行 CONNECT 入口（Runtime Agent 经隧道访问对象存储），不监听回环
// DNS 与透明入口（Agent 进程直连，由沙箱平台的原生策略判定）。
func TestEgressEntryConnectOnly(t *testing.T) {
	open := func(_ context.Context, mode string) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer func() { _ = b.Close() }()
			_, _ = io.WriteString(b, mode+"\n")
		}()
		return a, nil
	}
	https, connect, dns := freePort(t), freePort(t), freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunEgressEntry(ctx, EgressEntryConfig{
			DNSAddr: "127.0.0.1:" + strconv.Itoa(int(dns)), TransparentIP: "127.0.0.1", Ports: map[uint16]uint16{443: https},
			ConnectAddr: "127.0.0.1:" + strconv.Itoa(int(connect)), Open: open, Logger: slog.New(slog.DiscardHandler), ConnectOnly: true,
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	var conn net.Conn
	var err error
	for range 50 {
		if conn, err = net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(connect))); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(conn).ReadString('\n')
	_ = conn.Close()
	if line != "connect\n" {
		t.Fatalf("connect entry: %q", line)
	}
	for _, port := range []uint16{https, dns} {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(port)), 200*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("port %d must not listen in connect-only mode", port)
		}
	}
}
