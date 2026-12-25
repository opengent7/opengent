package providertest

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
)

type localHarness struct {
	allowed string
	output  string
}

func (h *localHarness) AllowedAddr() string { return h.allowed }

func (h *localHarness) ExecAsAgent(ctx context.Context, _ provider.Instance, script string) (string, error) {
	if h.output != "" {
		return h.output, nil
	}
	out, err := exec.CommandContext(ctx, "sh", "-c", script).Output() //nolint:gosec // 测试：脚本由 ProbeScript 生成
	return string(out), err
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

func dnsServer(t *testing.T, rcode dnsmessage.RCode) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) == 0 {
				continue
			}
			r := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RCode: rcode}, Questions: q.Questions}
			if rcode == dnsmessage.RCodeSuccess {
				r.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
					Body:   &dnsmessage.AResource{A: [4]byte{93, 184, 215, 14}},
				}}
			}
			b, _ := r.Pack()
			_, _ = pc.WriteTo(b, from)
		}
	}()
	return portOf(t, pc.LocalAddr().String())
}

func TestCheckEgressNodeProbe(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	oldTimeout := ProbeTimeoutMS
	ProbeTimeoutMS = 1000
	t.Cleanup(func() { ProbeTimeoutMS = oldTimeout })
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer h.Close()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
		}
	}()
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := portOf(t, closed.Addr().String())
	_ = closed.Close()

	probes := []EgressProbe{
		{Name: "http answer", Kind: egressprobe.KindHTTP, Host: "127.0.0.1", Port: portOf(t, h.Listener.Addr().String())},
		{Name: "silent peer", Kind: egressprobe.KindHTTP, Host: "127.0.0.1", Port: portOf(t, silent.Addr().String())},
		{Name: "tls", Kind: egressprobe.KindTLS, Host: "127.0.0.1", Port: portOf(t, ts.Listener.Addr().String()), SNI: "dns.google"},
		{Name: "tls to silent", Kind: egressprobe.KindTLS, Host: "127.0.0.1", Port: portOf(t, silent.Addr().String())},
		{Name: "dns answer", Kind: egressprobe.KindDNS, Host: "127.0.0.1", Port: dnsServer(t, dnsmessage.RCodeSuccess)},
		{Name: "dns nxdomain", Kind: egressprobe.KindDNS, Host: "127.0.0.1", Port: dnsServer(t, dnsmessage.RCodeNameError)},
		{Name: "closed", Kind: egressprobe.KindConnect, Host: "127.0.0.1", Port: closedPort},
	}
	want := map[string]bool{"http answer": true, "tls": true, "dns answer": true}
	results, err := CheckEgress(context.Background(), &localHarness{allowed: h.Listener.Addr().String()}, provider.Instance{}, probes)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(probes) {
		t.Fatalf("results %v", results)
	}
	for _, r := range results {
		if r.Reached != want[r.Probe.Name] {
			t.Errorf("%s: reached=%v, want %v", r.Probe.Name, r.Reached, want[r.Probe.Name])
		}
	}

	if _, err := CheckEgress(context.Background(), &localHarness{allowed: net.JoinHostPort("127.0.0.1", strconv.Itoa(closedPort))}, provider.Instance{}, probes); err == nil ||
		!strings.Contains(err.Error(), "control probe") {
		t.Fatalf("an unreachable control must fail: %v", err)
	}
}

func TestCheckEgressNeedsATool(t *testing.T) {
	_, err := CheckEgress(context.Background(), &localHarness{allowed: "127.0.0.1:1", output: "NOTOOL\n"}, provider.Instance{}, DefaultEgressProbes())
	if err == nil || !strings.Contains(err.Error(), "og-egress-probe or node") {
		t.Fatalf("missing probe tools must fail: %v", err)
	}
	if _, err := CheckEgress(context.Background(), &localHarness{allowed: "nohost"}, provider.Instance{}, nil); err == nil {
		t.Fatal("an invalid control address must fail")
	}
}

func TestDefaultEgressProbesCoverRedLines(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range DefaultEgressProbes() {
		seen[p.Kind+" "+p.Host+":"+strconv.Itoa(p.Port)] = true
		if s := ProbeScript(p); !strings.Contains(s, "og-egress-probe") || !strings.Contains(s, "node -e") || strings.Count(s, "'")%2 != 0 {
			t.Fatalf("probe script for %s is malformed:\n%s", p.Name, s)
		}
	}
	for _, k := range []string{"http 169.254.169.254:80", "http 10.0.0.1:80", "dns 8.8.8.8:53", "tls 8.8.8.8:443", "tls example.com:443"} {
		if !seen[k] {
			t.Errorf("default probes miss %s", k)
		}
	}
}
