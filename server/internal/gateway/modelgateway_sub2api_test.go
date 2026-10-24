package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/sub2api/sub2apitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

const (
	s2aKey   = "sk-s2a-FAKE-INFERENCE-0004"
	s2aModel = "s2a-claude"
)

// s2aRoutes is a published group of a native connection (mgw_1, account a) and a Sub2API connection (mgw_s2a,
// credential on the connection); s2aFirst puts the Sub2API member first.
type s2aRoutes struct {
	native, s2a *url.URL
	s2aProtocol wire.Protocol
	s2aFirst    bool
	// model overrides the Sub2API member's backend model when set.
	model string
	// conversion is the Sub2API connection's conversion location (empty: opengent).
	conversion string
}

func (f *s2aRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	backend := s2aModel
	if f.model != "" {
		backend = f.model
	}
	nativeP, s2aP := int32(0), int32(1)
	if f.s2aFirst {
		nativeP, s2aP = 1, 0
	}
	return ModelRoute{
		RouteGroupID: "mrg_s2a", RevisionID: "mrr_s2a", Strategy: route.StrategyOrder,
		Members: []route.Member{
			{ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-backend-5", Priority: nativeP, Accounts: []string{"mga_a"}},
			{ProviderID: "mgw_s2a", PluginKey: sub2api.PluginKey, Conversion: f.conversion, Protocol: f.s2aProtocol, BackendModel: backend, Priority: s2aP, ConnectionCredential: true},
		},
		BaseURLs: map[string]*url.URL{"mgw_1": f.native, "mgw_s2a": f.s2a},
	}, nil
}

func (f *s2aRoutes) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	switch {
	case tenantID != "tnt_x":
	case providerID == "mgw_1" && accountID == "mga_a":
		return modelgateway.Credential{Value: mgKeyA}, nil
	case providerID == "mgw_s2a" && accountID == "":
		return modelgateway.Credential{Value: s2aKey}, nil
	}
	return modelgateway.Credential{}, ErrCredentialDenied
}

func newS2AEnv(t *testing.T, s2aProtocol wire.Protocol, s2aFirst, failNative bool) (*credEnv, *sub2apitest.Server, chan upstreamSeen, *fakeAttempts, *fakeUsageSink) {
	t.Helper()
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: failNative})
	fake := sub2apitest.New(t, sub2apitest.Options{InferenceKeys: []string{s2aKey}, AdminKey: "admin-SECRET_ADMIN", Models: []string{s2aModel}})
	s2a, _ := url.Parse(fake.URL)
	nat := e.proxy.ModelGateway.Routes.(*fakeRoutes).base
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway.Routes = &s2aRoutes{native: nat, s2a: s2a, s2aProtocol: s2aProtocol, s2aFirst: s2aFirst}
	e.proxy.ModelGateway.Plugins[sub2api.PluginKey] = sub2api.New(connector.Options{Logger: e.proxy.Logger})
	e.proxy.ModelGateway.Attempts = attempts
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.HasPrefix(r.Path, "/api/") || r.XAPIKey != "" || strings.Contains(r.Authorization, "og-ph-") ||
				strings.Contains(r.Authorization, mgKeyA) {
				t.Errorf("Sub2API saw %+v", r)
			}
		}
	})
	return e, fake, seen, attempts, sink
}

// TestModelGatewayMixedGroupFailsOverToSub2API：自有成员（账户 a）429 时在首字节之前切换到 Sub2API 成员；Sub2API 只收到
// 连接的推理 Key（Bearer）、后端模型名与本次请求 / 尝试的关联头；账本事件与尝试记录 Sub2API 连接（没有账户）与它报告的
// Token。
func TestModelGatewayMixedGroupFailsOverToSub2API(t *testing.T) {
	e, fake, seen, attempts, sink := newS2AEnv(t, wire.Anthropic, false, true)
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || !strings.Contains(raw, "message_stop") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("status %d: %s", status, raw)
	}
	if s := <-seen; s.key != mgKeyA {
		t.Fatalf("native member not tried first: %+v", s)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Sub2API requests %+v", reqs)
	}
	r := reqs[0]
	ev := nextEvent(t, sink)
	started, _ := attempts.snapshot()
	if len(started) != 2 || started[1].ProviderID != "mgw_s2a" || started[1].AccountID != "" || started[1].AttemptNo != 2 {
		t.Fatalf("attempts %+v", started)
	}
	if r.Path != "/v1/messages" || r.Authorization != "Bearer "+s2aKey || r.Model != s2aModel ||
		r.RequestID != ev.RequestID || r.AttemptID != started[1].AttemptID {
		t.Fatalf("Sub2API saw %+v (request %s)", r, ev.RequestID)
	}
	if ev.ProviderID != "mgw_s2a" || ev.AccountID != "" || ev.Status != "succeeded" || ev.UsageStatus != "complete" ||
		ev.InputTokens != 37 || ev.OutputTokens != 11 || ev.CacheReadTokens != 6 || ev.CacheWriteTokens != 3 ||
		ev.ServedModel != s2aModel || ev.BackendRequestID != "msg_S2AFAKE" || ev.RouteGroupID != "mrg_s2a" {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e, ev, started)
	if strings.Contains(e.logs.String(), s2aKey) {
		t.Fatal("the Sub2API key leaked into the logs")
	}
}

// TestModelGatewayMixedGroupFailsOverFromSub2API：Sub2API 成员在前，首字节之前失败（没有可用账户 503、推理 Key 停用 401、
// 余额不足 403、订阅窗口 429、上游失败 502）时切换到自有成员；Sub2API 的错误正文不回显、不进入日志与事件。group 不允许的
// 模型（404）是请求错误：不切换，以 404 与 OpenGent 自己的错误文案结束。成员协议与客户端不同时（Chat 客户端、
// Sub2API 成员为 Anthropic）由 translate 转换。
func TestModelGatewayMixedGroupFailsOverFromSub2API(t *testing.T) {
	for _, f := range []sub2apitest.Failure{
		sub2apitest.NoAvailableAccounts(), sub2apitest.KeyDisabled(), sub2apitest.InsufficientBalance(),
		sub2apitest.WindowRateLimited("5"), sub2apitest.UpstreamFailed(),
	} {
		e, fake, seen, attempts, sink := newS2AEnv(t, wire.Anthropic, true, false)
		fake.Fail(s2aModel, f)
		status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusOK || strings.Contains(raw, "SECRET_UPSTREAM_ERROR") {
			t.Fatalf("%d %s: status %d: %s", f.Status, f.Code+f.Type, status, raw)
		}
		if s := <-seen; s.key != mgKeyA {
			t.Fatalf("native member not tried: %+v", s)
		}
		if ev := nextEvent(t, sink); ev.ProviderID != "mgw_1" || ev.AccountID != "mga_a" || ev.Status != "succeeded" {
			t.Fatalf("event %+v", ev)
		}
		if _, finished := attempts.snapshot(); len(finished) == 0 || finished[0].ErrorClass == "" || finished[0].Wrote {
			t.Fatalf("attempt results %+v", finished)
		}
		if len(fake.Requests()) != 1 {
			t.Fatalf("Sub2API requests %+v", fake.Requests())
		}
		assertNoLeak(t, e)
	}

	// a model the Sub2API group does not allow is the request's fault: no switch, Sub2API's 404 with OpenGent's message
	e, fake, seen, _, sink := newS2AEnv(t, wire.Anthropic, true, false)
	e.proxy.ModelGateway.Routes.(*s2aRoutes).model = "not-in-group"
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusNotFound || strings.Contains(raw, "SECRET_") || len(fake.Requests()) != 1 {
		t.Fatalf("model not in group: %d %s", status, raw)
	}
	select {
	case s := <-seen:
		t.Fatalf("switched to the native member on a request error: %+v", s)
	default:
	}
	if ev := nextEvent(t, sink); ev.ProviderID != "mgw_s2a" || ev.Status != "failed" || ev.ErrorClass != "bad_request" {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e)

	// the Sub2API member speaks Anthropic to a Chat client: translated, then served by Sub2API
	e, fake, _, _, sink = newS2AEnv(t, wire.Anthropic, true, false)
	status, raw = mgPost(t, e, "/m/chat/v1/chat/completions",
		`{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
	if status != http.StatusOK || !strings.Contains(raw, "[DONE]") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("translated: %d %s", status, raw)
	}
	if r := fake.Requests(); len(r) != 1 || r[0].Path != "/v1/messages" {
		t.Fatalf("Sub2API saw %+v", r)
	}
	if ev := nextEvent(t, sink); ev.ProviderID != "mgw_s2a" || ev.InputTokens != 37 {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e)
}

// TestModelGatewayMixedGroupSub2APIStreamFailureDoesNotSwitch：Sub2API 已回 200 与 ping（等待并发槽位）后以流内错误结束，
// 或首字节之后中断时，不再切换到自有成员（不重放），请求以 upstream_stream 结束。
func TestModelGatewayMixedGroupSub2APIStreamFailureDoesNotSwitch(t *testing.T) {
	for _, f := range []sub2apitest.Failure{sub2apitest.SlotWaitThenNoAccounts(), {CutAfterFirstEvent: true}} {
		e, fake, seen, _, sink := newS2AEnv(t, wire.Anthropic, true, false)
		fake.Fail(s2aModel, f)
		status, _ := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		ev := nextEvent(t, sink)
		if ev.ProviderID != "mgw_s2a" || ev.Status != "failed" || ev.ErrorClass != "upstream_stream" {
			t.Fatalf("%+v: event %+v", f, ev)
		}
		select {
		case s := <-seen:
			t.Fatalf("replayed on the native member after the first byte: %+v", s)
		default:
		}
		assertNoLeak(t, e, ev)
	}
}

// TestModelGatewaySub2APIForbiddenScopedToProtocol（确认事项 194）：Sub2API openai 平台分组未打开 allow_messages_dispatch，
// conversion=backend 时 /v1/messages 回 403 permission_error。Messages 客户端切换到自有成员，冷却只作用于"Sub2API 成员 ×
// Messages"：同一成员上的 Chat / Responses 客户端照常由 Sub2API 回答，之后的 Messages 请求先走自有成员；30 分钟后
// Messages 重新先试 Sub2API。401（推理 Key 停用）仍冷却整个成员。尝试与账本的错误分类不变（upstream_http）。
func TestModelGatewaySub2APIForbiddenScopedToProtocol(t *testing.T) {
	const respPrompt = `{"model":"claude-slug","input":"SECRET_PROMPT"}`
	e, fake, seen, attempts, sink := newS2AEnv(t, wire.Anthropic, true, false)
	e.proxy.ModelGateway.Routes.(*s2aRoutes).conversion = domain.GatewayConversionBackend
	clk := clocktest.New(time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	e.proxy.ModelGateway.Registry = route.NewRegistry(route.Options{Clock: clk})
	fake.Fail(s2aModel, sub2apitest.MessagesDispatchDisabled())

	paths := func() []string {
		var out []string
		for _, r := range fake.Requests() {
			out = append(out, r.Path)
		}
		fake.Reset()
		return out
	}
	native := func(want bool) {
		t.Helper()
		select {
		case s := <-seen:
			if !want {
				t.Fatalf("native member tried: %+v", s)
			}
		default:
			if want {
				t.Fatal("native member not tried")
			}
		}
	}
	n := 0
	post := func(path, body, provider string) {
		t.Helper()
		// a new conversation each time: session affinity would otherwise keep it on the member that answered last
		n++
		body = strings.Replace(body, "SECRET_PROMPT", fmt.Sprintf("SECRET_PROMPT %d", n), 1)
		if status, raw := mgPost(t, e, path, body); status != http.StatusOK || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
			t.Fatalf("%s: status %d: %s", path, status, raw)
		}
		if ev := nextEvent(t, sink); ev.ProviderID != provider || ev.Status != "succeeded" {
			t.Fatalf("%s: event %+v", path, ev)
		}
	}

	// Messages: Sub2API 403, switched to the native member; the attempt is recorded as before
	post("/m/anthropic/v1/messages", mgPrompt, "mgw_1")
	native(true)
	if got := paths(); len(got) != 1 || got[0] != "/v1/messages" {
		t.Fatalf("Sub2API saw %v", got)
	}
	if _, finished := attempts.snapshot(); len(finished) == 0 || finished[0].ErrorClass != domain.LLMErrorUpstreamHTTP ||
		finished[0].StatusCode != http.StatusForbidden || finished[0].Wrote {
		t.Fatalf("attempt results %+v", finished)
	}
	// Chat and Responses on the same member are not blocked
	post("/m/chat/v1/chat/completions", conversionChatPrompt, "mgw_s2a")
	post("/m/responses/v1/responses", respPrompt, "mgw_s2a")
	native(false)
	if got := paths(); len(got) != 2 || got[0] != "/v1/chat/completions" || got[1] != "/v1/responses" {
		t.Fatalf("Sub2API saw %v", got)
	}
	// the next Messages request goes to the native member first
	post("/m/anthropic/v1/messages", mgPrompt, "mgw_1")
	native(true)
	if got := paths(); len(got) != 0 {
		t.Fatalf("Sub2API tried while resting on messages: %v", got)
	}
	// the rest ends after 30 minutes: Messages tries Sub2API first again
	clk.Advance(30 * time.Minute)
	post("/m/anthropic/v1/messages", mgPrompt, "mgw_1")
	native(true)
	if got := paths(); len(got) != 1 || got[0] != "/v1/messages" {
		t.Fatalf("Sub2API not retried after the rest: %v", got)
	}

	// 401 is the credential: the whole member rests, Chat and Responses included
	fake.Recover()
	fake.Fail(s2aModel, sub2apitest.KeyDisabled())
	post("/m/chat/v1/chat/completions", conversionChatPrompt, "mgw_1")
	native(true)
	if got := paths(); len(got) != 1 || got[0] != "/v1/chat/completions" {
		t.Fatalf("Sub2API saw %v", got)
	}
	post("/m/responses/v1/responses", respPrompt, "mgw_1")
	native(true)
	clk.Advance(29 * time.Minute) // the Messages rest from before has ended; the member's has not
	post("/m/anthropic/v1/messages", mgPrompt, "mgw_1")
	native(true)
	if got := paths(); len(got) != 0 {
		t.Fatalf("Sub2API tried while the member rests: %v", got)
	}
	assertNoLeak(t, e)
}
