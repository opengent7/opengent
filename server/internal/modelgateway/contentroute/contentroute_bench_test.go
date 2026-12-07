package contentroute

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildEffortBenchPayload(targetBytes int, header string) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteByte('{')
	b.WriteString(header)
	b.WriteString(`,"messages":[`)
	snippet := strings.Repeat(`const result = await executePlan(step, workspace, options);\n`, 60)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Step %d:\n%s"}]}`, i, snippet)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkApplyReasoningEffort(b *testing.B) {
	for _, sz := range []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
	} {
		antPayload := buildEffortBenchPayload(sz.bytes, `"model":"claude-sonnet-4-5","max_tokens":4096,"output_config":{"effort":"low","format":"text"}`)
		respPayload := buildEffortBenchPayload(sz.bytes, `"model":"gpt-5","reasoning":{"effort":"low","summary":"auto"}`)

		b.Run("Anthropic_High_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Anthropic, antPayload, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Responses_None_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(respPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Responses, respPayload, "none")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}
