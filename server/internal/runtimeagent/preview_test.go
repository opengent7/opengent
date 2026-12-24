package runtimeagent

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestPreviewServerName(t *testing.T) {
	for _, c := range []struct {
		addr string
		want int
	}{{"127.0.0.1:42", 42}, {"[::1]:43", 43}, {"tcp://[::1]:44", 44}} {
		if got := addrPort(c.addr); got != c.want {
			t.Errorf("addrPort(%q) = %d, want %d", c.addr, got, c.want)
		}
	}
	for _, c := range []struct {
		name string
		port int
		ok   bool
	}{
		{PreviewServerName(1024), 1024, true},
		{PreviewServerName(5173), 5173, true},
		{PreviewServerName(65535), 65535, true},
		{"port-0.preview.opengent", 0, false},
		{"port-1023.preview.opengent", 0, false},
		{"port-65536.preview.opengent", 0, false},
		{"port-+5173.preview.opengent", 0, false},
		{"port-05173.preview.opengent", 0, false},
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

type unresolvedPreviewListener struct{ net.Listener }

func (unresolvedPreviewListener) Addr() net.Addr { return &net.TCPAddr{Port: 0} }

func TestPreviewReservedPorts(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	pc := (&harness{ca: ca}).platformCert(t)
	leaf, err := x509.ParseCertificate(pc.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	agent, err := New(Config{
		CA:                 ca.Certificate(),
		ForwardAddr:        "127.0.0.1:0",
		ControlAddr:        "127.0.0.1:0",
		ModelAddr:          "127.0.0.1:0",
		RuntimeAddr:        "127.0.0.1:3773",
		CredentialEndpoint: "[::1]:7448",
		AgentProxy:         "http://127.0.0.1:3129",
		EgressProxy:        "http://[::1]:3130",
		ObjectProxy:        "http://127.0.0.1:3131",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.Listen(); err != nil {
		t.Fatal(err)
	}
	listeners := []net.Listener{agent.fwd, agent.ctl, agent.mdl}
	closeListeners := func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}
	t.Cleanup(closeListeners)
	target := func(a *Agent, port int) (string, error) {
		return a.previewTarget(tls.ConnectionState{
			ServerName:     PreviewServerName(port),
			VerifiedChains: [][]*x509.Certificate{{leaf}},
		})
	}
	reject := func(a *Agent, port int) {
		t.Helper()
		if addr, err := target(a, port); err == nil || addr != "" {
			t.Errorf("reserved port %d resolved to %q, err=%v", port, addr, err)
		}
	}
	for _, port := range []int{0, 1023, 3128, 3129, 3130, 3131, 3773, 7448} {
		reject(agent, port)
	}
	configured := &Agent{fwd: agent.fwd, ctl: agent.ctl, cfg: Config{ForwardAddr: ":7443", ControlAddr: "[::1]:7444", ModelAddr: "127.0.0.1:7447"}}
	for _, port := range []int{7443, 7444, 7447} {
		reject(configured, port)
	}
	reject(&Agent{cfg: Config{ForwardAddr: ":0"}, fwd: unresolvedPreviewListener{agent.fwd}, ctl: agent.ctl}, 5173)
	t.Run("IPv6 listener reserves the port on IPv4 too", func(t *testing.T) {
		listener, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback unavailable: %v", err)
		}
		defer func() { _ = listener.Close() }()
		port := listener.Addr().(*net.TCPAddr).Port
		if addr, err := target(&Agent{fwd: agent.fwd, ctl: listener}, port); err == nil || addr != "" {
			t.Fatalf("IPv6 control port %d resolved to %q, err=%v", port, addr, err)
		}
	})
	var ports []int
	for _, listener := range listeners {
		port := listener.Addr().(*net.TCPAddr).Port
		reject(agent, port)
		ports = append(ports, port)
	}
	t.Run("start request carries only the bound and configured ports", func(t *testing.T) {
		req := ConfigRequest{Env: map[string]string{oginit.EnvT3ReservedPorts: "5173"}}
		pkgEnv := map[string]string{oginit.EnvT3ReservedPorts: "8080"}
		start, _, _, _, err := agent.buildStartRuntimeRequest(req, pkgEnv, false, false, "test")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(start)
		if err != nil {
			t.Fatal(err)
		}
		var decoded oginit.Request
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		want := append([]int{3128, 3129, 3130, 3131, 3773, 7448}, ports...)
		slices.Sort(want)
		if _, forged := decoded.Env[oginit.EnvT3ReservedPorts]; forged || !slices.Equal(decoded.ReservedPorts, want) {
			t.Fatalf("forged=%t, reserved ports=%v, want %v", forged, decoded.ReservedPorts, want)
		}
		overlap := &Agent{cfg: Config{AgentProxy: "http://" + DefaultConnectAddr}, fwd: agent.fwd, ctl: agent.ctl}
		if got := overlap.reservedPreviewPorts(); len(got) != 3 || !slices.Contains(got, 3128) {
			t.Fatalf("overlapping defaults must be deduplicated: %v", got)
		}
		for _, broken := range []*Agent{
			{cfg: agent.cfg, fwd: agent.fwd, ctl: agent.ctl},
			{cfg: agent.cfg, fwd: agent.fwd, mdl: agent.mdl},
			{cfg: agent.cfg, fwd: unresolvedPreviewListener{agent.fwd}, ctl: agent.ctl, mdl: agent.mdl},
			{cfg: Config{AgentProxy: "http://127.0.0.1:0"}, fwd: agent.fwd, ctl: agent.ctl},
		} {
			if got := broken.reservedPreviewPorts(); len(got) != 0 {
				t.Fatalf("incomplete list must disable preview, got %v", got)
			}
		}
	})
	dev, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	if got, err := target(agent, dev.Addr().(*net.TCPAddr).Port); err != nil || got != dev.Addr().String() {
		t.Fatalf("ordinary preview target = %q, err=%v", got, err)
	}
	if t.Failed() {
		return
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, port := range ports {
		wg.Go(func() {
			<-start
			for range 32 {
				reject(agent, port)
			}
		})
	}
	close(start)
	closeListeners()
	wg.Wait()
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
	devPort := dev.Addr().(*net.TCPAddr).Port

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
	if proto, out := preview(h.nodeCert(t), devPort); proto != PreviewALPN || out != "" {
		t.Fatalf("node certificates must not open previews: %q %q", proto, out)
	}
	for _, addr := range []string{h.fwd, h.ctl, DefaultConnectAddr, ":0"} {
		port := addrPort(addr)
		if proto, out := preview(pc, port); proto != PreviewALPN || out != "" {
			t.Fatalf("reserved port %d must not be previewed: %q %q", port, proto, out)
		}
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
