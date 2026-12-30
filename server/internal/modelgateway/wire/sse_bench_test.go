package wire

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func buildBareJSONErrorLines(lineCount int) []byte {
	var b bytes.Buffer
	b.Grow(lineCount * 68)
	b.WriteString("{\n")
	b.WriteString("  \"error\": {\n")
	b.WriteString("    \"type\": \"overloaded_error\",\n")
	b.WriteString("    \"details\": [\n")
	for i := range lineCount {
		comma := ","
		if i == lineCount-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "      {\"idx\": %d, \"msg\": \"upstream overloaded {retry} [soon]\"}%s\n", i, comma)
	}
	b.WriteString("    ]\n")
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.Bytes()
}

func BenchmarkReadSSE_BareJSONMultilineError(b *testing.B) {
	for _, lines := range []int{500, 2000, 5000} {
		payload := buildBareJSONErrorLines(lines)
		b.Run(fmt.Sprintf("lines_%d", lines), func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				var gotEvents int
				err := ReadSSE(bytes.NewReader(payload), func(ev, _ string) error {
					if ev == "error" {
						gotEvents++
					}
					return nil
				})
				if err != nil || gotEvents != 1 {
					b.Fatalf("ReadSSE bare error: gotEvents=%d err=%v", gotEvents, err)
				}
			}
		})
	}
}

func BenchmarkReadSSE_Stream5000(b *testing.B) {
	var raw strings.Builder
	raw.Grow(5000 * 140)
	raw.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":100}}}\n\n")
	raw.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	for i := range 5000 {
		fmt.Fprintf(&raw, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"token_%04d value here \"}}\n\n", i)
	}
	raw.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	raw.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5000}}\n\n")
	raw.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	payload := []byte(raw.String())

	b.Run("ReadSSE_String", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			n := 0
			err := ReadSSE(bytes.NewReader(payload), func(_, _ string) error {
				n++
				return nil
			})
			if err != nil || n != 5005 {
				b.Fatalf("n=%d err=%v", n, err)
			}
		}
	})

	b.Run("ReadSSE_Bytes", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			n := 0
			err := ReadSSEBytes(bytes.NewReader(payload), func(_ string, _ []byte) error {
				n++
				return nil
			})
			if err != nil || n != 5005 {
				b.Fatalf("n=%d err=%v", n, err)
			}
		}
	})
}
