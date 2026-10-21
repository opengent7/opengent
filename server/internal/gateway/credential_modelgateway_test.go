package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// TestCredentialProxyModelGatewayPath 覆盖代换监听上的 `/m/{protocol}/…`（M6 L 阶段 1 骨架，D-077）：开关关闭时与
// 未知路径一样 404，不鉴权、不记账；开启时以实例证书鉴权，通过后按协议格式返回 501，拒绝时 403，都写一条路径类别为
// model_gateway 的账本事件；请求正文不被读取，也不进入事件、日志与响应；`/p/` 不受影响。
func TestCredentialProxyModelGatewayPath(t *testing.T) {
	const prompt = `{"model":"claude-x","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/m/") {
			t.Errorf("model gateway path reached the upstream: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	type body struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	cases := []struct {
		name      string
		enabled   bool
		deny      bool
		path      string
		status    int
		anthropic bool   // Anthropic 错误格式（顶层 type=error）
		code      string // 错误码；为空表示纯文本 404
		event     string // 账本事件的 status；为空表示不记
	}{
		{name: "disabled", path: "/m/anthropic/v1/messages", status: http.StatusNotFound},
		{name: "disabled unknown protocol", path: "/m/gemini/v1/x", status: http.StatusNotFound},
		{name: "enabled anthropic", enabled: true, path: "/m/anthropic/v1/messages", status: http.StatusNotImplemented, anthropic: true, code: "UNAVAILABLE", event: "failed"},
		{name: "enabled chat", enabled: true, path: "/m/chat/chat/completions", status: http.StatusNotImplemented, code: "UNAVAILABLE", event: "failed"},
		{name: "enabled responses", enabled: true, path: "/m/responses/responses", status: http.StatusNotImplemented, code: "UNAVAILABLE", event: "failed"},
		{name: "enabled unknown protocol", enabled: true, path: "/m/gemini/v1/x", status: http.StatusNotFound},
		{name: "enabled denied", enabled: true, deny: true, path: "/m/anthropic/v1/messages", status: http.StatusForbidden, anthropic: true, code: "PERMISSION_DENIED", event: "denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newCredEnv(t, upstream, false)
			if tc.enabled {
				e.proxy.ModelGateway = &ModelGateway{}
			}
			e.resolver.deny = tc.deny
			sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 1)}
			e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+tc.path, strings.NewReader(prompt))
			req.Header.Set("X-Api-Key", "og-ph-placeholder")
			resp, err := e.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.status, raw)
			}
			if strings.Contains(string(raw), "SECRET_") || strings.Contains(e.logs.String(), "SECRET_") {
				t.Fatalf("content leaks: response %s logs %s", raw, e.logs.String())
			}
			if tc.code == "" {
				if string(raw) != "404 page not found\n" {
					t.Fatalf("404 body %q differs from an unknown path", raw)
				}
			} else {
				var b body
				if err := json.Unmarshal(raw, &b); err != nil || b.Error.Code != tc.code || b.Error.Message == "" ||
					(b.Type == "error") != tc.anthropic || resp.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("error body %s (%v)", raw, err)
				}
			}
			e.resolver.mu.Lock()
			calls := fmt.Sprint(e.resolver.calls)
			e.resolver.mu.Unlock()
			if tc.event == "" {
				if calls != "[]" {
					t.Fatalf("resolver called for a 404: %s", calls)
				}
				select {
				case ev := <-sink.events:
					t.Fatalf("unexpected event %+v", ev)
				case <-time.After(50 * time.Millisecond):
				}
				return
			}
			if !strings.HasSuffix(calls, "|]") || strings.Contains(calls, "mdp_") {
				t.Fatalf("model gateway must use ResolveCaller only: %s", calls)
			}
			var ev ModelRequestEvent
			select {
			case ev = <-sink.events:
			case <-time.After(5 * time.Second):
				t.Fatal("no model request event")
			}
			if ev.ProtocolPath != "model_gateway" || ev.Status != tc.event || int(ev.StatusCode) != tc.status || ev.ProviderID != "" ||
				ev.BytesIn != 0 || ev.TenantID != "tnt_x" || ev.InstanceID != e.instance || ev.Method != http.MethodPost {
				t.Fatalf("event %+v", ev)
			}
			if dump := fmt.Sprintf("%#v", ev); strings.Contains(dump, "SECRET_") || strings.Contains(dump, tc.path) || strings.Contains(dump, "og-ph-") {
				t.Fatalf("event leaks: %s", dump)
			}
		})
	}
}

// TestCredentialProxyModelGatewayKeepsSubstitution：开启模型网关后 `/p/` 代换照旧，`/m/` 与 `/p/` 共用按实例限流。
func TestCredentialProxyModelGatewayKeepsSubstitution(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != testKey {
			t.Errorf("upstream credential %q", r.Header.Get("X-Api-Key"))
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()
	e := newCredEnv(t, upstream, false)
	e.proxy.ModelGateway = &ModelGateway{}
	e.proxy.Limiter = &limitAfter{max: 2}
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/p/mdp_1/v1/messages", http.StatusTeapot},
		{"/m/anthropic/v1/messages", http.StatusNotImplemented},
		{"/m/anthropic/v1/messages", http.StatusTooManyRequests},
	} {
		resp, err := e.client.Post(e.srv.URL+tc.path, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: status %d, want %d", tc.path, resp.StatusCode, tc.status)
		}
		if tc.status == http.StatusTooManyRequests && (resp.Header.Get("Retry-After") == "" || resp.Header.Get("Content-Type") != "application/json") {
			t.Fatalf("429 headers %v", resp.Header)
		}
	}
}
