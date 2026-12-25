package gateway

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildChatLedgerBenchPayload(targetBytes int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"gpt-5","stream":true,"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],"messages":[{"role":"system","content":"You are a careful coding assistant."}`)
	snippet := strings.Repeat(`func runPipeline(ctx context.Context, payload []byte) error { return dispatch(ctx, payload) }\n`, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i%2 == 0 {
			fmt.Fprintf(&b, `,{"role":"user","content":"Turn %d:\n%s"}`, i, snippet)
		} else {
			fmt.Fprintf(&b, `,{"role":"assistant","content":"Processed turn %d"}`, i)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkMeasureContextSegmentsFromFields(b *testing.B) {
	chat1MB := buildChatLedgerBenchPayload(1 << 20)
	var backing [32]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(chat1MB, backing[:])
	if !ok || overflow {
		b.Fatalf("scan top fields failed: ok=%v overflow=%v", ok, overflow)
	}
	fields := backing[:n]

	b.Run("Chat_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sys, tools, msg := measureContextSegmentsFromFields(wire.Chat, chat1MB, fields)
			if sys == nil || *sys == 0 || tools == nil || *tools == 0 || msg == nil || *msg == 0 {
				b.Fatalf("unexpected segments: sys=%v tools=%v msg=%v", sys, tools, msg)
			}
		}
	})
}
