package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

type phase3Routes struct {
	route ModelRoute
	keys  map[string]string
}

func (r *phase3Routes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || caller.ProjectID != "prj_x" || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	return r.route, nil
}

func (r *phase3Routes) ModelCredential(_ context.Context, _, _, accountID string) (modelgateway.Credential, error) {
	if v, ok := r.keys[accountID]; ok {
		return modelgateway.Credential{Value: v}, nil
	}
	return modelgateway.Credential{}, ErrCredentialDenied
}

// TestModelGatewayPhase3PIIMaskingAndRestoration verifies end-to-end rules-only PII masking
// (skipping historical thinking blocks), split-chunk SSE restoration, and zero PII/count leakage.
func TestModelGatewayPhase3PIIMaskingAndRestoration(t *testing.T) {
	var mu sync.Mutex
	var upstreamSawBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstreamSawBody = string(raw)
		mu.Unlock()
		// Find the email placeholder in the masked user message and echo it split across two deltas.
		idx := strings.Index(string(raw), "__OG_PII_EMAIL_")
		if idx < 0 {
			t.Errorf("expected masked email placeholder in upstream body: %s", string(raw))
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		end := strings.Index(string(raw)[idx+15:], "__")
		tok := string(raw)[idx : idx+15+end+2]
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_pii\",\"model\":\"claude-5\",\"usage\":{\"input_tokens\":50}}}\n\n"+
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Sent to "+tok[:12]+"\"}}\n\n"+
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\""+tok[12:]+" ok\"}}\n\n"+
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":12}}\n\n"+
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		)
	}))
	defer up.Close()

	base, _ := url.Parse(up.URL)
	e := newCredEnv(t, up, false)
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 4)}
	e.proxy.ModelGateway = &ModelGateway{
		Routes: &phase3Routes{
			route: ModelRoute{
				RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
				Members: []route.Member{{
					ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic,
					BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"},
				}},
				BaseURLs:   map[string]*url.URL{"mgw_1": base},
				PIIMasking: true,
			},
			keys: map[string]string{"mga_a": mgKeyA},
		},
		Plugins:     map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:    route.NewRegistry(route.Options{}),
		PIIRegistry: pii.NewRegistry(16),
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	prompt := `{"model":"claude-slug","stream":true,"max_tokens":64,"messages":[` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"Keep bob@history.example untouched"}]},` +
		`{"role":"user","content":"Email alice@secret.example and phone 13812345678"}]}`

	code, body := mgPost(t, e, "/m/anthropic/v1/messages", prompt)
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%s", code, body)
	}
	mu.Lock()
	saw := upstreamSawBody
	mu.Unlock()
	if strings.Contains(saw, "alice@secret.example") || strings.Contains(saw, "13812345678") {
		t.Fatalf("PII leaked to upstream: %s", saw)
	}
	if !strings.Contains(saw, "bob@history.example") {
		t.Fatalf("historical thinking block should not have been masked: %s", saw)
	}
	if !strings.Contains(body, "alice@secret.example") || strings.Contains(body, "__OG_PII_") {
		t.Fatalf("client did not receive restored PII: %s", body)
	}
	ev := nextEvent(t, sink)
	if strings.Contains(e.logs.String(), "alice@secret.example") || strings.Contains(e.logs.String(), "13812345678") {
		t.Fatalf("PII leaked into gateway logs: %s", e.logs.String())
	}
	if ev.InputTokens != 50 || ev.OutputTokens != 12 {
		t.Fatalf("unexpected usage event: %+v", ev)
	}
}

// TestModelGatewayPhase3ContentRoutingAndDecisionModel verifies rule routing, native-only
// decision model routing with independent billing, and D-085 continuation mutual exclusion.
func TestModelGatewayPhase3ContentRoutingAndDecisionModel(t *testing.T) {
	var mu sync.Mutex
	var gotModel, gotEffort string
	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model        string `json:"model"`
			OutputConfig struct {
				Effort string `json:"effort"`
			} `json:"output_config"`
		}
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		gotModel, gotEffort = req.Model, req.OutputConfig.Effort
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_main","model":"`+req.Model+`","content":[{"type":"text","text":"routed ok"}],"stop_reason":"end_turn","usage":{"input_tokens":40,"output_tokens":10}}`)
	}))
	defer mainSrv.Close()

	decisionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_dec","model":"claude-haiku","content":[{"type":"text","text":"{\"member_index\":1,\"reasoning_effort\":\"high\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":15,"output_tokens":5}}`)
	}))
	defer decisionSrv.Close()

	mainURL, _ := url.Parse(mainSrv.URL)
	decURL, _ := url.Parse(decisionSrv.URL)
	e := newCredEnv(t, mainSrv, false)
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 8)}

	hasTools := true
	rt := ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{
			{ProviderID: "mgw_fast", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-fast", Weight: 1, Accounts: []string{"mga_a"}},
			{ProviderID: "mgw_deep", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-deep", Weight: 1, Accounts: []string{"mga_b"}},
		},
		MemberIndexes:         []int{0, 1},
		BaseURLs:              map[string]*url.URL{"mgw_fast": mainURL, "mgw_deep": mainURL},
		ContentRoutingEnabled: true,
		ContentRouting: &domain.ContentRoutingPolicy{
			Rules: []domain.ContentRoutingRule{
				{Name: "tool-rule", HasTools: &hasTools, TargetMemberIndex: 1, ReasoningEffort: "medium"},
			},
			DecisionModel: &domain.DecisionModelConfig{
				ProviderID: "mgw_dec", BackendModel: "claude-haiku", Protocol: "anthropic", TimeoutMS: 2000,
			},
		},
		DecisionTarget: &DecisionTarget{
			ProviderID: "mgw_dec", BaseURL: decURL, Protocol: wire.Anthropic, BackendModel: "claude-haiku",
			Accounts: []string{"mga_dec"}, TimeoutMS: 2000,
		},
	}
	e.proxy.ModelGateway = &ModelGateway{
		Routes: &phase3Routes{
			route: rt,
			keys:  map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyB, "mga_dec": mgKeyA},
		},
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	// 1. Request matching tool-rule routes to member 1 with medium effort (zero decision model calls).
	code, _ := mgPost(t, e, "/m/anthropic/v1/messages", `{"model":"claude-slug","max_tokens":32,"tools":[{"name":"ls","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"list files"}]}`)
	if code != http.StatusOK {
		t.Fatalf("rule route failed: %d", code)
	}
	mu.Lock()
	m1, e1 := gotModel, gotEffort
	mu.Unlock()
	if m1 != "claude-deep" || e1 != "medium" {
		t.Fatalf("rule route: got model=%q effort=%q, want claude-deep/medium", m1, e1)
	}
	_ = nextEvent(t, sink)

	// 2. Request NOT matching tool-rule invokes native decision model -> billed independently -> routes to member 1 with high effort!
	code, _ = mgPost(t, e, "/m/anthropic/v1/messages", `{"model":"claude-slug","max_tokens":32,"messages":[{"role":"user","content":"design distributed consensus"}]}`)
	if code != http.StatusOK {
		t.Fatalf("decision route failed: %d", code)
	}
	mu.Lock()
	m2, e2 := gotModel, gotEffort
	mu.Unlock()
	if m2 != "claude-deep" || e2 != "high" {
		t.Fatalf("decision route: got model=%q effort=%q, want claude-deep/high", m2, e2)
	}
	evDecision := nextEvent(t, sink)
	evMain := nextEvent(t, sink)
	if evDecision.ProviderID != "mgw_dec" || evDecision.InputTokens != 15 || evDecision.OutputTokens != 5 {
		t.Fatalf("expected independent billing event for decision model, got %+v", evDecision)
	}
	if evMain.ProviderID != "mgw_deep" || evMain.InputTokens != 40 || evMain.OutputTokens != 10 {
		t.Fatalf("expected main billing event on mgw_deep, got %+v", evMain)
	}
}

type phase3Continuations struct {
	binding  ContinuationBinding
	route    ModelRoute
	recorded []ContinuationBinding
}

func (c *phase3Continuations) RecordContinuation(_ context.Context, _ ContinuationCaller, b ContinuationBinding) error {
	c.recorded = append(c.recorded, b)
	return nil
}

func (c *phase3Continuations) LookupContinuation(_ context.Context, _ ContinuationCaller, hash string, _ time.Time) (ContinuationBinding, error) {
	if hash == c.binding.ResponseHash {
		return c.binding, nil
	}
	return ContinuationBinding{}, ErrContinuationNotFound
}

func (c *phase3Continuations) ResolveContinuationRoute(_ context.Context, _ Upstream, _ string, _ ContinuationBinding) (ModelRoute, error) {
	return c.route, nil
}

func TestModelGatewayPhase3ContinuationMutualExclusion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_123","model":"gpt-5","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	e := newCredEnv(t, srv, false)
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 4)}
	conts := &phase3Continuations{
		binding: ContinuationBinding{
			ResponseHash: domain.ContinuationHash("resp_prev_1"),
			RouteGroupID: "mrg_1", RevisionID: "mrr_1", MemberIndex: 0, ProviderID: "mgw_1", AccountID: "mga_a",
		},
		route: ModelRoute{
			RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{{
				ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Responses,
				BackendModel: "gpt-5", Weight: 1, Accounts: []string{"mga_a"},
			}},
			BaseURLs:   map[string]*url.URL{"mgw_1": base},
			PIIMasking: true,
		},
	}
	e.proxy.ModelGateway = &ModelGateway{
		Routes: &phase3Routes{
			route: conts.route,
			keys:  map[string]string{"mga_a": mgKeyA},
		},
		Continuations: conts,
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:      route.NewRegistry(route.Options{}),
		PIIRegistry:   pii.NewRegistry(8),
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	// 1. Fresh stored Responses reply must NOT be bound when PIIMasking is enabled.
	code, _ := mgPost(t, e, "/m/responses/v1/responses", `{"model":"claude-slug","store":true,"input":"hello"}`)
	if code != http.StatusOK {
		t.Fatalf("fresh responses call failed: %d", code)
	}
	if len(conts.recorded) != 0 {
		t.Fatalf("must not record D-085 continuation binding when PII masking is active")
	}
	_ = nextEvent(t, sink)

	// 2. Request with previous_response_id must be rejected with 400 when PIIMasking is enabled.
	code, body := mgPost(t, e, "/m/responses/v1/responses", `{"model":"claude-slug","previous_response_id":"resp_prev_1","input":"continue"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "PII masking") {
		t.Fatalf("expected 400 conflict on continuation with PII masking, got code=%d body=%s", code, body)
	}
}
