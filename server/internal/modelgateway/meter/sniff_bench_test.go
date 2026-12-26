package meter

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildChatSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+3)
	chunks = append(chunks, []byte("data: {\"id\":\"chatcmpl-bench1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"},\"finish_reason\":null}]}\n\n"))
	for i := range n {
		chunks = append(chunks, fmt.Appendf(nil, "data: {\"id\":\"chatcmpl-bench1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token_%04d \"},\"finish_reason\":null}]}\n\n", i))
	}
	chunks = append(chunks,
		[]byte("data: {\"id\":\"chatcmpl-bench1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4096,\"completion_tokens\":1000,\"prompt_tokens_details\":{\"cached_tokens\":2048},\"completion_tokens_details\":{\"reasoning_tokens\":128}}}\n\n"),
		[]byte("data: [DONE]\n\n"),
	)
	return chunks
}

func buildAnthropicSSEChunks(n int) [][]byte {
	chunks := make([][]byte, 0, n+4)
	chunks = append(chunks,
		[]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_bench1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5-20250929\",\"usage\":{\"input_tokens\":2048,\"cache_read_input_tokens\":4096,\"cache_creation_input_tokens\":512,\"output_tokens\":1}}}\n\n"),
		[]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"),
	)
	for i := range n {
		chunks = append(chunks, fmt.Appendf(nil, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"token_%04d \"}}\n\n", i))
	}
	chunks = append(chunks,
		[]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"),
		[]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1000}}\n\n"),
		[]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"),
	)
	return chunks
}

func BenchmarkSnifferSSE(b *testing.B) {
	chatChunks := buildChatSSEChunks(1000)
	var chatTotal int64
	for _, c := range chatChunks {
		chatTotal += int64(len(c))
	}
	b.Run("Chat_1000Chunks", func(b *testing.B) {
		b.SetBytes(chatTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := NewSniffer(wire.Chat, "text/event-stream")
			for _, c := range chatChunks {
				_, _ = s.Write(c)
			}
			u := s.Usage()
			if u.Output != 1000 || u.Stop != "stop" || !s.Whole() {
				b.Fatalf("unexpected chat usage: %+v whole=%v", u, s.Whole())
			}
		}
	})

	antChunks := buildAnthropicSSEChunks(1000)
	var antTotal int64
	for _, c := range antChunks {
		antTotal += int64(len(c))
	}
	b.Run("Anthropic_1000Chunks", func(b *testing.B) {
		b.SetBytes(antTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := NewSniffer(wire.Anthropic, "text/event-stream")
			for _, c := range antChunks {
				_, _ = s.Write(c)
			}
			u := s.Usage()
			if u.Output != 1000 || u.Stop != "end_turn" || !s.Whole() {
				b.Fatalf("unexpected anthropic usage: %+v whole=%v", u, s.Whole())
			}
		}
	})

	geminiChunks := buildGeminiSSEChunks(500, false)
	var geminiTotal int64
	for _, c := range geminiChunks {
		geminiTotal += int64(len(c))
	}
	b.Run("Gemini_500Chunks", func(b *testing.B) {
		b.SetBytes(geminiTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := NewSniffer(wire.Gemini, "text/event-stream")
			for _, c := range geminiChunks {
				_, _ = s.Write(c)
			}
			u := s.Usage()
			if u.Output != 628 || u.Stop != "STOP" || !s.Whole() {
				b.Fatalf("unexpected gemini usage: %+v whole=%v", u, s.Whole())
			}
		}
	})

	geminiWrapped := buildGeminiSSEChunks(500, true)
	var geminiWrappedTotal int64
	for _, c := range geminiWrapped {
		geminiWrappedTotal += int64(len(c))
	}
	b.Run("GeminiWrapped_500Chunks", func(b *testing.B) {
		b.SetBytes(geminiWrappedTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := NewSniffer(wire.Gemini, "text/event-stream")
			for _, c := range geminiWrapped {
				_, _ = s.Write(c)
			}
			u := s.Usage()
			if u.Output != 628 || u.Stop != "STOP" || !s.Whole() {
				b.Fatalf("unexpected gemini wrapped usage: %+v whole=%v", u, s.Whole())
			}
		}
	})

	respCompleted := buildResponsesCompleted512KB()
	b.Run("Responses_Completed_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(respCompleted)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := NewSniffer(wire.Responses, "text/event-stream")
			_, _ = s.Write(respCompleted)
			u := s.Usage()
			if u.Output != 512 || u.Input != 3072 || u.Stop != "tool_calls" || u.ResponseID != "resp_512k" || !s.Whole() {
				b.Fatalf("unexpected responses completed usage: %+v whole=%v", u, s.Whole())
			}
		}
	})
}

func buildGeminiSSEChunks(n int, wrapped bool) [][]byte {
	chunks := make([][]byte, 0, n+2)
	wrap := func(inner string) []byte {
		if wrapped {
			return []byte("data: {\"response\":" + inner + "}\n\n")
		}
		return []byte("data: " + inner + "\n\n")
	}
	for i := range n {
		chunks = append(chunks, wrap(fmt.Sprintf(`{"responseId":"gem_bench_1","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"token_%04d "}]}}],"usageMetadata":{"promptTokenCount":4096,"candidatesTokenCount":%d,"cachedContentTokenCount":1024,"thoughtsTokenCount":128}}`, i, i+1)))
	}
	chunks = append(chunks, wrap(`{"responseId":"gem_bench_1","modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"done"}]}}],"usageMetadata":{"promptTokenCount":4096,"candidatesTokenCount":500,"cachedContentTokenCount":1024,"thoughtsTokenCount":128}}`))
	return chunks
}

func buildResponsesCompleted512KB() []byte {
	var b bytes.Buffer
	b.Grow(560 << 10)
	b.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_512k\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.4\",\"instructions\":\"")
	b.WriteString(strings.Repeat("System instruction line for coding agent context. ", 400))
	b.WriteString(`","tools":[`)
	for i := range 250 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"function","name":"tool_%03d","description":"Tool %03d description with schema details","parameters":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"mode":{"type":"string"}},"required":["path"]}}`, i, i)
	}
	b.WriteString(`],"output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"`)
	b.WriteString(strings.Repeat("reasoning summary content ", 2000))
	b.WriteString(`"}]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"`)
	b.WriteString(strings.Repeat("assistant output payload content ", 6000))
	b.WriteString(`"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_001","arguments":"{\"path\":\"a.go\"}"}],"usage":{"input_tokens":4096,"output_tokens":512,"total_tokens":4608,"input_tokens_details":{"cached_tokens":1024},"output_tokens_details":{"reasoning_tokens":64}}}}` + "\n\n")
	return b.Bytes()
}
