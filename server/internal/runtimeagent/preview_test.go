package runtimeagent

import (
	"crypto/tls"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestPreviewServerName(t *testing.T) {
	for _, c := range []struct {
		name string
		port int
		ok   bool
	}{
		{PreviewServerName(5173), 5173, true},
		{"port-80.preview.opengent", 0, false},
		{"port-70000.preview.opengent", 0, false},
		{"port-x.preview.opengent", 0, false},
		{"port-3000.example.com", 0, false},
		{"", 0, false},
	} {
		if port, ok := parsePreviewServerName(c.name); port != c.port || ok != c.ok {
			t.Errorf("%q: got %d %v", c.name, port, ok)
		}
	}
}

func TestForwardPreview(t *testing.T) {
	h := start(t)
	// 假开发服务器：回复带前缀，区别于回显的假 T3。
	dev, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	go func() {
		for {
			c, err := dev.Accept()
			if err != nil {
				return
			}
			go func() {
				buf := make([]byte, 5)
				_, _ = io.ReadFull(c, buf)
				_, _ = c.Write(append([]byte("dev:"), buf...))
				_ = c.Close()
			}()
		}
	}()
	devPort, _ := strconv.Atoi(dev.Addr().(*net.TCPAddr).AddrPort().String()[len("127.0.0.1:"):])

	preview := func(cert tls.Certificate, port int) (string, string) {
		t.Helper()
		cfg := clientTLS(cert)
		cfg.NextProtos, cfg.ServerName = []string{PreviewALPN}, PreviewServerName(port)
		c, err := tls.Dial("tcp", h.fwd, cfg)
		if err != nil {
			return "", ""
		}
		defer func() { _ = c.Close() }()
		proto := c.ConnectionState().NegotiatedProtocol
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write([]byte("hello"))
		out, _ := io.ReadAll(c)
		return proto, string(out)
	}

	pc := h.platformCert(t)
	if proto, out := preview(pc, devPort); proto != PreviewALPN || out != "dev:hello" {
		t.Fatalf("preview: %q %q", proto, out)
	}
	// 节点证书、T3 端口与 Runtime Agent 自己的端口都不能预览：连接被关闭，没有数据。
	if _, out := preview(h.nodeCert(t), devPort); out != "" {
		t.Fatalf("node certificates must not open previews: %q", out)
	}
	for _, addr := range []string{h.fwd, h.ctl} {
		port := addrPort(addr)
		if _, out := preview(pc, port); out != "" {
			t.Fatalf("reserved port %d must not be previewed: %q", port, out)
		}
	}
	// 不声明预览的连接照常到达 T3。
	c, err := tls.Dial("tcp", h.fwd, clientTLS(pc))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if c.ConnectionState().NegotiatedProtocol != "" {
		t.Fatal("plain forward connections must not negotiate the preview protocol")
	}
	_, _ = c.Write([]byte("t3"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "t3" {
		t.Fatalf("plain forward: %q %v", buf, err)
	}
}
