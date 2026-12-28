package native

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRetryAfterDurationBounds(t *testing.T) {
	maxSeconds := int64(math.MaxInt64) / int64(time.Second)
	for _, tc := range []struct {
		name   string
		value  string
		want   time.Duration
		header string
	}{
		{name: "normal", value: "7", want: 7 * time.Second, header: "7"},
		{name: "largest whole seconds", value: strconv.FormatInt(maxSeconds, 10), want: time.Duration(maxSeconds) * time.Second, header: strconv.FormatInt(maxSeconds, 10)},
		{name: "overflow", value: strconv.FormatInt(maxSeconds+1, 10), want: time.Duration(math.MaxInt64), header: strconv.FormatInt(maxSeconds+1, 10)},
		{name: "max integer", value: strconv.FormatInt(math.MaxInt64, 10), want: time.Duration(math.MaxInt64), header: strconv.FormatInt(maxSeconds+1, 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeUpstream(t, http.StatusTooManyRequests, "application/json", `{"error":{"type":"rate_limit_error"}}`, http.Header{"Retry-After": {tc.value}})
			p := New(Options{})
			_, err := p.Call(context.Background(), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Chat, ""), Path: "v1/chat/completions", Body: []byte(`{"model":"test"}`),
			}, httptest.NewRecorder())
			var e *modelgateway.Error
			if !errors.As(err, &e) || e.RetryAfter != tc.want {
				t.Fatalf("error=%+v; want retry=%v", err, tc.want)
			}
			w := httptest.NewRecorder()
			WriteError(w, wire.Chat, err)
			if got := w.Header().Get("Retry-After"); got != tc.header {
				t.Fatalf("retry-after=%q; want %q", got, tc.header)
			}
		})
	}
}

func TestClassifyErrorMagpie36f6Alignments(t *testing.T) {
	cases := []struct {
		name           string
		status         int
		body           string
		wantClass      modelgateway.ErrorClass
		wantQuota      bool
		wantModelScope bool
	}{
		{
			name:      "concurrent limit 429 is rate limit not quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"type":"rate_limit_error","message":"Too many concurrent requests, concurrency limit reached"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: false,
		},
		{
			name:      "concurrent limit 403 is rate limit not auth or quota",
			status:    http.StatusForbidden,
			body:      `{"error":{"message":"Maximum concurrent requests exceeded"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: false,
		},
		{
			name:      "high demand is transient overload not quota",
			status:    http.StatusServiceUnavailable,
			body:      `{"error":{"message":"We are experiencing high demand right now, please retry"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "high demand alongside insufficient balance still counts as quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"message":"Insufficient balance during high demand"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "astron points exhausted is quota",
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"message":"Astron points exhausted"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "copilot 402 is quota exhausted",
			status:    http.StatusPaymentRequired,
			body:      `{"error":{"message":"payment required"}}`,
			wantClass: modelgateway.ErrorRateLimited,
			wantQuota: true,
		},
		{
			name:      "nvidia safety screening 400 is retryable refusal",
			status:    http.StatusBadRequest,
			body:      `{"error":{"message":"Request blocked by content safety screening"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "sensetime 100041 is retryable refusal",
			status:    http.StatusBadRequest,
			body:      `{"error":{"code":"100041","message":"rejected"}}`,
			wantClass: modelgateway.ErrorUpstreamHTTP,
			wantQuota: false,
		},
		{
			name:      "oauth token revoked is auth error",
			status:    http.StatusUnauthorized,
			body:      `{"error":{"message":"token_revoked"}}`,
			wantClass: modelgateway.ErrorAuth,
			wantQuota: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyError(tc.status, []byte(tc.body))
			if got.class != tc.wantClass || got.quotaExhausted != tc.wantQuota || got.modelScoped != tc.wantModelScope {
				t.Fatalf("got class=%s quota=%v modelScoped=%v; want class=%s quota=%v modelScoped=%v",
					got.class, got.quotaExhausted, got.modelScoped, tc.wantClass, tc.wantQuota, tc.wantModelScope)
			}
		})
	}
}

func TestRewriteThinkingAdaptiveBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name           string
		body           string
		wantOK         bool
		wantDisplay    string
		wantEffort     string
		wantPreserveOC bool
	}{
		{
			name:        "low budget <= 4096",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":4096}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "low",
		},
		{
			name:        "medium budget <= 12000",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":12000}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "medium",
		},
		{
			name:        "high budget <= 24000",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":16000}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "high",
		},
		{
			name:        "max budget > 24000",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":32000}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "max",
		},
		{
			name:        "preserves custom display",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":4096,"display":"omitted"}}`,
			wantOK:      true,
			wantDisplay: "omitted",
			wantEffort:  "low",
		},
		{
			name:           "preserves existing output_config keys and adds effort",
			body:           `{"model":"claude","thinking":{"type":"enabled","budget_tokens":10000},"output_config":{"format":"json"}}`,
			wantOK:         true,
			wantDisplay:    "summarized",
			wantEffort:     "medium",
			wantPreserveOC: true,
		},
		{
			name:        "does not overwrite existing output_config.effort",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":32000},"output_config":{"effort":"low"}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "low",
		},
		{
			name:        "non-integer float budget skips effort",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":4096.5}}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "",
		},
		{
			name:        "null output_config replaced when budget > 0",
			body:        `{"model":"claude","thinking":{"type":"enabled","budget_tokens":4096},"output_config":null}`,
			wantOK:      true,
			wantDisplay: "summarized",
			wantEffort:  "low",
		},
		{
			name:   "already adaptive returns false",
			body:   `{"model":"claude","thinking":{"type":"adaptive"}}`,
			wantOK: false,
		},
		{
			name:   "invalid json returns false",
			body:   `{"model":"claude","thinking":{"type":"enabled"`,
			wantOK: false,
		},
		{
			name:   "thinking not object returns false",
			body:   `{"model":"claude","thinking":true}`,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := rewriteThinkingAdaptive([]byte(tc.body))
			if ok != tc.wantOK {
				t.Fatalf("ok=%v want %v (out=%s)", ok, tc.wantOK, string(out))
			}
			if !ok {
				return
			}
			var decoded struct {
				Thinking struct {
					Type    string `json:"type"`
					Display string `json:"display"`
				} `json:"thinking"`
				OutputConfig struct {
					Effort string `json:"effort"`
					Format string `json:"format"`
				} `json:"output_config"`
			}
			if err := json.Unmarshal(out, &decoded); err != nil {
				t.Fatalf("invalid rewritten json %s: %v", string(out), err)
			}
			if decoded.Thinking.Type != "adaptive" || decoded.Thinking.Display != tc.wantDisplay {
				t.Fatalf("thinking=%+v want type=adaptive display=%q", decoded.Thinking, tc.wantDisplay)
			}
			if decoded.OutputConfig.Effort != tc.wantEffort {
				t.Fatalf("effort=%q want %q (out=%s)", decoded.OutputConfig.Effort, tc.wantEffort, string(out))
			}
			if tc.wantPreserveOC && decoded.OutputConfig.Format != "json" {
				t.Fatalf("expected output_config.format preserved, got %q", decoded.OutputConfig.Format)
			}
		})
	}
}

func TestIsEmptyReplyJSONFastSlowParity(t *testing.T) {
	cases := []struct {
		name  string
		proto wire.Protocol
		body  string
		want  bool
	}{
		{name: "chat non-empty text", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hello"}}]}`, want: false},
		{name: "chat whitespace only", proto: wire.Chat, body: `{"choices":[{"message":{"content":"  \n\t "}}]}`, want: true},
		{name: "chat unicode whitespace only", proto: wire.Chat, body: "{\"choices\":[{\"message\":{\"content\":\"\u00a0\u2003\"}}]}", want: true},
		{name: "chat escaped non-empty", proto: wire.Chat, body: `{"choices":[{"message":{"content":"  \n\u4f60\u597d"}}]}`, want: false},
		{name: "chat tool calls", proto: wire.Chat, body: `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1"}]}}]}`, want: false},
		{name: "chat empty choices", proto: wire.Chat, body: `{"choices":[]}`, want: true},
		{name: "chat malformed json", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hi"`, want: false},
		{name: "anthropic text", proto: wire.Anthropic, body: `{"content":[{"type":"text","text":"ok"}]}`, want: false},
		{name: "anthropic empty text and thinking", proto: wire.Anthropic, body: `{"content":[{"type":"thinking","thinking":"  "},{"type":"text","text":"\n"}]}`, want: true},
		{name: "anthropic tool_use", proto: wire.Anthropic, body: `{"content":[{"type":"tool_use","id":"t1"}]}`, want: false},
		{name: "responses output_text", proto: wire.Responses, body: `{"output_text":"done","output":[]}`, want: false},
		{name: "responses empty message", proto: wire.Responses, body: `{"output":[{"type":"message","content":[{"type":"output_text","text":"  "}]}]}`, want: true},
		{name: "responses function_call", proto: wire.Responses, body: `{"output":[{"type":"function_call","name":"f"}]}`, want: false},
		{name: "gemini text", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}`, want: false},
		{name: "gemini empty parts", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"text":"   "}]}}]}`, want: true},
		{name: "gemini functionCall", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f"}}]}}]}`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isEmptyReplyJSON(tc.proto, []byte(tc.body))
			slow := isEmptyReplyJSONSlow(tc.proto, []byte(tc.body))
			if got != tc.want {
				t.Fatalf("isEmptyReplyJSON=%v want %v", got, tc.want)
			}
			if got != slow {
				t.Fatalf("fast/slow mismatch: fast=%v slow=%v", got, slow)
			}
		})
	}
}
