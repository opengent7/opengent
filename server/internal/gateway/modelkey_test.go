package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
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
