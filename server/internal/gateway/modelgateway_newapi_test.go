package gateway

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/newapi/newapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	napKey   = "sk-NAPIFAKEINFERENCE0004"
	napModel = "nap-claude"
)

// napRoutes is a published group of a native connection (mgw_1, account a) and a New API connection
// (mgw_nap, token on the connection); napFirst puts the New API member first.
type napRoutes struct {
	native, nap *url.URL
	napProtocol wire.Protocol
	napFirst    bool
	// conversion is the New API connection's conversion location (empty: opengent).
	conversion string
}

func (f *napRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	nativeP, napP := int32(0), int32(1)
	if f.napFirst {
		nativeP, napP = 1, 0
	}
	return ModelRoute{
		RouteGroupID: "mrg_nap", RevisionID: "mrr_nap", Strategy: route.StrategyOrder,
		Members: []route.Member{
			{ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-backend-5", Priority: nativeP, Accounts: []string{"mga_a"}},
			{ProviderID: "mgw_nap", PluginKey: newapi.PluginKey, Conversion: f.conversion, Protocol: f.napProtocol, BackendModel: napModel, Priority: napP, ConnectionCredential: true},
		},
		BaseURLs: map[string]*url.URL{"mgw_1": f.native, "mgw_nap": f.nap},
	}, nil
}

func (f *napRoutes) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	switch {
	case tenantID != "tnt_x":
	case providerID == "mgw_1" && accountID == "mga_a":
		return modelgateway.Credential{Value: mgKeyA}, nil
	case providerID == "mgw_nap" && accountID == "":
		return modelgateway.Credential{Value: napKey}, nil
	}
	return modelgateway.Credential{}, ErrCredentialDenied
}

func newNewAPIEnv(t *testing.T, napProtocol wire.Protocol, napFirst bool, failNative bool) (*credEnv, *newapitest.Server, chan upstreamSeen, *fakeAttempts, *fakeUsageSink) {
	t.Helper()
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: failNative})
	fake := newapitest.New(t, newapitest.Options{Tokens: []string{napKey}, ManagementKey: "nap_SECRET_MANAGEMENT", Models: []string{napModel}})
	nap, _ := url.Parse(fake.URL)
	nat := e.proxy.ModelGateway.Routes.(*fakeRoutes).base
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway.Routes = &napRoutes{native: nat, nap: nap, napProtocol: napProtocol, napFirst: napFirst}
	e.proxy.ModelGateway.Plugins[newapi.PluginKey] = newapi.New(connector.Options{Logger: e.proxy.Logger})
	e.proxy.ModelGateway.Attempts = attempts
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.HasPrefix(r.Path, "/api/") || r.XAPIKey != "" || r.NewAPIUser != "" || strings.Contains(r.Authorization, "og-ph-") ||
				strings.Contains(r.Authorization, mgKeyA) {
				t.Errorf("New API saw %+v", r)
			}
		}
		if strings.Contains(e.logs.String(), napKey) {
			t.Error("the New API token leaked into the logs")
		}
	})
	return e, fake, seen, attempts, sink
}

// TestModelGatewayMixedGroupFailsOverToNewAPI：自有成员（账户 a）429 时在首字节之前切换到 New API 成员；New API 只收到
// 连接的推理令牌（Bearer）、后端模型名与本次请求 / 尝试的关联头；账本事件记录 New API 连接（没有账户）与它报告的 Token。
func TestModelGatewayMixedGroupFailsOverToNewAPI(t *testing.T) {
	e, fake, seen, attempts, sink := newNewAPIEnv(t, wire.Anthropic, false, true)
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || !strings.Contains(raw, "message_stop") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("status %d: %s", status, raw)
	}
	if s := <-seen; s.key != mgKeyA {
		t.Fatalf("native member not tried first: %+v", s)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("New API requests %+v", reqs)
	}
	r := reqs[0]
	ev := nextEvent(t, sink)
	started, _ := attempts.snapshot()
	if len(started) != 2 || started[1].ProviderID != "mgw_nap" || started[1].AccountID != "" || started[1].AttemptNo != 2 {
		t.Fatalf("attempts %+v", started)
	}
	if r.Path != "/v1/messages" || r.Authorization != "Bearer "+napKey || r.Model != napModel ||
		r.RequestID != ev.RequestID || r.AttemptID != started[1].AttemptID {
		t.Fatalf("New API saw %+v (request %s)", r, ev.RequestID)
	}
	if ev.ProviderID != "mgw_nap" || ev.AccountID != "" || ev.Status != "succeeded" || ev.UsageStatus != "complete" ||
		ev.InputTokens != 31 || ev.OutputTokens != 9 || ev.CacheReadTokens != 4 || ev.CacheWriteTokens != 2 ||
		ev.ServedModel != napModel || ev.BackendRequestID != "msg_NAPIFAKE" || ev.RouteGroupID != "mrg_nap" {
		t.Fatalf("event %+v", ev)
	}
	// the final attempt keeps New API's request ID (X-Oneapi-Request-Id) for reconciliation
	if ev.FinalAttempt == nil || ev.FinalAttempt.BackendTraceID != newapitest.RequestID(1) {
		t.Fatalf("final attempt %+v", ev.FinalAttempt)
	}
	assertNoLeak(t, e, ev, started)
}

// TestModelGatewayMixedGroupFailsOverFromNewAPI：New API 成员在前，令牌无效（401）、额度不足（403）、没有可用渠道（503）
// 或渠道上游限流（429）时都在首字节之前切换到自有成员；New API 的错误正文（模型名、额度、上游原文）不回显、不进入日志与事件。
func TestModelGatewayMixedGroupFailsOverFromNewAPI(t *testing.T) {
	for _, f := range []newapitest.Failure{
		newapitest.InvalidToken(), newapitest.InsufficientQuota(), newapitest.NoAvailableChannel(), newapitest.UpstreamRateLimited("5"),
		newapitest.UpstreamRequestFailed(),
	} {
		e, fake, seen, attempts, sink := newNewAPIEnv(t, wire.Anthropic, true, false)
		fake.Fail(napModel, f)
		status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusOK || strings.Contains(raw, "SECRET_") && !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
			t.Fatalf("%d: status %d: %s", f.Status, status, raw)
		}
		if strings.Contains(raw, "SECRET_QUOTA") || strings.Contains(raw, "SECRET_MODEL") || strings.Contains(raw, "SECRET_UPSTREAM_ERROR") {
			t.Fatalf("%d: the New API error reached the client: %s", f.Status, raw)
		}
		if s := <-seen; s.key != mgKeyA {
			t.Fatalf("native member not tried: %+v", s)
		}
		ev := nextEvent(t, sink)
		if ev.ProviderID != "mgw_1" || ev.AccountID != "mga_a" || ev.Status != "succeeded" {
			t.Fatalf("event %+v", ev)
		}
		started, finished := attempts.snapshot()
		if len(started) != 2 || started[0].ProviderID != "mgw_nap" || len(finished) == 0 || int(finished[0].StatusCode) != f.Status || finished[0].AttemptID != started[0].AttemptID ||
			finished[0].BackendTraceID != newapitest.RequestID(1) {
			t.Fatalf("%d: attempts %+v %+v", f.Status, started, finished)
		}
		if len(fake.Requests()) != 1 {
			t.Fatalf("New API requests %+v", fake.Requests())
		}
		assertNoLeak(t, e, ev, finished)
	}
}

// TestModelGatewayNewAPITranslated：成员协议与客户端不同时由 translate 转换——Chat 客户端到 Anthropic 成员，Anthropic
// 客户端到 Chat 成员——都由 New API 回答。
func TestModelGatewayNewAPITranslated(t *testing.T) {
	e, fake, _, _, sink := newNewAPIEnv(t, wire.Anthropic, true, false)
	status, raw := mgPost(t, e, "/m/chat/v1/chat/completions",
		`{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
	if status != http.StatusOK || !strings.Contains(raw, "[DONE]") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("chat → anthropic: %d %s", status, raw)
	}
	if r := fake.Requests(); len(r) != 1 || r[0].Path != "/v1/messages" {
		t.Fatalf("New API saw %+v", r)
	}
	if ev := nextEvent(t, sink); ev.ProviderID != "mgw_nap" || ev.InputTokens != 31 {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e)

	e, fake, _, _, sink = newNewAPIEnv(t, wire.Chat, true, false)
	status, raw = mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || !strings.Contains(raw, "message_stop") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("anthropic → chat: %d %s", status, raw)
	}
	if r := fake.Requests(); len(r) != 1 || r[0].Path != "/v1/chat/completions" || r[0].Model != napModel {
		t.Fatalf("New API saw %+v", r)
	}
	if ev := nextEvent(t, sink); ev.ProviderID != "mgw_nap" || ev.InputTokens != 14 || ev.OutputTokens != 5 {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e)
}

// TestModelGatewayNewAPIStreamFailureDoesNotSwitch：New API 的流在首字节之后断开时不再切换到自有成员（不重放），请求以
// upstream_stream 结束。
func TestModelGatewayNewAPIStreamFailureDoesNotSwitch(t *testing.T) {
	e, fake, seen, _, sink := newNewAPIEnv(t, wire.Anthropic, true, false)
	fake.Fail(napModel, newapitest.Failure{DropAfterFirstEvent: true})
	status, _ := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	ev := nextEvent(t, sink)
	if ev.ProviderID != "mgw_nap" || ev.Status != "failed" || ev.ErrorClass != "upstream_stream" || ev.UsageStatus != "partial" {
		t.Fatalf("event %+v", ev)
	}
	select {
	case s := <-seen:
		t.Fatalf("replayed on the native member after the first byte: %+v", s)
	default:
	}
	assertNoLeak(t, e, ev)
}

// TestModelGatewayNewAPIStreamWithoutTerminal：New API 的流在回答中途正常结束、没有终止事件时（真实冒烟的形态），按上游协议
// 判断：Anthropic 缺 message_stop 为流中断——账本 failed / upstream_stream、已读到的 Token 记为 partial，不切换到自有成员；
// 跨协议（chat 客户端、Anthropic 上游）同样。Chat 上游缺 [DONE] 保持现状（已知限制）：succeeded、usage partial。
func TestModelGatewayNewAPIStreamWithoutTerminal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		napProtocol wire.Protocol
		path, body  string
		status, cls string
		inputTokens int64
	}{
		{"anthropic passthrough", wire.Anthropic, "/m/anthropic/v1/messages", mgPrompt, "failed", "upstream_stream", 31},
		{
			"chat client, anthropic upstream", wire.Anthropic, "/m/chat/v1/chat/completions",
			`{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, "failed", "upstream_stream", 31,
		},
		{
			"chat passthrough without [DONE]", wire.Chat, "/m/chat/v1/chat/completions",
			`{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`, "succeeded", "none", 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, fake, seen, _, sink := newNewAPIEnv(t, tc.napProtocol, true, false)
			fake.Fail(napModel, newapitest.Failure{EndWithoutTerminal: true})
			if status, _ := mgPost(t, e, tc.path, tc.body); status != http.StatusOK {
				t.Fatalf("status %d", status)
			}
			ev := nextEvent(t, sink)
			if ev.ProviderID != "mgw_nap" || ev.Status != tc.status || ev.ErrorClass != tc.cls ||
				ev.UsageStatus != "partial" || tc.inputTokens != 0 && ev.InputTokens != tc.inputTokens {
				t.Fatalf("event %+v", ev)
			}
			select {
			case s := <-seen:
				t.Fatalf("replayed on the native member after the first byte: %+v", s)
			default:
			}
			assertNoLeak(t, e, ev)
		})
	}
}
