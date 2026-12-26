package chatgpt

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func buildBenchCodexBody(targetBytes int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteString(`{"model":"gpt-6.2-sol","service_tier":"priority","prompt_cache_key":"01234567-89ab-cdef-0123-456789abcdef","stream":true,"store":false,"input":[`)
	snippet := strings.Repeat(`codex conversation turn payload text for benchmarking `, 40)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"message","role":"user","content":[{"type":"input_text","text":"%s %d"}]}`, snippet, i)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkCodexApplyRequestHeaders(b *testing.B) {
	body512 := buildBenchCodexBody(512 << 10)
	b.Run("ApplyRequestHeaders_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(body512)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			h := make(http.Header, 12)
			ApplyRequestHeaders(h, "tok_bench", "acct_bench", body512, nil, true)
			if h.Get(RoutingHintHeader) != "model=gpt-6.2-sol;tier=priority" || h.Get("session-id") != "01234567-89ab-cdef-0123-456789abcdef" {
				b.Fatalf("unexpected headers: hint=%q sid=%q", h.Get(RoutingHintHeader), h.Get("session-id"))
			}
		}
	})
}
