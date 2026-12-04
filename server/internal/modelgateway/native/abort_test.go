package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var errClientGone = errors.New("client connection closed")

// leavingClient is a client that disconnects as soon as the reply written to it contains at ("" is its first
// bytes): its request's ctx is cancelled and every later write fails, as on a closed connection.
type leavingClient struct {
	*httptest.ResponseRecorder
	at     string
	cancel context.CancelFunc
	gone   bool
}

func (c *leavingClient) Write(b []byte) (int, error) {
	if c.gone {
		return 0, errClientGone
	}
	n, err := c.ResponseRecorder.Write(b)
	if strings.Contains(c.Body.String(), c.at) {
		c.gone = true
		c.cancel()
	}
	return n, err
}

// heldUpstream serves sent and flushes it, then holds the stream open until the Gateway's request to it ends
// — its own end (EOF, or a [DONE] still to come) is never read before the client goes, deterministically.
// With hold false it ends the stream after sent.
func heldUpstream(t *testing.T, sent string, hold bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sent)
		w.(http.Flusher).Flush()
		if !hold {
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// raceWant is how a call whose client left comes out.
type raceWant struct {
	class    modelgateway.ErrorClass
	complete bool
	input    int
	output   int
}

// TestClientLeavesAfterTheReplysEnd: a client that disconnects once the reply's terminal event (and its usage)
// reached it — Codex closes the stream on response.completed, before the Gateway has read the upstream's
// [DONE] / EOF — had the whole reply: succeeded with complete usage. A client that leaves before it is a
// client abort with the usage so far. Passthrough, each protocol; the upstream holds its stream open after
// what it sent, so the Gateway's next read only ends with the client's cancellation (the race, made
// deterministic).
func TestClientLeavesAfterTheReplysEnd(t *testing.T) {
	anthropicReply := fixture(t, "anthropic_messages.sse")
	chatReply := fixture(t, "openai_chat_completions.sse")
	chatNoUsage := cutBefore(t, chatReply, `data: {"id":"chatcmpl-FAKEFIXTURE","object":"chat.completion.chunk","created":1761000000,"model":"gpt-5-2025-08-07","choices":[],"usage"`)
	responsesNoData := cutBefore(t, responsesSSE, "event: response.completed") + "event: response.completed\n"
	ok := func(in, out int) raceWant { return raceWant{complete: true, input: in, output: out} }
	aborted := func(in, out int) raceWant {
		return raceWant{class: modelgateway.ErrorClientAborted, input: in, output: out}
	}
	cases := []struct {
		name  string
		proto wire.Protocol
		sent  string
		want  raceWant
	}{
		{"responses after response.completed", wire.Responses, responsesSSE, ok(40, 7)},
		{"responses after a relay's [DONE]", wire.Responses, responsesSSE + "data: [DONE]\n\n", ok(40, 7)},
		{"responses before response.completed", wire.Responses, cutBefore(t, responsesSSE, "event: response.completed"), aborted(0, 0)},
		{"responses terminal name without its data", wire.Responses, responsesNoData, aborted(0, 0)},
		{"anthropic after message_stop", wire.Anthropic, anthropicReply, ok(1203, 87)},
		{"anthropic before message_stop", wire.Anthropic, cutBefore(t, anthropicReply, "event: message_stop"), aborted(1203, 87)},
		{"anthropic mid-answer", wire.Anthropic, cutBefore(t, anthropicReply, "event: message_delta"), aborted(1203, 1)},
		{"chat after [DONE]", wire.Chat, chatReply, ok(1024, 64)},
		{"chat after finish_reason and usage", wire.Chat, cutBefore(t, chatReply, "data: [DONE]"), ok(1024, 64)},
		{"chat after finish_reason without usage", wire.Chat, chatNoUsage, aborted(0, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := heldUpstream(t, tc.sent, true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &leavingClient{ResponseRecorder: httptest.NewRecorder(), at: tc.sent, cancel: cancel}
			var logs bytes.Buffer
			res, err := call(ctx, t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, tc.proto, ""), Protocol: tc.proto, Path: translate.Path(tc.proto),
				Body: []byte(streamBody(tc.proto)),
			}, w)
			assertRace(t, res, err, tc.want)
			assertNoLeak(t, logs.String(), res, err)
		})
	}
}

// TestTranslatedClientLeavesAfterTheReplysEnd: translated, the client's terminal event (and Chat's
// finish_reason / usage chunks) are only written once the upstream's stream has been read to its end, so a
// client that leaves right after its terminal event cannot cut the upstream's read: succeeded, complete. A
// client that leaves before is a client abort.
func TestTranslatedClientLeavesAfterTheReplysEnd(t *testing.T) {
	anthropicReply := fixture(t, "anthropic_messages.sse")
	chatReply := fixture(t, "openai_chat_completions.sse")
	terminal := map[wire.Protocol]string{wire.Anthropic: "message_stop", wire.Responses: "response.completed", wire.Chat: "[DONE]"}
	for _, tc := range []struct {
		up, client wire.Protocol
		reply      string
		cut        string // where a stream cut before its end stops
		in, out    int
	}{
		{wire.Responses, wire.Anthropic, responsesSSE, "event: response.completed", 40, 7},
		{wire.Responses, wire.Chat, responsesSSE, "event: response.completed", 40, 7},
		{wire.Anthropic, wire.Responses, anthropicReply, "event: message_delta", 1203, 87},
		{wire.Anthropic, wire.Chat, anthropicReply, "event: message_delta", 1203, 87},
		{wire.Chat, wire.Responses, chatReply, "data: [DONE]", 1024, 64},
		{wire.Chat, wire.Anthropic, chatReply, "data: [DONE]", 1024, 64},
	} {
		t.Run(fmt.Sprintf("%s from %s", tc.client, tc.up), func(t *testing.T) {
			for _, leave := range []string{"after", "before"} {
				sent, hold, at, want := tc.reply, false, terminal[tc.client], raceWant{complete: true, input: tc.in, output: tc.out}
				if leave == "before" {
					sent, hold, at = cutBefore(t, tc.reply, tc.cut), true, ""
					want = raceWant{class: modelgateway.ErrorClientAborted, input: -1, output: -1}
				}
				srv := heldUpstream(t, sent, hold)
				ctx, cancel := context.WithCancel(context.Background())
				w := &leavingClient{ResponseRecorder: httptest.NewRecorder(), at: at, cancel: cancel}
				var logs bytes.Buffer
				res, err := call(ctx, t, newPlugin(&logs), modelgateway.CallRequest{
					Upstream: upstream(t, srv, tc.up, ""), Protocol: tc.client, Path: translate.Path(tc.client),
					Body: []byte(streamBody(tc.client)),
				}, w)
				cancel()
				if leave == "after" && !strings.Contains(w.Body.String(), terminal[tc.client]) {
					t.Fatalf("%s: the client never had its terminal event: %s", leave, w.Body.String())
				}
				assertRace(t, res, err, want)
				assertNoLeak(t, logs.String(), res, err)
			}
		})
	}
}

func assertRace(t *testing.T, res modelgateway.CallResult, err error, want raceWant) {
	t.Helper()
	if modelgateway.Classify(err) != want.class || res.Complete != want.complete || res.StreamFailed || !res.Wrote ||
		want.input >= 0 && res.Usage.Input != want.input || want.output >= 0 && res.Usage.Output != want.output {
		t.Fatalf("result %+v, error %v; want %+v", res, err, want)
	}
}

// TestCopyFlushDelivered: the reply's end only counts as delivered when it was written and flushed to a
// client still there; a client already gone when the terminal chunk was written did not get it.
func TestCopyFlushDelivered(t *testing.T) {
	end := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	for _, tc := range []struct {
		name      string
		goneFirst bool
		want      bool
	}{{"client there", false, true}, {"client already gone", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.goneFirst {
				cancel()
			}
			sniff := meter.NewSniffer(wire.Anthropic, "text/event-stream")
			rec := httptest.NewRecorder()
			r := io.MultiReader(strings.NewReader(end), errReader{})
			delivered, _, err := copyFlush(ctx, rec, io.TeeReader(r, sniff), sniff.Settled, nil)
			if err == nil || delivered != tc.want {
				t.Fatalf("delivered %v, error %v", delivered, err)
			}
		})
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, context.Canceled }

// failingFlushClient buffers writes successfully but reports a connection failure at flush time.
type failingFlushClient struct {
	*httptest.ResponseRecorder
	err error
}

func (c *failingFlushClient) FlushError() error { return c.err }

func TestCopyFlushStopsOnFlushFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "successful flush"},
		{name: "unsupported flush", err: http.ErrNotSupported},
		{name: "connection failure", err: errClientGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := strings.NewReader(strings.Repeat("x", 2*copyChunk))
			w := &failingFlushClient{ResponseRecorder: httptest.NewRecorder(), err: tc.err}
			delivered, _, err := copyFlush(context.Background(), w, r, func() bool { return true }, nil)
			if errors.Is(tc.err, errClientGone) {
				if !errors.Is(err, errClientGone) || delivered || r.Len() != copyChunk {
					t.Fatalf("flush failure: delivered=%v, unread=%d, error=%v", delivered, r.Len(), err)
				}
				return
			}
			if err != nil || !delivered || r.Len() != 0 {
				t.Fatalf("accepted flush: delivered=%v, unread=%d, error=%v", delivered, r.Len(), err)
			}
		})
	}
}

type failedReplyClient struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (c *failedReplyClient) Write([]byte) (int, error) {
	if c.cancel != nil {
		c.cancel()
	}
	return 0, errors.New("SECRET_CLIENT_WRITE_ERROR")
}

func TestTranslatedNonStreamingWriteFailure(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled=%v", canceled), func(t *testing.T) {
			srv := heldUpstream(t, responsesSSE, false)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &failedReplyClient{ResponseRecorder: httptest.NewRecorder()}
			want := modelgateway.ErrorUpstreamStream
			if canceled {
				w.cancel = cancel
				want = modelgateway.ErrorClientAborted
			}
			var logs bytes.Buffer
			res, err := call(ctx, t, newPlugin(&logs), modelgateway.CallRequest{
				Upstream: upstream(t, srv, wire.Responses, ""),
				Protocol: wire.Chat, Path: translate.Path(wire.Chat),
				Body: []byte(`{"model":"test","messages":[{"role":"user","content":"test"}]}`),
			}, w)
			if modelgateway.Classify(err) != want || !res.Wrote || !res.Complete || res.Usage.Output != 7 {
				t.Fatalf("result=%+v, error=%v; want class=%s with complete upstream usage", res, err, want)
			}
			assertNoLeak(t, logs.String(), res, err)
		})
	}
}
