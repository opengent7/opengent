package native

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildBenchCodingPayload(targetBytes int, extraFields string) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":16000,"stream":true,`)
	if extraFields != "" {
		b.WriteString(extraFields)
		b.WriteByte(',')
	}
	b.WriteString(`"tools":[{"name":"read_file","description":"Read file contents","input_schema":{"type":"object","properties":{"path":{"type":"string"},"start_line":{"type":"integer"}},"required":["path"]}},{"name":"edit_file","description":"Edit a source file","input_schema":{"type":"object","properties":{"path":{"type":"string"},"diff":{"type":"string"}},"required":["path","diff"]}}],"messages":[`)
	snippet := strings.Repeat(`func processRequest(ctx context.Context, payload []byte) error { return handlePayload(ctx, payload) }\n`, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Turn %d analysis of module %d:\n%s"}]}`, i, i, snippet)
		} else {
			fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"text","text":"Inspecting turn %d"},{"type":"tool_use","id":"toolu_%04d","name":"read_file","input":{"path":"internal/service/handler_%d.go"}}]}`, i, i, i)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkCompatBody(b *testing.B) {
	sizes := []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
	}
	for _, sz := range sizes {
		antPayload := buildBenchCodingPayload(sz.bytes, `"thinking":{"type":"enabled","budget_tokens":4096}`)
		chatPayload := buildBenchCodingPayload(sz.bytes, "")
		chatWithOpts := buildBenchCodingPayload(sz.bytes, `"stream_options":{"include_usage":true}`)

		b.Run("Anthropic_RewriteModel_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := compatBody(wire.Anthropic, antPayload, "claude-opus-4-5", true)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Chat_AddStreamOptions_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(chatPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := compatBody(wire.Chat, chatPayload, "gpt-5", true)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Chat_NoOpStreamOptions_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(chatWithOpts)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := compatBody(wire.Chat, chatWithOpts, "", true)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Anthropic_SameModelNoOp_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := compatBody(wire.Anthropic, antPayload, "claude-sonnet-4-5", true)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Chat_SameModelAndStreamOptsNoOp_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(chatWithOpts)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := compatBody(wire.Chat, chatWithOpts, "claude-sonnet-4-5", true)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}

func BenchmarkCopyFlush(b *testing.B) {
	payload := []byte(strings.Repeat("data: {\"choices\":[{\"delta\":{\"content\":\"hello \"}}]}\n\n", 100))
	ctx := context.Background()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		_, looped, err := copyFlush(ctx, rec, bytes.NewReader(payload), nil, nil)
		if err != nil || looped {
			b.Fatalf("copyFlush failed: looped=%v err=%v", looped, err)
		}
	}
}
