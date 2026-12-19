package runtimeagent

import (
	"crypto/tls"
	"crypto/x509"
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
	if _, out := preview(h.nodeCert(t), devPort); out != "" {
		t.Fatalf("node certificates must not open previews: %q", out)
	}
	for _, addr := range []string{h.fwd, h.ctl, DefaultConnectAddr} {
		port := addrPort(addr)
		if _, out := preview(pc, port); out != "" {
			t.Fatalf("reserved port %d must not be previewed: %q", port, out)
		}
	}
	mdlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mdlLn.Close() }()
	mdlPort := addrPort(mdlLn.Addr().String())
	leaf, err := x509.ParseCertificate(pc.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&Agent{cfg: Config{ModelAddr: "127.0.0.1:0"}, mdl: mdlLn}).previewTarget(tls.ConnectionState{
		ServerName:     PreviewServerName(mdlPort),
		VerifiedChains: [][]*x509.Certificate{{leaf}},
	}); err == nil {
		t.Fatalf("actual model proxy listener port %d must be rejected", mdlPort)
	}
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
