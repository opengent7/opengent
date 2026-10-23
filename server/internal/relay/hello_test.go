package relay

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

const testServerName = "tunnel.example.com"

// recordingConn 记录写出的全部字节。
type recordingConn struct {
	net.Conn
	mu  sync.Mutex
	out bytes.Buffer
}

func (c *recordingConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.out.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *recordingConn) written() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.out.Bytes())
}

// helloFrom 让 crypto/tls 客户端发起握手，返回中继侧读到的结果与客户端实际写出的字节。
func helloFrom(t *testing.T, cfg *tls.Config, maxBytes int) (*helloInfo, []byte, []byte, error) {
	t.Helper()
	client, server := net.Pipe()
	rec := &recordingConn{Conn: client}
	go func() { _ = tls.Client(rec, cfg).Handshake() }()
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	info, raw, err := readClientHello(server, maxBytes)
	_ = server.Close()
	_ = client.Close()
	return info, raw, rec.written(), err
}

func clientConfig(serverName string, alpn ...string) *tls.Config {
	return &tls.Config{ServerName: serverName, NextProtos: alpn, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // 只发送 ClientHello
}

func TestReadClientHelloAcceptsTLS13AndReplaysBytesExactly(t *testing.T) {
	info, raw, written, err := helloFrom(t, clientConfig(testServerName, "h2"), 16*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := info.check(testServerName, true); err != nil {
		t.Fatalf("valid TLS 1.3 ClientHello with h2 must pass: %v", err)
	}
	if len(raw) == 0 || !bytes.Equal(raw, written[:len(raw)]) {
		t.Fatal("replayed bytes must be exactly what the client sent")
	}
	if raw[0] != 0x16 {
		t.Fatalf("first byte must be a TLS handshake record, got %#x", raw[0])
	}
	// SNI 不区分大小写。
	if err := info.check("TUNNEL.example.com", true); err != nil {
		t.Fatal(err)
	}
}

func TestClientHelloChecks(t *testing.T) {
	tls12 := clientConfig(testServerName, "h2")
	tls12.MaxVersion = tls.VersionTLS12
	cases := []struct {
		name      string
		cfg       *tls.Config
		requireH2 bool
		want      error
	}{
		{"sni_mismatch", clientConfig("evil.example.com", "h2"), true, errSNIMismatch},
		{"no_sni", clientConfig("", "h2"), true, errSNIMismatch},
		{"ip_sni", clientConfig("127.0.0.1", "h2"), true, errSNIMismatch},
		{"tls12_only", tls12, true, errBadHello},
		{"missing_h2", clientConfig(testServerName, "http/1.1"), true, errBadHello},
		{"credential_without_h2", clientConfig(testServerName, "http/1.1"), false, nil},
		{"credential_no_alpn", clientConfig(testServerName), false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, _, err := helloFrom(t, tc.cfg, 16*1024)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.check(testServerName, tc.requireH2); !errors.Is(got, tc.want) && got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadClientHelloRejectsNonTLSTimeoutAndOversize(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		go func() { _, _ = io.WriteString(client, "GET / HTTP/1.1\r\nHost: tunnel.example.com\r\n\r\n") }()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := readClientHello(server, 16*1024); !errors.Is(err, errBadHello) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		_ = server.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		start := time.Now()
		if _, _, err := readClientHello(server, 16*1024); !errors.Is(err, errBadHello) {
			t.Fatalf("got %v", err)
		}
		if time.Since(start) > time.Second {
			t.Fatal("the hello timeout must bound the inspection")
		}
	})
	t.Run("oversize", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		go func() {
			// 握手记录头声明 16 KiB，随后持续发送：超过 max_hello_bytes 时立即拒绝，不等读完。
			_, _ = client.Write([]byte{0x16, 0x03, 0x01, 0x40, 0x00})
			_, _ = client.Write(make([]byte, 16*1024))
		}()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		_, _, err := readClientHello(server, 1024)
		if !errors.Is(err, errBadHello) || !errors.Is(err, errHelloTooLarge) {
			t.Fatalf("got %v", err)
		}
	})
}

// 中继在检查阶段从不向沙箱写任何字节（包括 crypto/tls 的告警）。
func TestReadClientHelloNeverWrites(t *testing.T) {
	for _, cfg := range []*tls.Config{clientConfig(testServerName, "h2"), clientConfig("evil.example.com")} {
		client, server := net.Pipe()
		go func() { _ = tls.Client(client, cfg).Handshake() }()
		got := make(chan []byte, 1)
		readSide, writeSide := net.Pipe()
		// 把服务端连接的写入方向接到另一条管道上，记录中继是否写出任何字节。
		probe := &writeProbe{Conn: server, w: writeSide}
		go func() { b, _ := io.ReadAll(readSide); got <- b }()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		_, _, _ = readClientHello(probe, 16*1024)
		_ = writeSide.Close()
		if b := <-got; len(b) != 0 {
			t.Fatalf("relay wrote %d bytes during inspection", len(b))
		}
		_ = server.Close()
		_ = client.Close()
	}
}

type writeProbe struct {
	net.Conn
	w net.Conn
}

func (p *writeProbe) Write(b []byte) (int, error) { return p.w.Write(b) }
