package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	mgKeyA = "sk-ant-FAKE-ACCOUNT-A-0001"
	mgKeyB = "sk-ant-FAKE-ACCOUNT-B-0002"
	// mgPrompt carries SECRET_ markers in every part that is content, never metadata.
	mgPrompt = `{"model":"claude-slug","stream":true,"max_tokens":64,"system":"SECRET_SYSTEM",` +
		`"messages":[{"role":"user","content":"SECRET_PROMPT"}],"metadata":{"user_id":"SECRET_META"}}`
)

// fakeRoutes is a ModelRouteResolver over one published group of one connection with two accounts.
type fakeRoutes struct {
	mu       sync.Mutex
	base     *url.URL
	protocol wire.Protocol
	tenant   string
	project  string
	keys     map[string]string // account → key
	calls    []string
	// price is the member's catalog price (nil: unpriced).
	price *ModelPriceSnapshot
}

func (f *fakeRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, caller.TenantID+"|"+model)
	if caller.TenantID != f.tenant || caller.ProjectID != f.project || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	return ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: f.protocol, BackendModel: "claude-backend-5",
			Weight: 1, Accounts: []string{"mga_a", "mga_b"},
		}},
		BaseURLs: map[string]*url.URL{"mgw_1": f.base},
		Prices:   []*ModelPriceSnapshot{f.price},
	}, nil
}

func (f *fakeRoutes) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	k, ok := f.keys[accountID]
	if !ok || tenantID != f.tenant || providerID != "mgw_1" {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: k}, nil
}

type upstreamSeen struct {
	key, path, model string
}

// mgUpstream is a fake Anthropic upstream: the account whose key is in fail answers 429 with an error body
// carrying a SECRET_ marker; the others stream the fixture.
func mgUpstream(t *testing.T, fail map[string]bool) (*httptest.Server, chan upstreamSeen) {
	t.Helper()
	fixture, err := os.ReadFile("../modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan upstreamSeen, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		key := r.Header.Get("X-Api-Key")
		seen <- upstreamSeen{key: key, path: r.URL.Path, model: body.Model}
		if r.Header.Get("Authorization") != "" || strings.Contains(r.Header.Get("X-Api-Key"), "og-ph-") {
			t.Errorf("caller credential reached the upstream: %v", r.Header)
		}
		if fail[key] {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func newModelGatewayEnv(t *testing.T, proto wire.Protocol, fail map[string]bool) (*credEnv, *fakeRoutes, chan upstreamSeen, *fakeUsageSink) {
	t.Helper()
	up, seen := mgUpstream(t, fail)
	e := newCredEnv(t, up, false)
	base, _ := url.Parse(up.URL)
	routes := &fakeRoutes{base: base, protocol: proto, tenant: "tnt_x", project: "prj_x", keys: map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyB}}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   routes,
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
	}
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 8)}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}
	return e, routes, seen, sink
}

func mgPost(t *testing.T, e *credEnv, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("X-Api-Key", "og-ph-placeholder")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(raw)
}

func nextEvent(t *testing.T, sink *fakeUsageSink) ModelRequestEvent {
	t.Helper()
	select {
	case ev := <-sink.events:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no model request event")
	}
	return ModelRequestEvent{}
}

// assertNoLeak checks that no content marker and no upstream key reached the response, logs or events.
func assertNoLeak(t *testing.T, e *credEnv, values ...any) {
	t.Helper()
	all := e.logs.String()
	for _, v := range values {
		all += fmt.Sprintf("%#v %+v", v, v)
	}
	for _, s := range []string{"SECRET_", mgKeyA, mgKeyB, "og-ph-"} {
		if strings.Contains(all, s) {
			t.Fatalf("%q leaked into the response, logs or events:\n%s", s, all)
		}
	}
}

// TestCredentialProxyModelGatewayPath 覆盖 `/m/{protocol}/…` 的开关、鉴权与路由解析：开关关闭时与未知路径一样 404，不鉴权、
// 不记账；开启时以实例证书鉴权（拒绝 403），按请求的 model 解析路由组（不存在或不允许该项目 404），都写一条路径类别为
// model_gateway 的账本事件；正文与 Key 不进入事件、日志与响应。
func TestCredentialProxyModelGatewayPath(t *testing.T) {
	cases := []struct {
		name    string
		enabled bool
		deny    bool
		project string
		path    string
		body    string
		status  int
		code    string // 错误码；为空表示纯文本 404
		event   string // 账本事件的 status；为空表示不记
	}{
		{name: "disabled", path: "/m/anthropic/v1/messages", status: http.StatusNotFound},
		{name: "disabled unknown protocol", path: "/m/gemini/v1/x", status: http.StatusNotFound},
		{name: "enabled unknown protocol", enabled: true, path: "/m/gemini/v1/x", status: http.StatusNotFound},
		{name: "denied", enabled: true, deny: true, path: "/m/anthropic/v1/messages", status: http.StatusForbidden, code: "PERMISSION_DENIED", event: "denied"},
		{
			name: "unknown model", enabled: true, path: "/m/anthropic/v1/messages", body: strings.Replace(mgPrompt, "claude-slug", "other", 1),
			status: http.StatusNotFound, code: "NOT_FOUND", event: "denied",
		},
		{name: "project not allowed", enabled: true, project: "prj_other", path: "/m/anthropic/v1/messages", status: http.StatusNotFound, code: "NOT_FOUND", event: "denied"},
		{name: "no model", enabled: true, path: "/m/chat/v1/chat/completions", body: `{"messages":"SECRET_PROMPT"}`, status: http.StatusBadRequest, code: "INVALID_ARGUMENT", event: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, routes, seen, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
			if !tc.enabled {
				e.proxy.ModelGateway = nil
			}
			if tc.project != "" {
				routes.project = tc.project
			}
			e.resolver.deny = tc.deny
			body := tc.body
			if body == "" {
				body = mgPrompt
			}
			status, raw := mgPost(t, e, tc.path, body)
			if status != tc.status {
				t.Fatalf("status %d, want %d: %s", status, tc.status, raw)
			}
			if tc.code == "" {
				if raw != "404 page not found\n" {
					t.Fatalf("404 body %q differs from an unknown path", raw)
				}
				select {
				case ev := <-sink.events:
					t.Fatalf("unexpected event %+v", ev)
				case <-time.After(50 * time.Millisecond):
				}
				return
			}
			var b struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(raw), &b); err != nil || b.Error.Code != tc.code || b.Error.Message == "" {
				t.Fatalf("error body %s (%v)", raw, err)
			}
			ev := nextEvent(t, sink)
			if ev.ProtocolPath != "model_gateway" || ev.Status != tc.event || int(ev.StatusCode) != tc.status || ev.ProviderID != "" ||
				ev.TenantID != "tnt_x" || ev.InstanceID != e.instance || ev.AccountID != "" ||
				// OpenGent's own error is not an upstream first byte; the protocol comes from /m/{protocol}
				ev.HasFirstByte || ev.FirstByteMS != 0 || !strings.HasPrefix(tc.path, "/m/"+ev.ClientProtocol+"/") {
				t.Fatalf("event %+v", ev)
			}
			select {
			case s := <-seen:
				t.Fatalf("the upstream was called: %+v", s)
			default:
			}
			assertNoLeak(t, e, raw, ev)
		})
	}
}

// TestModelGatewayRoutesAndMeters 覆盖同协议与跨协议调用：路由选择第一个账户，上游收到该账户的 Key 与后端模型名（不收到占位
// 凭据），账本事件带路由组、版本、连接、账户、请求与回答的模型、响应 ID 与 Token。
func TestModelGatewayRoutesAndMeters(t *testing.T) {
	cases := []struct {
		name, path string
		body       string
		wantInBody string
	}{
		{name: "same protocol", path: "/m/anthropic/v1/messages", body: mgPrompt, wantInBody: "message_stop"},
		{
			name: "chat client, anthropic upstream", path: "/m/chat/v1/chat/completions",
			body:       `{"model":"claude-slug","stream":true,"messages":[{"role":"system","content":"SECRET_SYSTEM"},{"role":"user","content":"SECRET_PROMPT"}]}`,
			wantInBody: "[DONE]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, nil)
			status, raw := mgPost(t, e, tc.path, tc.body)
			if status != http.StatusOK || !strings.Contains(raw, tc.wantInBody) {
				t.Fatalf("status %d: %s", status, raw)
			}
			s := <-seen
			if s.key != mgKeyA || s.path != "/v1/messages" || s.model != "claude-backend-5" {
				t.Fatalf("upstream saw %+v", s)
			}
			ev := nextEvent(t, sink)
			want := ModelRequestEvent{
				ProviderID: "mgw_1", AccountID: "mga_a", RouteGroupID: "mrg_1", RevisionID: "mrr_1", RequestedModel: "claude-slug",
				ServedModel: "claude-sonnet-4-5-20250929", BackendRequestID: "msg_01FAKEFIXTURE", UsageStatus: "complete",
				InputTokens: 1203, OutputTokens: 87, CacheReadTokens: 4096, CacheWriteTokens: 512, Status: "succeeded",
			}
			got := ModelRequestEvent{
				ProviderID: ev.ProviderID, AccountID: ev.AccountID, RouteGroupID: ev.RouteGroupID, RevisionID: ev.RevisionID,
				RequestedModel: ev.RequestedModel, ServedModel: ev.ServedModel, BackendRequestID: ev.BackendRequestID,
				UsageStatus: ev.UsageStatus, InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
				CacheReadTokens: ev.CacheReadTokens, CacheWriteTokens: ev.CacheWriteTokens, Status: ev.Status,
			}
			if got != want || ev.ProtocolPath != "model_gateway" || ev.BytesIn != int64(len(tc.body)) || ev.BytesOut == 0 ||
				!strings.HasPrefix(tc.path, "/m/"+ev.ClientProtocol+"/") || ev.ClientProtocol == "" || !ev.HasFirstByte ||
				ev.FirstByteMS > ev.LatencyMS {
				t.Fatalf("event %+v\nwant %+v", ev, want)
			}
			// the answer's own content reaches the client, but never the logs or the event
			if !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
				t.Fatalf("the reply must reach the client: %s", raw)
			}
			assertNoLeak(t, e, ev)
		})
	}
}

// TestModelGatewayFailsOverBeforeTheFirstByte：第一个账户 429 时在首字节之前换到第二个账户；第一个账户冷却，下一个请求直接用
// 第二个；全部账户失败时按协议写固定错误（429 + Retry-After），不回显上游错误正文。
func TestModelGatewayFailsOverBeforeTheFirstByte(t *testing.T) {
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: true})
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || strings.Contains(raw, "SECRET_UPSTREAM_ERROR") {
		t.Fatalf("failover: %d %s", status, raw)
	}
	if a, b := <-seen, <-seen; a.key != mgKeyA || b.key != mgKeyB {
		t.Fatalf("tried %s then %s", a.key, b.key)
	}
	if ev := nextEvent(t, sink); ev.AccountID != "mga_b" || ev.Status != "succeeded" || ev.UsageStatus != "complete" {
		t.Fatalf("event %+v", ev)
	}
	// a rests after its 429 (Retry-After 120s): b goes first
	if status, _ := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt); status != http.StatusOK {
		t.Fatalf("second request: %d", status)
	}
	if s := <-seen; s.key != mgKeyB {
		t.Fatalf("resting account tried first: %+v", s)
	}
	nextEvent(t, sink)

	// every account rate limited
	e2, _, seen2, sink2 := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: true, mgKeyB: true})
	req, _ := http.NewRequest(http.MethodPost, e2.srv.URL+"/m/anthropic/v1/messages", strings.NewReader(mgPrompt))
	resp, err := e2.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" || strings.Contains(string(b), "SECRET_") ||
		!strings.Contains(string(b), `"type":"error"`) {
		t.Fatalf("all failed: %d %v %s", resp.StatusCode, resp.Header, b)
	}
	<-seen2
	<-seen2
	ev := nextEvent(t, sink2)
	if ev.Status != "failed" || ev.ErrorClass != "upstream_http" || ev.AccountID != "mga_b" || ev.UsageStatus != "unknown" || ev.InputTokens != 0 ||
		ev.HasFirstByte || ev.ClientProtocol != "anthropic" {
		t.Fatalf("failed event %+v", ev)
	}
	assertNoLeak(t, e2, string(b), ev)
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
		{"/m/anthropic/v1/messages", http.StatusBadRequest}, // no model in the body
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
