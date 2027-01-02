package meter

import (
	"fmt"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildPerf10WHChatCamelExtChunks(n int) [][]byte {
	chunks := make([][]byte, 0, max(n, 0))
	chunks = append(chunks, []byte("data: {\"id\":\"chatcmpl-ext1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"serviceTier\":\"default\",\"providerName\":\"openai\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"},\"finish_reason\":null}]}\n\n"))
	for i := range n {
		chunks = append(chunks, fmt.Appendf(nil, "data: {\"id\":\"chatcmpl-ext1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"serviceTier\":\"default\",\"providerName\":\"openai\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token_%05d \"},\"finish_reason\":null}]}\n\n", i))
	}
	chunks = append(chunks,
		[]byte("data: {\"id\":\"chatcmpl-ext1\",\"object\":\"chat.completion.chunk\",\"created\":1761000000,\"model\":\"gpt-5-2025-08-07\",\"serviceTier\":\"default\",\"providerName\":\"openai\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8192,\"completion_tokens\":10000,\"prompt_tokens_details\":{\"cached_tokens\":4096},\"completion_tokens_details\":{\"reasoning_tokens\":256}}}\n\n"),
		[]byte("data: [DONE]\n\n"),
	)
	return chunks
}

func buildPerf10WHResponsesDeltaChunks(n int) [][]byte {
	chunks := make([][]byte, 0, max(n, 0))
	chunks = append(chunks, []byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_10k\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\"}}\n\n"))
	for i := range n {
		chunks = append(chunks, fmt.Appendf(nil, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"token_%05d \"}\n\n", i))
	}
	chunks = append(chunks, []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_10k\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"output\":[{\"type\":\"message\"}],\"usage\":{\"input_tokens\":8192,\"output_tokens\":10000,\"input_tokens_details\":{\"cached_tokens\":4096},\"output_tokens_details\":{\"reasoning_tokens\":256}}}}\n\n"))
	return chunks
}

func BenchmarkPerf10WHSniffer_10kTokens_ChatCamelCaseExt(b *testing.B) {
	chunks := buildPerf10WHChatCamelExtChunks(10000)
	var total int64
	for _, c := range chunks {
		total += int64(len(c))
	}
	b.SetBytes(total)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		s := NewSniffer(wire.Chat, "text/event-stream")
		for _, c := range chunks {
			_, _ = s.Write(c)
		}
		u := s.Usage()
		if u.Output != 10000 || u.Input != 4096 || u.CacheRead != 4096 || u.Reasoning != 256 || u.Stop != "stop" || !s.Whole() || !s.HasContent() {
			b.Fatalf("unexpected chat usage: %+v whole=%v content=%v", u, s.Whole(), s.HasContent())
		}
	}
}

func BenchmarkPerf10WHSniffer_10kTokens_AnthropicDelta(b *testing.B) {
	chunks := buildAnthropicSSEChunks(10000)
	chunks[len(chunks)-2] = []byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":10000}}\n\n")
	var total int64
	for _, c := range chunks {
		total += int64(len(c))
	}
	b.SetBytes(total)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		for _, c := range chunks {
			_, _ = s.Write(c)
		}
		u := s.Usage()
		if u.Output != 10000 || u.Input != 2048 || u.CacheRead != 4096 || u.CacheWrite != 512 || u.Stop != "end_turn" || !s.Whole() || !s.HasContent() {
			b.Fatalf("unexpected anthropic usage: %+v whole=%v content=%v", u, s.Whole(), s.HasContent())
		}
	}
}

func BenchmarkPerf10WHSniffer_10kTokens_ResponsesDelta(b *testing.B) {
	chunks := buildPerf10WHResponsesDeltaChunks(10000)
	var total int64
	for _, c := range chunks {
		total += int64(len(c))
	}
	b.SetBytes(total)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		s := NewSniffer(wire.Responses, "text/event-stream")
		for _, c := range chunks {
			_, _ = s.Write(c)
		}
		u := s.Usage()
		if u.Output != 10000 || u.Input != 4096 || u.CacheRead != 4096 || u.Reasoning != 256 || u.Stop != "end_turn" || !s.Whole() || !s.HasContent() {
			b.Fatalf("unexpected responses usage: %+v whole=%v content=%v", u, s.Whole(), s.HasContent())
		}
	}
}
