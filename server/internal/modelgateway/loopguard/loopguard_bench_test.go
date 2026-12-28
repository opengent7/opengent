package loopguard

import (
	"bytes"
	"fmt"
	"testing"
)

func buildChatSSEChunks(n int) [][]byte {
	chunks := make([][]byte, n)
	for i := range n {
		chunks[i] = []byte(fmt.Sprintf(
			"data: {\"id\":\"chatcmpl_1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token_%04d_w%d \"}}]}\n\n",
			i, i*17,
		))
	}
	return chunks
}

func buildAnthropicSSEChunks(n int) [][]byte {
	chunks := make([][]byte, n)
	for i := range n {
		chunks[i] = []byte(fmt.Sprintf(
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"line_%04d_v%d\\n\"}}\n\n",
			i, i*31,
		))
	}
	return chunks
}

func BenchmarkFeedSSE(b *testing.B) {
	chat1000 := buildChatSSEChunks(1000)
	chat5000 := buildChatSSEChunks(5000)
	ant1000 := buildAnthropicSSEChunks(1000)

	var chat1000Total int64
	for _, c := range chat1000 {
		chat1000Total += int64(len(c))
	}
	var chat5000Total int64
	for _, c := range chat5000 {
		chat5000Total += int64(len(c))
	}
	var ant1000Total int64
	for _, c := range ant1000 {
		ant1000Total += int64(len(c))
	}

	b.Run("Chat_1000Chunks", func(b *testing.B) {
		b.SetBytes(chat1000Total)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range chat1000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	b.Run("Chat_5000Chunks", func(b *testing.B) {
		b.SetBytes(chat5000Total)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range chat5000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	b.Run("Anthropic_1000Chunks_Newlines", func(b *testing.B) {
		b.SetBytes(ant1000Total)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range ant1000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	fragRaw := bytes.Join(chat1000[:200], nil)
	b.Run("Chat_200Chunks_1ByteAtATime_SlowNetwork", func(b *testing.B) {
		b.SetBytes(int64(len(fragRaw)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for i := range len(fragRaw) {
				if g.FeedSSE(fragRaw[i : i+1]) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	longToolChunks := make([][]byte, 200)
	var longToolTotal int64
	for i := range longToolChunks {
		var sb bytes.Buffer
		fmt.Fprintf(&sb, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"line_%04d_", i)
		for j := range 96 {
			fmt.Fprintf(&sb, "k%d_v%d_", (i+j)%97, (i*13+j*7)%997)
		}
		sb.WriteString(`\\n"}}` + "\n\n")
		longToolChunks[i] = sb.Bytes()
		longToolTotal += int64(len(longToolChunks[i]))
	}
	b.Run("Anthropic_ToolArgs_200LongLines_1KB", func(b *testing.B) {
		b.SetBytes(longToolTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range longToolChunks {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	longTextChunks := make([][]byte, 200)
	var longTextTotal int64
	for i := range longTextChunks {
		var sb bytes.Buffer
		fmt.Fprintf(&sb, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"para_%04d ", i)
		for j := range 96 {
			fmt.Fprintf(&sb, "word%d_%d ", (i+j)%97, (i*17+j*11)%997)
		}
		sb.WriteString("\\n\"}}]}\n\n")
		longTextChunks[i] = sb.Bytes()
		longTextTotal += int64(len(longTextChunks[i]))
	}
	b.Run("Chat_Text_200LongLines_1KB", func(b *testing.B) {
		b.SetBytes(longTextTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range longTextChunks {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	var multiToolChunks [][]byte
	var multiToolTotal int64
	for call := range 50 {
		start := []byte(fmt.Sprintf("data: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t_%d\",\"name\":\"edit\"}}\n\n", call, call))
		multiToolChunks = append(multiToolChunks, start)
		multiToolTotal += int64(len(start))
		for j := range 20 {
			ev := []byte(fmt.Sprintf("data: {\"type\":\"content_block_delta\",\"index\":%d,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"call_%d_line_%d_val_%d\\\\n\"}}\n\n", call, call, j, call*31+j))
			multiToolChunks = append(multiToolChunks, ev)
			multiToolTotal += int64(len(ev))
		}
		stop := []byte(fmt.Sprintf("data: {\"type\":\"content_block_stop\",\"index\":%d}\n\n", call))
		multiToolChunks = append(multiToolChunks, stop)
		multiToolTotal += int64(len(stop))
	}
	b.Run("Anthropic_50ToolCalls_1000Chunks", func(b *testing.B) {
		b.SetBytes(multiToolTotal)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range multiToolChunks {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})

	chatTool2000 := make([][]byte, 2000)
	var chatTool2000Total int64
	for i := range chatTool2000 {
		chatTool2000[i] = []byte(fmt.Sprintf(
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"func handler_%04d(ctx context.Context) error { return step_%d(ctx) }\\\\n\"}}]}}]}\n\n",
			i, i*23,
		))
		chatTool2000Total += int64(len(chatTool2000[i]))
	}
	b.Run("Chat_ToolCalls_2000Lines", func(b *testing.B) {
		b.SetBytes(chatTool2000Total)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range chatTool2000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected loop trip")
				}
			}
		}
	})
}
