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

func buildBenchCodexBodyWith100Tools(turns int, toolCount int, salt int) []byte {
	var b bytes.Buffer
	b.Grow(256 << 10)
	b.WriteString(`{"model":"gpt-6.2-sol","service_tier":"fast","prompt_cache_key":"01234567-89ab-cdef-0123-456789abcdef","stream":false,"max_output_tokens":4096,"temperature":0.2,"reasoning":{"effort":"high"},"input":[`)
	snippet := strings.Repeat(`func processTurn(ctx context.Context, req *Request) error { return dispatch(ctx, req) } `, 20)
	for i := range turns {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		fmt.Fprintf(&b, `{"type":"message","role":"%s","content":[{"type":"input_text","text":"Turn %d %s"}]}`, role, i, snippet)
	}
	b.WriteString(`],"tools":[`)
	for i := range toolCount {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"function","name":"mcp_tool_%d_%d","description":"Execute MCP tool %d operation on workspace resources","strict":true,"parameters":{"type":"object","additionalProperties":false,"required":["target","mode","options"],"properties":{"target":{"type":"string","description":"Target identifier"},"mode":{"oneOf":[{"type":"string","enum":["fast","safe"]},{"type":"object","additionalProperties":false,"required":["custom"],"properties":{"custom":{"type":"string"}}}]},"options":{"type":"object","additionalProperties":false,"required":["retries","tags"],"properties":{"retries":{"type":"integer"},"tags":{"type":"array","items":{"oneOf":[{"type":"string"},{"type":"integer"}]}}}}}}}`, salt, i, i)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkCodexRewriteResponsesBody_Large100Tools(b *testing.B) {
	warmBody := buildBenchCodexBodyWith100Tools(60, 100, 0)

	b.Run("Warm", func(b *testing.B) {
		_, _, _ = RewriteResponsesBodyWithMeta(warmBody, "")
		b.SetBytes(int64(len(warmBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, _, ok := RewriteResponsesBodyWithMeta(warmBody, "")
			if !ok || len(out) == 0 {
				b.Fatal("expected rewrite ok")
			}
		}
	})

	b.Run("Cold", func(b *testing.B) {
		b.SetBytes(int64(len(warmBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			b.StopTimer()
			coldBody := buildBenchCodexBodyWith100Tools(60, 100, i+1)
			b.StartTimer()
			out, _, ok := RewriteResponsesBodyWithMeta(coldBody, "")
			if !ok || len(out) == 0 {
				b.Fatal("expected rewrite ok")
			}
		}
	})
}

func buildBenchWideSchemaCodexBody(propCount int, salt int) []byte {
	var b bytes.Buffer
	b.Grow(propCount * 64)
	b.WriteString(`{"model":"gpt-6.2-sol","service_tier":"fast","prompt_cache_key":"01234567-89ab-cdef-0123-456789abcdef","stream":false,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"wide schema test"}]}],"tools":[{"type":"function","name":"wide_tool_`)
	fmt.Fprintf(&b, "%d", salt)
	b.WriteString(`","strict":true,"parameters":{"type":"object","additionalProperties":false,"properties":{`)
	for i := range propCount {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%100 == 0 {
			fmt.Fprintf(&b, `"prop_%04d":{"oneOf":[{"type":"string"},{"type":"integer"}]}`, i)
		} else {
			fmt.Fprintf(&b, `"prop_%04d":{"type":"string"}`, i)
		}
	}
	b.WriteString(`},"required":[`)
	for i := range propCount {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"prop_%04d"`, i)
	}
	b.WriteString(`]}}]}`)
	return b.Bytes()
}

func BenchmarkCodexRewriteResponsesBody_WideSchema2000PropsCold(b *testing.B) {
	sample := buildBenchWideSchemaCodexBody(2000, 0)
	b.SetBytes(int64(len(sample)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		b.StopTimer()
		cold := buildBenchWideSchemaCodexBody(2000, i+1)
		b.StartTimer()
		out, _, ok := RewriteResponsesBodyWithMeta(cold, "")
		if !ok || len(out) == 0 {
			b.Fatal("expected wide schema rewrite ok")
		}
	}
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
