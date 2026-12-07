package policy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildPolicyBenchPayload(targetBytes int, headerFields string) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteByte('{')
	b.WriteString(headerFields)
	b.WriteString(`,"messages":[`)
	snippet := strings.Repeat(`func computeMetric(values []float64) float64 { var sum float64; for _, v := range values { sum += v }; return sum }\n`, 36)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Message %d:\n%s"}]}`, i, snippet)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkCapMaxTokens(b *testing.B) {
	sizes := []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
	}
	for _, sz := range sizes {
		antExceeds := buildPolicyBenchPayload(sz.bytes, `"model":"claude-sonnet-4-5","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":8000}`)
		antWithin := buildPolicyBenchPayload(sz.bytes, `"model":"claude-sonnet-4-5","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024}`)
		chatExceeds := buildPolicyBenchPayload(sz.bytes, `"model":"gpt-5","max_completion_tokens":16000`)

		b.Run("Anthropic_CapWithThinking_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antExceeds)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, chg := CapMaxTokens(wire.Anthropic, antExceeds, 4096)
				if !chg || len(out) == 0 {
					b.Fatal("expected cap change")
				}
			}
		})

		b.Run("Anthropic_WithinCapNoOp_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antWithin)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				_, chg := CapMaxTokens(wire.Anthropic, antWithin, 4096)
				if chg {
					b.Fatal("expected no change")
				}
			}
		})

		b.Run("Chat_CapCompletionTokens_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(chatExceeds)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out, chg := CapMaxTokens(wire.Chat, chatExceeds, 4096)
				if !chg || len(out) == 0 {
					b.Fatal("expected cap change")
				}
			}
		})
	}
}

func BenchmarkEvaluate(b *testing.B) {
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	sorted := make([]domain.ModelGatewayPolicy, 20)
	for i := range sorted {
		sorted[i] = domain.ModelGatewayPolicy{
			ID:       fmt.Sprintf("mgpol_%02d", i),
			Name:     fmt.Sprintf("policy-%d", i),
			Enabled:  true,
			Priority: (i + 1) * 10,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols: []string{domain.GatewayProtocolAnthropic},
			},
			Actions: domain.ModelGatewayPolicyActions{
				CapMaxTokens: intPtr(8192 - i*100),
			},
		}
	}
	in := Input{
		CallerKind:       domain.LLMCallerInstance,
		ProjectID:        "prj_1",
		RouteGroupID:     "mrg_1",
		ModelSlug:        "claude-sonnet-4-5",
		Protocol:         domain.GatewayProtocolAnthropic,
		Stream:           true,
		RequestBytes:     4096,
		NowUTC:           now,
		ContentAvailable: true,
	}

	b.Run("Sorted20_NoMatch", func(b *testing.B) {
		noMatchIn := in
		noMatchIn.Protocol = domain.GatewayProtocolResponses
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(sorted, noMatchIn)
			if len(res.Matched) != 0 {
				b.Fatal("unexpected match")
			}
		}
	})

	b.Run("Sorted20_AllMatch", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(sorted, in)
			if res.CapMaxTokens == nil {
				b.Fatal("expected cap")
			}
		}
	})
}
