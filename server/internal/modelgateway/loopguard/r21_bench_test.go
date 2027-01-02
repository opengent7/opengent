package loopguard

import (
	"fmt"
	"strings"
	"testing"
)

func buildR21NonWordToolSSE(lines int) [][]byte {
	chunks := make([][]byte, lines)
	for i := range lines {
		chunks[i] = []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"}\\\\n\"}}]}}]}\n\n")
	}
	return chunks
}

func buildR21Period4NonWordToolSSE(lines int) [][]byte {
	pats := []string{"}\\\\n", "0x00 0x01\\\\n", "--------\\\\n", "12345 67890\\\\n"}
	chunks := make([][]byte, lines)
	for i := range lines {
		chunks[i] = []byte(fmt.Sprintf(
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"%s\"}}]}}]}\n\n",
			pats[i%len(pats)],
		))
	}
	return chunks
}

func buildR21UnitCyclePeriod51Text(repeats int) string {
	var sb strings.Builder
	for range repeats {
		for i := range 25 {
			fmt.Fprintf(&sb, "Sentence alpha_%02d explains step %c.\n", i, rune('A'+(i%26)))
		}
		for i := range 26 {
			fmt.Fprintf(&sb, "0x%04x\n", i)
		}
	}
	return sb.String()
}

func BenchmarkR21LoopGuard(b *testing.B) {
	nonWord2000 := buildR21NonWordToolSSE(2000)
	var nonWordBytes int64
	for _, c := range nonWord2000 {
		nonWordBytes += int64(len(c))
	}
	b.Run("ArgCycle_2000NonWordLines_SSE", func(b *testing.B) {
		b.SetBytes(nonWordBytes)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range nonWord2000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected trip on non-word tool args")
				}
			}
		}
	})

	period4NonWord2000 := buildR21Period4NonWordToolSSE(2000)
	var period4Bytes int64
	for _, c := range period4NonWord2000 {
		period4Bytes += int64(len(c))
	}
	b.Run("ArgCycle_2000Period4NonWordLines_SSE", func(b *testing.B) {
		b.SetBytes(period4Bytes)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			for _, c := range period4NonWord2000 {
				if g.FeedSSE(c) {
					b.Fatal("unexpected trip on period-4 non-word tool args")
				}
			}
		}
	})

	unitText := buildR21UnitCyclePeriod51Text(40)
	b.Run("UnitCycle_2040MixedPeriod51_FeedText", func(b *testing.B) {
		b.SetBytes(int64(len(unitText)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			g := New()
			if g.FeedText(unitText) {
				b.Fatal("unexpected trip on period-51 mixed text")
			}
		}
	})

	b.Run("UnitCycle_Direct_2000NonWordHasPeriod", func(b *testing.B) {
		raw := []byte("}")
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			var c unitCycle
			for range 2000 {
				c.addBytes(raw, false, false)
				if c.hasPeriod() {
					b.Fatal("unexpected trip")
				}
			}
		}
	})
}
