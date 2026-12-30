package contentroute

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildEffortBenchPayload(targetBytes int, header string) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteByte('{')
	b.WriteString(header)
	b.WriteString(`,"messages":[`)
	snippet := strings.Repeat(`const result = await executePlan(step, workspace, options);\n`, 60)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Step %d:\n%s"}]}`, i, snippet)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func buildGeminiEffortBenchPayload(targetBytes int, genConfig string) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 4096)
	b.WriteByte('{')
	if genConfig != "" {
		b.WriteString(genConfig)
		b.WriteByte(',')
	}
	b.WriteString(`"contents":[`)
	snippet := strings.Repeat(`const result = await executePlan(step, workspace, options);\n`, 60)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","parts":[{"text":"Step %d:\n%s"}]}`, i, snippet)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkApplyReasoningEffort(b *testing.B) {
	for _, sz := range []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
	} {
		antPayload := buildEffortBenchPayload(sz.bytes, `"model":"claude-sonnet-4-5","max_tokens":4096,"output_config":{"effort":"low","format":"text"}`)
		respPayload := buildEffortBenchPayload(sz.bytes, `"model":"gpt-5","reasoning":{"effort":"low","summary":"auto"}`)

		b.Run("Anthropic_High_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(antPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Anthropic, antPayload, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Responses_None_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(respPayload)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Responses, respPayload, "none")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}

	for _, sz := range []struct {
		name  string
		bytes int
	}{
		{"512KB", 512 << 10},
		{"1MB", 1 << 20},
		{"5MB", 5 << 20},
	} {
		gemWithGC := buildGeminiEffortBenchPayload(sz.bytes, `"generationConfig":{"temperature":0.7,"maxOutputTokens":8192,"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"low"}}`)
		gemNoGC := buildGeminiEffortBenchPayload(sz.bytes, "")

		b.Run("Gemini_High_WithGC_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(gemWithGC)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Gemini, gemWithGC, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Gemini_None_WithGC_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(gemWithGC)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Gemini, gemWithGC, "none")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		b.Run("Gemini_High_NoGC_"+sz.name, func(b *testing.B) {
			b.SetBytes(int64(len(gemNoGC)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Gemini, gemNoGC, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}

func BenchmarkApplyReasoningEffortGeminiDupScaling(b *testing.B) {
	for _, n := range []int{50, 500, 2000} {
		var tcBuf bytes.Buffer
		tcBuf.WriteString(`{"generationConfig":{"temperature":0.2`)
		for i := range n {
			if i%2 == 0 {
				tcBuf.WriteString(`,"thinkingConfig":{"thinkingBudget":1024}`)
			} else {
				tcBuf.WriteString(`,"thinking_config":{"thinkingLevel":"low"}`)
			}
		}
		tcBuf.WriteString(`,"temperature":0.7},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
		dupTC := tcBuf.Bytes()

		b.Run(fmt.Sprintf("DupThinkingConfig/N=%d", n), func(b *testing.B) {
			b.SetBytes(int64(len(dupTC)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Gemini, dupTC, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})

		var rootBuf bytes.Buffer
		rootBuf.WriteString(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]`)
		for i := range n {
			if i%2 == 0 {
				rootBuf.WriteString(`,"generation_config":{"temperature":0.2}`)
			} else {
				rootBuf.WriteString(`,"generationConfig":{"temperature":0.7}`)
			}
		}
		rootBuf.WriteByte('}')
		dupRoot := rootBuf.Bytes()

		b.Run(fmt.Sprintf("DupRootGenerationConfig/N=%d", n), func(b *testing.B) {
			b.SetBytes(int64(len(dupRoot)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := ApplyReasoningEffort(wire.Gemini, dupRoot, "high")
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}

func buildContentRouteAgentPayload(proto wire.Protocol, targetBytes int, toolCount int) []byte {
	var b bytes.Buffer
	b.Grow(targetBytes + 8192)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":8192,"stream":true,`)
	if proto == wire.Anthropic {
		b.WriteString(`"system":"You are a senior systems engineer.",`)
	}
	b.WriteString(`"tools":[`)
	for i := range toolCount {
		if i > 0 {
			b.WriteByte(',')
		}
		if proto == wire.Anthropic {
			fmt.Fprintf(&b, `{"name":"tool_%02d","description":"Tool %d","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}`, i, i)
		} else {
			fmt.Fprintf(&b, `{"type":"function","function":{"name":"tool_%02d","description":"Tool %d","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}`, i, i)
		}
	}
	b.WriteString(`],"messages":[`)
	if proto == wire.Chat {
		b.WriteString(`{"role":"system","content":"You are a senior systems engineer."},`)
	}
	snippet := strings.Repeat(`const result = await executePlan(step, workspace, options);\n`, 48)
	for i := 0; b.Len() < targetBytes; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			if proto == wire.Anthropic {
				fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Step %d:\n%s"}]}`, i, snippet)
			} else {
				fmt.Fprintf(&b, `{"role":"user","content":"Step %d:\n%s"}`, i, snippet)
			}
		} else {
			if proto == wire.Anthropic {
				fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"text","text":"Done %d"}]}`, i)
			} else {
				fmt.Fprintf(&b, `{"role":"assistant","content":"Done %d"}`, i)
			}
		}
	}
	if proto == wire.Anthropic {
		b.WriteString(`,{"role":"user","content":[{"type":"text","text":"Please refactor the gateway pipeline carefully."}]}`)
	} else {
		b.WriteString(`,{"role":"user","content":"Please refactor the gateway pipeline carefully."}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkExtractFeatures(b *testing.B) {
	ant1MB := buildContentRouteAgentPayload(wire.Anthropic, 1<<20, 40)
	chat1MB := buildContentRouteAgentPayload(wire.Chat, 1<<20, 40)

	b.Run("Anthropic_1MB_40Tools", func(b *testing.B) {
		b.SetBytes(int64(len(ant1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f := ExtractFeatures(wire.Anthropic, ant1MB)
			if !f.HasTools || f.MessageChars == 0 || f.LastUserText == "" {
				b.Fatalf("unexpected features: %+v", f)
			}
		}
	})

	b.Run("Chat_1MB_40Tools", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f := ExtractFeatures(wire.Chat, chat1MB)
			if !f.HasTools || f.MessageChars == 0 || f.LastUserText == "" {
				b.Fatalf("unexpected features: %+v", f)
			}
		}
	})
}
