package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

func TestPhase1Pseudo200JSONError(t *testing.T) {
	cases := []struct {
		name        string
		client      wire.Protocol
		up          wire.Protocol
		body        string
		wantClass   modelgateway.ErrorClass
		wantStatus  int
		wantModelSc bool
	}{
		{
			name:       "passthrough chat rate limit 200",
			client:     wire.Chat,
			up:         wire.Chat,
			body:       `{"error":{"code":429,"type":"rate_limit_error","message":"SECRET_RATE_LIMIT"}}`,
			wantClass:  modelgateway.ErrorRateLimited,
			wantStatus: 429,
		},
		{
			name:        "passthrough anthropic model overloaded 200",
			client:      wire.Anthropic,
			up:          wire.Anthropic,
			body:        `{"type":"error","error":{"type":"overloaded_error","message":"SECRET_TEXT model is currently overloaded"}}`,
			wantClass:   modelgateway.ErrorUpstreamHTTP,
			wantStatus:  200,
			wantModelSc: true,
		},
		{
			name:       "translated chat->anthropic pseudo 200 auth error",
			client:     wire.Chat,
			up:         wire.Anthropic,
			body:       `{"error":{"code":401,"type":"authentication_error","message":"SECRET_KEY_BAD"}}`,
			wantClass:  modelgateway.ErrorAuth,
			wantStatus: 401,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeUpstream(t, http.StatusOK, "application/json", tc.body, nil)
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			reqBody := `{"model":"m","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
			if tc.client == wire.Anthropic {
				reqBody = `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
			}
			res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, tc.up, ""),
				Protocol: tc.client,
				Path:     translate.Path(tc.client),
				Body:     []byte(reqBody),
			}, rec)
			if res.Wrote || rec.Body.Len() != 0 {
				t.Fatalf("expected nothing written on pseudo-200 error, wrote=%v body=%q", res.Wrote, rec.Body.String())
			}
			var e *modelgateway.Error
			if !errors.As(err, &e) {
				t.Fatalf("expected *modelgateway.Error, got %v", err)
			}
			if e.Class != tc.wantClass || e.StatusCode != tc.wantStatus || e.ModelScoped != tc.wantModelSc {
				t.Fatalf("got class=%s status=%d modelScoped=%v, want %s %d %v", e.Class, e.StatusCode, e.ModelScoped, tc.wantClass, tc.wantStatus, tc.wantModelSc)
			}
			assertNoLeak(t, logs.String(), res, err, err.Error())
		})
	}
}

func TestPhase1Pseudo200SSEFirstEventError(t *testing.T) {
	cases := []struct {
		name        string
		client      wire.Protocol
		up          wire.Protocol
		reply       string
		wantClass   modelgateway.ErrorClass
		wantModelSc bool
	}{
		{
			name:        "passthrough anthropic first event error",
			client:      wire.Anthropic,
			up:          wire.Anthropic,
			reply:       "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SECRET_MSG model is currently overloaded\"}}\n\n",
			wantClass:   modelgateway.ErrorUpstreamHTTP,
			wantModelSc: true,
		},
		{
			name:      "passthrough chat first event error",
			client:    wire.Chat,
			up:        wire.Chat,
			reply:     "data: {\"error\":{\"code\":429,\"type\":\"rate_limit_error\",\"message\":\"SECRET_LIMIT\"}}\n\n",
			wantClass: modelgateway.ErrorRateLimited,
		},
		{
			name:      "passthrough chat bare json error line",
			client:    wire.Chat,
			up:        wire.Chat,
			reply:     "{\"error\":{\"code\":503,\"message\":\"SECRET_OVERLOAD service unavailable\"}}\n",
			wantClass: modelgateway.ErrorUpstreamHTTP,
		},
		{
			name:        "translated chat<-anthropic first event model channel shortage",
			client:      wire.Chat,
			up:          wire.Anthropic,
			reply:       "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"SECRET_RELAY no available channel for model claude-opus\"}}\n\n",
			wantClass:   modelgateway.ErrorUpstreamHTTP,
			wantModelSc: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeUpstream(t, http.StatusOK, "text/event-stream", tc.reply, nil)
			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, tc.up, ""),
				Protocol: tc.client,
				Path:     translate.Path(tc.client),
				Body:     []byte(streamBody(tc.client)),
			}, rec)
			if res.Wrote || rec.Body.Len() != 0 {
				t.Fatalf("expected Wrote=false and empty body, got wrote=%v body=%q", res.Wrote, rec.Body.String())
			}
			var e *modelgateway.Error
			if !errors.As(err, &e) || e.Class != tc.wantClass || e.ModelScoped != tc.wantModelSc {
				t.Fatalf("got err=%+v, want class=%s modelScoped=%v", err, tc.wantClass, tc.wantModelSc)
			}
			assertNoLeak(t, logs.String(), res, err, err.Error())
		})
	}
}

func TestPhase1ErrorPatternClassification(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantClass   modelgateway.ErrorClass
		wantModelSc bool
	}{
		{
			name:      "zhipu 1308 quota",
			status:    429,
			body:      `{"error":{"code":"1308","message":"SECRET_QUOTA 额度不足"}}`,
			wantClass: modelgateway.ErrorRateLimited,
		},
		{
			name:        "model-scoped rate limit",
			status:      429,
			body:        `{"error":{"type":"rate_limit_error","message":"SECRET_TEXT rate limit reached for model gpt-5"}}`,
			wantClass:   modelgateway.ErrorRateLimited,
			wantModelSc: true,
		},
		{
			name:      "account suspended on 400",
			status:    400,
			body:      `{"error":{"message":"SECRET_ACCT your account has been suspended"}}`,
			wantClass: modelgateway.ErrorAuth,
		},
		{
			name:        "no available channel for model on 503",
			status:      503,
			body:        `{"error":{"message":"SECRET_RELAY no available channel for model claude-sonnet"}}`,
			wantClass:   modelgateway.ErrorUpstreamHTTP,
			wantModelSc: true,
		},
		{
			name:      "plain bad request stays non-retryable",
			status:    400,
			body:      `{"error":{"type":"invalid_request_error","message":"SECRET_BAD max_tokens must be positive"}}`,
			wantClass: modelgateway.ErrorBadRequest,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := classifyBodyError(tc.status, []byte(tc.body), "", clock.Real{})
			if e.Class != tc.wantClass || e.ModelScoped != tc.wantModelSc {
				t.Fatalf("got class=%s modelScoped=%v, want %s %v", e.Class, e.ModelScoped, tc.wantClass, tc.wantModelSc)
			}
			assertNoLeak(t, "", e, e.Error())
		})
	}
}

func TestPhase1AdaptiveThinkingCompatRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client wire.Protocol
		body   string
	}{
		{
			name:   "passthrough anthropic",
			client: wire.Anthropic,
			body:   `{"model":"custom-opus","max_tokens":4096,"stream":true,"thinking":{"type":"enabled","budget_tokens":16000},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "translated chat to anthropic",
			client: wire.Chat,
			body:   `{"model":"custom-opus","stream":true,"reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			var secondBody []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				n := attempts.Add(1)
				if n == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"custom-opus requires adaptive thinking; omit thinking or use thinking.type=adaptive"}}`)
					return
				}
				secondBody = b
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, fixture(t, "anthropic_messages.sse"))
			}))
			t.Cleanup(srv.Close)

			var logs bytes.Buffer
			rec := httptest.NewRecorder()
			res, err := call(context.Background(), t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Anthropic, ""),
				Protocol: tc.client,
				Path:     translate.Path(tc.client),
				Body:     []byte(tc.body),
			}, rec)
			if err != nil || !res.Wrote || !res.Complete {
				t.Fatalf("got res=%+v err=%v", res, err)
			}
			if attempts.Load() != 2 {
				t.Fatalf("attempts = %d, want 2", attempts.Load())
			}
			var q map[string]any
			if err := json.Unmarshal(secondBody, &q); err != nil {
				t.Fatalf("second body json: %v", err)
			}
			th, _ := q["thinking"].(map[string]any)
			if th["type"] != "adaptive" || th["display"] != "summarized" {
				t.Fatalf("second thinking = %+v, want adaptive/summarized", th)
			}
			oc, _ := q["output_config"].(map[string]any)
			if oc["effort"] != "high" {
				t.Fatalf("second output_config = %+v, want effort=high", oc)
			}
		})
	}
}

func FuzzClassifyErrorAndPseudo200(f *testing.F) {
	f.Add(400, []byte(`{"error":{"type":"invalid_request_error","message":"SECRET_TEXT"}}`))
	f.Add(429, []byte(`{"error":{"code":"1308","message":"SECRET_QUOTA for model x"}}`))
	f.Add(200, []byte(`{"error":{"code":503,"message":"SECRET_OVERLOAD"}}`))
	f.Add(200, []byte(`{"id":"ok","choices":[{"message":{"content":"SECRET_REPLY"}}]}`))
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if len(body) > maxErrorBody {
			body = body[:maxErrorBody]
		}
		tagged := append([]byte(nil), body...)
		e := classifyBodyError(status, tagged, "", clock.Real{})
		if e == nil {
			t.Fatal("nil error")
		}
		if strings.Contains(e.Error(), secretMarker) {
			t.Fatalf("error leaked secret: %s", e.Error())
		}
		if pe := pseudo200JSONError(body, "", clock.Real{}); pe != nil && strings.Contains(pe.Error(), secretMarker) {
			t.Fatalf("pseudo200 leaked secret: %s", pe.Error())
		}
	})
}

func FuzzPeekSSEFirstEvent(f *testing.F) {
	f.Add([]byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\ndata: {\"ok\":true}\n\n"))
	f.Add([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\n\n"))
	f.Add([]byte(": ping\n\ndata: {\"error\":{\"type\":\"api_error\"}}\n\n"))
	f.Add([]byte("{\"error\":{\"code\":429}}\n"))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 128<<10 {
			input = input[:128<<10]
		}
		r := bytes.NewReader(input)
		buf, errPayload, _, readErr := peekSSEFirstEvent(r)
		if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			t.Fatalf("unexpected read error: %v", readErr)
		}
		if errPayload == nil && readErr == nil {
			rest, _ := io.ReadAll(r)
			reconstructed := append(append([]byte(nil), buf...), rest...)
			if !bytes.Equal(reconstructed, input) {
				t.Fatalf("peek mutated non-error stream: got %d bytes, want %d bytes", len(reconstructed), len(input))
			}
		}
	})
}
