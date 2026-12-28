package native

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestClassifyErrorMagpieUpstreamParity(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		body           string
		wantClass      modelgateway.ErrorClass
		wantQuota      bool
		wantModelScope bool
		wantNoRest     bool
		wantRestricted bool
	}{
		{
			name:      "openrouter max_tokens_exceeded is bad_request not rate_limit",
			status:    http.StatusOK,
			body:      `{"error":{"type":"invalid_request_error","error_type":"max_tokens_exceeded","message":"too many tokens"}}`,
			wantClass: modelgateway.ErrorBadRequest,
		},
		{
			name:      "openrouter authentication error_type is auth",
			status:    http.StatusBadRequest,
			body:      `{"error":{"type":"invalid_request_error","error_type":"authentication","message":"bad key"}}`,
			wantClass: modelgateway.ErrorAuth,
		},
		{
			name:       "openrouter content_policy_violation fails over without rest",
			status:     http.StatusBadRequest,
			body:       `{"error":{"type":"invalid_request_error","error_type":"content_policy_violation","message":"blocked"}}`,
			wantClass:  modelgateway.ErrorUpstreamHTTP,
			wantNoRest: true,
		},
		{
			name:      "openrouter metadata error_type provider_overloaded",
			status:    http.StatusOK,
			body:      `{"error":{"message":"busy","metadata":{"error_type":"provider_overloaded"}}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
		},
		{
			name:           "account_inactive 403 restricts account",
			status:         http.StatusForbidden,
			body:           `{"error":{"code":"account_inactive","message":"account is not active"}}`,
			wantClass:      modelgateway.ErrorAuth,
			wantRestricted: true,
		},
		{
			name:           "plain account is not active 403 restricts account",
			status:         http.StatusForbidden,
			body:           `{"error":{"message":"account is not active"}}`,
			wantClass:      modelgateway.ErrorAuth,
			wantRestricted: true,
		},
		{
			name:      "google 400 api key not valid fails over as auth",
			status:    http.StatusBadRequest,
			body:      `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"API key not valid. Please pass a valid API key."}}`,
			wantClass: modelgateway.ErrorAuth,
		},
		{
			name:           "bedrock data retention 403 fails over model-scoped without rest",
			status:         http.StatusForbidden,
			body:           `{"error":{"message":"Model requires AWS review and data retention configuration"}}`,
			wantClass:      modelgateway.ErrorUpstreamHTTP,
			wantModelScope: true,
			wantNoRest:     true,
		},
		{
			name:      "relay 503 with exhausted quota classifies as rate_limited quota",
			status:    http.StatusServiceUnavailable,
			body:      `{"error":{"type":"service_unavailable","message":"insufficient balance on upstream accounts"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyError(tc.status, []byte(tc.body))
			if got.class != tc.wantClass || got.quotaExhausted != tc.wantQuota ||
				got.modelScoped != tc.wantModelScope || got.noRest != tc.wantNoRest ||
				got.restricted != tc.wantRestricted {
				t.Fatalf("got %+v; want class=%s quota=%v modelScoped=%v noRest=%v restricted=%v",
					got, tc.wantClass, tc.wantQuota, tc.wantModelScope, tc.wantNoRest, tc.wantRestricted)
			}
		})
	}
}

func TestCompatBodyFillsMissingAnthropicThinkingBudget(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantBudget int
	}{
		{
			name:       "fills budget from low effort",
			body:       `{"model":"claude","max_tokens":16000,"thinking":{"type":"enabled"},"output_config":{"effort":"low"}}`,
			wantBudget: 4096,
		},
		{
			name:       "clamps budget below max_tokens",
			body:       `{"model":"claude","max_tokens":8000,"thinking":{"type":"enabled"},"output_config":{"effort":"high"}}`,
			wantBudget: 6976,
		},
		{
			name:       "leaves explicit budget untouched",
			body:       `{"model":"claude","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":2048}}`,
			wantBudget: 2048,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := compatBody(wire.Anthropic, []byte(tc.body), "claude", false)
			var parsed struct {
				Thinking struct {
					BudgetTokens int `json:"budget_tokens"`
				} `json:"thinking"`
			}
			if err := json.Unmarshal(out, &parsed); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if parsed.Thinking.BudgetTokens != tc.wantBudget {
				t.Fatalf("got budget_tokens=%d want %d (out=%s)", parsed.Thinking.BudgetTokens, tc.wantBudget, string(out))
			}
		})
	}
}

func TestApplyShouldRetryHeader(t *testing.T) {
	e := modelgateway.NewError(modelgateway.ErrorRateLimited, http.StatusTooManyRequests, nil)
	applyShouldRetryHeader(e, "false")
	if !e.NoRetry {
		t.Fatal("expected NoRetry=true for X-Should-Retry: false")
	}
}

func TestShouldRetryFalseEndToEndHTTPAndPseudo200AndSSE(t *testing.T) {
	t.Run("suppresses Anthropic adaptive thinking retry when X-Should-Retry is false", func(t *testing.T) {
		for _, noRetry := range []bool{true, false} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if noRetry {
					w.Header().Set("X-Should-Retry", "false")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type adaptive is not supported for this model"}}`))
			}))
			defer srv.Close()
			base, _ := url.Parse(srv.URL)
			p := New(Options{Client: srv.Client()})
			body := []byte(`{"model":"claude-sonnet-5","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":4096},"messages":[{"role":"user","content":"hi"}]}`)
			meta, _ := meter.ReadRequestMeta(body)
			_, err := p.Call(context.Background(), modelgateway.CallRequest{
				Upstream: modelgateway.Upstream{BaseURL: base, Protocol: wire.Anthropic, Model: "claude-sonnet-5", Credential: modelgateway.Credential{Value: "sk-ant-test"}},
				Protocol: wire.Anthropic, Path: "v1/messages", Body: body, Meta: meta,
			}, httptest.NewRecorder())
			var me *modelgateway.Error
			if !errors.As(err, &me) {
				t.Fatalf("noRetry=%v: expected *modelgateway.Error, got %v", noRetry, err)
			}
			wantCalls := int32(2)
			if noRetry {
				wantCalls = 1
			}
			if calls.Load() != wantCalls {
				t.Fatalf("noRetry=%v: calls=%d want %d", noRetry, calls.Load(), wantCalls)
			}
			if me.NoRetry != noRetry {
				t.Fatalf("noRetry=%v: me.NoRetry=%v", noRetry, me.NoRetry)
			}
		}
	})

	t.Run("propagates X-Should-Retry false on pseudo-200 JSON and first SSE errors", func(t *testing.T) {
		cases := []struct {
			name     string
			client   wire.Protocol
			upstream wire.Protocol
			ct       string
			body     string
		}{
			{
				name:     "passthrough pseudo-200 json",
				client:   wire.Chat,
				upstream: wire.Chat,
				ct:       "application/json",
				body:     `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"busy"}}`,
			},
			{
				name:     "passthrough first SSE error",
				client:   wire.Anthropic,
				upstream: wire.Anthropic,
				ct:       "text/event-stream",
				body:     "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"busy\"}}\n\n",
			},
			{
				name:     "translated pseudo-200 json",
				client:   wire.Chat,
				upstream: wire.Anthropic,
				ct:       "application/json",
				body:     `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"busy"}}`,
			},
			{
				name:     "translated first SSE error",
				client:   wire.Chat,
				upstream: wire.Anthropic,
				ct:       "text/event-stream",
				body:     "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"busy\"}}\n\n",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Should-Retry", "false")
					w.Header().Set("Content-Type", tc.ct)
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				base, _ := url.Parse(srv.URL)
				p := New(Options{Client: srv.Client()})
				reqBody := []byte(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
				path := "v1/chat/completions"
				if tc.client == wire.Anthropic {
					reqBody = []byte(`{"model":"m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
					path = "v1/messages"
				}
				meta, _ := meter.ReadRequestMeta(reqBody)
				_, err := p.Call(context.Background(), modelgateway.CallRequest{
					Upstream: modelgateway.Upstream{BaseURL: base, Protocol: tc.upstream, Model: "m", Credential: modelgateway.Credential{Value: "sk-test"}},
					Protocol: tc.client, Path: path, Body: reqBody, Meta: meta,
				}, httptest.NewRecorder())
				var me *modelgateway.Error
				if !errors.As(err, &me) || !me.NoRetry {
					t.Fatalf("expected *modelgateway.Error with NoRetry=true, got %#v", err)
				}
			})
		}
	})
}
