package native

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestEmptyReplyPreFirstByteRetry(t *testing.T) {
	cases := []struct {
		name   string
		proto  wire.Protocol
		ct     string
		body   string
		req    string
		path   string
		stream bool
		wantOK bool
	}{
		{
			name:   "anthropic json empty content",
			proto:  wire.Anthropic,
			ct:     "application/json",
			body:   `{"id":"msg_1","type":"message","role":"assistant","content":[],"stop_reason":"end_turn"}`,
			req:    `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/messages",
			wantOK: false,
		},
		{
			name:   "anthropic json empty text block",
			proto:  wire.Anthropic,
			ct:     "application/json",
			body:   `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"   "}],"stop_reason":"end_turn"}`,
			req:    `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/messages",
			wantOK: false,
		},
		{
			name:   "anthropic count_tokens not treated as empty",
			proto:  wire.Anthropic,
			ct:     "application/json",
			body:   `{"input_tokens":42}`,
			req:    `{"model":"m","messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/messages/count_tokens",
			wantOK: true,
		},
		{
			name:   "anthropic tool_use only is non-empty",
			proto:  wire.Anthropic,
			ct:     "application/json",
			body:   `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"ls","input":{}}],"stop_reason":"tool_use"}`,
			req:    `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/messages",
			wantOK: true,
		},
		{
			name:   "chat json empty choices",
			proto:  wire.Chat,
			ct:     "application/json",
			body:   `{"id":"c1","choices":[]}`,
			req:    `{"model":"m","messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			wantOK: false,
		},
		{
			name:   "chat json empty message content",
			proto:  wire.Chat,
			ct:     "application/json",
			body:   `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
			req:    `{"model":"m","messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			wantOK: false,
		},
		{
			name:   "responses json empty output",
			proto:  wire.Responses,
			ct:     "application/json",
			body:   `{"id":"resp_1","status":"completed","output":[]}`,
			req:    `{"model":"m","input":"SECRET_P"}`,
			path:   "v1/responses",
			wantOK: false,
		},
		{
			name:   "sse zero bytes eof",
			proto:  wire.Chat,
			ct:     "text/event-stream",
			body:   "",
			req:    `{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			stream: true,
			wantOK: false,
		},
		{
			name:   "chat sse bare done",
			proto:  wire.Chat,
			ct:     "text/event-stream",
			body:   "data: [DONE]\n\n",
			req:    `{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			stream: true,
			wantOK: false,
		},
		{
			name:   "chat sse immediate empty finish",
			proto:  wire.Chat,
			ct:     "text/event-stream",
			body:   "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			req:    `{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			stream: true,
			wantOK: false,
		},
		{
			name:   "chat sse normal role-only first chunk then text",
			proto:  wire.Chat,
			ct:     "text/event-stream",
			body:   "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			req:    `{"model":"m","stream":true,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/chat/completions",
			stream: true,
			wantOK: true,
		},
		{
			name:   "anthropic sse bare message_stop",
			proto:  wire.Anthropic,
			ct:     "text/event-stream",
			body:   "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			req:    `{"model":"m","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"SECRET_P"}]}`,
			path:   "v1/messages",
			stream: true,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := fakeUpstream(t, http.StatusOK, tc.ct, tc.body, nil)
			rec := httptest.NewRecorder()
			res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
				Upstream: upstream(t, srv, tc.proto, ""),
				Protocol: tc.proto,
				Path:     tc.path,
				Body:     []byte(tc.req),
				Meta:     meter.RequestMeta{Model: "m", Stream: tc.stream},
			}, rec)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("expected ok, got err=%v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected retryable error on empty reply, got nil")
			}
			if res.Wrote || rec.Body.Len() != 0 {
				t.Fatalf("must not write before empty-reply retry: wrote=%v body=%q", res.Wrote, rec.Body.String())
			}
			if !modelgateway.Classify(err).Retryable() {
				t.Fatalf("expected retryable error class, got %v", modelgateway.Classify(err))
			}
		})
	}
}

func TestEmptyReplyFailoverToSecondCandidate(t *testing.T) {
	emptySrv, _ := fakeUpstream(t, http.StatusOK, "application/json", `{"id":"c1","choices":[]}`, nil)
	goodSrv, _ := fakeUpstream(t, http.StatusOK, "application/json", `{"id":"c2","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, nil)

	reg := route.NewRegistry(route.Options{})
	st := reg.Tenant("tnt_empty_failover")
	cands := []route.Candidate{
		{ProviderID: "p1", AccountID: "a1", Protocol: wire.Chat, BackendModel: "m"},
		{ProviderID: "p2", AccountID: "a2", Protocol: wire.Chat, BackendModel: "m"},
	}
	servers := map[string]*httptest.Server{"p1": emptySrv, "p2": goodSrv}
	plugin := New(Options{})
	rec := httptest.NewRecorder()
	reqBody := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	out := st.Dispatch(context.Background(), cands, 2, func(ctx context.Context, c route.Candidate) (bool, error) {
		res, err := plugin.Call(ctx, modelgateway.CallRequest{
			Upstream: upstream(t, servers[c.ProviderID], wire.Chat, ""),
			Protocol: wire.Chat,
			Path:     "v1/chat/completions",
			Body:     reqBody,
			Meta:     meter.RequestMeta{Model: "m"},
		}, rec)
		return res.Wrote, err
	})
	if out.Err != nil || !out.Wrote || out.Tried != 2 || out.Last.ProviderID != "p2" {
		t.Fatalf("failover result: %+v", out)
	}
	if !strings.Contains(rec.Body.String(), `"hello"`) {
		t.Fatalf("unexpected client body: %s", rec.Body.String())
	}
}

func TestTranslatedCollectEmptyReplyRetryable(t *testing.T) {
	// Anthropic upstream streams only thinking and stops without any text/tool_use.
	thinkingOnly := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_th\",\"model\":\"claude\",\"usage\":{\"input_tokens\":12}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	srv, _ := fakeUpstream(t, http.StatusOK, "text/event-stream", thinkingOnly, nil)
	rec := httptest.NewRecorder()
	res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
		Upstream: upstream(t, srv, wire.Anthropic, ""),
		Protocol: wire.Chat,
		Path:     translate.Path(wire.Chat),
		Body:     []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
		Meta:     meter.RequestMeta{Model: "m", Stream: false},
	}, rec)
	if err == nil || !modelgateway.Classify(err).Retryable() {
		t.Fatalf("expected retryable error on thinking-only collect reply, got %v", err)
	}
	if res.Wrote || rec.Body.Len() != 0 {
		t.Fatalf("must not write before retry: wrote=%v body=%q", res.Wrote, rec.Body.String())
	}
}

func TestLoopGuardPassthroughAndTranslated(t *testing.T) {
	var upstreamCanceled atomic.Bool
	loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_loop_trace_1")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_loop\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":150}}}\n\n"))
		_, _ = w.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
		if fl != nil {
			fl.Flush()
		}
		phrases := []string{"Now.\\n", "Writing.\\n", "SECRET_LOOP_CONTENT.\\n", "OK.\\n"}
		for i := 0; i < 600; i++ {
			select {
			case <-r.Context().Done():
				upstreamCanceled.Store(true)
				return
			default:
			}
			_, err := w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + phrases[i%len(phrases)] + "\"}}\n\n"))
			if err != nil {
				upstreamCanceled.Store(true)
				return
			}
			if fl != nil && i%16 == 0 {
				fl.Flush()
			}
		}
		if r.URL.Query().Get("hang") == "1" {
			// Hold the stream open like a runaway model until the gateway cancels it.
			<-r.Context().Done()
			upstreamCanceled.Store(true)
			return
		}
		_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":999}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer loopSrv.Close()

	t.Run("passthrough enabled trips and preserves usage", func(t *testing.T) {
		upstreamCanceled.Store(false)
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:  upstream(t, loopSrv, wire.Anthropic, ""),
			Protocol:  wire.Anthropic,
			Path:      "v1/messages",
			Query:     "hang=1",
			Body:      []byte(`{"model":"claude-x","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
			Meta:      meter.RequestMeta{Model: "claude-x", Stream: true},
			LoopGuard: true,
		}, rec)
		if modelgateway.Classify(err) != modelgateway.ErrorLoopDetected {
			t.Fatalf("got class %v (%v), want loop_detected", modelgateway.Classify(err), err)
		}
		if modelgateway.Classify(err).Retryable() {
			t.Fatalf("loop_detected must not be retryable")
		}
		if !res.Wrote || res.Complete || !res.StreamFailed {
			t.Fatalf("unexpected CallResult flags: %+v", res)
		}
		if res.Usage.Input != 150 {
			t.Fatalf("expected pre-cutoff input tokens 150 preserved, got %+v", res.Usage)
		}
		if res.BackendTraceID != "req_loop_trace_1" {
			t.Fatalf("expected trace id preserved, got %q", res.BackendTraceID)
		}
		if !strings.Contains(rec.Body.String(), loopDetectedMessage) {
			t.Fatalf("expected fixed loop error event in client stream")
		}
		if strings.Contains(err.Error(), "SECRET_") {
			t.Fatalf("error leaked secret: %v", err)
		}
		// Give handler goroutine a brief moment to observe ctx cancellation.
		deadline := time.Now().Add(time.Second)
		for !upstreamCanceled.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !upstreamCanceled.Load() {
			t.Fatalf("expected upstream request to be cancelled on loop trip")
		}
	})

	t.Run("passthrough disabled does not trip", func(t *testing.T) {
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:  upstream(t, loopSrv, wire.Anthropic, ""),
			Protocol:  wire.Anthropic,
			Path:      "v1/messages",
			Body:      []byte(`{"model":"claude-x","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
			Meta:      meter.RequestMeta{Model: "claude-x", Stream: true},
			LoopGuard: false,
		}, rec)
		if err != nil || !res.Complete {
			t.Fatalf("with LoopGuard=false expected normal completion, got err=%v res=%+v", err, res)
		}
	})

	t.Run("translated stream enabled trips", func(t *testing.T) {
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:  upstream(t, loopSrv, wire.Anthropic, ""),
			Protocol:  wire.Chat,
			Path:      translate.Path(wire.Chat),
			Body:      []byte(`{"model":"claude-x","stream":true,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
			Meta:      meter.RequestMeta{Model: "claude-x", Stream: true},
			LoopGuard: true,
		}, rec)
		if modelgateway.Classify(err) != modelgateway.ErrorLoopDetected {
			t.Fatalf("got class %v (%v), want loop_detected", modelgateway.Classify(err), err)
		}
		if !res.Wrote || res.Complete || !res.StreamFailed || res.Usage.Input != 150 {
			t.Fatalf("unexpected CallResult: %+v", res)
		}
		if !strings.Contains(rec.Body.String(), loopDetectedMessage) {
			t.Fatalf("expected fixed loop error event in translated chat stream, got %s", rec.Body.String())
		}
	})

	t.Run("translated collect enabled trips before first byte", func(t *testing.T) {
		rec := httptest.NewRecorder()
		res, err := call(context.Background(), t, New(Options{}), modelgateway.CallRequest{
			Upstream:  upstream(t, loopSrv, wire.Anthropic, ""),
			Protocol:  wire.Chat,
			Path:      translate.Path(wire.Chat),
			Body:      []byte(`{"model":"claude-x","stream":false,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`),
			Meta:      meter.RequestMeta{Model: "claude-x", Stream: false},
			LoopGuard: true,
		}, rec)
		if modelgateway.Classify(err) != modelgateway.ErrorLoopDetected {
			t.Fatalf("got class %v (%v), want loop_detected", modelgateway.Classify(err), err)
		}
		if res.Wrote || rec.Body.Len() != 0 {
			t.Fatalf("collect loop trip must leave Wrote=false: %+v", res)
		}
		if res.Usage.Input != 150 {
			t.Fatalf("expected pre-cutoff input tokens 150 preserved, got %+v", res.Usage)
		}
		// WriteError renders 502 with fixed loop message.
		WriteError(rec, wire.Chat, err)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), loopDetectedMessage) {
			t.Fatalf("WriteError: code=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}
