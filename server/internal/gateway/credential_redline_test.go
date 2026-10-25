package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

// TestCredentialProxyRefusesForbiddenProviderAddresses 覆盖代换路径 `/p/` 的红线（AGENTS.md §3.6）：供应商地址是云元数据、
// 链路本地等地址（此前保存的记录）时 403 且不连接；域名在连接时解析到这些地址（DNS 重绑定）同样 403；账本记为 denied。
// 解析到回环的域名照常转发（私有化部署的内网供应商）。
func TestCredentialProxyRefusesForbiddenProviderAddresses(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	port := upstream.URL[strings.LastIndex(upstream.URL, ":")+1:]
	e := newCredEnv(t, upstream, true)
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	e.proxy.Transport = egress.GuardTransport(direct, func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "rebind.test":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		case "alibaba.test":
			return []netip.Addr{netip.MustParseAddr("100.100.100.200")}, nil
		case "upstream.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	})
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 16)}
	e.proxy.Usage = sink
	call := func(base string) (int, string) {
		t.Helper()
		u, _ := url.Parse(base)
		e.resolver.mu.Lock()
		e.resolver.upstream.BaseURL = u
		e.resolver.mu.Unlock()
		resp, err := e.client.Post(e.srv.URL+"/p/mdp_1/chat/completions", "application/json", strings.NewReader(`{"model":"m"}`))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}
	for _, base := range []string{
		"http://169.254.169.254/v1",
		"http://[::ffff:169.254.169.254]/v1",
		"http://2852039166/v1",
		"http://metadata.google.internal/v1",
		"http://[fd00:ec2::254]/v1",
		"http://rebind.test:" + port + "/v1",
		"http://alibaba.test:" + port + "/v1",
	} {
		code, body := call(base)
		if code != http.StatusForbidden || !strings.Contains(body, "model provider address is not allowed") {
			t.Errorf("%s: %d %q", base, code, body)
		}
		if strings.Contains(body, "169.254") || strings.Contains(body, testKey) {
			t.Errorf("%s: the error leaks details: %q", base, body)
		}
		select {
		case ev := <-sink.events:
			if ev.Status != domain.LLMStatusDenied || ev.ErrorClass != domain.LLMErrorDenied || ev.StatusCode != http.StatusForbidden {
				t.Errorf("%s: ledger %+v", base, ev)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no ledger event", base)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the upstream was reached %d times", n)
	}
	if code, body := call("http://upstream.test:" + port + "/v1"); code != http.StatusOK || body != "ok" {
		t.Fatalf("loopback provider: %d %q", code, body)
	}
	if logs := e.logs.String(); strings.Contains(logs, testKey) {
		t.Fatal("the key leaked into the logs")
	}
}
