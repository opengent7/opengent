package native

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

		{name: "responses dup output_text case alias clears", proto: wire.Responses, body: `{"output_text":"hello","OUTPUT_TEXT":"","output":[]}`, want: true},
		{name: "responses dup output_text exact clears", proto: wire.Responses, body: `{"output_text":"hello","output_text":"","output":[]}`, want: true},
		{name: "responses unicode escaped output_text clears", proto: wire.Responses, body: `{"\u006futput_text":"hello","output_text":"","output":[]}`, want: true},
		{name: "responses dup output case alias clears", proto: wire.Responses, body: `{"output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}],"OUTPUT":[]}`, want: true},
		{name: "responses nested item type alias to message", proto: wire.Responses, body: `{"output":[{"type":"function_call","TYPE":"message","content":[{"type":"output_text","text":""}]}]}`, want: true},
		{name: "responses nested part text alias clears", proto: wire.Responses, body: `{"output":[{"type":"message","content":[{"type":"output_text","text":"hi","TEXT":""}]}]}`, want: true},
		{name: "responses nested part type alias to output_text", proto: wire.Responses, body: `{"output":[{"type":"message","content":[{"type":"other","TYPE":"output_text","text":""}]}]}`, want: true},

		{name: "chat dup choices case alias clears", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hello"}}],"CHOICES":[]}`, want: true},
		{name: "chat dup message case alias clears", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hello"},"MESSAGE":{"content":""}}]}`, want: true},
		{name: "chat nested content case alias clears", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hello","CONTENT":""}}]}`, want: true},
		{name: "chat nested content exact dup clears", proto: wire.Chat, body: `{"choices":[{"message":{"content":"hello","content":null}}]}`, want: true},
		{name: "chat nested content unicode escape clears", proto: wire.Chat, body: `{"choices":[{"message":{"\u0063ontent":"hello","content":""}}]}`, want: true},
		{name: "chat nested tool_calls case alias clears", proto: wire.Chat, body: `{"choices":[{"message":{"tool_calls":[{"id":"1"}],"TOOL_CALLS":[]}}]}`, want: true},
		{name: "chat nested reasoning case alias clears", proto: wire.Chat, body: `{"choices":[{"message":{"reasoning":"hi","REASONING":""}}]}`, want: true},

		{name: "anthropic dup content case alias clears", proto: wire.Anthropic, body: `{"content":[{"type":"text","text":"hi"}],"CONTENT":[]}`, want: true},
		{name: "anthropic block text case alias clears", proto: wire.Anthropic, body: `{"content":[{"type":"text","text":"hello","TEXT":""}]}`, want: true},
		{name: "anthropic block text unicode escape clears", proto: wire.Anthropic, body: `{"content":[{"type":"text","\u0074ext":"hello","text":""}]}`, want: true},
		{name: "anthropic block thinking case alias clears", proto: wire.Anthropic, body: `{"content":[{"type":"thinking","thinking":"x","THINKING":""}]}`, want: true},
		{name: "anthropic block type case alias to text", proto: wire.Anthropic, body: `{"content":[{"type":"tool_use","TYPE":"text","text":""}]}`, want: true},

		{name: "gemini dup candidates case alias clears", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hi"}]}}],"CANDIDATES":[]}`, want: true},
		{name: "gemini dup content case alias clears", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hi"}]},"CONTENT":{"parts":[]}}]}`, want: true},
		{name: "gemini part text case alias clears", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"text":"hi","TEXT":""}]}}]}`, want: true},
		{name: "gemini part text unicode escape clears", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"\u0074ext":"hi","text":""}]}}]}`, want: true},
		{name: "gemini part functionCall case alias clears", proto: wire.Gemini, body: `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f"},"FUNCTIONCALL":null}]}}]}`, want: true},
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

func TestClassifyEmptyReplyJSONFastExplicitFallbackOnTrailingAmbiguity(t *testing.T) {
	cases := []struct {
		name  string
		proto wire.Protocol
		body  string
		want  emptyReplyFastResult
	}{
		{
			name:  "responses non-empty output_text with duplicate OUTPUT falls back",
			proto: wire.Responses,
			body:  `{"output_text":"hello","output":[],"OUTPUT":[]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "responses non-empty output_text with trailing item alias falls back",
			proto: wire.Responses,
			body:  `{"output_text":"hello","output":[{"type":"message","content":[{"type":"output_text","text":"a"}]},{"TYPE":"message","content":[]}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "responses multi-item elem0 non-empty elem1 duplicate part text falls back",
			proto: wire.Responses,
			body:  `{"output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]},{"type":"message","content":[{"type":"output_text","text":"a","TEXT":""}]}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "chat multi-choice elem0 non-empty elem1 alias CONTENT falls back",
			proto: wire.Chat,
			body:  `{"choices":[{"message":{"content":"hello"}},{"message":{"content":"x","CONTENT":""}}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "chat multi-choice elem0 non-empty elem1 duplicate MESSAGE falls back",
			proto: wire.Chat,
			body:  `{"choices":[{"message":{"content":"hello"}},{"message":{"content":"x"},"MESSAGE":{"content":""}}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "anthropic multi-block elem0 non-empty elem1 alias TEXT falls back",
			proto: wire.Anthropic,
			body:  `{"content":[{"type":"text","text":"hello"},{"type":"text","text":"x","TEXT":""}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "anthropic multi-block elem0 tool_use elem1 unicode escape key falls back",
			proto: wire.Anthropic,
			body:  `{"content":[{"type":"tool_use","id":"t1"},{"type":"text","\u0074ext":"x"}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "gemini multi-candidate elem0 non-empty elem1 alias TEXT falls back",
			proto: wire.Gemini,
			body:  `{"candidates":[{"content":{"parts":[{"text":"hi"}]}},{"content":{"parts":[{"text":"x","TEXT":""}]}}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "gemini multi-part elem0 non-empty elem1 alias FUNCTIONCALL falls back",
			proto: wire.Gemini,
			body:  `{"candidates":[{"content":{"parts":[{"text":"hi"},{"functionCall":{"name":"f"},"FUNCTIONCALL":null}]}}]}`,
			want:  emptyReplyFastFallback,
		},
		{
			name:  "clean non-empty responses takes fast path",
			proto: wire.Responses,
			body:  `{"output_text":"hello","output":[]}`,
			want:  emptyReplyFastNonEmpty,
		},
		{
			name:  "clean non-empty chat takes fast path",
			proto: wire.Chat,
			body:  `{"choices":[{"message":{"content":"hello"}}]}`,
			want:  emptyReplyFastNonEmpty,
		},
		{
			name:  "clean non-empty anthropic takes fast path",
			proto: wire.Anthropic,
			body:  `{"content":[{"type":"text","text":"hello"}]}`,
			want:  emptyReplyFastNonEmpty,
		},
		{
			name:  "clean non-empty gemini takes fast path",
			proto: wire.Gemini,
			body:  `{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}`,
			want:  emptyReplyFastNonEmpty,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyEmptyReplyJSONFast(tc.proto, []byte(tc.body))
			if got != tc.want {
				t.Fatalf("classifyEmptyReplyJSONFast=%v want %v", got, tc.want)
			}
			if fast, slow := isEmptyReplyJSON(tc.proto, []byte(tc.body)), isEmptyReplyJSONSlow(tc.proto, []byte(tc.body)); fast != slow {
				t.Fatalf("isEmptyReplyJSON=%v slow=%v mismatch", fast, slow)
			}
		})
	}
}

func TestCompatBodyEffortBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantBudget int
	}{
		{
			name:       "plain effort low",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"low"}}`,
			wantBudget: 4096,
		},
		{
			name:       "case alias EFFORT overwrites earlier effort",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"low","EFFORT":"max"}}`,
			wantBudget: 32000,
		},
		{
			name:       "trailing null preserves earlier effort",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"high","effort":null}}`,
			wantBudget: 24000,
		},
		{
			name:       "trailing empty string clears earlier effort",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"high","effort":""}}`,
			wantBudget: 10000,
		},
		{
			name:       "single uppercase EFFORT key",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"EFFORT":"low"}}`,
			wantBudget: 4096,
		},
		{
			name:       "unicode escaped key",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"\u0065ffort":"max"}}`,
			wantBudget: 32000,
		},
		{
			name:       "escaped effort value",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"hi\u0067h"}}`,
			wantBudget: 24000,
		},
		{
			name:       "non-string effort falls back to default",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":123}}`,
			wantBudget: 10000,
		},
		{
			name:       "duplicate exact effort last wins",
			body:       `{"model":"claude","thinking":{"type":"enabled"},"output_config":{"effort":"low","effort":"high"}}`,
			wantBudget: 24000,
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
				t.Fatalf("unmarshal rewritten body: %v (%s)", err, string(out))
			}
			if parsed.Thinking.BudgetTokens != tc.wantBudget {
				t.Fatalf("budget_tokens=%d want %d (out=%s)", parsed.Thinking.BudgetTokens, tc.wantBudget, string(out))
			}
		})
	}
}

func TestRewriteThinkingAdaptiveMaxNestingDepthParity(t *testing.T) {
	buildNested := func(totalDepth int, leaf string, wrapObj bool) []byte {
		inner := totalDepth - 1
		var sb strings.Builder
		sb.WriteString(`{"thinking":{"type":"enabled","budget_tokens":4096},"nested":`)
		if wrapObj {
			for range inner - 1 {
				sb.WriteString(`{"a":`)
			}
			sb.WriteString(leaf)
			for range inner - 1 {
				sb.WriteByte('}')
			}
		} else {
			for range inner - 1 {
				sb.WriteByte('[')
			}
			sb.WriteString(leaf)
			for range inner - 1 {
				sb.WriteByte(']')
			}
		}
		sb.WriteByte('}')
		return []byte(sb.String())
	}

	for _, leafCase := range []struct {
		name    string
		leaf    string
		wrapObj bool
	}{
		{name: "empty_array", leaf: `[]`, wrapObj: false},
		{name: "nonempty_array", leaf: `[1]`, wrapObj: false},
		{name: "empty_object", leaf: `{}`, wrapObj: true},
		{name: "nonempty_object", leaf: `{"x":1}`, wrapObj: true},
	} {
		for _, totalDepth := range []int{9999, 10000, 10001} {
			name := leafCase.name + "/depth=" + strconv.Itoa(totalDepth)
			t.Run(name, func(t *testing.T) {
				body := buildNested(totalDepth, leafCase.leaf, leafCase.wrapObj)
				var probe map[string]any
				wantOK := json.NewDecoder(strings.NewReader(string(body))).Decode(&probe) == nil
				_, gotOK := rewriteThinkingAdaptive(body)
				if gotOK != wantOK {
					t.Fatalf("depth=%d (%s): rewriteThinkingAdaptive ok=%v, encoding/json Decode ok=%v",
						totalDepth, leafCase.name, gotOK, wantOK)
				}
			})
		}
	}
}
