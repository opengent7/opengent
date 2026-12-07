package meter

import (
	"fmt"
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
}
