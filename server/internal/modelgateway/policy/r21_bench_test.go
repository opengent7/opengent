package policy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildR21Gemini30TurnCamelToolHistory() []byte {
	var b bytes.Buffer
	b.Grow(128 << 10)
	b.WriteString(`{"systemInstruction":{"parts":[{"text":"You are a careful senior Go engineer."}]},"tools":[{"functionDeclarations":[{"name":"readFile","description":"Read a workspace file"}]}],"contents":[`)
	snippet := strings.Repeat(`func computeMetric(values []float64) float64 { var sum float64; for _, v := range values { sum += v }; return sum }\n`, 12)
	for i := range 30 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b,
			`{"role":"user","parts":[{"text":"Inspect module %d"}]},{"role":"model","parts":[{"functionCall":{"name":"readFile","args":{"path":"server/mod_%d.go"}}}]},{"role":"user","parts":[{"functionResponse":{"name":"readFile","response":{"status":"ok","file":"server/mod_%d.go","lines":%d,"content":"%s","meta":{"rev":%d,"checksum":"abc%04d"}}}}]}`,
			i, i, i, 120+i, snippet, i+1, i,
		)
	}
	b.WriteString(`,{"role":"user","parts":[{"text":"Summarize the performance findings."}]}]}`)
	return b.Bytes()
}

func buildR21LargeLastUserPayload(proto wire.Protocol, userBytes int) []byte {
	var b bytes.Buffer
	b.Grow(userBytes + 4096)
	bodyText := strings.Repeat("Review the gateway pipeline and identify CPU cliffs across hot paths. ", userBytes/70+1)
	if len(bodyText) > userBytes {
		bodyText = bodyText[:userBytes]
	}
	switch proto {
	case wire.Anthropic:
		b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":4096,"tools":[{"name":"grep","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":[{"type":"text","text":"`)
		b.WriteString(bodyText)
		b.WriteString(`"}]}]}`)
	default:
		b.WriteString(`{"model":"gpt-5","tools":[{"type":"function","function":{"name":"grep"}}],"messages":[{"role":"user","content":"`)
		b.WriteString(bodyText)
		b.WriteString(`"}]}`)
	}
	return b.Bytes()
}

func BenchmarkR21PolicyContentRoute(b *testing.B) {
	gemini30 := buildR21Gemini30TurnCamelToolHistory()
	var gBuf [16]wire.TopLevelField
	gn, gover, gok := wire.ScanTopLevelFields(gemini30, gBuf[:])
	if !gok || gover {
		b.Fatal("scan gemini top fields failed")
	}
	gFields := gBuf[:gn]

	b.Run("Gemini30TurnCamel_ExtractWithLastUser", func(b *testing.B) {
		b.SetBytes(int64(len(gemini30)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, cr, ok := ExtractFeaturesFromFieldsWithLastUser(wire.Gemini, gemini30, gFields)
			if !ok || !f.HasTools || cr.MessageChars == 0 || cr.LastUserText == "" {
				b.Fatalf("unexpected: f=%+v cr.MessageChars=%d ok=%v", f, cr.MessageChars, ok)
			}
		}
	})

	chat1MB := buildR21LargeLastUserPayload(wire.Chat, 1<<20)
	var cBuf [16]wire.TopLevelField
	cn, cover, cok := wire.ScanTopLevelFields(chat1MB, cBuf[:])
	if !cok || cover {
		b.Fatal("scan chat top fields failed")
	}
	cFields := cBuf[:cn]

	b.Run("Chat1MB_ExtractWithLastUser_Baseline", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, cr, ok := ExtractFeaturesFromFieldsWithLastUser(wire.Chat, chat1MB, cFields)
			if !ok || !f.HasTools || cr.MessageChars == 0 || len(cr.LastUserText) == 0 {
				b.Fatalf("unexpected: f=%+v len=%d ok=%v", f, len(cr.LastUserText), ok)
			}
		}
	})

	b.Run("Chat1MB_ExtractForContentRoute_Cap0", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, cr, ok := ExtractFeaturesFromFieldsForContentRoute(wire.Chat, chat1MB, cFields, 0)
			if !ok || !f.HasTools || cr.MessageChars == 0 || cr.LastUserText != "" {
				b.Fatalf("unexpected: f=%+v len=%d ok=%v", f, len(cr.LastUserText), ok)
			}
		}
	})

	b.Run("Chat1MB_ExtractForContentRoute_Cap1024", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			f, cr, ok := ExtractFeaturesFromFieldsForContentRoute(wire.Chat, chat1MB, cFields, 1024)
			if !ok || !f.HasTools || cr.MessageChars == 0 || len(cr.LastUserText) != 1024 {
				b.Fatalf("unexpected: f=%+v len=%d ok=%v", f, len(cr.LastUserText), ok)
			}
		}
	})
}
