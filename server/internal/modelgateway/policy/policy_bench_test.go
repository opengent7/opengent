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

	regexPolicies := make([]domain.ModelGatewayPolicy, 8)
	for i := range regexPolicies {
		regexPolicies[i] = domain.ModelGatewayPolicy{
			ID:       fmt.Sprintf("mgpol_re_%02d", i),
			Name:     fmt.Sprintf("regex-%d", i),
			Enabled:  true,
			Priority: (i + 1) * 10,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				PromptRegexes: []string{
					`(?i)(?:secret|token|apikey)-[a-z0-9]{16,}`,
					`(?i)confidential\s+project\s+[0-9]{4}`,
					`(?i)BEGIN\s+(?:RSA|EC|OPENSSH)\s+PRIVATE\s+KEY`,
				},
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		}
	}
	regexIn := in
	regexIn.AllowRegex = true
	regexIn.PromptText = strings.Repeat("func processBatch(ctx context.Context, items []string) error { return nil }\n", 800)

	b.Run("Regex8x3_64KBPrompt_NoMatch", func(b *testing.B) {
		b.SetBytes(int64(len(regexIn.PromptText)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(regexPolicies, regexIn)
			if res.Denied {
				b.Fatal("unexpected deny")
			}
		}
	})

	shortRegexIn := regexIn
	shortRegexIn.PromptText = strings.Repeat("func processBatch(ctx context.Context, items []string) error { return nil }\n", 25)
	b.Run("Regex8x3_2KBPrompt_NoMatch", func(b *testing.B) {
		b.SetBytes(int64(len(shortRegexIn.PromptText)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(regexPolicies, shortRegexIn)
			if res.Denied {
				b.Fatal("unexpected deny")
			}
		}
	})

	sharedDLP50 := make([]domain.ModelGatewayPolicy, 50)
	for i := range sharedDLP50 {
		sharedDLP50[i] = domain.ModelGatewayPolicy{
			ID:       fmt.Sprintf("mgpol_dlp_%02d", i),
			Name:     fmt.Sprintf("dlp-%d", i),
			Enabled:  true,
			Priority: (i + 1) * 10,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				PromptRegexes: []string{
					`(?i)(?:secret|token|apikey)-[a-z0-9]{16,}`,
					`(?i)confidential\s+project\s+[0-9]{4}`,
					`(?i)BEGIN\s+(?:RSA|EC|OPENSSH)\s+PRIVATE\s+KEY`,
				},
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		}
	}
	b.Run("SharedDLP50x3_64KBPrompt_NoMatch", func(b *testing.B) {
		b.SetBytes(int64(len(regexIn.PromptText)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(sharedDLP50, regexIn)
			if res.Denied {
				b.Fatal("unexpected deny")
			}
		}
	})

	singleRegexPolicy := regexPolicies[:1]
	b.Run("SingleRegex1x3_64KBPrompt_NoMatch", func(b *testing.B) {
		b.SetBytes(int64(len(regexIn.PromptText)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := Evaluate(singleRegexPolicy, regexIn)
			if res.Denied {
				b.Fatal("unexpected deny")
			}
		}
	})
}

func BenchmarkCompilePromptRegex(b *testing.B) {
	for _, n := range []int{256, 1050, 2000} {
		pats := make([]string, n)
		for i := range n {
			pats[i] = fmt.Sprintf(`(?i)tenant_%04d_(?:secret|token)-[a-z0-9]{8,}`, i)
		}

		b.Run(fmt.Sprintf("Distinct_%d_Seq", n), func(b *testing.B) {
			for _, p := range pats {
				if re, ok := compilePromptRegex(p); !ok || re == nil {
					b.Fatalf("compile failed for %q", p)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				for _, p := range pats {
					re, ok := compilePromptRegex(p)
					if !ok || re == nil {
						b.Fatalf("compile failed for %q", p)
					}
				}
			}
		})

		b.Run(fmt.Sprintf("Distinct_%d_Parallel", n), func(b *testing.B) {
			for _, p := range pats {
				if re, ok := compilePromptRegex(p); !ok || re == nil {
					b.Fatalf("compile failed for %q", p)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					for _, p := range pats {
						re, ok := compilePromptRegex(p)
						if !ok || re == nil {
							b.Fatalf("compile failed for %q", p)
						}
					}
				}
			})
		})
	}
}

func buildHugeAgentPayload(proto wire.Protocol, targetBytes int, toolCount int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 8192)
	b.WriteByte('{')
	b.WriteString(`"model":"claude-sonnet-4-5","max_tokens":8192,"stream":true,`)
	if proto == wire.Anthropic {
		b.WriteString(`"system":"You are a meticulous senior systems engineer reviewing Go services.",`)
	}
	b.WriteString(`"tools":[`)
	for i := range toolCount {
		if i > 0 {
			b.WriteByte(',')
		}
		if proto == wire.Anthropic {
			fmt.Fprintf(&b, `{"name":"tool_%02d","description":"Execute workspace operation %d","input_schema":{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":"integer"}},"required":["path"]}}`, i, i)
		} else {
			fmt.Fprintf(&b, `{"type":"function","function":{"name":"tool_%02d","description":"Execute workspace operation %d","parameters":{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":"integer"}},"required":["path"]}}}`, i, i)
		}
	}
	b.WriteString(`],"messages":[`)
	if proto == wire.Chat {
		b.WriteString(`{"role":"system","content":"You are a meticulous senior systems engineer reviewing Go services."},`)
	}
	snippet := strings.Repeat(`func computeMetric(values []float64) float64 { var sum float64; for _, v := range values { sum += v }; return sum }\n`, 28)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			if proto == wire.Anthropic {
				fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Turn %d:\n%s"}]}`, i, snippet)
			} else {
				fmt.Fprintf(&b, `{"role":"user","content":"Turn %d:\n%s"}`, i, snippet)
			}
		} else {
			if proto == wire.Anthropic {
				fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"text","text":"Checked turn %d"},{"type":"tool_use","id":"toolu_%04d","name":"tool_01","input":{"path":"server/file_%d.go"}}]}`, i, i, i)
			} else {
				fmt.Fprintf(&b, `{"role":"assistant","content":"Checked turn %d","tool_calls":[{"id":"call_%04d","type":"function","function":{"name":"tool_01","arguments":"{\"path\":\"server/file_%d.go\"}"}}]}`, i, i, i)
			}
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkExtractFeatures(b *testing.B) {
	ant1MB := buildHugeAgentPayload(wire.Anthropic, 1<<20, 40)
	chat1MB := buildHugeAgentPayload(wire.Chat, 1<<20, 40)

	b.Run("Anthropic_1MB_40Tools", func(b *testing.B) {
		b.SetBytes(int64(len(ant1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, ok := ExtractFeatures(wire.Anthropic, ant1MB)
			if !ok || !f.HasTools || f.MessageChars == 0 {
				b.Fatalf("unexpected features: %+v ok=%v", f, ok)
			}
		}
	})

	b.Run("Chat_1MB_40Tools", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, ok := ExtractFeatures(wire.Chat, chat1MB)
			if !ok || !f.HasTools || f.MessageChars == 0 {
				b.Fatalf("unexpected features: %+v ok=%v", f, ok)
			}
		}
	})
}

func BenchmarkExtractPromptText(b *testing.B) {
	ant1MB := buildHugeAgentPayload(wire.Anthropic, 1<<20, 40)
	chat1MB := buildHugeAgentPayload(wire.Chat, 1<<20, 40)

	var antFieldBuf [32]wire.TopLevelField
	antN, antOver, antOK := wire.ScanTopLevelFields(ant1MB, antFieldBuf[:])
	if !antOK || antOver {
		b.Fatalf("scan anthropic top fields failed")
	}
	antFields := antFieldBuf[:antN]

	var chatFieldBuf [32]wire.TopLevelField
	chatN, chatOver, chatOK := wire.ScanTopLevelFields(chat1MB, chatFieldBuf[:])
	if !chatOK || chatOver {
		b.Fatalf("scan chat top fields failed")
	}
	chatFields := chatFieldBuf[:chatN]

	b.Run("Anthropic_1MB_64KB_FromFields", func(b *testing.B) {
		b.SetBytes(64 << 10)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := ExtractPromptTextFromFields(wire.Anthropic, ant1MB, antFields, 64<<10)
			if len(s) != 64<<10 {
				b.Fatalf("len=%d want %d", len(s), 64<<10)
			}
		}
	})

	b.Run("Chat_1MB_64KB_FromFields", func(b *testing.B) {
		b.SetBytes(64 << 10)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			s := ExtractPromptTextFromFields(wire.Chat, chat1MB, chatFields, 64<<10)
			if len(s) != 64<<10 {
				b.Fatalf("len=%d want %d", len(s), 64<<10)
			}
		}
	})
}

func BenchmarkApplySystemPrompt(b *testing.B) {
	ant1MB := buildHugeAgentPayload(wire.Anthropic, 1<<20, 40)
	chat1MB := buildHugeAgentPayload(wire.Chat, 1<<20, 40)
	act := &domain.PolicySystemPromptAction{
		Mode:    domain.PolicySystemPromptPrepend,
		Content: "Follow strict enterprise data handling guidelines.",
	}

	b.Run("Anthropic_Prepend_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(ant1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, chg := ApplySystemPrompt(wire.Anthropic, ant1MB, act)
			if !chg || len(out) == 0 {
				b.Fatal("expected change")
			}
		}
	})

	b.Run("Chat_Prepend_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, chg := ApplySystemPrompt(wire.Chat, chat1MB, act)
			if !chg || len(out) == 0 {
				b.Fatal("expected change")
			}
		}
	})
}
