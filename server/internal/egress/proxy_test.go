package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type recordingReporter struct {
	mu     sync.Mutex
	events []BlockEvent
}

func (r *recordingReporter) Blocked(e BlockEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recordingReporter) last() BlockEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) == 0 {
		return BlockEvent{}
	}
	return r.events[len(r.events)-1]
}

var loopback = netip.MustParseAddr("127.0.0.1")

func testTables(t testing.TB, client netip.Addr) *Tables {
	t.Helper()
	tbl, err := NewTable(PolicyFile{
		Instances: []Client{{IP: client, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}},
		Policies:  map[string]Policy{"p": testPolicy()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := &Tables{}
	ts.Set(tbl)
	return ts
}

func dnsQuery(t testing.TB, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET})
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDNSAnswers(t *testing.T) {
	rep := &recordingReporter{}
	proxyIP := netip.MustParseAddr("172.30.0.2")
	s := &DNSServer{Tables: testTables(t, loopback), ProxyIP: proxyIP, TTL: 30, Report: rep, Now: func() time.Time { return now }, Logger: slog.Default()}
	answer := func(client netip.Addr, name string, typ dnsmessage.Type) dnsmessage.Message {
		t.Helper()
		raw, err := s.Answer(client, dnsQuery(t, name, typ))
		if err != nil {
			t.Fatal(err)
		}
		var m dnsmessage.Message
		if err := m.Unpack(raw); err != nil {
			t.Fatal(err)
		}
		if m.ID != 7 || !m.Response {
			t.Fatalf("bad header: %+v", m.Header)
		}
		return m
	}
	m := answer(loopback, "github.com.", dnsmessage.TypeA)
	if m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != 1 || m.Answers[0].Body.(*dnsmessage.AResource).A != proxyIP.As4() {
		t.Fatalf("allowed A: %+v", m)
	}
	if m := answer(loopback, "github.com.", dnsmessage.TypeAAAA); m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != 0 {
		t.Fatalf("AAAA must be empty: %+v", m)
	}
	if m := answer(loopback, "example.org.", dnsmessage.TypeA); m.RCode != dnsmessage.RCodeNameError || len(m.Answers) != 0 {
		t.Fatalf("not allowed: %+v", m)
	}
	if e := rep.last(); e.Reason != ReasonDNSNotAllowed || e.Host != "example.org" || e.Client.InstanceID != "ins_1" {
		t.Fatalf("block event: %+v", e)
	}
	if m := answer(loopback, "evil.example.com.", dnsmessage.TypeA); m.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("denied domain: %+v", m)
	}
	if m := answer(netip.MustParseAddr("127.0.0.9"), "github.com.", dnsmessage.TypeA); m.RCode != dnsmessage.RCodeRefused {
		t.Fatalf("unknown client: %+v", m)
	}
}

type proxyEnv struct {
	p       *Proxy
	rep     *recordingReporter
	addr    string
	connect string
	mu      sync.Mutex
	dialed  []string
}

func startProxy(t *testing.T, client netip.Addr, resolve map[string]string, upstream string) *proxyEnv {
	t.Helper()
	env := &proxyEnv{rep: &recordingReporter{}}
	env.p = &Proxy{
		Tables: testTables(t, client),
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			a, ok := resolve[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return []netip.Addr{netip.MustParseAddr(a)}, nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			env.mu.Lock()
			env.dialed = append(env.dialed, address)
			env.mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, network, upstream)
		},
		Report: env.rep, Now: func() time.Time { return now }, Logger: slog.Default(),
		SniffTimeout: 2 * time.Second, DialTimeout: 2 * time.Second,
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	lt, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lc, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = env.p.ServeTransparent(ctx, lt, 443) }()
	go func() { _ = env.p.ServeConnect(ctx, lc) }()
	env.addr, env.connect = lt.Addr().String(), lc.Addr().String()
	return env
}

func (e *proxyEnv) lastDial() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.dialed) == 0 {
		return ""
	}
	return e.dialed[len(e.dialed)-1]
}

func TestProxyTLSBySNI(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "upstream") }))
	t.Cleanup(up.Close)
	env := startProxy(t, loopback, map[string]string{
		"github.com": "140.82.112.3", "api.example.com": "10.9.9.9", "raw.githubusercontent.com": "169.254.169.254",
	}, up.Listener.Addr().String())

	get := func(sni string) (string, error) {
		conn, err := net.Dial("tcp", env.addr)
		if err != nil {
			return "", err
		}
		defer func() { _ = conn.Close() }()
		tc := tls.Client(conn, &tls.Config{ServerName: sni, InsecureSkipVerify: true}) //nolint:gosec // 测试上游使用自签名证书
		_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(tc, "GET / HTTP/1.1\r\nHost: "+sni+"\r\nConnection: close\r\n\r\n"); err != nil {
			return "", err
		}
		body, err := io.ReadAll(tc)
		return string(body), err
	}
	body, err := get("github.com")
	if err != nil || !strings.HasSuffix(body, "upstream") || env.lastDial() != "140.82.112.3:443" {
		t.Fatalf("allowed SNI: %q %v (dialed %s)", body, err, env.lastDial())
	}
	before := env.lastDial()
	if _, err := get("example.org"); err == nil {
		t.Fatal("SNI outside the allowlist must be rejected")
	}
	if e := env.rep.last(); e.Reason != ReasonDomainNotAllow || e.Host != "example.org" || env.lastDial() != before {
		t.Fatalf("block event: %+v", e)
	}
	if _, err := get("api.example.com"); err == nil || env.rep.last().Reason != ReasonAddressNotAllow {
		t.Fatalf("private resolution must be rejected: %v %+v", err, env.rep.last())
	}
	if _, err := get("raw.githubusercontent.com"); err == nil || env.rep.last().Addr != netip.MustParseAddr("169.254.169.254") {
		t.Fatalf("metadata resolution must be rejected: %v %+v", err, env.rep.last())
	}
}

func TestProxyHTTPByHost(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "host="+r.Host) //nolint:gosec // 测试上游，回显 Host 供断言
	}))
	t.Cleanup(up.Close)
	env := startProxy(t, loopback, map[string]string{"api.example.com": "93.184.216.34"}, up.Listener.Addr().String())
	send := func(raw string) string {
		conn, err := net.Dial("tcp", env.addr)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.WriteString(conn, raw)
		b, _ := io.ReadAll(conn)
		return string(b)
	}
	if out := send("POST /x HTTP/1.1\r\nHost: api.example.com\r\nContent-Length: 2\r\nConnection: close\r\n\r\nhi"); !strings.Contains(out, "host=api.example.com") {
		t.Fatalf("allowed host: %q", out)
	}
	if out := send("GET / HTTP/1.1\r\nHost: example.org\r\nConnection: close\r\n\r\n"); out != "" {
		t.Fatalf("host outside the allowlist must be rejected: %q", out)
	}
	if out := send("SSH-2.0-OpenSSH_9.6\r\n"); out != "" || env.rep.last().Reason != ReasonNoTarget {
		t.Fatalf("non-HTTP traffic must be rejected: %q %+v", out, env.rep.last())
	}
}

func TestProxyConnect(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer func() { _ = c.Close() }(); _, _ = io.Copy(c, c) }()
		}
	}()
	env := startProxy(t, loopback, map[string]string{"git.corp.test": "192.0.2.10", "enroll.corp.test": "10.43.0.10"}, echo.Addr().String())
	connect := func(target string) (string, net.Conn) {
		conn, err := net.Dial("tcp", env.connect)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		return line, conn
	}
	line, conn := connect("10.20.3.4:22")
	if !strings.Contains(line, "200") || env.lastDial() != "10.20.3.4:22" {
		t.Fatalf("allowed CIDR: %q", line)
	}
	_ = conn.Close()
	line, conn = connect("git.corp.test:22")
	if !strings.Contains(line, "200") || env.lastDial() != "192.0.2.10:22" {
		t.Fatalf("allowed domain on 22: %q", line)
	}
	_ = conn.Close()
	line, conn = connect("enroll.corp.test:8443")
	if !strings.Contains(line, "200") || env.lastDial() != "10.43.0.10:8443" {
		t.Fatalf("platform endpoint on a private address: %q", line)
	}
	_ = conn.Close()
	for _, target := range []string{"10.30.0.1:22", "169.254.169.254:80", "github.com:22", "140.82.112.3:443", "enroll.corp.test:22"} {
		line, conn = connect(target)
		if !strings.Contains(line, "403") {
			t.Fatalf("%s must be forbidden: %q", target, line)
		}
		_ = conn.Close()
	}
}

func TestProxyUnknownClient(t *testing.T) {
	env := startProxy(t, netip.MustParseAddr("172.30.0.5"), nil, "127.0.0.1:1")
	conn, err := net.Dial("tcp", env.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: github.com\r\n\r\n")
	if b, _ := io.ReadAll(conn); len(b) != 0 {
		t.Fatalf("unknown client must be dropped: %q", b)
	}
	if e := env.rep.last(); e.Reason != ReasonUnknownClient || e.ClientIP != loopback {
		t.Fatalf("block event: %+v", e)
	}
}

func TestProxyConnectUnknownClientReturns403(t *testing.T) {
	env := startProxy(t, netip.MustParseAddr("172.30.0.5"), nil, "127.0.0.1:1")

	conn, err := net.Dial("tcp", env.connect)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	req, err := http.NewRequest(http.MethodConnect, "http://storage.example.com:443", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Opaque = "storage.example.com:443"
	req.Host = "storage.example.com:443"
	if err := req.Write(conn); err != nil {
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatalf("read CONNECT response (must be clean HTTP 403, not TCP RST): %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %s, want 403 Forbidden", resp.Status)
	}
	if !resp.Close {
		t.Fatal("expected Connection: close (resp.Close == true)")
	}
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("after 403 response, expected clean EOF, got %v", err)
	}
	if e := env.rep.last(); e.Reason != ReasonUnknownClient || e.ClientIP != loopback {
		t.Fatalf("block event: %+v", e)
	}

	badConn, err := net.Dial("tcp", env.connect)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = badConn.Close() }()
	_ = badConn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(badConn, "NOT-HTTP\r\n")
	if b, _ := io.ReadAll(badConn); len(b) != 0 {
		t.Fatalf("malformed unknown client request must not get HTTP response: %q", b)
	}
}

func TestProxyServeStopsActiveTransparentTransfer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stop    func(context.CancelFunc, net.Listener)
		wantErr bool
	}{
		{name: "context cancellation", stop: func(cancel context.CancelFunc, _ net.Listener) { cancel() }},
		{name: "listener failure", stop: func(_ context.CancelFunc, l net.Listener) { _ = l.Close() }, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()

			upstreamReady := make(chan struct{})
			upstreamDone := make(chan error, 1)
			proxy := &Proxy{
				Tables: testTables(t, loopback),
				Resolve: func(context.Context, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
				},
				Dial: func(context.Context, string, string) (net.Conn, error) {
					proxyConn, upstream := net.Pipe()
					go func() {
						defer func() { _ = upstream.Close() }()
						buf := make([]byte, 512)
						n, err := upstream.Read(buf)
						if err != nil || !strings.Contains(string(buf[:n]), "Host: github.com") {
							upstreamDone <- fmt.Errorf("read forwarded request: %q: %w", buf[:n], err)
							return
						}
						close(upstreamReady)
						_, err = upstream.Read(buf[:1])
						if err == nil {
							err = errors.New("upstream connection remained open")
						}
						upstreamDone <- err
					}()
					return proxyConn, nil
				},
				Report: &recordingReporter{}, Now: func() time.Time { return now }, Logger: slog.Default(),
				SniffTimeout: time.Second, DialTimeout: time.Second,
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- proxy.ServeTransparent(ctx, l, 443) }()

			conn, err := net.Dial("tcp", l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: github.com\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-upstreamReady:
			case <-time.After(time.Second):
				t.Fatal("transparent transfer did not reach upstream")
			}
			tc.stop(cancel, l)

			select {
			case err := <-done:
				if (err != nil) != tc.wantErr {
					t.Fatalf("ServeTransparent error = %v, want error %v", err, tc.wantErr)
				}
			case <-time.After(time.Second):
				t.Fatal("ServeTransparent did not stop with an idle upstream")
			}
			select {
			case err := <-upstreamDone:
				if err == nil {
					t.Fatal("upstream read unexpectedly succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("upstream connection was not closed")
			}
		})
	}
}

func TestProxyServeConnectClosesIdleUpstreamOnCancel(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	upstreamClosed := make(chan error, 1)
	rep := &recordingReporter{}
	proxy := &Proxy{
		Tables: testTables(t, loopback),
		Dial: func(context.Context, string, string) (net.Conn, error) {
			proxyConn, upstream := net.Pipe()
			go func() {
				defer func() { _ = upstream.Close() }()
				_, err := upstream.Read(make([]byte, 1))
				upstreamClosed <- err
			}()
			return proxyConn, nil
		},
		Report: rep, Now: func() time.Time { return now }, Logger: slog.Default(), SniffTimeout: time.Second, DialTimeout: time.Second,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- proxy.ServeConnect(ctx, l) }()

	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "CONNECT 10.20.3.4:22 HTTP/1.1\r\nHost: 10.20.3.4:22\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		t.Fatalf("CONNECT response = %q, %v (last block: %+v)", line, err, rep.last())
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeConnect after cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("ServeConnect did not stop after cancellation")
	}
	select {
	case err := <-upstreamClosed:
		if err == nil {
			t.Fatal("idle upstream was not closed")
		}
	case <-time.After(time.Second):
		t.Fatal("idle upstream connection was not closed")
	}
}

func wrapTLSRecords(handshake []byte, chunkSize int) []byte {
	var out []byte
	for off := 0; off < len(handshake); off += chunkSize {
		end := min(off+chunkSize, len(handshake))
		chunk := handshake[off:end]
		n := uint16(len(chunk)) //nolint:gosec // test helper; chunk <= tlsMaxRecordLen
		out = append(out, 0x16, 0x03, 0x01, byte(n>>8), byte(n))
		out = append(out, chunk...)
	}
	return out
}

func buildCustomClientHello(extensions []byte) []byte {
	var body []byte
	body = append(body, 0x03, 0x03)
	body = append(body, make([]byte, 32)...)
	body = append(body, 0x00)
	body = append(body, 0x00, 0x02, 0x13, 0x01)
	body = append(body, 0x01, 0x00)
	if extensions != nil {
		body = binary.BigEndian.AppendUint16(body, uint16(len(extensions))) //nolint:gosec // test helper
		body = append(body, extensions...)
	}
	var hsHdr [4]byte
	binary.BigEndian.PutUint32(hsHdr[:], uint32(len(body))) //nolint:gosec // test helper; body < 64 KiB
	hsHdr[0] = 0x01
	hs := append(hsHdr[:], body...)
	return wrapTLSRecords(hs, len(hs))
}

type sniEntry struct {
	typ  byte
	name string
}

func buildSNIExtension(names ...sniEntry) []byte {
	var list []byte
	for _, entry := range names {
		list = append(list, entry.typ)
		list = binary.BigEndian.AppendUint16(list, uint16(len(entry.name))) //nolint:gosec // test helper
		list = append(list, entry.name...)
	}
	var extData []byte
	extData = binary.BigEndian.AppendUint16(extData, uint16(len(list))) //nolint:gosec // test helper
	extData = append(extData, list...)
	var ext []byte
	ext = binary.BigEndian.AppendUint16(ext, 0x0000)
	ext = binary.BigEndian.AppendUint16(ext, uint16(len(extData))) //nolint:gosec // test helper
	ext = append(ext, extData...)
	return ext
}

func TestTLSServerNameEdgeCases(t *testing.T) {
	hello13 := tls13ClientHello(t, "api.github.com")
	hello12 := clientHello(t, "raw.githubusercontent.com")
	noSNI := tls13ClientHello(t, "")

	hs13 := hello13[5:]
	frag32 := wrapTLSRecords(hs13, 32)
	frag1 := wrapTLSRecords(hs13, 1)

	validSNIExt := buildSNIExtension(sniEntry{0x00, "example.com"})
	otherThenHostExt := buildSNIExtension(
		sniEntry{0x01, "ignored"},
		sniEntry{0x00, "api.example.com"},
	)
	trailingDotExt := buildSNIExtension(sniEntry{0x00, "example.com."})
	dupHostExt := buildSNIExtension(
		sniEntry{0x00, "a.example.com"},
		sniEntry{0x00, "b.example.com"},
	)
	dupSNIExt := append(bytes.Clone(validSNIExt), validSNIExt...)

	cases := []struct {
		name string
		raw  []byte
		want string
	}{
		{"tls13", hello13, "api.github.com"},
		{"tls12", hello12, "raw.githubusercontent.com"},
		{"tls13_no_sni", noSNI, ""},
		{"fragmented_32B", frag32, "api.github.com"},
		{"fragmented_1B", frag1, "api.github.com"},
		{"other_name_type_before_host", buildCustomClientHello(otherThenHostExt), "api.example.com"},
		{"no_extensions", buildCustomClientHello(nil), ""},
		{"empty_extensions", buildCustomClientHello([]byte{}), ""},
		{"trailing_dot_rejected", buildCustomClientHello(trailingDotExt), ""},
		{"duplicate_host_name_rejected", buildCustomClientHello(dupHostExt), ""},
		{"duplicate_sni_ext_rejected", buildCustomClientHello(dupSNIExt), ""},
		{"truncated_half", hello13[:len(hello13)/2], ""},
		{"truncated_header", hello13[:3], ""},
		{"oversized_record", []byte{0x16, 0x03, 0x01, 0xff, 0xff}, ""},
		{"bad_record_type", []byte{0x17, 0x03, 0x03, 0x00, 0x05, 1, 2, 3, 4, 5}, ""},
		{"bad_record_version", []byte{0x16, 0x04, 0x00, 0x00, 0x05, 1, 2, 3, 4, 5}, ""},
		{"non_client_hello_handshake", []byte{0x16, 0x03, 0x03, 0x00, 0x05, 0x02, 0x00, 0x00, 0x01, 0x00}, ""},
		{"empty", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tlsServerName(bytes.NewReader(tc.raw)); got != tc.want {
				t.Fatalf("tlsServerName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProxyBlockPrivateRejectsTenantPrivateCIDRButAllowsPlatform(t *testing.T) {
	dialed := ""
	rep := &recordingReporter{}
	p := &Proxy{
		BlockPrivate: true,
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "enroll.corp.test" {
				return []netip.Addr{netip.MustParseAddr("10.43.0.10")}, nil
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = address
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
		Report: rep, Now: func() time.Time { return now }, Logger: slog.Default(), DialTimeout: time.Second,
	}
	m := testPolicy().Compile()
	client := Client{InstanceID: "ins_1", TenantID: "tnt_1"}

	source := &flowPolicy{client: client, matcher: m}
	if flow, ok := p.connectTarget(context.Background(), source, "10.20.1.5", 22, false); ok {
		flow.close()
		t.Fatal("BlockPrivate proxy must block tenant private CIDR allow rule 10.20.1.5:22")
	}
	if rep.last().Reason != ReasonAddressNotAllow {
		t.Fatalf("unexpected block reason: %+v", rep.last())
	}
	if flow, ok := p.connectTarget(context.Background(), source, "enroll.corp.test", 8443, false); !ok {
		t.Fatal("BlockPrivate proxy must still allow Platform domain rule to private address")
	} else {
		flow.close()
	}
	if dialed != "10.43.0.10:8443" {
		t.Fatalf("dialed = %q, want 10.43.0.10:8443", dialed)
	}
	if err := DialControlNoLoopback("tcp4", "127.0.0.1:80", nil); err == nil {
		t.Fatal("DialControlNoLoopback must reject 127.0.0.1")
	}
	if err := DialControlNoLoopback("tcp4", "169.254.170.23:80", nil); err == nil {
		t.Fatal("DialControlNoLoopback must reject EKS Pod Identity metadata")
	}
}

func TestProxyConnectPublicOnlyEnforcesStrictPrivateAndPlatformRejection(t *testing.T) {
	var dialedMu sync.Mutex
	var dialed []string
	rep := &recordingReporter{}
	p := &Proxy{
		Tables: testTables(t, loopback),
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "github.com":
				return []netip.Addr{netip.MustParseAddr("140.82.121.4")}, nil
			case "enroll.corp.test":
				return []netip.Addr{netip.MustParseAddr("10.43.0.10")}, nil
			case "mixed.github.com":
				return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("140.82.121.4")}, nil
			default:
				return nil, errors.New("nxdomain")
			}
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dialedMu.Lock()
			dialed = append(dialed, address)
			dialedMu.Unlock()
			c1, c2 := net.Pipe()
			go func() {
				defer func() { _ = c2.Close() }()
				_, _ = io.Copy(c2, c2)
			}()
			return c1, nil
		},
		Report: rep, Now: func() time.Time { return now }, Logger: slog.Default(),
		SniffTimeout: 2 * time.Second, DialTimeout: 2 * time.Second,
	}
	pol := testPolicy()
	pol.Rules = append(pol.Rules, Rule{Domain: "mixed.github.com", Ports: []uint16{443}, Action: ActionAllow})
	tbl, err := NewTable(PolicyFile{
		Instances: []Client{{IP: loopback, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "p"}},
		Policies:  map[string]Policy{"p": pol},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Tables.Set(tbl)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	lc, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.ServeConnect(ctx, lc) }()

	doConnect := func(target string, publicOnly bool) (*http.Response, net.Conn) {
		t.Helper()
		conn, err := net.DialTimeout("tcp", lc.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		reqLine := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
		if publicOnly {
			reqLine += HeaderPublicOnly + ": 1\r\n"
		}
		reqLine += "\r\n"
		if _, err := io.WriteString(conn, reqLine); err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		return resp, conn
	}

	resp, conn := doConnect("github.com:443", true)
	_ = conn.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get(HeaderPublicOnly) != HeaderPublicOnlyEnforced {
		t.Fatalf("allowed public host: status=%d header=%q", resp.StatusCode, resp.Header.Get(HeaderPublicOnly))
	}

	respPlatNormal, connPlatNormal := doConnect("enroll.corp.test:8443", false)
	_ = connPlatNormal.Close()
	if respPlatNormal.StatusCode != http.StatusOK {
		t.Fatalf("normal CONNECT to platform rule should succeed, got %d", respPlatNormal.StatusCode)
	}
	respPlatStrict, connPlatStrict := doConnect("enroll.corp.test:8443", true)
	_ = connPlatStrict.Close()
	if respPlatStrict.StatusCode != http.StatusForbidden {
		t.Fatalf("public-only CONNECT must reject Platform private target, got %d", respPlatStrict.StatusCode)
	}

	respPriv, connPriv := doConnect("10.20.1.5:22", true)
	_ = connPriv.Close()
	if respPriv.StatusCode != http.StatusForbidden {
		t.Fatalf("public-only CONNECT must reject private CIDR target, got %d", respPriv.StatusCode)
	}

	respMeta, connMeta := doConnect("169.254.169.254:443", true)
	_ = connMeta.Close()
	if respMeta.StatusCode != http.StatusForbidden {
		t.Fatalf("public-only CONNECT must reject metadata IP, got %d", respMeta.StatusCode)
	}

	respMixed, connMixed := doConnect("mixed.github.com:443", true)
	_ = connMixed.Close()
	if respMixed.StatusCode != http.StatusForbidden {
		t.Fatalf("public-only CONNECT must reject mixed private+public DNS answer, got %d", respMixed.StatusCode)
	}
}
