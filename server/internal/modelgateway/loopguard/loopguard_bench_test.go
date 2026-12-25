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
}
