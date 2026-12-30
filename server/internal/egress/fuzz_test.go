package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type scriptConn struct {
	r io.Reader
	w io.Writer
}

func (c scriptConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (c scriptConn) Write(b []byte) (int, error) {
	if c.w == nil {
		return len(b), nil
	}
	return c.w.Write(b)
}
func (scriptConn) Close() error                     { return nil }
func (scriptConn) LocalAddr() net.Addr              { return nil }
func (scriptConn) RemoteAddr() net.Addr             { return nil }
func (scriptConn) SetDeadline(time.Time) error      { return nil }
func (scriptConn) SetReadDeadline(time.Time) error  { return nil }
func (scriptConn) SetWriteDeadline(time.Time) error { return nil }

func clientHello(tb testing.TB, serverName string) []byte {
	tb.Helper()
	var rec bytes.Buffer
	conn := scriptConn{r: bytes.NewReader(nil), w: &rec}
	_ = tls.Client(conn, &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}).Handshake()
	if rec.Len() == 0 {
		tb.Fatal("no ClientHello recorded")
	}
	return rec.Bytes()
}

func FuzzSniffHost(f *testing.F) {
	hello := clientHello(f, "github.com")
	f.Add(hello)
	f.Add(hello[:len(hello)/2])
	f.Add(append(bytes.Clone(hello), "trailing application data"...))
	f.Add([]byte("GET / HTTP/1.1\r\nHost: github.com\r\n\r\nbody"))
	f.Add([]byte("POST http://registry.npmjs.org:443/x HTTP/1.1\r\nHost: github.com\r\nContent-Length: 2\r\n\r\nhi"))
	f.Add([]byte("CONNECT github.com:443 HTTP/1.1\r\nHost: github.com:443\r\n\r\n"))
	f.Add([]byte{0x16, 0x03, 0x01, 0xff, 0xff})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		host, prefix, sb := sniffHostPooled(scriptConn{r: bytes.NewReader(data)})
		if sb != nil {
			prefix = bytes.Clone(prefix)
			putTLSSniffBuf(sb)
		}
		if len(prefix) > maxSniffBytes {
			t.Fatalf("read %d bytes, limit %d", len(prefix), maxSniffBytes)
		}
		if !bytes.HasPrefix(data, prefix) {
			t.Fatalf("replayed bytes are not what the client sent: %q of %q", prefix, data)
		}
		if host == "" {
			return
		}
		if len(prefix) == 0 {
			t.Fatalf("host %q decided without reading anything", host)
		}
		if data[0] == 0x16 && !bytes.Contains(prefix, []byte(host)) {
			t.Fatalf("SNI %q is not in the ClientHello", host)
		}
	})
}

func fuzzProxy(tb testing.TB, resolved []netip.Addr, dialed *[]netip.AddrPort) *Proxy {
	tb.Helper()
	var mu sync.Mutex
	return &Proxy{
		Tables: testTables(tb, loopback),
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			if len(resolved) == 0 {
				return nil, errors.New("no such host")
			}
			return resolved, nil
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				tb.Errorf("dial target %q is not an address: %v", address, err)
			}
			mu.Lock()
			*dialed = append(*dialed, ap)
			mu.Unlock()
			return nil, errors.New("fuzz: no network")
		},
		Report: &recordingReporter{}, Now: func() time.Time { return now },
		Logger:       slog.New(slog.DiscardHandler),
		SniffTimeout: time.Second, DialTimeout: time.Second,
	}
}

func FuzzProxyDialTargets(f *testing.F) {
	hello := clientHello(f, "github.com")
	f.Add(hello, []byte{140, 82, 112, 3}, uint16(443), false)
	f.Add(hello, []byte{169, 254, 169, 254}, uint16(443), false)
	f.Add(clientHello(f, "enroll.corp.test"), []byte{10, 0, 0, 7}, uint16(8443), false)
	f.Add(clientHello(f, "enroll.corp.test"), []byte{0, 0, 188, 7}, uint16(8443), false)
	f.Add(clientHello(f, "a.example.com"), []byte{127, 0, 0, 1}, uint16(443), false)
	f.Add([]byte("GET / HTTP/1.1\r\nHost: github.com\r\n\r\n"), []byte{198, 51, 100, 9}, uint16(80), false)
	f.Add([]byte("GET / HTTP/1.1\r\nHost: 169.254.169.254\r\n\r\n"), []byte{}, uint16(80), false)
	f.Add([]byte("CONNECT git.corp.test:22 HTTP/1.1\r\n\r\n"), []byte{10, 20, 3, 4}, uint16(0), true)
	f.Add([]byte("CONNECT 10.20.3.4:22 HTTP/1.1\r\n\r\n"), []byte{}, uint16(0), true)
	f.Add([]byte("CONNECT 169.254.169.254:80 HTTP/1.1\r\n\r\n"), []byte{}, uint16(0), true)
	f.Add([]byte("CONNECT [::ffff:169.254.169.254]:80 HTTP/1.1\r\n\r\n"), []byte{}, uint16(0), true)
	f.Add([]byte("CONNECT metadata.google.internal:80 HTTP/1.1\r\n\r\n"), []byte{8, 8, 8, 8}, uint16(0), true)
	f.Add([]byte("CONNECT github.com:443 HTTP/1.1\r\n\r\n"),
		[]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 169, 254, 0, 23}, uint16(0), true)

	allowedPrivate := netip.MustParsePrefix("10.20.0.0/16")
	denied := netip.MustParsePrefix("198.51.100.0/24")
	f.Fuzz(func(t *testing.T, data, resolved []byte, port uint16, connect bool) {
		var addrs []netip.Addr
		if a, ok := netip.AddrFromSlice(resolved); ok {
			addrs = []netip.Addr{a}
		}
		if port == 0 {
			port = 443
		}
		var dialed []netip.AddrPort
		p := fuzzProxy(t, addrs, &dialed)
		c, pol, _ := p.Tables.Current().Lookup(loopback)
		conn := scriptConn{r: bytes.NewReader(data)}
		if connect {
			p.ConnectAs(t.Context(), conn, c, pol)
		} else {
			p.TransparentAs(t.Context(), conn, port, c, pol)
		}
		for _, ap := range dialed {
			a := ap.Addr()
			switch {
			case !a.Is4():
				t.Fatalf("dialed %s: only IPv4 targets are dialed", ap)
			case ap.Port() == 0:
				t.Fatalf("dialed %s: port 0", ap)
			case !connect && ap.Port() != port:
				t.Fatalf("dialed %s: a transparent connection keeps its port %d", ap, port)
			case ForbiddenAddr(a):
				t.Fatalf("dialed %s: cloud metadata, link-local and reserved addresses are never dialed", ap)
			case denied.Contains(a) && (ap.Port() == 80 || ap.Port() == 443):
				t.Fatalf("dialed %s: a deny rule covers it", ap)
			case !IsPrivate(a):
			case allowedPrivate.Contains(a) && ap.Port() == 22:
			case ap.Port() == 8443 && !a.IsLoopback():
			default:
				t.Fatalf("dialed %s: a private address no rule allows", ap)
			}
		}
	})
}

func FuzzDNSAnswer(f *testing.F) {
	for _, name := range []string{"github.com.", "raw.githubusercontent.com.", "evil.example.com.", "metadata.google.internal.", "."} {
		for _, typ := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA, dnsmessage.TypeTXT} {
			f.Add(dnsQuery(f, name, typ))
		}
	}
	f.Add([]byte{})
	f.Add([]byte{0, 7, 0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0})

	proxyIP := netip.MustParseAddr("172.30.0.2")
	unknown := netip.MustParseAddr("192.0.2.77")
	s := &DNSServer{
		Tables: testTables(f, loopback), ProxyIP: proxyIP, TTL: 30,
		Report: &recordingReporter{}, Now: func() time.Time { return now }, Logger: slog.New(slog.DiscardHandler),
	}
	pol := testPolicy()
	parse := func(t *testing.T, msg []byte) (dnsmessage.Header, dnsmessage.Question, []dnsmessage.Resource) {
		t.Helper()
		var p dnsmessage.Parser
		h, err := p.Start(msg)
		if err != nil {
			t.Fatalf("answer header does not parse: %v", err)
		}
		q, err := p.Question()
		if err != nil {
			t.Fatalf("answer question does not parse: %v", err)
		}
		if err := p.SkipAllQuestions(); err != nil {
			t.Fatalf("answer carries more than the question asked: %v", err)
		}
		answers, err := p.AllAnswers()
		if err != nil {
			t.Fatalf("answer records do not parse: %v", err)
		}
		return h, q, answers
	}
	f.Fuzz(func(t *testing.T, req []byte) {
		resp, err := s.Answer(loopback, req)
		if err != nil {
			if _, err := s.Answer(unknown, req); err == nil {
				t.Fatal("a query the server cannot answer was answered for an unknown client")
			}
			return
		}
		var rp dnsmessage.Parser
		rh, err := rp.Start(req)
		if err != nil {
			t.Fatalf("answered a query whose header does not parse: %v", err)
		}
		h, q, answers := parse(t, resp)
		if h.ID != rh.ID || !h.Response {
			t.Fatalf("answer header %+v for query %+v", h, rh)
		}
		allowed := pol.DomainAllowed(NormalizeHost(q.Name.String()), 0, now)
		if h.RCode == dnsmessage.RCodeSuccess && !allowed {
			t.Fatalf("NOERROR for %q, which no rule allows", q.Name.String())
		}
		for _, rr := range answers {
			a, ok := rr.Body.(*dnsmessage.AResource)
			if !ok || netip.AddrFrom4(a.A) != proxyIP {
				t.Fatalf("answered %q with %v, want only the proxy address", q.Name.String(), rr.Body)
			}
		}
		if len(answers) > 0 && (!allowed || q.Type != dnsmessage.TypeA || h.RCode != dnsmessage.RCodeSuccess) {
			t.Fatalf("%d answers for %q type %v rcode %v allowed %v", len(answers), q.Name.String(), q.Type, h.RCode, allowed)
		}

		resp, err = s.Answer(unknown, req)
		if err != nil {
			t.Fatalf("known and unknown clients disagree on whether the query parses: %v", err)
		}
		if h, _, answers := parse(t, resp); h.RCode != dnsmessage.RCodeRefused || len(answers) > 0 {
			t.Fatalf("unknown client got rcode %v with %d answers", h.RCode, len(answers))
		}
	})
}
