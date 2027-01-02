package systemd

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/opengent7/opengent/server/internal/egress"
)

func TestClientKey(t *testing.T) {
	t.Parallel()
	if clientKey(0) != netip.MustParseAddr("127.77.0.0") || clientKey(258) != netip.MustParseAddr("127.77.1.2") {
		t.Fatal(clientKey(258))
	}
}

func TestHostEgressBlockLog(t *testing.T) {
	t.Parallel()
	h := NewHostEgress(slog.New(slog.NewTextHandler(io.Discard, nil)))
	before := time.Now()
	h.Proxy.Report.Blocked(egress.BlockEvent{Client: egress.Client{InstanceID: "ins_1", TenantID: "tnt_1"}, Host: "example.org", Port: 443, Reason: egress.ReasonDomainNotAllow})
	rc, err := h.EgressLogs(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	if !strings.Contains(string(b), `"msg":"egress blocked"`) || !strings.Contains(string(b), `"instance_id":"ins_1"`) {
		t.Fatalf("block log: %s", b)
	}
	rc, _ = h.EgressLogs(context.Background(), time.Now().Add(time.Hour))
	if b, _ := io.ReadAll(rc); len(b) != 0 {
		t.Fatalf("lines before since must be skipped: %s", b)
	}
}

func TestHostEgressPublicOnlyRejectsMixedPublicAAndPrivateAAAA(t *testing.T) {
	t.Parallel()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, rerr := pc.ReadFrom(buf)
			if rerr != nil {
				return
			}
			var q dnsmessage.Message
			if err := q.Unpack(buf[:n]); err != nil || len(q.Questions) == 0 {
				continue
			}
			quest := q.Questions[0]
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
				ID: q.ID, Response: true, RecursionDesired: q.RecursionDesired, RecursionAvailable: true,
			})
			_ = b.StartQuestions()
			_ = b.Question(quest)
			_ = b.StartAnswers()
			hdr := dnsmessage.ResourceHeader{Name: quest.Name, Type: quest.Type, Class: dnsmessage.ClassINET, TTL: 30}
			switch quest.Name.String() {
			case "mixed-systemd.example.":
				switch quest.Type {
				case dnsmessage.TypeA:
					_ = b.AResource(hdr, dnsmessage.AResource{A: [4]byte{140, 82, 121, 4}})
				case dnsmessage.TypeAAAA:
					_ = b.AAAAResource(hdr, dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("fd12::1").As16()})
				}
			case "public-systemd.example.":
				switch quest.Type {
				case dnsmessage.TypeA:
					_ = b.AResource(hdr, dnsmessage.AResource{A: [4]byte{140, 82, 121, 4}})
				case dnsmessage.TypeAAAA:
					_ = b.AAAAResource(hdr, dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2606:4700::1111").As16()})
				}
			}
			if raw, err := b.Finish(); err == nil {
				_, _ = pc.WriteTo(raw, addr)
			}
		}
	}()

	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, pc.LocalAddr().String())
		},
	}
	h := newHostEgressWithResolver(slog.New(slog.DiscardHandler), resolver)
	var dialed string
	h.Proxy.Dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = address
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return c1, nil
	}
	pol := egress.Policy{Rules: []egress.Rule{
		{Domain: "mixed-systemd.example", Ports: []uint16{443}, Action: egress.ActionAllow},
		{Domain: "public-systemd.example", Ports: []uint16{443}, Action: egress.ActionAllow},
	}}
	client := egress.Client{InstanceID: "ins_sys", TenantID: "tnt_1"}

	doConnect := func(target string) *http.Response {
		t.Helper()
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		go h.Proxy.ConnectAs(context.Background(), c2, client, pol)
		if _, err := io.WriteString(c1, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s: 1\r\n\r\n", target, target, egress.HeaderPublicOnly)); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c1), &http.Request{Method: http.MethodConnect})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	if resp := doConnect("mixed-systemd.example:443"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("systemd public-only CONNECT must reject public A + private AAAA, got %d", resp.StatusCode)
	}
	resp := doConnect("public-systemd.example:443")
	if resp.StatusCode != http.StatusOK || resp.Header.Get(egress.HeaderPublicOnly) != egress.HeaderPublicOnlyEnforced {
		t.Fatalf("systemd public-only CONNECT should accept public A + public AAAA, got %d %q", resp.StatusCode, resp.Header.Get(egress.HeaderPublicOnly))
	}
	if dialed != "140.82.121.4:443" {
		t.Fatalf("expected IPv4 dial 140.82.121.4:443, got %q", dialed)
	}
}

func TestHostEgressConnLimiterAndDNSStreamDeadline(t *testing.T) {
	t.Parallel()
	lim := newConnLimiter(3, 2)
	if !lim.acquire("ins_a") {
		t.Fatal("expected first acquisition for ins_a to succeed")
	}
	if !lim.acquire("ins_a") {
		t.Fatal("expected second acquisition for ins_a to succeed")
	}
	if lim.acquire("ins_a") {
		t.Fatal("expected per-instance cap to reject third connection for ins_a")
	}
	if !lim.acquire("ins_b") {
		t.Fatal("expected ins_b to acquire remaining global slot")
	}
	if lim.acquire("ins_c") {
		t.Fatal("expected global cap to reject ins_c")
	}
	lim.release("ins_a")
	if !lim.acquire("ins_c") {
		t.Fatal("expected release to free slot for ins_c")
	}

	h := NewHostEgress(slog.New(slog.DiscardHandler))
	h.DNSTCPDeadline = 40 * time.Millisecond
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.serveDNSStream(c2, clientKey(1))
	}()
	_, _ = c1.Write([]byte{0xff, 0xff})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("serveDNSStream hung on partial TCP DNS frame without deadline")
	}
}
