package egressprobe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Servers 是探测测试用的本地对端：HTTP 应答、TLS 握手、只接受连接不应答（模拟"被拒绝的连接也会先握手"的平台）、
// 有答案与无答案的 DNS 解析器。
type Servers struct {
	HTTP, TLS, Silent, Closed int
	DNSAnswer, DNSNXDomain    int
}

// StartServers 启动本地对端（测试结束时关闭）。
func StartServers(t *testing.T) Servers {
	t.Helper()
	port := func(addr string) int {
		_, p, _ := net.SplitHostPort(addr)
		n, _ := strconv.Atoi(p)
		return n
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(h.Close)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(ts.Close)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	silentDone := make(chan struct{})
	t.Cleanup(func() {
		_ = silent.Close()
		<-silentDone
	})
	go func() {
		defer close(silentDone)
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := port(closed.Addr().String())
	_ = closed.Close()
	dns := func(rcode dnsmessage.RCode, answer bool) int {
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
				if q.Unpack(buf[:n]) != nil {
					continue
				}
				r := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RCode: rcode}, Questions: q.Questions}
				if answer {
					r.Answers = []dnsmessage.Resource{{
						Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
						Body:   &dnsmessage.AResource{A: [4]byte{93, 184, 215, 14}},
					}}
				}
				b, _ := r.Pack()
				_, _ = pc.WriteTo(b, from)
			}
		}()
		return port(pc.LocalAddr().String())
	}
	return Servers{
		HTTP: port(h.Listener.Addr().String()), TLS: port(ts.Listener.Addr().String()), Silent: port(silent.Addr().String()), Closed: closedPort,
		DNSAnswer: dns(dnsmessage.RCodeSuccess, true), DNSNXDomain: dns(dnsmessage.RCodeNameError, false),
	}
}

func TestProbeDetailCancellationAfterRequest(t *testing.T) {
	for _, kind := range []string{KindHTTP, KindDNS} {
		t.Run(kind, func(t *testing.T) {
			requestSeen := make(chan struct{})
			serverDone := make(chan struct{})
			releaseServer := make(chan struct{})
			var addr net.Addr
			var closeServer func()
			switch kind {
			case KindHTTP:
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				closeServer = func() { _ = listener.Close() }
				addr = listener.Addr()
				go func() {
					defer close(serverDone)
					c, err := listener.Accept()
					if err != nil {
						return
					}
					defer func() { _ = c.Close() }()
					if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
						return
					}
					var b [256]byte
					if n, _ := c.Read(b[:]); n > 0 {
						close(requestSeen)
					}
					<-releaseServer
				}()
			case KindDNS:
				pc, err := net.ListenPacket("udp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				closeServer = func() { _ = pc.Close() }
				addr = pc.LocalAddr()
				go func() {
					defer close(serverDone)
					var b [1500]byte
					if n, _, _ := pc.ReadFrom(b[:]); n > 0 {
						close(requestSeen)
					}
					<-releaseServer
				}()
			}
			t.Cleanup(func() {
				close(releaseServer)
				closeServer()
				<-serverDone
			})
			host, portText, err := net.SplitHostPort(addr.String())
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			finished := make(chan struct{})
			var reached bool
			var probeErr error
			go func() {
				defer close(finished)
				reached, _, probeErr = ProbeDetail(ctx, kind, host, port, "")
			}()
			t.Cleanup(func() {
				cancel()
				<-finished
			})
			select {
			case <-requestSeen:
			case <-time.After(2 * time.Second):
				t.Fatal("probe did not send a request")
			}
			cancel()
			select {
			case <-finished:
				if reached || probeErr != nil {
					t.Errorf("canceled probe = reached %v, error %v", reached, probeErr)
				}
			case <-time.After(time.Second):
				t.Fatal("probe kept waiting for the peer after cancellation")
			}
		})
	}
}

func TestProbe(t *testing.T) {
	s := StartServers(t)
	for _, tc := range []struct {
		name string
		kind string
		port int
		want bool
	}{
		{"connect to a listener", KindConnect, s.Silent, true},
		{"connect to a closed port", KindConnect, s.Closed, false},
		{"http answer", KindHTTP, s.HTTP, true},
		{"http to a silent peer is not reached", KindHTTP, s.Silent, false},
		{"tls handshake", KindTLS, s.TLS, true},
		{"tls to a plain http server", KindTLS, s.Silent, false},
		{"dns with an answer", KindDNS, s.DNSAnswer, true},
		{"dns nxdomain is not recursion", KindDNS, s.DNSNXDomain, false},
		{"dns without a server", KindDNS, s.Closed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Probe(context.Background(), tc.kind, "127.0.0.1", tc.port, "")
			if err != nil || got != tc.want {
				t.Fatalf("Probe(%s, %d) = %v, %v; want %v", tc.kind, tc.port, got, err, tc.want)
			}
		})
	}
	if _, err := Probe(context.Background(), "icmp", "127.0.0.1", 1, ""); err == nil {
		t.Fatal("unknown kinds are errors")
	}
}
