package copilot

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func buildBenchCopilotMessagesPayload(targetBytes int, lastToolResult bool) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"gpt-5.4","stream":true,"messages":[`)
	snippet := strings.Repeat(`func handle(x int) int { return x + 1 }\n`, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			fmt.Fprintf(&b, `{"role":"user","content":"Turn %d:\n%s"}`, i, snippet)
		} else {
			fmt.Fprintf(&b, `{"role":"assistant","content":"Done turn %d"}`, i)
		}
	}
	if lastToolResult {
		b.WriteString(`,{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"ok"},{"type":"tool_result","tool_use_id":"call_2","content":"done"}]}`)
	} else {
		b.WriteString(`,{"role":"user","content":"please summarize"}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func buildBenchCopilotResponsesPayload(targetBytes int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"gpt-5.4","stream":true,"input":[`)
	snippet := strings.Repeat(`item payload text for responses turn `, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"%s %d"}]}`, snippet, i)
	}
	b.WriteString(`,{"type":"message","role":"user","content":[{"type":"input_text","text":"next step"}]}]}`)
	return b.Bytes()
}

func BenchmarkLastRole(b *testing.B) {
	chatUser := buildBenchCopilotMessagesPayload(512<<10, false)
	chatTool := buildBenchCopilotMessagesPayload(512<<10, true)
	respUser := buildBenchCopilotResponsesPayload(512 << 10)

	b.Run("Chat_User_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(chatUser)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := lastRole(chatUser); got != "user" {
				b.Fatalf("got %q, want user", got)
			}
		}
	})
	b.Run("Chat_ToolResult_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(chatTool)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := lastRole(chatTool); got != "tool" {
				b.Fatalf("got %q, want tool", got)
			}
		}
	})
	b.Run("Responses_User_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(respUser)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if got := lastRole(respUser); got != "user" {
				b.Fatalf("got %q, want user", got)
			}
		}
	})
}

func BenchmarkChatObjectBackfillReader(b *testing.B) {
	var missingBuf, presentBuf bytes.Buffer
	for i := range 1000 {
		fmt.Fprintf(&missingBuf, "data: {\"id\":\"chatcmpl-%04d\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token_%04d \"}}]}\n\n", i, i)
		fmt.Fprintf(&presentBuf, "data: {\"id\":\"chatcmpl-%04d\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"token_%04d \"}}]}\n\n", i, i)
	}
	missingBuf.WriteString("data: [DONE]\n\n")
	presentBuf.WriteString("data: [DONE]\n\n")
	missing := missingBuf.Bytes()
	present := presentBuf.Bytes()

	b.Run("MissingObject_1000Chunks", func(b *testing.B) {
		b.SetBytes(int64(len(missing)))
		b.ReportAllocs()
		b.ResetTimer()
		buf := make([]byte, 32<<10)
		for range b.N {
			rd := NewChatObjectBackfillReader(bytes.NewReader(missing))
			if _, err := io.CopyBuffer(io.Discard, rd, buf); err != nil {
				b.Fatalf("copy: %v", err)
			}
		}
	})
	b.Run("PresentObject_1000Chunks", func(b *testing.B) {
		b.SetBytes(int64(len(present)))
		b.ReportAllocs()
		b.ResetTimer()
		buf := make([]byte, 32<<10)
		for range b.N {
			rd := NewChatObjectBackfillReader(bytes.NewReader(present))
			if _, err := io.CopyBuffer(io.Discard, rd, buf); err != nil {
				b.Fatalf("copy: %v", err)
			}
		}
	})
}
