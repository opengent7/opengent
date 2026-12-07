package translate

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildSessionBenchPayload(msgCount int, msgBytes int) []byte {
	var b bytes.Buffer
	b.Grow(msgCount*msgBytes + 4096)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"messages":[`)
	pad := strings.Repeat(`func work(x int) int { return x + 1 }\n`, max(msgBytes/38, 1))
	for i := range msgCount {
		if i > 0 {
			b.WriteByte(',')
		}
		switch {
		case i == msgCount-1:
			b.WriteString(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_99","content":"ok"},{"type":"text","text":"continue"}]}`)
		case i%2 == 0:
			fmt.Fprintf(&b, `{"role":"user","content":"Turn %d:\n%s"}`, i, pad)
		default:
			fmt.Fprintf(&b, `{"role":"assistant","content":"Reply %d:\n%s"}`, i, pad)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkPrefixHash(b *testing.B) {
	payload := buildSessionBenchPayload(100, 5*1024)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		h := PrefixHash(wire.Anthropic, payload)
		if len(h) != 64 {
			b.Fatalf("unexpected hash: %q", h)
		}
	}
}

func BenchmarkIsNewUserTurn(b *testing.B) {
	payload := buildSessionBenchPayload(100, 5*1024)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if IsNewUserTurn(wire.Anthropic, payload) {
			b.Fatal("expected tool_result turn to return false")
		}
	}
}
