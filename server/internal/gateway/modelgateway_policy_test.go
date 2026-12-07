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
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func metricCounterVal(t *testing.T, reg *prometheus.Registry, name, mode, action string) float64 {
	t.Helper()
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, fam := range fams {
		if fam.GetName() != name {
			continue
		}
		for _, m := range fam.GetMetric() {
			var gotMode, gotAction string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "mode":
					gotMode = lp.GetValue()
				case "action":
					gotAction = lp.GetValue()
				}
			}
			if gotMode == mode && gotAction == action {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

var _ = (*dto.Metric)(nil)

func TestModelGatewayPolicyEnforceDenyAndAuditOnly(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":4}}`)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	reg := prometheus.NewRegistry()
	metrics := NewModelGatewayMetrics(clock.Real{})
	if err := metrics.Register(reg); err != nil {
		t.Fatal(err)
	}

	routes := &phase3Routes{
		route: ModelRoute{
			RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{{
				ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic,
				BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"},
			}},
			BaseURLs: map[string]*url.URL{"mgw_1": base},
			Policies: []domain.ModelGatewayPolicy{{
				ID: "mgpol_audit", Name: "observe-claude", Enabled: true, Priority: 10, Mode: domain.PolicyModeAuditOnly,
				Conditions: domain.ModelGatewayPolicyConditions{ModelSlugs: []string{"claude-*"}},
				Actions:    domain.ModelGatewayPolicyActions{Deny: true},
			}},
		},
		keys: map[string]string{"mga_a": mgKeyA},
	}

	e := newCredEnv(t, up, false)
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 8)}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:      routes,
		Plugins:     map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:    route.NewRegistry(route.Options{}),
		PIIRegistry: pii.NewRegistry(16),
		Metrics:     metrics,
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	reqBody := `{"model":"claude-slug","max_tokens":128,"messages":[{"role":"user","content":"secret prompt must never leak"}]}`
	// 1. audit_only must allow the request and increment audit_only counter.
	code, body := mgPost(t, e, "/m/anthropic/v1/messages", reqBody)
	if code != http.StatusOK {
		t.Fatalf("audit_only expected 200, got %d: %s", code, body)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", upstreamCalls.Load())
	}
	_ = nextEvent(t, sink)
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "audit_only", "deny"); v != 1 {
		t.Fatalf("audit_only deny metric=%v want 1", v)
	}

	// 2. Switch policy to enforce: must reject 403 POLICY_DENIED with zero upstream calls and zero prompt leakage.
	routes.route.Policies[0].Mode = domain.PolicyModeEnforce
	code, body = mgPost(t, e, "/m/anthropic/v1/messages", reqBody)
	if code != http.StatusForbidden || !strings.Contains(body, "POLICY_DENIED") {
		t.Fatalf("enforce deny expected 403 POLICY_DENIED, got %d: %s", code, body)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("enforce deny must not call upstream, got %d calls", upstreamCalls.Load())
	}
	if strings.Contains(body, "secret prompt") || strings.Contains(e.logs.String(), "secret prompt") {
		t.Fatalf("prompt text leaked into error or logs")
	}
	ev := nextEvent(t, sink)
	if ev.Status != domain.LLMStatusDenied || ev.ErrorClass != domain.LLMErrorDenied {
		t.Fatalf("unexpected ledger event on policy deny: %+v", ev)
	}
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "enforce", "deny"); v != 1 {
		t.Fatalf("enforce deny metric=%v want 1", v)
	}
}

func TestModelGatewayPolicyCapTokensEffortPreferProviderAndPII(t *testing.T) {
	var mu sync.Mutex
	var gotProvider, gotBody string
	makeSrv := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotProvider = name
			gotBody = string(raw)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_p","type":"message","role":"assistant","model":"claude-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`)
		}))
	}
	srvA := makeSrv("mgw_a")
	defer srvA.Close()
	srvB := makeSrv("mgw_b")
	defer srvB.Close()
	srvSmall := makeSrv("mgw_small")
	defer srvSmall.Close()

	baseA, _ := url.Parse(srvA.URL)
	baseB, _ := url.Parse(srvB.URL)
	baseSmall, _ := url.Parse(srvSmall.URL)

	cap512 := 512
	routes := &phase3Routes{
		route: ModelRoute{
			RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{
				{ProviderID: "mgw_a", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"}, ContextTokens: 200_000, ReasoningEffort: "low"},
				{ProviderID: "mgw_b", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_b"}, ContextTokens: 200_000},
				{ProviderID: "mgw_small", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_s"}, ContextTokens: 10},
			},
			BaseURLs: map[string]*url.URL{"mgw_a": baseA, "mgw_b": baseB, "mgw_small": baseSmall},
			// Tenant global PIIMasking is OFF, policy forces it ON!
			PIIMasking: false,
			Policies: []domain.ModelGatewayPolicy{{
				ID: "mgpol_guard", Name: "guardrail", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Conditions: domain.ModelGatewayPolicyConditions{Protocols: []string{domain.GatewayProtocolAnthropic}},
				Actions: domain.ModelGatewayPolicyActions{
					CapMaxTokens:        &cap512,
					SetReasoningEffort:  "high",
					PreferProviderIDs:   []string{"mgw_small", "mgw_b"}, // mgw_small is too small -> must pick mgw_b!
					RequirePIIRedaction: true,
				},
			}},
		},
		keys: map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyA, "mga_s": mgKeyA},
	}

	e := newCredEnv(t, srvA, false)
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 4)}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:      routes,
		Plugins:     map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:    route.NewRegistry(route.Options{}),
		PIIRegistry: pii.NewRegistry(16),
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	bodyIn := `{"model":"claude-slug","max_tokens":16000,"messages":[{"role":"user","content":"Please contact alice@policy.example about the deployment plan today"}]}`
	code, resp := mgPost(t, e, "/m/anthropic/v1/messages", bodyIn)
	if code != http.StatusOK {
		t.Fatalf("status=%d resp=%s", code, resp)
	}
	mu.Lock()
	prov, sent := gotProvider, gotBody
	mu.Unlock()
	if prov != "mgw_b" {
		t.Fatalf("expected RoomySplit-preserving provider mgw_b, got %q", prov)
	}
	if strings.Contains(sent, "alice@policy.example") || !strings.Contains(sent, "__OG_PII_EMAIL_") {
		t.Fatalf("policy RequirePIIRedaction did not mask email: %s", sent)
	}
	var parsed struct {
		MaxTokens    int `json:"max_tokens"`
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal([]byte(sent), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.MaxTokens != 512 {
		t.Fatalf("max_tokens=%d want 512", parsed.MaxTokens)
	}
	if parsed.OutputConfig.Effort != "high" {
		t.Fatalf("effort=%q want high", parsed.OutputConfig.Effort)
	}
}

type fakePolicyContinuations struct {
	route ModelRoute
}

func (f *fakePolicyContinuations) RecordContinuation(_ context.Context, _ ContinuationCaller, _ ContinuationBinding) error {
	return nil
}

func (f *fakePolicyContinuations) LookupContinuation(_ context.Context, _ ContinuationCaller, hash string, _ time.Time) (ContinuationBinding, error) {
	return ContinuationBinding{
		ResponseHash: hash,
		RouteGroupID: f.route.RouteGroupID,
		RevisionID:   f.route.RevisionID,
		ProviderID:   "mgw_1",
		AccountID:    "mga_a",
	}, nil
}

func (f *fakePolicyContinuations) ResolveContinuationRoute(_ context.Context, _ Upstream, _ string, _ ContinuationBinding) (ModelRoute, error) {
	return f.route, nil
}

func TestModelGatewayPolicyPIIRejectsContinuation(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when policy PII conflicts with continuation")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	rt := ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Responses,
			BackendModel: "gpt-5", Weight: 1, Accounts: []string{"mga_a"},
		}},
		BaseURLs: map[string]*url.URL{"mgw_1": base},
		Policies: []domain.ModelGatewayPolicy{{
			ID: "mgpol_pii", Name: "force-pii", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
			Actions: domain.ModelGatewayPolicyActions{RequirePIIRedaction: true},
		}},
	}
	e := newCredEnv(t, up, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:        &phase3Routes{route: rt, keys: map[string]string{"mga_a": mgKeyA}},
		Continuations: &fakePolicyContinuations{route: rt},
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:      route.NewRegistry(route.Options{}),
		PIIRegistry:   pii.NewRegistry(16),
	}
	e.proxy.Clock = clock.Real{}

	code, body := mgPost(t, e, "/m/responses/v1/responses", `{"model":"claude-slug","previous_response_id":"resp_abc1234567890","input":"continue"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, "CONTINUATION_UNSUPPORTED") {
		t.Fatalf("expected 400 CONTINUATION_UNSUPPORTED, got %d: %s", code, body)
	}
}

func TestModelGatewayPolicyContentConditionRequiresTenantOptIn(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_c","type":"message","role":"assistant","model":"claude-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	hasTools := true
	routes := &phase3Routes{
		route: ModelRoute{
			RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{{
				ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic,
				BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"},
			}},
			BaseURLs:              map[string]*url.URL{"mgw_1": base},
			ContentRoutingEnabled: false,
			Policies: []domain.ModelGatewayPolicy{{
				ID: "mgpol_tools", Name: "deny-tools", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Conditions: domain.ModelGatewayPolicyConditions{HasTools: &hasTools},
				Actions:    domain.ModelGatewayPolicyActions{Deny: true},
			}},
		},
		keys: map[string]string{"mga_a": mgKeyA},
	}

	e := newCredEnv(t, up, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   routes,
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
	}
	e.proxy.Clock = clock.Real{}

	bodyWithTools := `{"model":"claude-slug","max_tokens":32,"tools":[{"name":"shell","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"run"}]}`
	// Opt-in disabled: content-shape rule must NOT fire.
	code, _ := mgPost(t, e, "/m/anthropic/v1/messages", bodyWithTools)
	if code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("expected 200 when ContentRoutingEnabled=false, got code=%d calls=%d", code, calls.Load())
	}

	// Opt-in enabled: content-shape rule MUST deny pre-dispatch.
	routes.route.ContentRoutingEnabled = true
	code, resp := mgPost(t, e, "/m/anthropic/v1/messages", bodyWithTools)
	if code != http.StatusForbidden || !strings.Contains(resp, "POLICY_DENIED") || calls.Load() != 1 {
		t.Fatalf("expected 403 POLICY_DENIED when ContentRoutingEnabled=true, got code=%d calls=%d body=%s", code, calls.Load(), resp)
	}

	// Regression (P2-9): float max_tokens + server-side tool must still trigger has_tools deny on passthrough.
	floatTools := `{"model":"claude-slug","max_tokens":1024.0,"tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"search"}]}`
	code, resp = mgPost(t, e, "/m/anthropic/v1/messages", floatTools)
	if code != http.StatusForbidden || !strings.Contains(resp, "POLICY_DENIED") || calls.Load() != 1 {
		t.Fatalf("expected float max_tokens + server tool denied, got code=%d calls=%d body=%s", code, calls.Load(), resp)
	}
}

func TestModelGatewayPolicyNonInferencePathsUnmutated(t *testing.T) {
	var mu sync.Mutex
	var gotBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":12}`)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	cap512 := 512
	reg := prometheus.NewRegistry()
	metrics := NewModelGatewayMetrics(clock.Real{})
	if err := metrics.Register(reg); err != nil {
		t.Fatal(err)
	}
	routes := &phase3Routes{
		route: ModelRoute{
			RouteGroupID: "mrg_1", ModelSlug: "claude-slug", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{{
				ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Anthropic,
				BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"}, ReasoningEffort: "high",
			}},
			BaseURLs: map[string]*url.URL{"mgw_1": base},
			Policies: []domain.ModelGatewayPolicy{{
				ID: "mgpol_cap", Name: "cap-and-effort", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: &cap512, SetReasoningEffort: "low"},
			}},
		},
		keys: map[string]string{"mga_a": mgKeyA},
	}
	e := newCredEnv(t, up, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   routes,
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
		Metrics:  metrics,
	}
	e.proxy.Clock = clock.Real{}

	code, body := mgPost(t, e, "/m/anthropic/v1/messages/count_tokens", `{"model":"claude-slug","messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusOK {
		t.Fatalf("count_tokens expected 200, got %d: %s", code, body)
	}
	mu.Lock()
	sent := gotBody
	mu.Unlock()
	if strings.Contains(sent, "max_tokens") || strings.Contains(sent, "output_config") {
		t.Fatalf("count_tokens body must not receive max_tokens or output_config (even with member ReasoningEffort): %s", sent)
	}
	// Non-inference path must NOT record unapplied cap_max_tokens or set_reasoning_effort metrics.
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "enforce", "cap_max_tokens"); v != 0 {
		t.Fatalf("count_tokens must not increment cap_max_tokens metric, got %v", v)
	}
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "enforce", "set_reasoning_effort"); v != 0 {
		t.Fatalf("count_tokens must not increment set_reasoning_effort metric, got %v", v)
	}
}

func TestModelGatewayPolicyContinuationEffortModelSlugAndContentConflict(t *testing.T) {
	var mu sync.Mutex
	var gotBody string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_next","status":"completed","model":"gpt-5","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":3}}`)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	// 1. Continuation must match route group ModelSlug (even when client sends mismatched model under ignore policy)
	//    AND must enforce SetReasoningEffort.
	rt := ModelRoute{
		RouteGroupID: "mrg_1", ModelSlug: "gpt-5-prod", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Responses,
			BackendModel: "gpt-5", Weight: 1, Accounts: []string{"mga_a"},
		}},
		BaseURLs: map[string]*url.URL{"mgw_1": base},
		Policies: []domain.ModelGatewayPolicy{{
			ID: "mgpol_eff", Name: "effort-cap", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{ModelSlugs: []string{"gpt-5-*"}},
			Actions:    domain.ModelGatewayPolicyActions{SetReasoningEffort: "low"},
		}},
	}
	e := newCredEnv(t, up, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:        &phase3Routes{route: rt, keys: map[string]string{"mga_a": mgKeyA}},
		Continuations: &fakePolicyContinuations{route: rt},
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:      route.NewRegistry(route.Options{}),
	}
	e.proxy.Clock = clock.Real{}

	// Client sends arbitrary "model":"bypass-attempt" (simulating continuation_model_mismatch=ignore),
	// yet route group ModelSlug is "gpt-5-prod", so policy MUST match and force reasoning.effort="low"!
	code, resp := mgPost(t, e, "/m/responses/v1/responses", `{"model":"bypass-attempt","previous_response_id":"resp_abc1234567890","reasoning":{"effort":"xhigh"},"input":"continue"}`)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", code, resp)
	}
	mu.Lock()
	sent := gotBody
	mu.Unlock()
	if !strings.Contains(sent, `"effort":"low"`) {
		t.Fatalf("continuation did not enforce SetReasoningEffort via rt.ModelSlug: %s", sent)
	}

	// 2. Active enforced content-inspection policy must fail closed with 400 CONTINUATION_UNSUPPORTED on continuations.
	hasTools := true
	rt.ContentRoutingEnabled = true
	rt.Policies = []domain.ModelGatewayPolicy{{
		ID: "mgpol_c", Name: "deny-tools", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
		Conditions: domain.ModelGatewayPolicyConditions{HasTools: &hasTools},
		Actions:    domain.ModelGatewayPolicyActions{Deny: true},
	}}
	e.proxy.ModelGateway.Continuations = &fakePolicyContinuations{route: rt}
	code, resp = mgPost(t, e, "/m/responses/v1/responses", `{"model":"gpt-5-prod","previous_response_id":"resp_abc1234567890","input":"continue"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp, "CONTINUATION_UNSUPPORTED") {
		t.Fatalf("enforced content policy must reject continuation with 400 CONTINUATION_UNSUPPORTED, got %d: %s", code, resp)
	}

	// 3. audit_only content-inspection policy must NOT reject continuations!
	rt.Policies[0].Mode = domain.PolicyModeAuditOnly
	e.proxy.ModelGateway.Continuations = &fakePolicyContinuations{route: rt}
	code, resp = mgPost(t, e, "/m/responses/v1/responses", `{"model":"gpt-5-prod","previous_response_id":"resp_abc1234567890","input":"continue"}`)
	if code != http.StatusOK {
		t.Fatalf("audit_only content policy must not break continuation, got %d: %s", code, resp)
	}
}

func TestModelGatewayPolicyMetricsNoDoubleCountAndCooldownRespected(t *testing.T) {
	var hitA, hitB atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_a","type":"message","role":"assistant","model":"claude-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_b","type":"message","role":"assistant","model":"claude-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer srvB.Close()
	baseA, _ := url.Parse(srvA.URL)
	baseB, _ := url.Parse(srvB.URL)

	reg := prometheus.NewRegistry()
	metrics := NewModelGatewayMetrics(clock.Real{})
	if err := metrics.Register(reg); err != nil {
		t.Fatal(err)
	}
	routeReg := route.NewRegistry(route.Options{})
	// Put mgw_a/mga_a into auth cooldown!
	candA := route.Candidate{ProviderID: "mgw_a", AccountID: "mga_a", Protocol: wire.Anthropic}
	routeReg.Tenant("tnt_x").Failed(candA, modelgateway.ErrorAuth, 0)

	cap512 := 512
	routes := &phase3Routes{
		route: ModelRoute{
			RouteGroupID: "mrg_1", ModelSlug: "claude-slug", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
			Members: []route.Member{
				{ProviderID: "mgw_a", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_a"}},
				{ProviderID: "mgw_b", PluginKey: native.PluginKey, Protocol: wire.Anthropic, BackendModel: "claude-5", Weight: 1, Accounts: []string{"mga_b"}},
			},
			BaseURLs: map[string]*url.URL{"mgw_a": baseA, "mgw_b": baseB},
			Policies: []domain.ModelGatewayPolicy{{
				ID: "mgpol_pref", Name: "prefer-a", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{PreferProviderIDs: []string{"mgw_a"}},
			}},
		},
		keys: map[string]string{"mga_a": mgKeyA, "mga_b": mgKeyA},
	}

	e := newCredEnv(t, srvA, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   routes,
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: routeReg,
		Metrics:  metrics,
	}
	e.proxy.Clock = clock.Real{}

	// 1. Cooling mgw_a must NOT be promoted ahead of healthy mgw_b!
	code, resp := mgPost(t, e, "/m/anthropic/v1/messages", `{"model":"claude-slug","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusOK || hitA.Load() != 0 || hitB.Load() != 1 {
		t.Fatalf("expected healthy mgw_b called without hammering cooling mgw_a: code=%d hitA=%d hitB=%d resp=%s", code, hitA.Load(), hitB.Load(), resp)
	}

	// 2. Multi-deny + cleared earlier mutation: deny counter must increment by 1, cleared cap_max_tokens by 0!
	routes.route.Policies = []domain.ModelGatewayPolicy{
		{ID: "mgpol_cap", Name: "cap", Enabled: true, Priority: 5, Mode: domain.PolicyModeEnforce, Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: &cap512}},
		{ID: "mgpol_d1", Name: "deny1", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce, Actions: domain.ModelGatewayPolicyActions{Deny: true}},
		{ID: "mgpol_d2", Name: "deny2", Enabled: true, Priority: 20, Mode: domain.PolicyModeEnforce, Actions: domain.ModelGatewayPolicyActions{Deny: true}},
	}
	code, _ = mgPost(t, e, "/m/anthropic/v1/messages", `{"model":"claude-slug","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", code)
	}
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "enforce", "deny"); v != 1 {
		t.Fatalf("enforce deny metric=%v want 1", v)
	}
	if v := metricCounterVal(t, reg, "opengent_model_gateway_policy_evaluations_total", "enforce", "cap_max_tokens"); v != 0 {
		t.Fatalf("cleared enforce cap_max_tokens metric=%v want 0", v)
	}
}

func TestModelGatewayRejectsAmbiguousKeysAndResponsesToolSearchOutput(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_ok","status":"completed","model":"gpt-5","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":2}}`)
	}))
	defer up.Close()
	base, _ := url.Parse(up.URL)

	hasTools := true
	rt := ModelRoute{
		RouteGroupID: "mrg_1", ModelSlug: "gpt-5-prod", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: wire.Responses,
			BackendModel: "gpt-5", Weight: 1, Accounts: []string{"mga_a"},
		}},
		BaseURLs:              map[string]*url.URL{"mgw_1": base},
		ContentRoutingEnabled: true,
		Policies: []domain.ModelGatewayPolicy{{
			ID: "mgpol_tools", Name: "deny-tools", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{HasTools: &hasTools},
			Actions:    domain.ModelGatewayPolicyActions{Deny: true},
		}},
	}
	e := newCredEnv(t, up, false)
	e.proxy.ModelGateway = &ModelGateway{
		Routes:        &phase3Routes{route: rt, keys: map[string]string{"mga_a": mgKeyA}},
		Continuations: &fakePolicyContinuations{route: rt},
		Plugins:       map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry:      route.NewRegistry(route.Options{}),
	}
	e.proxy.Clock = clock.Real{}

	// 1. Duplicate / folded JSON keys must fail closed with 400 INVALID_ARGUMENT before reaching policy or upstream.
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{
			name: "duplicate stream with case fold",
			path: "/m/responses/v1/responses",
			body: `{"model":"gpt-5-prod","stream":true,"STREAM":false,"input":"hi"}`,
		},
		{
			name: "duplicate previous_response_id with case fold",
			path: "/m/responses/v1/responses",
			body: `{"model":"gpt-5-prod","previous_response_id":"resp_1","PREVIOUS_RESPONSE_ID":"","input":"hi"}`,
		},
		{
			name: "duplicate max_tokens with trailing null",
			path: "/m/chat/v1/chat/completions",
			body: `{"model":"gpt-5-prod","max_tokens":10,"max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "conflicting type and TYPE in content block",
			path: "/m/anthropic/v1/messages",
			body: `{"model":"gpt-5-prod","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","TYPE":"thinking","text":"alice@corp.example"}]}]}`,
		},
	} {
		code, resp := mgPost(t, e, tc.path, tc.body)
		if code != http.StatusBadRequest || !strings.Contains(resp, "INVALID_ARGUMENT") {
			t.Fatalf("%s: expected 400 INVALID_ARGUMENT, got %d: %s", tc.name, code, resp)
		}
	}

	// 2. Responses tool_search_output carrying tools must trigger has_tools=true deny policy (403 POLICY_DENIED).
	code, resp := mgPost(t, e, "/m/responses/v1/responses", `{"model":"claude-slug","input":[{"type":"tool_search_output","call_id":"c1","tools":[{"type":"function","name":"exec"}]}]}`)
	if code != http.StatusForbidden || !strings.Contains(resp, "POLICY_DENIED") {
		t.Fatalf("tool_search_output must trigger 403 POLICY_DENIED, got %d: %s", code, resp)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls across rejected/denied requests, got %d", upstreamCalls.Load())
	}
}
