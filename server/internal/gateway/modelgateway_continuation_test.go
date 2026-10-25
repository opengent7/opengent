package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// fakeContinuations keeps bindings in memory, keyed by the caller's identity and the response hash (the
// service does the same in SQL); revoked makes every bound route unavailable.
type fakeContinuations struct {
	mu       sync.Mutex
	bindings map[string]ContinuationBinding
	lookups  []string
	revoked  bool
	// protocol is the bound member's protocol (Responses unless a test binds a translated member)
	protocol wire.Protocol
	base     *url.URL
	// external binds to an external connection (Sub2API, credential on the connection) instead of a native one
	external bool
	// single is the external connection's single_upstream_account attestation (item 195); plugin overrides Sub2API
	single bool
	plugin string
}

func contKey(c ContinuationCaller, hash string) string {
	return strings.Join([]string{c.TenantID, c.ProjectID, c.UserID, c.CallerKind, c.InstanceID, c.VirtualKeyID, hash}, "|")
}

func (f *fakeContinuations) RecordContinuation(_ context.Context, c ContinuationCaller, b ContinuationBinding) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.bindings[contKey(c, b.ResponseHash)]; !ok {
		f.bindings[contKey(c, b.ResponseHash)] = b
	}
	return nil
}

func (f *fakeContinuations) LookupContinuation(_ context.Context, c ContinuationCaller, hash string, now time.Time) (ContinuationBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, hash)
	b, ok := f.bindings[contKey(c, hash)]
	if !ok || !domain.ContinuationLive(b.ExpiresAt, now) {
		return ContinuationBinding{}, ErrContinuationNotFound
	}
	return b, nil
}

func (f *fakeContinuations) ResolveContinuationRoute(_ context.Context, _ Upstream, model string, b ContinuationBinding) (ModelRoute, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.revoked:
		return ModelRoute{}, ErrContinuationRevoked
	case model != "gpt-slug":
		return ModelRoute{}, ErrContinuationModelMismatch
	}
	m := route.Member{
		ProviderID: b.ProviderID, PluginKey: native.PluginKey, Protocol: f.protocol, BackendModel: "gpt-backend", Weight: 1,
		Accounts: []string{b.AccountID},
	}
	if f.external {
		m.PluginKey, m.Accounts, m.ConnectionCredential, m.SingleUpstreamAccount = sub2api.PluginKey, nil, true, f.single
		if f.plugin != "" {
			m.PluginKey = f.plugin
		}
	}
	return ModelRoute{
		RouteGroupID: b.RouteGroupID, RevisionID: b.RevisionID, Strategy: route.StrategyOrder,
		Members:       []route.Member{m},
		MemberIndexes: []int{b.MemberIndex},
		BaseURLs:      map[string]*url.URL{b.ProviderID: f.base},
	}, nil
}

func (f *fakeContinuations) all() []ContinuationBinding {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ContinuationBinding
	for _, b := range f.bindings {
		out = append(out, b)
	}
	return out
}

// respSeen is what the fake Responses upstream saw: the account key and the continuation it was asked for.
type respSeen struct{ key, previous string }

// respOptions shape the fake Responses upstream.
type respOptions struct {
	// fail: the accounts (by key) that answer 429
	fail map[string]bool
	// id is the nth reply's response ID; resp_FAKE%04d when nil
	id func(n int64) string
	// hold keeps a stream open after response.completed until the Gateway's request to it ends: the relay's
	// [DONE] and EOF are never read before the client goes
	hold bool
}

// respUpstream is a fake OpenAI Responses upstream: every reply has a new response ID (resp_N, or opt.id); the
// account whose key is in opt.fail answers 429. Streams end with response.completed, JSON bodies are whole responses.
func respUpstream(t *testing.T, opt respOptions) (*httptest.Server, chan respSeen) {
	t.Helper()
	fail := opt.fail
	var n atomic.Int64
	seen := make(chan respSeen, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Stream   bool   `json:"stream"`
			Previous string `json:"previous_response_id"`
		}
		_ = json.Unmarshal(raw, &b)
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seen <- respSeen{key: key, previous: b.Previous}
		if fail[key] {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR"}}`)
			return
		}
		id := fmt.Sprintf("resp_FAKE%04d", n.Add(1))
		if opt.id != nil {
			id = opt.id(n.Load())
		}
		usage := `{"input_tokens":5,"output_tokens":2,"total_tokens":7}`
		if !b.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q,"object":"response","model":"gpt-x","status":"completed",`+
				`"output":[{"type":"message","content":[{"type":"output_text","text":"SECRET_ANSWER"}]}],"usage":%s}`, id, usage)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"model\":\"gpt-x\"}}\n\n", id)
		_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_ANSWER\"}\n\n")
		_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"model\":\"gpt-x\",\"usage\":%s}}\n\n", id, usage)
		if opt.hold {
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// respRoutes publishes gpt-slug: one Responses connection with two accounts (revision mrr_new).
type respRoutes struct {
	base     *url.URL
	protocol wire.Protocol
}

func (f *respRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || model != "gpt-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	return ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_new", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: f.protocol, BackendModel: "gpt-backend", Weight: 1,
			Accounts: []string{"mga_a", "mga_b"},
		}},
		MemberIndexes: []int{0},
		BaseURLs:      map[string]*url.URL{"mgw_1": f.base},
	}, nil
}

func (f *respRoutes) ModelCredential(_ context.Context, tenantID, _, accountID string) (modelgateway.Credential, error) {
	k, ok := map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyB}[accountID]
	if !ok || tenantID != "tnt_x" {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: k}, nil
}

type contEnv struct {
	*credEnv
	conts    *fakeContinuations
	seen     chan respSeen
	sink     *fakeUsageSink
	attempts *fakeAttempts
}

func newContinuationEnv(t *testing.T, upstreamProtocol wire.Protocol, fail map[string]bool) contEnv {
	t.Helper()
	return newContinuationEnvWith(t, upstreamProtocol, respOptions{fail: fail})
}

func newContinuationEnvWith(t *testing.T, upstreamProtocol wire.Protocol, opt respOptions) contEnv {
	t.Helper()
	up, seen := respUpstream(t, opt)
	e := newCredEnv(t, up, false)
	base, _ := url.Parse(up.URL)
	conts := &fakeContinuations{bindings: map[string]ContinuationBinding{}, protocol: wire.Responses, base: base}
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:        &respRoutes{base: base, protocol: upstreamProtocol},
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:      route.NewRegistry(route.Options{}),
		Continuations: conts, ContinuationTTL: time.Hour, Attempts: attempts,
	}
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 16)}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}
	return contEnv{credEnv: e, conts: conts, seen: seen, sink: sink, attempts: attempts}
}

func (e contEnv) caller() ContinuationCaller {
	return ContinuationCaller{TenantID: "tnt_x", ProjectID: "prj_x", UserID: "usr_x", CallerKind: domain.LLMCallerInstance, InstanceID: e.instance}
}

// bind seeds a binding of responseID to account acct of mgw_1 under revision mrr_old.
func (e contEnv) bind(responseID, acct string) {
	now := time.Now().UTC()
	_ = e.conts.RecordContinuation(context.Background(), e.caller(), ContinuationBinding{
		ResponseHash: domain.ContinuationHash(responseID), RouteGroupID: "mrg_1", RevisionID: "mrr_old", ProviderID: "mgw_1",
		AccountID: acct, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	})
}

func respBody(extra string) string {
	return `{"model":"gpt-slug","stream":true,"input":"SECRET_PROMPT"` + extra + `}`
}

func errorCode(t *testing.T, raw string) string {
	t.Helper()
	var b struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatalf("error body %q: %v", raw, err)
	}
	return b.Error.Code
}

// TestModelGatewayRecordsContinuationBindings：被上游保存的 Responses 回复（store 缺省）登记绑定——只有响应 ID 的哈希，连接、账户与
// 当前发布版本、成员序号与有效期；流式与非流式都登记。store=false 的回复不登记；账本的 backend_request_id 对 Responses 回复只保留哈希。
func TestModelGatewayRecordsContinuationBindings(t *testing.T) {
	e := newContinuationEnv(t, wire.Responses, nil)
	if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody("")); s != http.StatusOK || !strings.Contains(raw, "response.completed") {
		t.Fatalf("stream: %d %s", s, raw)
	}
	ev := nextEvent(t, e.sink)
	if ev.BackendRequestID != domain.ContinuationRef("resp_FAKE0001") {
		t.Fatalf("ledger response id %q, want its hash", ev.BackendRequestID)
	}
	if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", `{"model":"gpt-slug","input":"SECRET_PROMPT"}`); s != http.StatusOK ||
		!strings.Contains(raw, "resp_FAKE0002") {
		t.Fatalf("json: %d %s", s, raw)
	}
	_ = nextEvent(t, e.sink)
	if s, _ := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"store":false`)); s != http.StatusOK {
		t.Fatalf("store=false: %d", s)
	}
	if ev := nextEvent(t, e.sink); ev.BackendRequestID != domain.ContinuationRef("resp_FAKE0003") {
		t.Fatalf("ledger response id %q, want its hash", ev.BackendRequestID)
	}
	got := e.conts.all()
	if len(got) != 2 {
		t.Fatalf("bindings %+v, want the two stored replies", got)
	}
	for _, b := range got {
		if b.ResponseHash != domain.ContinuationHash("resp_FAKE0001") && b.ResponseHash != domain.ContinuationHash("resp_FAKE0002") {
			t.Fatalf("binding hash %q", b.ResponseHash)
		}
		if b.RouteGroupID != "mrg_1" || b.RevisionID != "mrr_new" || b.ProviderID != "mgw_1" || b.AccountID != "mga_a" || b.MemberIndex != 0 ||
			!b.ExpiresAt.Equal(b.CreatedAt.Add(time.Hour)) {
			t.Fatalf("binding %+v", b)
		}
	}
	if strings.Contains(e.logs.String(), "resp_FAKE") || strings.Contains(e.logs.String(), domain.ContinuationHash("resp_FAKE0001")) {
		t.Fatalf("a response id or its hash reached the logs: %s", e.logs.String())
	}
	assertNoLeak(t, e.credEnv, got)
}

// TestModelGatewayContinuationRoutesToTheBinding：带 previous_response_id 的请求按调用方的绑定只发往绑定的账户与发布版本（当前发布版本
// 是 mrr_new，绑定是 mrr_old）；绑定的账户 429 时不切换到另一个账户（只尝试一次），尝试记录 continuation 与绑定的版本；继续得到的回复
// 再登记到同一版本。
func TestModelGatewayContinuationRoutesToTheBinding(t *testing.T) {
	e := newContinuationEnv(t, wire.Responses, map[string]bool{mgKeyA: true})
	e.bind("resp_OLD", "mga_b")
	if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_OLD"`)); s != http.StatusOK {
		t.Fatalf("continuation: %d %s", s, raw)
	}
	if got := <-e.seen; got.key != mgKeyB || got.previous != "resp_OLD" {
		t.Fatalf("upstream saw %+v", got)
	}
	ev := nextEvent(t, e.sink)
	if ev.RevisionID != "mrr_old" || ev.AccountID != "mga_b" || ev.Status != domain.LLMStatusSucceeded {
		t.Fatalf("event %+v", ev)
	}
	starts, _ := e.attempts.snapshot()
	if len(starts) != 1 || !starts[0].Continuation || starts[0].RevisionID != "mrr_old" || starts[0].AccountID != "mga_b" {
		t.Fatalf("attempts %+v", starts)
	}
	// the continuation's own reply is bound to the old revision as well
	var chained bool
	for _, b := range e.conts.all() {
		if b.ResponseHash == domain.ContinuationHash("resp_FAKE0001") {
			chained = b.RevisionID == "mrr_old" && b.AccountID == "mga_b"
		}
	}
	if !chained {
		t.Fatalf("the continued reply is not bound to the old revision: %+v", e.conts.all())
	}

	// bound to the failing account: one attempt, no failover to mga_b
	e.bind("resp_ON_A", "mga_a")
	if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_ON_A"`)); s != http.StatusTooManyRequests {
		t.Fatalf("bound account rate limited: %d %s", s, raw)
	}
	if got := <-e.seen; got.key != mgKeyA {
		t.Fatalf("upstream saw %+v", got)
	}
	select {
	case got := <-e.seen:
		t.Fatalf("a continuation failed over to %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
	_ = nextEvent(t, e.sink)
	if starts, _ := e.attempts.snapshot(); len(starts) != 2 {
		t.Fatalf("attempts %d, want one per continuation", len(starts))
	}
	assertNoLeak(t, e.credEnv)
}

// TestModelGatewayContinuationRefusals：查不到绑定（未知、过期、其他实例的）一律 400 CONTINUATION_EXPIRED，绑定不可用 403
// CONTINUATION_REVOKED，模型不同 400 INVALID_ARGUMENT，conversation 400 CONTINUATION_UNSUPPORTED，绑定的成员需要协议转换 403；都不调用
// 上游、不回退到当前发布版本。查找只用响应 ID 的哈希。
func TestModelGatewayContinuationRefusals(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(e contEnv)
		body   string
		status int
		code   string
		event  string
	}{
		{name: "unknown", body: respBody(`,"previous_response_id":"resp_UNKNOWN"`), status: 400, code: "CONTINUATION_EXPIRED", event: "failed"},
		{
			name: "expired", body: respBody(`,"previous_response_id":"resp_OLD"`), status: 400, code: "CONTINUATION_EXPIRED", event: "failed",
			setup: func(e contEnv) {
				now := time.Now().UTC().Add(-2 * time.Hour)
				_ = e.conts.RecordContinuation(context.Background(), e.caller(), ContinuationBinding{
					ResponseHash: domain.ContinuationHash("resp_OLD"), RouteGroupID: "mrg_1", RevisionID: "mrr_old", ProviderID: "mgw_1",
					AccountID: "mga_a", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
				})
			},
		},
		{
			name: "another instance", body: respBody(`,"previous_response_id":"resp_OLD"`), status: 400, code: "CONTINUATION_EXPIRED", event: "failed",
			setup: func(e contEnv) {
				c := e.caller()
				c.InstanceID = "ins_other"
				now := time.Now().UTC()
				_ = e.conts.RecordContinuation(context.Background(), c, ContinuationBinding{
					ResponseHash: domain.ContinuationHash("resp_OLD"), RouteGroupID: "mrg_1", RevisionID: "mrr_old", ProviderID: "mgw_1",
					AccountID: "mga_a", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
				})
			},
		},
		{name: "malformed id", body: respBody(`,"previous_response_id":"resp 1"`), status: 400, code: "CONTINUATION_EXPIRED", event: "failed"},
		{
			name: "revoked", body: respBody(`,"previous_response_id":"resp_OLD"`), status: 403, code: "CONTINUATION_REVOKED", event: "denied",
			setup: func(e contEnv) { e.bind("resp_OLD", "mga_a"); e.conts.revoked = true },
		},
		{
			name: "translated member", body: respBody(`,"previous_response_id":"resp_OLD"`), status: 403, code: "CONTINUATION_REVOKED", event: "denied",
			setup: func(e contEnv) { e.bind("resp_OLD", "mga_a"); e.conts.protocol = wire.Anthropic },
		},
		{
			name: "another model", body: strings.Replace(respBody(`,"previous_response_id":"resp_OLD"`), "gpt-slug", "gpt-other", 1),
			status: 400, code: "INVALID_ARGUMENT", event: "failed",
			setup: func(e contEnv) { e.bind("resp_OLD", "mga_a") },
		},
		{name: "conversation", body: respBody(`,"conversation":{"id":"SECRET_CONV"}`), status: 400, code: "CONTINUATION_UNSUPPORTED", event: "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newContinuationEnv(t, wire.Responses, nil)
			if tc.setup != nil {
				tc.setup(e)
			}
			s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", tc.body)
			if s != tc.status || errorCode(t, raw) != tc.code {
				t.Fatalf("status %d %s, want %d %s", s, raw, tc.status, tc.code)
			}
			ev := nextEvent(t, e.sink)
			if ev.Status != tc.event || int(ev.StatusCode) != tc.status || ev.ProviderID != "" {
				t.Fatalf("event %+v", ev)
			}
			select {
			case got := <-e.seen:
				t.Fatalf("a refused continuation reached the upstream: %+v", got)
			default:
			}
			for _, h := range e.conts.lookups {
				if strings.Contains(h, "resp_") || len(h) != 64 {
					t.Fatalf("lookup by %q, want the hash", h)
				}
			}
			if strings.Contains(raw, "resp_") || strings.Contains(e.logs.String(), "resp_") {
				t.Fatalf("the response id leaked: %s / %s", raw, e.logs.String())
			}
			assertNoLeak(t, e.credEnv, raw, ev)
		})
	}
}

// TestModelGatewayContinuationStatelessProtocols：Anthropic / Chat 没有服务端状态——请求体里同名的字段不触发绑定查找，照常路由；协议转换得到的
// Responses 回复不登记绑定（上游没有以 Responses 保存它）。
func TestModelGatewayContinuationStatelessProtocols(t *testing.T) {
	e := newContinuationEnv(t, wire.Responses, nil)
	body := `{"model":"gpt-slug","stream":true,"previous_response_id":"resp_X","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	if s, raw := mgPost(t, e.credEnv, "/m/chat/v1/chat/completions", body); s != http.StatusOK {
		t.Fatalf("chat with a stray field: %d %s", s, raw)
	}
	_ = nextEvent(t, e.sink)
	if len(e.conts.lookups) != 0 || len(e.conts.all()) != 0 {
		t.Fatalf("a Chat request used continuations: lookups %v, bindings %v", e.conts.lookups, e.conts.all())
	}

	tr := newContinuationEnv(t, wire.Chat, nil)
	// the upstream answers Responses events to anything; with a Chat member the reply is translated and never bound
	if s, _ := mgPost(t, tr.credEnv, "/m/responses/v1/responses", respBody("")); s == 0 {
		t.Fatal("no answer")
	}
	_ = nextEvent(t, tr.sink)
	if len(tr.conts.all()) != 0 {
		t.Fatalf("a translated reply was bound: %+v", tr.conts.all())
	}
}

// TestContinuationWriterBindsBeforeTheLastEvent：终止事件写给客户端之前绑定已经登记；错误结束的流不登记；非流式回复不在写入时读取。
func TestContinuationWriterBindsBeforeTheLastEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	var seenAtBind string
	var bound []string
	w := &continuationWriter{ResponseWriter: rec, onEnd: func(id string) { bound = append(bound, id); seenAtBind = rec.Body.String() }}
	_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_9\"}}\n\n")
	_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_9\"}}\n\n")
	_, _ = io.WriteString(w, "event: response.completed\ndata: {}\n\n")
	if len(bound) != 1 || bound[0] != "resp_9" || strings.Contains(seenAtBind, "response.completed") || !strings.Contains(rec.Body.String(), "response.completed") {
		t.Fatalf("bound %v; the client had %q at that time", bound, seenAtBind)
	}
	var none []string
	failed := httptest.NewRecorder()
	failed.Header().Set("Content-Type", "text/event-stream")
	fw := &continuationWriter{ResponseWriter: failed, onEnd: func(id string) { none = append(none, id) }}
	_, _ = io.WriteString(fw, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_9\"}}\n\n")
	_, _ = io.WriteString(fw, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_9\"}}\n\n")
	jr := httptest.NewRecorder()
	jr.Header().Set("Content-Type", "application/json")
	jw := &continuationWriter{ResponseWriter: jr, onEnd: func(id string) { none = append(none, id) }}
	_, _ = io.WriteString(jw, `{"id":"resp_9","status":"completed"}`)
	if len(none) != 0 || !jw.off {
		t.Fatalf("bound %v (json off %v)", none, jw.off)
	}
}

// TestModelGatewayClientLeavesAfterResponseCompleted 复现 2026-10-25 真实模型运行中的竞态：Codex 收到 response.completed 后立即关闭
// 流，而中继在其后才发出 [DONE] 并关闭（这里上游一直保持到 Gateway 放弃对它的请求，Gateway 必然在读到上游结尾之前看到客户端
// 断开）。完整的回复与用量已经送达：账本与尝试都是 succeeded、用量 complete（不是 aborted / partial），绑定照常登记。
func TestModelGatewayClientLeavesAfterResponseCompleted(t *testing.T) {
	e := newContinuationEnvWith(t, wire.Responses, respOptions{hold: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/m/responses/v1/responses", strings.NewReader(respBody("")))
	req.Header.Set("X-Api-Key", "og-ph-placeholder")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(resp.Body)
	for completed := false; ; {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before response.completed: %v", err)
		}
		completed = completed || strings.HasPrefix(line, "event: response.completed")
		if completed && line == "\n" {
			break // the whole terminal event is here: leave, as Codex does
		}
	}
	cancel()
	_ = resp.Body.Close()
	ev := nextEvent(t, e.sink)
	fin := ev.FinalAttempt
	if ev.Status != domain.LLMStatusSucceeded || ev.ErrorClass != domain.LLMErrorNone || ev.ClientAborted ||
		ev.UsageStatus != domain.LLMUsageComplete || ev.InputTokens != 5 || ev.OutputTokens != 2 ||
		fin == nil || fin.Status != domain.LLMStatusSucceeded || fin.ErrorClass != domain.LLMErrorNone {
		t.Fatalf("event %+v, final attempt %+v", ev, fin)
	}
	if got := e.conts.all(); len(got) != 1 || got[0].ResponseHash != domain.ContinuationHash("resp_FAKE0001") {
		t.Fatalf("bindings %+v", got)
	}
	assertNoLeak(t, e.credEnv, ev)
}

// TestModelGatewayLongResponseIDs：中继的 Responses ID 可以很长（实测 425 字符）。这样的回复（流式与非流式）照常登记绑定，带它的
// previous_response_id 能继续、只发往绑定的账户；账本只有哈希。超过 domain.MaxResponseIDLen 的回复 ID 不登记，只记一条 Debug
// 日志（只有长度，不含 ID 与哈希）。
func TestModelGatewayLongResponseIDs(t *testing.T) {
	long := func(n int64) string { return fmt.Sprintf("resp_%s%04d", strings.Repeat("A", 416), n) }
	if len(long(1)) != 425 {
		t.Fatalf("id length %d", len(long(1)))
	}
	e := newContinuationEnvWith(t, wire.Responses, respOptions{id: long})
	for i, body := range []string{respBody(""), `{"model":"gpt-slug","input":"SECRET_PROMPT"}`} {
		if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", body); s != http.StatusOK {
			t.Fatalf("reply %d: %d %s", i+1, s, raw)
		}
		<-e.seen
		if ev := nextEvent(t, e.sink); ev.BackendRequestID != domain.ContinuationRef(long(int64(i+1))) {
			t.Fatalf("ledger response id %q, want the hash of the long id", ev.BackendRequestID)
		}
	}
	if got := e.conts.all(); len(got) != 2 {
		t.Fatalf("bindings %+v, want both long-id replies", got)
	}
	for i := int64(1); i <= 2; i++ {
		s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(fmt.Sprintf(`,"previous_response_id":%q`, long(i))))
		if s != http.StatusOK {
			t.Fatalf("continuing reply %d: %d %s", i, s, raw)
		}
		if got := <-e.seen; got.previous != long(i) || got.key != mgKeyA {
			t.Fatalf("continuation reached %+v", got)
		}
		if ev := nextEvent(t, e.sink); ev.Status != domain.LLMStatusSucceeded {
			t.Fatalf("continuation event %+v", ev)
		}
	}
	if strings.Contains(e.logs.String(), long(1)[:64]) {
		t.Fatalf("a response id reached the logs: %s", e.logs.String())
	}

	tooLong := func(n int64) string {
		return fmt.Sprintf("resp_%s%04d", strings.Repeat("B", domain.MaxResponseIDLen), n)
	}
	o := newContinuationEnvWith(t, wire.Responses, respOptions{id: tooLong})
	o.proxy.Logger = slog.New(slog.NewTextHandler(o.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if s, raw := mgPost(t, o.credEnv, "/m/responses/v1/responses", respBody("")); s != http.StatusOK {
		t.Fatalf("over-long id reply: %d %s", s, raw)
	}
	_ = nextEvent(t, o.sink)
	logs := o.logs.String()
	if got := o.conts.all(); len(got) != 0 {
		t.Fatalf("an over-long id was bound: %+v", got)
	}
	if !strings.Contains(logs, "model continuation not recorded") || !strings.Contains(logs, fmt.Sprintf("response_id_len=%d", len(tooLong(1)))) ||
		strings.Contains(logs, "BBBBBBBB") || strings.Contains(logs, domain.ContinuationHash(tooLong(1))) {
		t.Fatalf("logs: %s", logs)
	}
}

// extRespRoutes publishes gpt-slug as one Sub2API connection (mgw_ext, inference key on the connection) whose
// member protocol is protocol and whose conversion location is conversion.
type extRespRoutes struct {
	base       *url.URL
	protocol   wire.Protocol
	conversion string
	// single is the connection's single_upstream_account attestation (item 195); plugin overrides Sub2API
	single bool
	plugin string
}

func (f *extRespRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || model != "gpt-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	plugin := sub2api.PluginKey
	if f.plugin != "" {
		plugin = f.plugin
	}
	return ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_new", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_ext", PluginKey: plugin, Conversion: f.conversion, Protocol: f.protocol, BackendModel: "gpt-backend",
			Weight: 1, ConnectionCredential: true, SingleUpstreamAccount: f.single,
		}},
		MemberIndexes: []int{0},
		BaseURLs:      map[string]*url.URL{"mgw_ext": f.base},
	}, nil
}

func (f *extRespRoutes) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	if tenantID != "tnt_x" || providerID != "mgw_ext" || accountID != "" {
		return modelgateway.Credential{}, ErrCredentialDenied
	}
	return modelgateway.Credential{Value: mgKeyA}, nil
}

// TestModelGatewayExternalConnectorsOfferNoContinuation：外部后端不保证把 continuation 发回保存回复的上游账户（2026-10-25 真实上游实测：
// New API 按渠道亲和缓存、Sub2API 按 1 小时的粘性会话调度，被绑定的渠道 / 账户不可用时改发到别处；CLIProxyAPI 把 Responses 转成 Chat），
// connector 不声明 responses.continuation：经外部连接的 store=true 回复（成员协议 Responses 的同协议直通与 conversion=backend 直通，流式与
// 非流式）照常返回但不登记绑定，继续它们得到 400 CONTINUATION_EXPIRED、不调用后端；此前登记到外部连接的绑定继续时 400
// CONTINUATION_UNSUPPORTED（账本 failed / bad_request），不发往后端。自有内核声明该能力。
func TestModelGatewayExternalConnectorsOfferNoContinuation(t *testing.T) {
	if !keepsContinuations(native.New(native.Options{}), false) {
		t.Fatal("the native kernel does not declare responses.continuation")
	}
	for _, tc := range []struct {
		name, conversion string
		member           wire.Protocol
	}{
		{"same protocol", domain.GatewayConversionOpenGent, wire.Responses},
		{"backend pass-through", domain.GatewayConversionBackend, wire.Chat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newContinuationEnv(t, wire.Responses, nil)
			plugin := sub2api.New(connector.Options{Logger: e.proxy.Logger})
			if keepsContinuations(plugin, false) {
				t.Fatal("the Sub2API connector declares responses.continuation")
			}
			e.proxy.ModelGateway.Plugins[sub2api.PluginKey] = plugin
			e.proxy.ModelGateway.Routes = &extRespRoutes{base: e.conts.base, protocol: tc.member, conversion: tc.conversion}
			for i, body := range []string{respBody(""), `{"model":"gpt-slug","store":true,"input":"SECRET_PROMPT"}`} {
				s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", body)
				if s != http.StatusOK || !strings.Contains(raw, fmt.Sprintf("resp_FAKE%04d", i+1)) {
					t.Fatalf("reply %d: %d %s", i+1, s, raw)
				}
				<-e.seen
				if ev := nextEvent(t, e.sink); ev.Status != domain.LLMStatusSucceeded || ev.ProviderID != "mgw_ext" {
					t.Fatalf("event %+v", ev)
				}
			}
			if got := e.conts.all(); len(got) != 0 {
				t.Fatalf("an external connection's reply was bound: %+v", got)
			}
			s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_FAKE0001"`))
			if s != http.StatusBadRequest || errorCode(t, raw) != "CONTINUATION_EXPIRED" {
				t.Fatalf("continuing an unbound reply: %d %s", s, raw)
			}
			_ = nextEvent(t, e.sink)

			// a binding recorded before the connector stopped offering the capability
			e.conts.external = true
			now := time.Now().UTC()
			_ = e.conts.RecordContinuation(context.Background(), e.caller(), ContinuationBinding{
				ResponseHash: domain.ContinuationHash("resp_OLD"), RouteGroupID: "mrg_1", RevisionID: "mrr_old", ProviderID: "mgw_ext",
				CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			})
			s, raw = mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_OLD"`))
			if s != http.StatusBadRequest || errorCode(t, raw) != "CONTINUATION_UNSUPPORTED" {
				t.Fatalf("continuing an external binding: %d %s", s, raw)
			}
			if ev := nextEvent(t, e.sink); ev.Status != domain.LLMStatusFailed || ev.ErrorClass != domain.LLMErrorBadRequest || ev.ProviderID != "" {
				t.Fatalf("event %+v", ev)
			}
			select {
			case got := <-e.seen:
				t.Fatalf("a refused continuation reached the backend: %+v", got)
			default:
			}
			if starts, _ := e.attempts.snapshot(); len(starts) != 2 {
				t.Fatalf("attempts %d, want only the two new requests", len(starts))
			}
			if strings.Contains(raw, "resp_") || strings.Contains(e.logs.String(), "resp_") {
				t.Fatalf("the response id leaked: %s / %s", raw, e.logs.String())
			}
			assertNoLeak(t, e.credEnv, raw)
		})
	}
}

// TestModelGatewaySingleUpstreamAccountContinuation（第 195 项）：租户管理员确认 New API / Sub2API 连接的模型在后端只有一个上游账户
// 后，经该连接同协议直通的 store=true 回复与自有连接一样登记绑定（只有哈希、按调用方、没有账户），continuation 只发往这个连接一次并带上
// previous_response_id；模型名不同照样拒绝（调用方隔离、哈希与有效期由 service 实现，见集成测试）。撤销确认后不再登记，已有的绑定继续时 CONTINUATION_UNSUPPORTED、不调用后端。
// CLIProxyAPI 即使带着确认也不登记（它把 Responses 转成 Chat）。
func TestModelGatewaySingleUpstreamAccountContinuation(t *testing.T) {
	if keepsContinuations(sub2api.New(connector.Options{}), true) != true ||
		keepsContinuations(cliproxyapi.New(connector.Options{}), true) || keepsContinuations(sub2api.New(connector.Options{}), false) {
		t.Fatal("keepsContinuations: only an attested New API / Sub2API connection keeps continuations")
	}
	for _, tc := range []struct {
		name, conversion string
		member           wire.Protocol
	}{
		{"same protocol", domain.GatewayConversionOpenGent, wire.Responses},
		{"backend pass-through", domain.GatewayConversionBackend, wire.Chat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newContinuationEnv(t, wire.Responses, nil)
			e.proxy.ModelGateway.Plugins[sub2api.PluginKey] = sub2api.New(connector.Options{Logger: e.proxy.Logger})
			routes := &extRespRoutes{base: e.conts.base, protocol: tc.member, conversion: tc.conversion, single: true}
			e.proxy.ModelGateway.Routes = routes
			e.conts.external, e.conts.single = true, true

			s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(""))
			if s != http.StatusOK || !strings.Contains(raw, "resp_FAKE0001") {
				t.Fatalf("reply: %d %s", s, raw)
			}
			<-e.seen
			_ = nextEvent(t, e.sink)
			got := e.conts.all()
			if len(got) != 1 || got[0].ResponseHash != domain.ContinuationHash("resp_FAKE0001") || got[0].ProviderID != "mgw_ext" ||
				got[0].AccountID != "" || got[0].RevisionID != "mrr_new" {
				t.Fatalf("binding %+v", got)
			}
			if ttl := got[0].ExpiresAt.Sub(got[0].CreatedAt); ttl != time.Hour { // the configured TTL, as for native bindings
				t.Fatalf("binding TTL %s", ttl)
			}
			// the continuation goes to the bound connection once, with previous_response_id
			s, raw = mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_FAKE0001"`))
			if s != http.StatusOK {
				t.Fatalf("continuation: %d %s", s, raw)
			}
			if seen := <-e.seen; seen.previous != "resp_FAKE0001" || seen.key != mgKeyA {
				t.Fatalf("backend saw %+v", seen)
			}
			_ = nextEvent(t, e.sink)
			// another model name: refused like a native continuation (the fake resolver applies the default)
			s, raw = mgPost(t, e.credEnv, "/m/responses/v1/responses",
				strings.Replace(respBody(`,"previous_response_id":"resp_FAKE0001"`), "gpt-slug", "gpt-other", 1))
			if s != http.StatusBadRequest || errorCode(t, raw) != "INVALID_ARGUMENT" {
				t.Fatalf("another model: %d %s", s, raw)
			}
			_ = nextEvent(t, e.sink)

			// the attestation is withdrawn: no new bindings, and existing ones are refused without a call
			routes.single, e.conts.single = false, false
			before := len(e.conts.all())
			s, _ = mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(""))
			if s != http.StatusOK {
				t.Fatalf("reply after withdrawal: %d", s)
			}
			<-e.seen
			_ = nextEvent(t, e.sink)
			if len(e.conts.all()) != before {
				t.Fatal("a reply was bound after the attestation was withdrawn")
			}
			s, raw = mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody(`,"previous_response_id":"resp_FAKE0001"`))
			if s != http.StatusBadRequest || errorCode(t, raw) != "CONTINUATION_UNSUPPORTED" {
				t.Fatalf("after withdrawal: %d %s", s, raw)
			}
			_ = nextEvent(t, e.sink)
			select {
			case got := <-e.seen:
				t.Fatalf("a refused continuation reached the backend: %+v", got)
			default:
			}
			assertNoLeak(t, e.credEnv, raw)
		})
	}
	t.Run("cliproxyapi", func(t *testing.T) {
		e := newContinuationEnv(t, wire.Responses, nil)
		e.proxy.ModelGateway.Plugins[cliproxyapi.PluginKey] = cliproxyapi.New(connector.Options{Logger: e.proxy.Logger})
		e.proxy.ModelGateway.Routes = &extRespRoutes{
			base: e.conts.base, protocol: wire.Responses, conversion: domain.GatewayConversionOpenGent, single: true, plugin: cliproxyapi.PluginKey,
		}
		if s, raw := mgPost(t, e.credEnv, "/m/responses/v1/responses", respBody("")); s != http.StatusOK {
			t.Fatalf("reply: %d %s", s, raw)
		}
		<-e.seen
		_ = nextEvent(t, e.sink)
		if got := e.conts.all(); len(got) != 0 {
			t.Fatalf("a CLIProxyAPI reply was bound: %+v", got)
		}
	})
}
