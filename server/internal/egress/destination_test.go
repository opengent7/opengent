package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestDialControl(t *testing.T) {
	for addr, want := range map[string]bool{
		"169.254.169.254:80":          true,
		"[::ffff:169.254.169.254]:80": true,
		"[fe80::1%lo0]:80":            true,
		"100.100.100.200:80":          true,
		"not-an-address":              true,
		"127.0.0.1:80":                false,
		"10.0.0.1:443":                false,
		"[2001:db8::1]:443":           false,
	} {
		err := DialControl("tcp", addr, nil)
		if (err != nil) != want || (err != nil && !errors.Is(err, ErrForbiddenDestination)) {
			t.Errorf("DialControl(%q) = %v, want forbidden=%v", addr, err, want)
		}
	}
}

// fakeLookup 把测试域名解析到指定地址（模拟 DNS 重绑定）。
func fakeLookup(m map[string][]string) Lookup {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		raw, ok := m[host]
		if !ok {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		out := make([]netip.Addr, 0, len(raw))
		for _, r := range raw {
			out = append(out, netip.MustParseAddr(r))
		}
		return out, nil
	}
}

func TestGuardedDialer(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	d := &GuardedDialer{Lookup: fakeLookup(map[string][]string{
		"rebind.test":    {"169.254.169.254"},
		"mixed.test":     {"127.0.0.1", "169.254.169.254"},
		"mapped.test":    {"::ffff:169.254.169.254"},
		"alibaba.test":   {"100.100.100.200"},
		"ok.test":        {"127.0.0.1"},
		"linklocal.test": {"fe80::1"},
	})}
	ctx := context.Background()
	for _, host := range []string{"rebind.test", "mixed.test", "mapped.test", "alibaba.test", "linklocal.test", "169.254.169.254", "metadata.google.internal", "2852039166"} {
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, ErrForbiddenDestination) {
			t.Errorf("dial %s: %v, want ErrForbiddenDestination", host, err)
		}
	}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("ok.test", port))
	if err != nil {
		t.Fatalf("dial ok.test: %v", err)
	}
	_ = conn.Close()
	conn, err = d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial loopback literal: %v", err)
	}
	_ = conn.Close()
}

func TestGuardTransport(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		if r.URL.Path == "/redirect-name" {
			w.Header().Set("Location", "http://rebind.test:"+r.Host[strings.LastIndex(r.Host, ":")+1:]+"/")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	lookup := fakeLookup(map[string][]string{
		"rebind.test":   {"169.254.169.254"},
		"upstream.test": {"127.0.0.1"},
	})
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	tr := GuardTransport(direct, lookup)
	// 跟随重定向的客户端：每一跳都经 RoundTrip 检查
	client := &http.Client{Transport: tr}
	get := func(raw string) error {
		resp, err := client.Get(raw)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	if err := get("http://upstream.test:" + u.Port() + "/"); err != nil {
		t.Fatalf("allowed name: %v", err)
	}
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://rebind.test:" + u.Port() + "/",
		"http://[::ffff:169.254.169.254]/",
		"http://2852039166/",
		srv.URL + "/redirect",
		srv.URL + "/redirect-name",
	} {
		if err := get(raw); !errors.Is(err, ErrForbiddenDestination) {
			t.Errorf("GET %s: %v, want ErrForbiddenDestination", raw, err)
		}
	}
	if hits != 3 {
		t.Errorf("upstream hits = %d, want 3 (one allowed request and two redirects)", hits)
	}
	// 不跟随重定向的客户端：3xx 原样返回，不访问重定向目标
	resp, err := (&http.Client{Transport: tr, CheckRedirect: NewGuardedClient(nil).CheckRedirect}).Get(srv.URL + "/redirect")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status %d", resp.StatusCode)
	}
}

// 经 HTTP 代理时连接的是代理：目标域名在发给代理前自行解析检查，解析到红线地址的请求不发给代理。
func TestGuardTransportViaProxy(t *testing.T) {
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.Host)
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = http.ProxyURL(pu)
	client := &http.Client{Transport: GuardTransport(base, fakeLookup(map[string][]string{
		"rebind.test":   {"203.0.113.10", "169.254.169.254"},
		"upstream.test": {"203.0.113.10"},
	}))}
	for raw, forbidden := range map[string]bool{
		"http://upstream.test/":            false,
		"http://rebind.test/":              true,
		"http://169.254.169.254/":          true,
		"http://metadata.google.internal/": true,
	} {
		resp, err := client.Get(raw)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if forbidden != errors.Is(err, ErrForbiddenDestination) || (!forbidden && err != nil) {
			t.Errorf("GET %s via proxy: %v, want forbidden=%v", raw, err, forbidden)
		}
	}
	if len(proxied) != 1 || proxied[0] != "upstream.test" {
		t.Errorf("proxy saw %v, want only upstream.test", proxied)
	}
}

// GuardTransport 接收未设置 TLSClientConfig 的 base（例如制品拉取用的 &http.Transport{Proxy: …}）时，副本仍要能与
// 只接受 HTTP/2 协商的服务器通信：Clone 会把 "h2" 写进副本的 ALPN，副本若没有启用 HTTP/2，就会以 HTTP/1.1 读取 HTTP/2 帧
// （registry.npmjs.org 上 "malformed HTTP response \x00\x00\x12\x04…"）。
func TestGuardTransportHTTP2WithBareBase(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	rt := GuardTransport(&http.Transport{Proxy: http.ProxyFromEnvironment}, nil)
	gt, ok := rt.(*guardedTransport)
	if !ok {
		t.Fatalf("unexpected transport %T", rt)
	}
	// 只信任测试服务器的证书，其余配置（包括 ALPN）保持 GuardTransport 生成的样子。
	trusted, ok := srv.Client().Transport.(*http.Transport)
	if !ok || gt.base.TLSClientConfig == nil {
		t.Fatalf("expected a TLS client configuration on the guarded copy")
	}
	gt.base.TLSClientConfig.RootCAs = trusted.TLSClientConfig.RootCAs
	resp, err := (&http.Client{Transport: rt}).Get(srv.URL)
	if err != nil {
		t.Fatalf("GET over TLS: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestDNSNoLoopbackGuardedClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port := u.Port()
	lookup := fakeLookup(map[string][]string{
		"rebind.example":       {"127.0.0.1"},
		"rebind6.example":      {"::1"},
		"rebind-nat64.example": {"64:ff9b:1:0:7f:0:100:beef"},
		"localhost":            {"127.0.0.1"},
	})
	for name, client := range map[string]*http.Client{
		"dns_guarded":        NewDNSNoLoopbackGuardedClient(lookup),
		"direct_dns_guarded": NewDirectDNSNoLoopbackClient(lookup),
	} {
		t.Run(name, func(t *testing.T) {
			for _, host := range []string{
				"rebind.example", "rebind6.example", "rebind-nat64.example", "localhost", "sub.localhost", "0x7f000001",
				"１２７.０.０.１", "127。0。0。1", "ｌｏｃａｌｈｏｓｔ", "１６９.２５４.１６９.２５４",
			} {
				resp, err := client.Get("http://" + host + ":" + port + "/")
				if resp != nil {
					_ = resp.Body.Close()
				}
				if !errors.Is(err, ErrForbiddenDestination) {
					t.Fatalf("%s: GET %s got err=%v, want ErrForbiddenDestination", name, host, err)
				}
			}
			// Literal loopback IP remains reachable for co-located external backends & integration test fixtures.
			resp, err := client.Get(srv.URL)
			if err != nil {
				t.Fatalf("%s: literal loopback failed: %v", name, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: status=%d", name, resp.StatusCode)
			}
		})
	}
}

// TestDNSNoLoopbackGuardedClientViaLoopbackProxy ensures production inference (NewDNSNoLoopbackGuardedClient)
// can reach public upstream hostnames through an operator-configured local HTTP proxy (127.0.0.1 or localhost)
// while continuing to reject loopback-rebinding, IDNA loopback, and cloud metadata upstreams before contacting the proxy.
func TestDNSNoLoopbackGuardedClientViaLoopbackProxy(t *testing.T) {
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.Host)
		_, _ = io.WriteString(w, "ok-via-proxy")
	}))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	localhostProxy := &url.URL{Scheme: pu.Scheme, Host: "localhost:" + pu.Port()}

	lookup := fakeLookup(map[string][]string{
		"upstream.test": {"203.0.113.10"},
		"rebind.test":   {"127.0.0.1"},
		"localhost":     {"127.0.0.1"},
	})
	for name, proxyURL := range map[string]*url.URL{
		"loopback_ip":   pu,
		"loopback_host": localhostProxy,
	} {
		t.Run(name, func(t *testing.T) {
			proxied = nil
			client := NewDNSNoLoopbackGuardedClient(lookup)
			client.Transport.(*guardedTransport).base.Proxy = http.ProxyURL(proxyURL)

			resp, err := client.Get("http://upstream.test/v1/chat/completions")
			if err != nil {
				t.Fatalf("public upstream via %s proxy failed: %v", name, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || len(proxied) != 1 || proxied[0] != "upstream.test" {
				t.Fatalf("unexpected proxy result: status=%d proxied=%v", resp.StatusCode, proxied)
			}
			for _, bad := range []string{
				"http://rebind.test/",
				"http://１２７.０.０.１/",
				"http://169.254.169.254/",
			} {
				r, gerr := client.Get(bad)
				if r != nil {
					_ = r.Body.Close()
				}
				if !errors.Is(gerr, ErrForbiddenDestination) {
					t.Fatalf("GET %s via %s proxy got %v, want ErrForbiddenDestination", bad, name, gerr)
				}
			}
			if len(proxied) != 1 {
				t.Fatalf("forbidden upstreams must never reach %s proxy, saw %v", name, proxied)
			}
		})
	}
}
