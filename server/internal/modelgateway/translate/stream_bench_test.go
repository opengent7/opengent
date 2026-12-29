package translate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

type benchClock struct{ t time.Time }

func (c benchClock) Now() time.Time { return c.t }

type discardResponseWriter struct {
	hdr     http.Header
	code    int
	writes  int
	flushes int
	bytes   int64
}

func newDiscardResponseWriter() *discardResponseWriter {
	return &discardResponseWriter{hdr: make(http.Header, 4)}
}

func (w *discardResponseWriter) Header() http.Header  { return w.hdr }
func (w *discardResponseWriter) WriteHeader(code int) { w.code = code }
func (w *discardResponseWriter) Flush()               { w.flushes++ }
func (w *discardResponseWriter) Write(p []byte) (int, error) {
	w.writes++
	w.bytes += int64(len(p))
	return len(p), nil
}

func (w *discardResponseWriter) reset() {
	clear(w.hdr)
	w.code = 0
	w.writes = 0
	w.flushes = 0
	w.bytes = 0
}

type failingResponseWriter struct {
	hdr       http.Header
	code      int
	failAfter int
	writes    int
	flushes   int
	err       error
}

func (w *failingResponseWriter) Header() http.Header  { return w.hdr }
func (w *failingResponseWriter) WriteHeader(code int) { w.code = code }
func (w *failingResponseWriter) Flush()               { w.flushes++ }
func (w *failingResponseWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes > w.failAfter {
		return 0, w.err
	}
	return len(p), nil
}

type slowConsumerResponseWriter struct {
	hdr             http.Header
	code            int
	writes          int
	flushes         int
	bytes           int64
	maxFrameBytes   int
	unflushedWrites int
	maxUnflushed    int
}

func (w *slowConsumerResponseWriter) Header() http.Header  { return w.hdr }
func (w *slowConsumerResponseWriter) WriteHeader(code int) { w.code = code }
func (w *slowConsumerResponseWriter) Flush() {
	w.flushes++
	w.unflushedWrites = 0
}

func (w *slowConsumerResponseWriter) Write(p []byte) (int, error) {
	w.writes++
	w.unflushedWrites++
	if w.unflushedWrites > w.maxUnflushed {
		w.maxUnflushed = w.unflushedWrites
	}
	if len(p) > w.maxFrameBytes {
		w.maxFrameBytes = len(p)
	}
	for off := 0; off < len(p); off += 64 {
		end := min(off+64, len(p))
		w.bytes += int64(end - off)
	}
	return len(p), nil
}

func buildAnthropicSSE5000() []byte {
	var b bytes.Buffer
	b.Grow(5000 * 145)
	b.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_bench_1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":1024,\"cache_read_input_tokens\":512,\"output_tokens\":1}}}\n\n")
	b.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"chunk_%04d sample output text \"}}\n\n", i)
	}
	b.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5000}}\n\n")
	b.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return b.Bytes()
}

func buildChatSSE5000() []byte {
	var b bytes.Buffer
	b.Grow(5000 * 135)
	b.WriteString("data: {\"id\":\"chatcmpl-bench-1\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "data: {\"id\":\"chatcmpl-bench-1\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk_%04d sample output text \"}}]}\n\n", i)
	}
	b.WriteString("data: {\"id\":\"chatcmpl-bench-1\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	b.WriteString("data: {\"id\":\"chatcmpl-bench-1\",\"model\":\"gpt-5\",\"choices\":[],\"usage\":{\"prompt_tokens\":1536,\"completion_tokens\":5000,\"prompt_tokens_details\":{\"cached_tokens\":512}}}\n\n")
	b.WriteString("data: [DONE]\n\n")
	return b.Bytes()
}

func buildResponsesSSE5000() []byte {
	var b bytes.Buffer
	b.Grow(5000 * 145)
	b.WriteString("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_bench_1\",\"model\":\"gpt-5\"}}\n\n")
	b.WriteString("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\"}}\n\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"chunk_%04d sample output text \"}\n\n", i)
	}
	b.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_bench_1\",\"model\":\"gpt-5\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1536,\"output_tokens\":5000,\"input_tokens_details\":{\"cached_tokens\":512}}}}\n\n")
	return b.Bytes()
}

func buildResponsesInterleavedToolArgs() []string {
	lines := make([]string, 0, 1505)
	lines = append(lines, `{"type":"response.created","response":{"id":"resp_inter","model":"gpt-5"}}`)
	lines = append(lines, `{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_big","name":"write_file"}}`)
	lines = append(lines, `{"type":"response.function_call_arguments.delta","delta":"{\"path\":\"main.go\",\"content\":\""}`)
	argChunk := strings.Repeat("a", 200)
	argEvent := fmt.Sprintf(`{"type":"response.function_call_arguments.delta","delta":"%s"}`, argChunk)
	reasonEvent := `{"type":"response.reasoning_summary_text.delta","delta":"step "}`
	for i := range 500 {
		lines = append(lines, argEvent)
		lines = append(lines, reasonEvent)
		lines = append(lines, reasonEvent)
		_ = i
	}
	lines = append(lines, `{"type":"response.function_call_arguments.delta","delta":"\"}"}`)
	lines = append(lines, `{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_big","name":"write_file"}}`)
	lines = append(lines, `{"type":"response.completed","response":{"id":"resp_inter","model":"gpt-5","status":"completed","usage":{"input_tokens":100,"output_tokens":200}}}`)
	return lines
}

func BenchmarkStream_5000Chunks(b *testing.B) {
	clk := benchClock{t: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)}
	anthSSE := buildAnthropicSSE5000()
	chatSSE := buildChatSSE5000()
	respSSE := buildResponsesSSE5000()
	req := &Request{Model: "bench-model", Stream: true}

	cases := []struct {
		name     string
		client   wire.Protocol
		upstream wire.Protocol
		payload  []byte
	}{
		{"Anthropic_to_Chat", wire.Chat, wire.Anthropic, anthSSE},
		{"Anthropic_to_Responses", wire.Responses, wire.Anthropic, anthSSE},
		{"Chat_to_Anthropic", wire.Anthropic, wire.Chat, chatSSE},
		{"Responses_to_Anthropic", wire.Anthropic, wire.Responses, respSSE},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			w := newDiscardResponseWriter()
			var rdr bytes.Reader
			b.SetBytes(int64(len(tc.payload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				w.reset()
				rdr.Reset(tc.payload)
				out, err := Stream(tc.client, tc.upstream, req, &rdr, w, Options{Clock: clk})
				if err != nil || !out.Ended || out.Failed {
					b.Fatalf("Stream failed: out=%+v err=%v", out, err)
				}
			}
		})
	}
}

func BenchmarkStream_Bad1_DroppedClient(b *testing.B) {
	clk := benchClock{t: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)}
	anthSSE := buildAnthropicSSE5000()
	req := &Request{Model: "bench-model", Stream: true}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"ClosedPipe", io.ErrClosedPipe},
		{"EPIPE", syscall.EPIPE},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var rdr bytes.Reader
			var lastWrites int
			b.SetBytes(int64(len(anthSSE)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				w := &failingResponseWriter{
					hdr:       make(http.Header, 4),
					failAfter: 10,
					err:       tc.err,
				}
				rdr.Reset(anthSSE)
				_, err := Stream(wire.Chat, wire.Anthropic, req, &rdr, w, Options{Clock: clk})
				if err != nil && !errors.Is(err, tc.err) {
					b.Fatalf("unexpected error: %v", err)
				}
				lastWrites = w.writes
			}
			b.ReportMetric(float64(lastWrites), "writes/op")
		})
	}
}

func BenchmarkResponsesDecoder_Bad2_InterleavedToolArgs(b *testing.B) {
	lines := buildResponsesInterleavedToolArgs()
	var totalBytes int64
	for _, l := range lines {
		totalBytes += int64(len(l))
	}
	b.SetBytes(totalBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		d := &responsesDecoder{}
		var toolArgsBytes int
		var thinkCount int
		emit := func(ev Event) {
			switch ev.Kind {
			case KToolArgs:
				toolArgsBytes += len(ev.Text)
			case KThink:
				thinkCount++
			}
		}
		for _, line := range lines {
			if err := d.decode(line, emit); err != nil {
				b.Fatalf("decode: %v", err)
			}
		}
		if toolArgsBytes < 100000 || thinkCount != 1000 {
			b.Fatalf("unexpected counts: toolArgsBytes=%d thinkCount=%d", toolArgsBytes, thinkCount)
		}
	}
}

func BenchmarkStream_Bad4_SlowConsumer(b *testing.B) {
	clk := benchClock{t: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)}
	anthSSE := buildAnthropicSSE5000()
	req := &Request{Model: "bench-model", Stream: true}

	b.SetBytes(int64(len(anthSSE)))
	b.ReportAllocs()
	b.ResetTimer()
	var lastFlushes, lastMaxUnflushed, lastMaxFrame int
	for range b.N {
		w := &slowConsumerResponseWriter{hdr: make(http.Header, 4)}
		out, err := Stream(wire.Chat, wire.Anthropic, req, bytes.NewReader(anthSSE), w, Options{Clock: clk})
		if err != nil || !out.Ended || out.Failed {
			b.Fatalf("Stream failed: out=%+v err=%v", out, err)
		}
		lastFlushes = w.flushes
		lastMaxUnflushed = w.maxUnflushed
		lastMaxFrame = w.maxFrameBytes
	}
	b.ReportMetric(float64(lastFlushes), "flushes/op")
	b.ReportMetric(float64(lastMaxUnflushed), "max_unflushed")
	b.ReportMetric(float64(lastMaxFrame), "max_frame_B")
}
