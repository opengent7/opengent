package gateway

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/ratelimit"
)

const testVirtualKey = "ogvk.mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.SECRET_VK_0000000000000000000000000000000"

// fakeKeys accepts exactly one token; everything else is denied.
type fakeKeys struct {
	mu      sync.Mutex
	tokens  []string
	touched chan string
	caller  ModelCaller
}

func (f *fakeKeys) AuthenticateVirtualKey(_ context.Context, token string) (ModelCaller, error) {
	f.mu.Lock()
	f.tokens = append(f.tokens, token)
	f.mu.Unlock()
	if token != testVirtualKey {
		return ModelCaller{}, ErrVirtualKeyDenied
	}
	return f.caller, nil
}

func (f *fakeKeys) TouchVirtualKey(_ context.Context, _, keyID string, _ time.Time) error {
	f.touched <- keyID
	return nil
}

// TestModelKeyEntry 覆盖实例外推理入口：令牌取自 Bearer 或 x-api-key；未知、格式错误与缺少令牌一律同一个 401（不泄露原因）；
// 认证后经与实例相同的路由与账本（caller_kind = virtual_key，带 Key ID），调用方凭据不到达上游，正文与 Key 不进入日志与事件；
// Key 的模型名限制与不存在的模型一样 404；最近使用时间异步更新且节流。
func TestModelKeyEntry(t *testing.T) {
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
	keys := &fakeKeys{touched: make(chan string, 8), caller: ModelCaller{
		Upstream:     Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", TargetScope: "tenant"},
		VirtualKeyID: "mvk_01jbz3k6x8q2w5e7r9t1y3u5i7",
	}}
	entry := &ModelKeyEntry{Proxy: e.proxy, Keys: keys}
	srv := httptest.NewServer(entry)
	t.Cleanup(srv.Close)
	post := func(path string, hdr map[string]string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(mgPrompt))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw), resp.Header
	}
	denied := ""
	for name, hdr := range map[string]map[string]string{
		"missing":      {},
		"wrong":        {"Authorization": "Bearer ogvk.mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.WRONG"},
		"basic":        {"Authorization": "Basic " + testVirtualKey},
		"x-api-key":    {"X-Api-Key": "nope"},
		"forged scope": {"X-OpenGent-Tenant": "tnt_x", "X-OpenGent-Authorization": "Bearer x"},
	} {
		code, body, h := post("/m/anthropic/v1/messages", hdr)
		if code != http.StatusUnauthorized || h.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		if denied == "" {
			denied = body
		} else if body != denied {
			t.Fatalf("%s: denial bodies differ: %q vs %q", name, body, denied)
		}
	}
	if code, _, _ := post("/m/unknown/v1/messages", map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusNotFound {
		t.Fatalf("unknown protocol: %d", code)
	}
	if code, _, _ := post("/api/v1/projects", map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusNotFound {
		t.Fatalf("non-model path: %d", code)
	}
	if len(seen) != 0 {
		t.Fatal("denied requests must not reach the upstream")
	}

	for _, hdr := range []map[string]string{
		{"Authorization": "Bearer " + testVirtualKey, "X-OpenGent-Tenant": "tnt_other"},
		{"X-Api-Key": testVirtualKey},
	} {
		code, body, _ := post("/m/anthropic/v1/messages", hdr)
		if code != http.StatusOK || !strings.Contains(body, "message_stop") {
			t.Fatalf("authenticated call: %d %s", code, body)
		}
		up := <-seen
		if up.key != mgKeyA || up.model != "claude-backend-5" {
			t.Fatalf("upstream saw %+v", up)
		}
		ev := nextEvent(t, sink)
		if ev.CallerKind != domain.LLMCallerVirtualKey || ev.VirtualKeyID != keys.caller.VirtualKeyID || ev.InstanceID != "" ||
			ev.TenantID != "tnt_x" || ev.UserID != "usr_x" || ev.Status != domain.LLMStatusSucceeded {
			t.Fatalf("event %+v", ev)
		}
		assertNoLeak(t, e, ev)
	}
	select {
	case id := <-keys.touched:
		if id != keys.caller.VirtualKeyID {
			t.Fatalf("touched %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("last_used_at not touched")
	}
	select {
	case <-keys.touched:
		t.Fatal("last_used_at must be throttled")
	case <-time.After(200 * time.Millisecond):
	}

	// the key's model patterns restrict the models it can use: anything else is an unknown model
	keys.caller.ModelPatterns = []string{"gpt-*"}
	if code, _, _ := post("/m/anthropic/v1/messages", map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusNotFound {
		t.Fatalf("model outside the key's patterns: %d", code)
	}
	ev := nextEvent(t, sink)
	if ev.Status != domain.LLMStatusDenied || ev.CallerKind != domain.LLMCallerVirtualKey {
		t.Fatalf("denied event %+v", ev)
	}
	keys.caller.ModelPatterns, keys.caller.RouteGroupIDs = nil, []string{"mrg_other"}
	if code, _, _ := post("/m/anthropic/v1/messages", map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusNotFound {
		t.Fatalf("route group outside the key's groups: %d", code)
	}
	_ = nextEvent(t, sink)
	if strings.Contains(e.logs.String(), "SECRET_VK") {
		t.Fatal("the virtual key leaked into the logs")
	}
}

func TestModelKeyHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer a")
	h.Set("X-Api-Key", "b")
	if virtualKeyFrom(h) != "a" {
		t.Fatal("Bearer wins")
	}
	h.Del("Authorization")
	if virtualKeyFrom(h) != "b" {
		t.Fatal("x-api-key is accepted")
	}
	for _, k := range []string{"X-Opengent-Tenant", "X-OpenGent-Authorization", "Cookie", "X-Forwarded-For", "Proxy-Authorization", "Api-Key"} {
		h.Set(k, "v")
	}
	h.Set("Anthropic-Version", "2023-06-01")
	stripModelKeyHeaders(h)
	if len(h) != 1 || h.Get("Anthropic-Version") == "" {
		t.Fatalf("headers left: %v", h)
	}
}

func TestGatewayRoutesModelKeyHost(t *testing.T) {
	cp, _ := url.Parse("http://127.0.0.1:1")
	keys := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h, err := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControlPlane: cp, ModelKeyHost: "models.example.com", ModelKeys: keys})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]int{"models.example.com": http.StatusTeapot, "MODELS.example.com:8443": http.StatusTeapot, "app.example.com": http.StatusOK} {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: %d", host, rec.Code)
		}
	}
}

// TestModelGatewayEndpointAllowlist: both entry points (instance certificate `/m/` and the virtual key entry)
// refuse every method + path but the inference endpoints before authenticating or calling the upstream — the
// tenant's shared upstream account must not expose batches, files, fine-tuning or stored responses.
func TestModelGatewayEndpointAllowlist(t *testing.T) {
	e, routes, seen, _ := newModelGatewayEnv(t, wire.Anthropic, nil)
	keys := &fakeKeys{touched: make(chan string, 64), caller: ModelCaller{
		Upstream:     Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", TargetScope: "tenant"},
		VirtualKeyID: "mvk_01jbz3k6x8q2w5e7r9t1y3u5i7",
	}}
	entry := httptest.NewServer(&ModelKeyEntry{Proxy: e.proxy, Keys: keys})
	t.Cleanup(entry.Close)
	denied := []struct{ method, path string }{
		{http.MethodGet, "/m/anthropic/v1/messages/batches"},
		{http.MethodPost, "/m/anthropic/v1/messages/batches"},
		{http.MethodGet, "/m/anthropic/v1/messages/batches/msgbatch_1/results"},
		{http.MethodGet, "/m/anthropic/v1/messages"},
		{http.MethodPost, "/m/anthropic/v1/files"},
		{http.MethodPost, "/m/anthropic/v1//messages"},
		{http.MethodPost, "/m/anthropic/v1/messages/"},
		{http.MethodPost, "/m/anthropic//v1/messages"},
		{http.MethodGet, "/m/chat/v1/files"},
		{http.MethodDelete, "/m/chat/v1/files/file_1"},
		{http.MethodPost, "/m/chat/v1/fine_tuning/jobs"},
		{http.MethodPost, "/m/chat/v1/batches"},
		{http.MethodGet, "/m/chat/v1/models"},
		{http.MethodGet, "/m/responses/v1/responses/resp_1"},
		{http.MethodDelete, "/m/responses/v1/responses/resp_1"},
		{http.MethodPost, "/m/responses/v1/responses/resp_1/cancel"},
	}
	send := func(c *http.Client, base, method, path string, hdr map[string]string) int {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(mgPrompt))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, d := range denied {
		if code := send(e.client, e.srv.URL, d.method, d.path, map[string]string{"X-Api-Key": "og-ph-placeholder"}); code != http.StatusNotFound {
			t.Errorf("instance %s %s: %d", d.method, d.path, code)
		}
		if code := send(http.DefaultClient, entry.URL, d.method, d.path, map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusNotFound {
			t.Errorf("virtual key %s %s: %d", d.method, d.path, code)
		}
	}
	if len(seen) != 0 || len(routes.calls) != 0 || len(keys.tokens) != 0 {
		t.Fatalf("denied endpoints reached the upstream (%d), routing (%d) or key authentication (%d)", len(seen), len(routes.calls), len(keys.tokens))
	}
	// the inference endpoint itself still works on both
	if code := send(e.client, e.srv.URL, http.MethodPost, "/m/anthropic/v1/messages", map[string]string{"X-Api-Key": "og-ph-placeholder"}); code != http.StatusOK {
		t.Fatalf("instance inference: %d", code)
	}
	if code := send(http.DefaultClient, entry.URL, http.MethodPost, "/m/anthropic/v1/messages", map[string]string{"Authorization": "Bearer " + testVirtualKey}); code != http.StatusOK {
		t.Fatalf("virtual key inference: %d", code)
	}
}

// TestModelKeyEntryLimitsUnauthenticatedLoad: before any key lookup the entry limits requests per client IP and,
// after too many failed authentications from an IP, answers 429 without touching the database until the window
// ends. Both apply to any key alike (nothing about a key's existence leaks); other IPs are unaffected.
func TestModelKeyEntryLimitsUnauthenticatedLoad(t *testing.T) {
	e, _, _, _ := newModelGatewayEnv(t, wire.Anthropic, nil)
	keys := &fakeKeys{touched: make(chan string, 64), caller: ModelCaller{
		Upstream:     Upstream{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", TargetScope: "tenant"},
		VirtualKeyID: "mvk_01jbz3k6x8q2w5e7r9t1y3u5i7",
	}}
	clk := clocktest.New(time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	_, proxies, _ := net.ParseCIDR("10.0.0.0/8")
	entry := &ModelKeyEntry{
		Proxy: e.proxy, Keys: keys, TrustedProxies: []*net.IPNet{proxies},
		Failures: ratelimit.NewMemory(3, time.Minute, clk), IPLimiter: ratelimit.NewMemory(10, time.Minute, clk),
	}
	call := func(remote, xff, token string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/m/anthropic/v1/messages", strings.NewReader(mgPrompt))
		req.RemoteAddr = remote + ":5000"
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		entry.ServeHTTP(rec, req)
		return rec.Code
	}
	wrong := "ogvk.mvk_01jbz3k6x8q2w5e7r9t1y3u5i7.WRONG"
	for i := range 3 {
		if code := call("203.0.113.7", "", wrong); code != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, code)
		}
	}
	tried := len(keys.tokens)
	// the IP used up its failure budget: even a valid key gets 429 without a lookup
	if code := call("203.0.113.7", "", testVirtualKey); code != http.StatusTooManyRequests {
		t.Fatalf("blocked IP: %d", code)
	}
	if len(keys.tokens) != tried {
		t.Fatal("a blocked IP must not reach key authentication")
	}
	// another client behind the trusted proxy is its own IP; a spoofed left-most hop is ignored
	if code := call("10.1.2.3", "203.0.113.7, 198.51.100.9", testVirtualKey); code != http.StatusOK {
		t.Fatalf("other client behind the proxy: %d", code)
	}
	if code := call("10.1.2.3", "198.51.100.9, 203.0.113.7", testVirtualKey); code != http.StatusTooManyRequests {
		t.Fatalf("the blocked client behind the proxy: %d", code)
	}
	// an untrusted peer's X-Forwarded-For is ignored
	if code := call("198.51.100.20", "203.0.113.7", testVirtualKey); code != http.StatusOK {
		t.Fatalf("untrusted forwarded-for: %d", code)
	}
	clk.Advance(time.Minute)
	if code := call("203.0.113.7", "", testVirtualKey); code != http.StatusOK {
		t.Fatalf("after the window: %d", code)
	}
	// the per-IP request limit applies before authentication too (failures not counted here)
	entry.Failures = nil
	for range 10 {
		call("192.0.2.1", "", wrong)
	}
	before := len(keys.tokens)
	if code := call("192.0.2.1", "", testVirtualKey); code != http.StatusTooManyRequests {
		t.Fatalf("per-IP request limit: %d", code)
	}
	if len(keys.tokens) != before {
		t.Fatal("a rate-limited request must not reach key authentication")
	}
}
