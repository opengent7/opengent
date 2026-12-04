package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

type phase2Routes struct {
	base      *url.URL
	protocol  wire.Protocol
	loopGuard bool
}

func (r *phase2Routes) ResolveModelRoute(_ context.Context, caller Upstream, model string) (ModelRoute, error) {
	if caller.TenantID != "tnt_x" || caller.ProjectID != "prj_x" || model != "claude-slug" {
		return ModelRoute{}, ErrModelRouteNotFound
	}
	return ModelRoute{
		RouteGroupID: "mrg_1", RevisionID: "mrr_1", Strategy: route.StrategyOrder,
		Members: []route.Member{{
			ProviderID: "mgw_1", PluginKey: native.PluginKey, Protocol: r.protocol, BackendModel: "claude-backend-5",
			Weight: 1, Accounts: []string{"mga_a", "mga_b"},
		}},
		BaseURLs:  map[string]*url.URL{"mgw_1": r.base},
		LoopGuard: r.loopGuard,
	}, nil
}

func (r *phase2Routes) ModelCredential(_ context.Context, _, _, accountID string) (modelgateway.Credential, error) {
	if accountID == "mga_a" {
		return modelgateway.Credential{Value: mgKeyA}, nil
	}
	return modelgateway.Credential{Value: mgKeyB}, nil
}

// TestModelGatewayPhase2MetadataAndFailover verifies:
//   - Pre-first-byte empty reply on candidate 1 fails over cleanly to candidate 2
//   - Native upstream request-id header is persisted to FinalAttempt.BackendTraceID (D-076/D-122)
//   - usage.server_tool_use.web_search_requests is persisted to ModelRequestEvent.WebSearchRequests
func TestModelGatewayPhase2MetadataAndFailover(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") == mgKeyA {
			// Candidate 1 returns an immediate empty stream before first byte.
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("request-id", "req_empty_a")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
			return
		}
		// Candidate 2 succeeds with request-id and native server_tool_use.web_search_requests.
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_ok_b_987")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ws_ok\",\"model\":\"claude-backend-5\",\"usage\":{\"input_tokens\":210}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\n" +
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":35,\"server_tool_use\":{\"web_search_requests\":2}}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		))
	}))
	defer up.Close()

	e := newCredEnv(t, up, false)
	base, _ := url.Parse(up.URL)
	attempts := &fakeAttempts{}
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 4)}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   &phase2Routes{base: base, protocol: wire.Anthropic},
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
		Attempts: attempts,
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	code, body := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if code != http.StatusOK || !strings.Contains(body, `"answer"`) {
		t.Fatalf("status=%d body=%s", code, body)
	}
	ev := nextEvent(t, sink)
	if ev.Status != domain.LLMStatusSucceeded || ev.ErrorClass != domain.LLMErrorNone {
		t.Fatalf("unexpected event outcome: %+v", ev)
	}
	if ev.AccountID != "mga_b" || ev.InputTokens != 210 || ev.OutputTokens != 35 || ev.WebSearchRequests != 2 {
		t.Fatalf("unexpected usage billing: %+v", ev)
	}
	if ev.FinalAttempt == nil || ev.FinalAttempt.BackendTraceID != "req_ok_b_987" {
		t.Fatalf("expected final attempt trace id req_ok_b_987, got %+v", ev.FinalAttempt)
	}
	attempts.mu.Lock()
	startedCount := len(attempts.started)
	finishedCount := len(attempts.finished)
	var firstTrace string
	if finishedCount > 0 {
		firstTrace = attempts.finished[0].BackendTraceID
	}
	attempts.mu.Unlock()
	if startedCount != 2 || finishedCount != 1 || firstTrace != "req_empty_a" {
		t.Fatalf("expected 2 started attempts and 1 closed failover attempt (trace=%q), got started=%d finished=%d",
			firstTrace, startedCount, finishedCount)
	}
	assertNoLeak(t, e, ev)
}

// TestModelGatewayPhase2LoopGuardLedger verifies that when LoopGuard is enabled on the tenant route,
// a runaway loop terminates with status=failed, error_class=loop_detected, partial token billing
// preserved, and zero reply text leaked into logs or events.
func TestModelGatewayPhase2LoopGuardLedger(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("x-request-id", "req_loop_xid_1")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_lg\",\"model\":\"claude-backend-5\",\"usage\":{\"input_tokens\":320}}}\n\n"))
		_, _ = w.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		phrases := []string{"Now.\\n", "Writing.\\n", "SECRET_LOOP_TEXT.\\n", "Go.\\n"}
		for i := 0; i < 400; i++ {
			_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + phrases[i%len(phrases)] + "\"}}\n\n"))
		}
		<-r.Context().Done()
	}))
	defer up.Close()

	e := newCredEnv(t, up, false)
	base, _ := url.Parse(up.URL)
	attempts := &fakeAttempts{}
	sink := &fakeUsageSink{events: make(chan ModelRequestEvent, 4)}
	e.proxy.ModelGateway = &ModelGateway{
		Routes:   &phase2Routes{base: base, protocol: wire.Anthropic, loopGuard: true},
		Plugins:  map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Logger: e.proxy.Logger})},
		Registry: route.NewRegistry(route.Options{}),
		Attempts: attempts,
	}
	e.proxy.Usage, e.proxy.Clock = sink, clock.Real{}

	code, body := mgPost(t, e, "/m/anthropic/v1/messages", mgPrompt)
	if code != http.StatusOK || !strings.Contains(body, "repetition loop") {
		t.Fatalf("status=%d body=%s", code, body)
	}
	ev := nextEvent(t, sink)
	if ev.Status != domain.LLMStatusFailed || ev.ErrorClass != domain.LLMErrorLoopDetected {
		t.Fatalf("expected failed/loop_detected, got status=%s error_class=%s", ev.Status, ev.ErrorClass)
	}
	if ev.UsageStatus != domain.LLMUsagePartial || ev.InputTokens != 320 {
		t.Fatalf("expected partial usage with 320 input tokens billed, got %+v", ev)
	}
	if ev.FinalAttempt == nil || ev.FinalAttempt.ErrorClass != domain.LLMErrorLoopDetected || ev.FinalAttempt.BackendTraceID != "req_loop_xid_1" {
		t.Fatalf("unexpected final attempt: %+v", ev.FinalAttempt)
	}
	assertNoLeak(t, e, ev)
}
