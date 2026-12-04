package native

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestBoundedStreamContinuation(t *testing.T) {
	t.Run("resumes interrupted translated stream on same account and sums tokens", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if n == 1 {
				// Round 0: emits partial text and drops BEFORE message_stop.
				_, _ = io.WriteString(w,
					"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_c1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":100}}}\n\n"+
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello world\"}}\n\n"+
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":10}}\n\n",
				)
				return
			}
			// Round 1: verify assistant prefill message was sent.
			var body struct {
				Messages []struct {
					Role string `json:"role"`
				} `json:"messages"`
			}
			_ = json.Unmarshal(raw, &body)
			if len(body.Messages) < 2 || body.Messages[len(body.Messages)-1].Role != "assistant" {
				t.Errorf("expected trailing assistant prefill message, got %s", string(raw))
			}
			// Echo "world" overlap + remainder, then finish cleanly.
			_, _ = io.WriteString(w,
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_c2\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":110}}}\n\n"+
					"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"world! Done.\"}}\n\n"+
					"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":8}}\n\n"+
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			)
		}))
		defer srv.Close()

		up := upstream(t, srv, wire.Anthropic, "")
		up.Model = "claude-sonnet-4-5"
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:           up,
			Protocol:           wire.Chat,
			Path:               translate.Path(wire.Chat),
			Body:               []byte(`{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"say hi"}]}`),
			Meta:               meter.RequestMeta{Model: "claude-sonnet-4-5", Stream: true},
			StreamContinuation: true,
		}, rec)
		if err != nil {
			t.Fatalf("expected seamless continuation, got err=%v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 upstream calls, got %d", calls.Load())
		}
		if !res.Complete || res.StreamFailed || res.Usage.Input != 210 || res.Usage.Output != 18 {
			t.Fatalf("expected summed usage (210/18) and Complete=true, got %+v", res)
		}
		bodyStr := rec.Body.String()
		if !strings.Contains(bodyStr, "Hello world") || !strings.Contains(bodyStr, "! Done.") || strings.Contains(bodyStr, "worldworld") {
			t.Fatalf("unexpected deduplicated stream output: %s", bodyStr)
		}
	})

	t.Run("respects input token budget cap", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			// Input tokens exceed MaxContinuationInputTokens (128,000).
			_, _ = io.WriteString(w,
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_big\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":150000}}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n",
			)
		}))
		defer srv.Close()

		up := upstream(t, srv, wire.Anthropic, "")
		up.Model = "claude-sonnet-4-5"
		rec := httptest.NewRecorder()
		_, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:           up,
			Protocol:           wire.Chat,
			Path:               translate.Path(wire.Chat),
			Body:               []byte(`{"model":"claude-sonnet-4-5","stream":true,"messages":[{"role":"user","content":"big"}]}`),
			Meta:               meter.RequestMeta{Model: "claude-sonnet-4-5", Stream: true},
			StreamContinuation: true,
		}, rec)
		if err == nil {
			t.Fatalf("expected stream error when continuation skipped due to token budget")
		}
		if calls.Load() != 1 {
			t.Fatalf("must not issue continuation when input token budget exceeded; got %d calls", calls.Load())
		}
	})

	t.Run("disabled when switch is off or model unsupported", func(t *testing.T) {
		if translate.SupportsPrefill(wire.Anthropic, "claude-opus-4-6", "api.anthropic.com") {
			t.Fatalf("claude-opus-4-6 should not be marked prefill-capable")
		}
		if translate.SupportsPrefill(wire.Chat, "gpt-5", "api.openai.com") {
			t.Fatalf("api.openai.com gpt-5 should not be marked prefill-capable")
		}
		if !translate.SupportsPrefill(wire.Chat, "deepseek-chat", "api.deepseek.com") {
			t.Fatalf("deepseek-chat should be prefill-capable")
		}
	})
}
