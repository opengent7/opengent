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
		_, looped, err := copyFlushWithHooks(ctx, rec, bytes.NewReader(payload), nil, nil, nil, nil)
		if err != nil || looped {
			b.Fatalf("copyFlush failed: looped=%v err=%v", looped, err)
		}
	}
}

func BenchmarkRewriteThinkingAdaptive(b *testing.B) {
	for _, sz := range []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
	} {
		payload := buildBenchCodingPayload(sz.bytes, `"thinking":{"type":"enabled","budget_tokens":16000}`)
		b.Run("Anthropic_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, ok := rewriteThinkingAdaptive(payload)
				if !ok || len(out) == 0 {
					b.Fatal("expected rewrite")
				}
			}
		})
	}
}

func BenchmarkEnsureAnthropicThinkingBudget(b *testing.B) {
	missingBudget := buildBenchCodingPayload(512<<10, `"thinking":{"type":"enabled"},"output_config":{"effort":"high"}`)
	b.Run("Anthropic_InsertBudget_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(missingBudget)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out := compatBody(wire.Anthropic, missingBudget, "claude-sonnet-4-5", true)
			if len(out) == 0 {
				b.Fatal("empty output")
			}
		}
	})
}

func BenchmarkIsEmptyReplyJSON(b *testing.B) {
	text32K := strings.Repeat("func processItem(id int) error { return handle(id) } ", 600)
	chatReply := []byte(`{"id":"chatcmpl_1","object":"chat.completion","created":1700000000,"model":"gpt-5","choices":[{"index":0,"message":{"role":"assistant","content":"` + text32K + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":8000}}`)
	antReply := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"thinking","thinking":"` + text32K[:4096] + `"},{"type":"text","text":"` + text32K + `"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":8000}}`)
	respReply := []byte(`{"id":"resp_1","object":"response","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text32K + `"}]}]}`)
	gemReply := []byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text32K + `"}]},"finishReason":"STOP"}]}`)

	cases := []struct {
		name  string
		proto wire.Protocol
		body  []byte
	}{
		{"Chat_32KB", wire.Chat, chatReply},
		{"Anthropic_36KB", wire.Anthropic, antReply},
		{"Responses_32KB", wire.Responses, respReply},
		{"Gemini_32KB", wire.Gemini, gemReply},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.body)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if isEmptyReplyJSON(tc.proto, tc.body) {
					b.Fatal("expected non-empty reply")
				}
			}
		})
	}
}
