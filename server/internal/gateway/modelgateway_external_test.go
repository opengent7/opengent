package gateway

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector/cliproxyapi/cliproxyapitest"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	cpaKey   = "sk-cpa-FAKE-INFERENCE-0003"
	cpaModel = "cpa-claude"
)

type mixedRoutes struct {
	native, cpa *url.URL
	cpaProtocol wire.Protocol
	cpaFirst    bool
	conversion  string
}

func (f *mixedRoutes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	nativeP, cpaP := int32(0), int32(1)
	if f.cpaFirst {
		nativeP, cpaP = 1, 0
	}
	return ModelRoute{
		RouteGroupID: "mrg_mix", RevisionID: "mrr_mix", Strategy: route.StrategyOrder,
		Members: []route.Member{
			{ProviderID: "mgw_newapi", PluginKey: "new-api", Protocol: wire.Anthropic, BackendModel: "x", ConnectionCredential: true},
			{ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-backend-5", Priority: nativeP, Accounts: []string{"mga_a"}},
			{ProviderID: "mgw_cpa", PluginKey: cliproxyapi.PluginKey, Conversion: f.conversion, Protocol: f.cpaProtocol, BackendModel: cpaModel, Priority: cpaP, ConnectionCredential: true},
		},
		BaseURLs: map[string]*url.URL{"mgw_1": f.native, "mgw_cpa": f.cpa, "mgw_newapi": f.cpa},
	}, nil
}

func (f *mixedRoutes) ModelCredential(_ context.Context, tenantID, providerID, accountID string) (modelgateway.Credential, error) {
	switch {
	case tenantID != "tnt_x":
	case providerID == "mgw_1" && accountID == "mga_a":
		return modelgateway.Credential{Value: mgKeyA}, nil
	case providerID == "mgw_cpa" && accountID == "":
		return modelgateway.Credential{Value: cpaKey}, nil
	}
	return modelgateway.Credential{}, ErrCredentialDenied
}

func newMixedEnv(t *testing.T, cpaProtocol wire.Protocol, cpaFirst bool, failNative bool) (*credEnv, *cliproxyapitest.Server, chan upstreamSeen, *fakeAttempts, *fakeUsageSink) {
	t.Helper()
	e, _, seen, sink := newModelGatewayEnv(t, wire.Anthropic, map[string]bool{mgKeyA: failNative})
	fake := cliproxyapitest.New(t, cliproxyapitest.Options{InferenceKeys: []string{cpaKey}, ManagementKey: "mgmt-SECRET_MANAGEMENT", Models: []string{cpaModel}})
	cpa, _ := url.Parse(fake.URL)
	nat := e.proxy.ModelGateway.Routes.(*fakeRoutes).base
	attempts := &fakeAttempts{}
	e.proxy.ModelGateway.Routes = &mixedRoutes{native: nat, cpa: cpa, cpaProtocol: cpaProtocol, cpaFirst: cpaFirst}
	e.proxy.ModelGateway.Plugins[cliproxyapi.PluginKey] = cliproxyapi.New(connector.Options{Logger: e.proxy.Logger})
	e.proxy.ModelGateway.Attempts = attempts
	t.Cleanup(func() {
		for _, r := range fake.Requests() {
			if strings.Contains(r.Path, "management") || r.XAPIKey != "" || strings.Contains(r.Authorization, "og-ph-") ||
				strings.Contains(r.Authorization, mgKeyA) {
				t.Errorf("CLIProxyAPI saw %+v", r)
			}
		}
	})
	return e, fake, seen, attempts, sink
}

func TestModelGatewayMixedGroupFailsOverToCLIProxyAPI(t *testing.T) {
	e, fake, seen, attempts, sink := newMixedEnv(t, wire.Anthropic, false, true)
	status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK || !strings.Contains(raw, "message_stop") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("status %d: %s", status, raw)
	}
	if s := <-seen; s.key != mgKeyA {
		t.Fatalf("native member not tried first: %+v", s)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("CLIProxyAPI requests %+v", reqs)
	}
	r := reqs[0]
	ev := nextEvent(t, sink)
	started, _ := attempts.snapshot()
	if len(started) != 2 || started[1].ProviderID != "mgw_cpa" || started[1].AccountID != "" || started[1].AttemptNo != 2 {
		t.Fatalf("attempts %+v", started)
	}
	if r.Path != "/v1/messages" || r.Authorization != "Bearer "+cpaKey || r.Model != cpaModel ||
		r.RequestID != ev.RequestID || r.AttemptID != started[1].AttemptID {
		t.Fatalf("CLIProxyAPI saw %+v (request %s)", r, ev.RequestID)
	}
	if ev.ProviderID != "mgw_cpa" || ev.AccountID != "" || ev.Status != "succeeded" || ev.UsageStatus != "complete" ||
		ev.InputTokens != 31 || ev.OutputTokens != 9 || ev.CacheReadTokens != 4 || ev.CacheWriteTokens != 2 ||
		ev.ServedModel != cpaModel || ev.BackendRequestID != "msg_CPAFAKE" || ev.RouteGroupID != "mrg_mix" {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e, ev, started)
	if strings.Contains(e.logs.String(), cpaKey) {
		t.Fatal("the CLIProxyAPI key leaked into the logs")
	}
}

func TestModelGatewayMixedGroupFailsOverFromCLIProxyAPI(t *testing.T) {
	for _, f := range []cliproxyapitest.Failure{cliproxyapitest.NoAuthAvailable(), cliproxyapitest.InvalidKey(), cliproxyapitest.RateLimited("5")} {
		e, fake, seen, _, sink := newMixedEnv(t, wire.Anthropic, true, false)
		fake.Fail(cpaModel, f)
		status, raw := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
		if status != http.StatusOK || strings.Contains(raw, "SECRET_UPSTREAM_ERROR") {
			t.Fatalf("%d: status %d: %s", f.Status, status, raw)
		}
		if s := <-seen; s.key != mgKeyA {
			t.Fatalf("native member not tried: %+v", s)
		}
		if ev := nextEvent(t, sink); ev.ProviderID != "mgw_1" || ev.AccountID != "mga_a" || ev.Status != "succeeded" {
			t.Fatalf("event %+v", ev)
		}
		if len(fake.Requests()) != 1 {
			t.Fatalf("CLIProxyAPI requests %+v", fake.Requests())
		}
		assertNoLeak(t, e)
	}

	e, fake, _, _, sink := newMixedEnv(t, wire.Anthropic, true, false)
	status, raw := mgPost(t, e, "/m/chat/v1/chat/completions",
		`{"model":"claude-slug","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`)
	if status != http.StatusOK || !strings.Contains(raw, "[DONE]") || !strings.Contains(raw, "SECRET_ANSWER_TEXT") {
		t.Fatalf("translated: %d %s", status, raw)
	}
	if r := fake.Requests(); len(r) != 1 || r[0].Path != "/v1/messages" {
		t.Fatalf("CLIProxyAPI saw %+v", r)
	}
	if ev := nextEvent(t, sink); ev.ProviderID != "mgw_cpa" || ev.InputTokens != 31 {
		t.Fatalf("event %+v", ev)
	}
	assertNoLeak(t, e)
}

func TestModelGatewayMixedGroupStreamFailureDoesNotSwitch(t *testing.T) {
	e, fake, seen, _, sink := newMixedEnv(t, wire.Anthropic, true, false)
	fake.Fail(cpaModel, cliproxyapitest.Failure{CutAfterFirstEvent: true})
	status, _ := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	ev := nextEvent(t, sink)
	if ev.ProviderID != "mgw_cpa" || ev.Status != "failed" || ev.ErrorClass != "upstream_stream" || ev.UsageStatus != "partial" {
		t.Fatalf("event %+v", ev)
	}
	select {
	case s := <-seen:
		t.Fatalf("replayed on the native member after the first byte: %+v", s)
	default:
	}
	assertNoLeak(t, e, ev)
}
