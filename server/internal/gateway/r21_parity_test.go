package gateway

import (
	"bytes"
	"context"
	"fmt"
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
	"github.com/opengent7/opengent/server/internal/modelgateway/contentroute"
	"github.com/opengent7/opengent/server/internal/modelgateway/native"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func TestR21ContentRoutingMaxLastUserBytes(t *testing.T) {
	bTrue := true
	cases := []struct {
		name string
		rt   ModelRoute
		want int
	}{
		{
			name: "metadata only without decision target skips decoding",
			rt: ModelRoute{
				ContentRouting: &domain.ContentRoutingPolicy{
					Rules: []domain.ContentRoutingRule{{Name: "tools", HasTools: &bTrue, TargetMemberIndex: 1}},
				},
			},
			want: 0,
		},
		{
			name: "metadata only with decision target caps at MaxDecisionExcerptBytes",
			rt: ModelRoute{
				ContentRouting: &domain.ContentRoutingPolicy{
					Rules: []domain.ContentRoutingRule{{Name: "tools", HasTools: &bTrue, TargetMemberIndex: 1}},
				},
				DecisionTarget: &DecisionTarget{ProviderID: "p_dec"},
			},
			want: contentroute.MaxDecisionExcerptBytes,
		},
		{
			name: "empty rules with decision target caps at MaxDecisionExcerptBytes",
			rt: ModelRoute{
				ContentRouting: &domain.ContentRoutingPolicy{
					DecisionModel: &domain.DecisionModelConfig{ProviderID: "p_dec"},
				},
				DecisionTarget: &DecisionTarget{ProviderID: "p_dec"},
			},
			want: contentroute.MaxDecisionExcerptBytes,
		},
		{
			name: "keyword rule without decision target is unlimited",
			rt: ModelRoute{
				ContentRouting: &domain.ContentRoutingPolicy{
					Rules: []domain.ContentRoutingRule{
						{Name: "tools", HasTools: &bTrue, TargetMemberIndex: 1},
						{Name: "kw", Keywords: []string{"needle"}, TargetMemberIndex: 0},
					},
				},
			},
			want: -1,
		},
		{
			name: "keyword rule with decision target is unlimited",
			rt: ModelRoute{
				ContentRouting: &domain.ContentRoutingPolicy{
					Rules: []domain.ContentRoutingRule{
						{Name: "kw", Keywords: []string{"needle"}, TargetMemberIndex: 0},
					},
				},
				DecisionTarget: &DecisionTarget{ProviderID: "p_dec"},
			},
			want: -1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := contentRoutingMaxLastUserBytes(tc.rt); got != tc.want {
				t.Fatalf("contentRoutingMaxLastUserBytes=%d want %d", got, tc.want)
			}
		})
	}
}

func TestR21ApplyContentRoutingKeywordAndDecisionExcerptParity(t *testing.T) {
	t.Run("keyword beyond 64KB still matches across protocols", func(t *testing.T) {
		longText := strings.Repeat("ordinary prompt text ", 4000) + "UNIQUE_DEEP_NEEDLE"
		rt := ModelRoute{
			RouteGroupID:          "mrg_kw",
			RevisionID:            "mrr_kw",
			MemberIndexes:         []int{0, 1},
			ContentRoutingEnabled: true,
			ContentRouting: &domain.ContentRoutingPolicy{
				Rules: []domain.ContentRoutingRule{
					{ID: "r_kw", Name: "deep-kw", Keywords: []string{"unique_deep_needle"}, TargetMemberIndex: 1},
				},
			},
		}
		ordered := []route.Candidate{
			{Member: 0, ProviderID: "p0", AccountID: "a0"},
			{Member: 1, ProviderID: "p1", AccountID: "a1"},
		}
		g := &ModelGateway{}
		bodies := map[wire.Protocol][]byte{
			wire.Chat:      []byte(fmt.Sprintf(`{"model":"gpt-5","messages":[{"role":"user","content":%q}]}`, longText)),
			wire.Anthropic: []byte(fmt.Sprintf(`{"model":"claude","messages":[{"role":"user","content":[{"type":"text","text":%q}]}]}`, longText)),
			wire.Responses: []byte(fmt.Sprintf(`{"model":"gpt-5","input":[{"role":"user","content":[{"type":"input_text","text":%q}]}]}`, longText)),
			wire.Gemini:    []byte(fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, longText)),
		}
		for proto, body := range bodies {
			obj, ok := wire.ParseTopLevelObject(body)
			if !ok {
				t.Fatalf("proto=%s parse failed", proto)
			}
			for _, fields := range [][]wire.TopLevelField{obj.Fields, nil} {
				next, _, outcome, _ := g.applyContentRoutingWithFeatures(
					context.Background(), nil, nil, proto, ModelCaller{}, rt, ordered, body, 1024, nil, fields,
				)
				if len(next) != 2 || next[0].Member != 1 || outcome.RuleID != "r_kw" {
					t.Fatalf("proto=%s fields=%v: got next=%+v outcome=%+v", proto, fields != nil, next, outcome)
				}
			}
		}
	})

	t.Run("decision model receives exact UTF-8 boundary excerpt", func(t *testing.T) {
		var capturedReq []byte
		decSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			capturedReq, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_d","type":"message","content":[{"type":"text","text":"{\"member_index\":1,\"reasoning_effort\":\"high\",\"confidence\":\"high\"}"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
		}))
		defer decSrv.Close()

		decURL, _ := url.Parse(decSrv.URL)
		utf8Text := strings.Repeat("a", contentroute.MaxDecisionExcerptBytes-2) + "中😀" + strings.Repeat("tail", 500)
		reqBody := []byte(fmt.Sprintf(`{"model":"claude","messages":[{"role":"user","content":[{"type":"text","text":%q}]}]}`, utf8Text))
		obj, ok := wire.ParseTopLevelObject(reqBody)
		if !ok {
			t.Fatal("parse failed")
		}

		bTrue := true
		rt := ModelRoute{
			RouteGroupID:          "mrg_dec",
			RevisionID:            "mrr_dec",
			Members:               []route.Member{{ProviderID: "p0"}, {ProviderID: "p1"}},
			MemberIndexes:         []int{0, 1},
			ContentRoutingEnabled: true,
			ContentRouting: &domain.ContentRoutingPolicy{
				Rules: []domain.ContentRoutingRule{{Name: "tools", HasTools: &bTrue, TargetMemberIndex: 0}},
				DecisionModel: &domain.DecisionModelConfig{
					ProviderID: "p_dec", BackendModel: "claude-haiku", Protocol: "anthropic", TimeoutMS: 2000,
				},
			},
			DecisionTarget: &DecisionTarget{
				ProviderID: "p_dec", BaseURL: decURL, Protocol: wire.Anthropic, BackendModel: "claude-haiku",
				Accounts: []string{"acc_dec"}, TimeoutMS: 2000, Hints: []string{"fast", "deep"},
			},
		}
		g := &ModelGateway{
			Routes:  &r21CredStore{creds: map[string]string{"acc_dec": "sk-test-decision-1234567890"}},
			Plugins: map[string]modelgateway.Plugin{native.PluginKey: native.New(native.Options{Client: decSrv.Client(), Clock: clock.Real{}})},
		}
		proxy := &CredentialProxy{Clock: clock.Real{}}
		ordered := []route.Candidate{
			{Member: 0, ProviderID: "p0", AccountID: "a0"},
			{Member: 1, ProviderID: "p1", AccountID: "a1"},
		}
		req := httptest.NewRequest(http.MethodPost, "/m/anthropic/v1/messages", nil)
		next, _, outcome, effortApplied := g.applyContentRoutingWithFeatures(
			context.Background(), proxy, req, wire.Anthropic, ModelCaller{Upstream: Upstream{TenantID: "tnt_1"}}, rt, ordered, reqBody, 256, nil, obj.Fields,
		)
		if len(next) != 2 || next[0].Member != 1 || outcome.Source != "decision_model" || !effortApplied {
			t.Fatalf("unexpected decision route: next=%+v outcome=%+v effort=%v", next, outcome, effortApplied)
		}
		wantFeat := contentroute.ExtractFeatures(wire.Anthropic, reqBody)
		wantReq := contentroute.BuildDecisionRequest(wire.Anthropic, "claude-haiku", wantFeat, 2, []string{"fast", "deep"})
		if !bytes.Equal(capturedReq, wantReq) {
			t.Fatalf("decision request mismatch:\n got=%s\nwant=%s", string(capturedReq), string(wantReq))
		}
	})
}

type r21CredStore struct {
	creds map[string]string
}

func (s *r21CredStore) ResolveModelRoute(context.Context, Upstream, string) (ModelRoute, error) {
	return ModelRoute{}, nil
}

func (s *r21CredStore) ModelCredential(_ context.Context, _, _, accountID string) (modelgateway.Credential, error) {
	return modelgateway.Credential{Header: native.HeaderAPIKey, Value: s.creds[accountID]}, nil
}

type r21D129RouteWrapper struct {
	ModelRouteResolver
	d129 domain.EffectiveModelGatewayD129
}

func (w r21D129RouteWrapper) ResolveModelRoute(ctx context.Context, caller Upstream, model string) (ModelRoute, error) {
	rt, err := w.ModelRouteResolver.ResolveModelRoute(ctx, caller, model)
	if err != nil {
		return ModelRoute{}, err
	}
	rt.D129 = w.d129
	return rt, nil
}

type r21EvalSink func(context.Context, EvalTrialPayloadEvent) (bool, error)

func (f r21EvalSink) RecordEvalTrialPayload(ctx context.Context, ev EvalTrialPayloadEvent) (bool, error) {
	return f(ctx, ev)
}

func TestR21BodyCaptureAndEvalCaptureReuseScrubbedPreview(t *testing.T) {
	t.Parallel()

	e, _, usage := attemptEnv(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"msg_r21","type":"message","role":"assistant","content":[{"type":"text","text":"reply with sk-ant-secret1234567890"}],"usage":{"input_tokens":5,"output_tokens":3}}`)
	})

	e.proxy.ModelGateway.Routes = r21D129RouteWrapper{
		ModelRouteResolver: e.proxy.ModelGateway.Routes,
		d129: domain.EffectiveModelGatewayD129{
			BodyCapture:                true,
			EvalBodyCapture:            true,
			BodyCaptureMaxBytes:        4096,
			BodyCaptureRetentionDays:   7,
			PlatformBodyCaptureEpoch:   11,
			TenantBodyCaptureEpoch:     12,
			TenantEvalBodyCaptureEpoch: 13,
		},
	}

	e.proxy.ModelGateway.EphemeralLeases = &staticLeaseResolver{
		lease: &EphemeralLeaseBinding{
			OwnerKind:        domain.EphemeralOwnerAgentEval,
			OwnerRefID:       "evt_r21_1",
			SuiteID:          "evs_r21_1",
			RunID:            "evr_r21_1",
			TrialID:          "evt_r21_1",
			CaptureEnabled:   true,
			EvalCaptureEpoch: 14,
		},
	}

	var (
		mu       sync.Mutex
		captured EvalTrialPayloadEvent
		gotEval  bool
	)
	e.proxy.ModelGateway.EvalPayloads = r21EvalSink(func(_ context.Context, ev EvalTrialPayloadEvent) (bool, error) {
		mu.Lock()
		captured = ev
		gotEval = true
		mu.Unlock()
		return true, nil
	})

	reqBody := `{"model":"claude-slug","max_tokens":16,"messages":[{"role":"user","content":"prompt with sk-proj-secret1234567890"}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		e.srv.URL+"/m/anthropic/v1/messages", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var ev ModelRequestEvent
	select {
	case ev = <-usage.events:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for usage event")
	}

	mu.Lock()
	defer mu.Unlock()
	if !gotEval {
		t.Fatal("expected eval payload sink to be called")
	}
	if ev.Payload == nil {
		t.Fatal("expected body capture payload on usage event")
	}
	if ev.Payload.RequestBodyPreview != captured.RequestBody {
		t.Fatalf("request preview mismatch: body=%q eval=%q", ev.Payload.RequestBodyPreview, captured.RequestBody)
	}
	if ev.Payload.ResponseBodyPreview != captured.ResponseBody {
		t.Fatalf("response preview mismatch: body=%q eval=%q", ev.Payload.ResponseBodyPreview, captured.ResponseBody)
	}
	if strings.Contains(captured.RequestBody, "sk-proj-secret1234567890") || strings.Contains(captured.ResponseBody, "sk-ant-secret1234567890") {
		t.Fatalf("secrets leaked: req=%q resp=%q", captured.RequestBody, captured.ResponseBody)
	}
	if !strings.Contains(captured.RequestBody, domain.RedactedMarker) || !strings.Contains(captured.ResponseBody, domain.RedactedMarker) {
		t.Fatalf("expected redacted markers: req=%q resp=%q", captured.RequestBody, captured.ResponseBody)
	}
}
