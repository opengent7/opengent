// 来源：yetone/magpie internal/gateway/sniff_test.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package meter

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestSniffAnthropicStream(t *testing.T) {
	s := NewSniffer(wire.Anthropic, "text/event-stream")
	write(s, []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"input_tokens\":12,\"cache_read_input_tokens\":300,\"cache_creation_input_tokens\":40,\"output_tokens\":1}}}\n\n"))
	write(s, []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":57}}\n\n"))
	got := s.Usage()
	want := Usage{Input: 12, Output: 57, CacheRead: 300, CacheWrite: 40, ResponseID: "m"}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestSniffChatStreamSplitAcrossWrites(t *testing.T) {
	s := NewSniffer(wire.Chat, "text/event-stream; charset=utf-8")
	line := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"prompt_tokens_details\":{\"cached_tokens\":60},\"completion_tokens_details\":{\"reasoning_tokens\":5}}}\n\ndata: [DONE]\n\n"
	write(s, []byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}],\"usage\":null}\n\n"+line[:30]))
	write(s, []byte(line[30:]))
	got := s.Usage()
	want := Usage{Input: 40, Output: 20, CacheRead: 60, Reasoning: 5}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestSniffResponsesJSON(t *testing.T) {
	s := NewSniffer(wire.Responses, "application/json")
	write(s, []byte(`{"id":"r","output":[],`))
	write(s, []byte(`"usage":{"input_tokens":50,"output_tokens":9,"input_tokens_details":{"cached_tokens":10}}}`))
	got := s.Usage()
	want := Usage{Input: 40, Output: 9, CacheRead: 10, ResponseID: "r"}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	s = NewSniffer(wire.Responses, "text/event-stream")
	write(s, []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}\n"))
	if got := s.Usage(); got != (Usage{Input: 7, Output: 3}) {
		t.Fatalf("got %+v", got)
	}
}

func TestSniffResponsesMultilineAndUnterminatedSSE(t *testing.T) {
	for _, payload := range []string{
		"event: response.completed\ndata: {\"response\":\ndata: {\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}\n\n",
		"event: response.completed\ndata: {\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}",
	} {
		s := NewSniffer(wire.Responses, "text/event-stream")
		for i := 0; i < len(payload); i += 9 {
			end := i + 9
			if end > len(payload) {
				end = len(payload)
			}
			write(s, []byte(payload[i:end]))
		}
		if got := s.Usage(); got != (Usage{Input: 7, Output: 3}) {
			t.Errorf("usage %+v from %q", got, payload)
		}
	}
}

func TestSniffSingleNewlineEvents(t *testing.T) {
	payload := "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7}}}\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":3}}\n"
	s := NewSniffer(wire.Anthropic, "text/event-stream")
	write(s, []byte(payload))
	if got := s.Usage(); got.Input != 7 || got.Output != 3 {
		t.Errorf("usage %+v", got)
	}
}

func TestSniffCaseInsensitiveEventStreamContentType(t *testing.T) {
	for _, ct := range []string{
		"TEXT/EVENT-STREAM",
		"Text/Event-Stream; charset=UTF-8",
		" text/event-stream ; charset=utf-8",
	} {
		t.Run(ct, func(t *testing.T) {
			s := NewSniffer(wire.Responses, ct)
			write(s, []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":11,\"output_tokens\":4}}}\n\n"))
			if !s.Whole() || !s.Settled() {
				t.Fatalf("expected SSE detection for %q: whole=%v settled=%v", ct, s.Whole(), s.Settled())
			}
			got := s.Usage()
			if got != (Usage{Input: 11, Output: 4, ResponseID: "resp_1"}) {
				t.Fatalf("ct=%q usage=%+v", ct, got)
			}
		})
	}
	nonSSE := NewSniffer(wire.Responses, "text/event-stream-custom")
	write(nonSSE, []byte(`{"id":"r2","usage":{"input_tokens":5,"output_tokens":2}}`))
	if nonSSE.sse {
		t.Fatal("non-standard media type must not be misclassified as SSE")
	}
	if got := nonSSE.Usage(); got != (Usage{Input: 5, Output: 2, ResponseID: "r2"}) {
		t.Fatalf("non-SSE usage=%+v", got)
	}
}

func write(s *Sniffer, b []byte) { _, _ = s.Write(b) }
