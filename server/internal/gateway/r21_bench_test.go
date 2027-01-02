package gateway

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildR21GatewayChat1MB() []byte {
	var b bytes.Buffer
	b.Grow((1 << 20) + 4096)
	bodyText := strings.Repeat("Review the gateway pipeline and identify CPU cliffs across hot paths. ", (1<<20)/70+1)
	if len(bodyText) > 1<<20 {
		bodyText = bodyText[:1<<20]
	}
	b.WriteString(`{"model":"gpt-5","tools":[{"type":"function","function":{"name":"grep"}}],"messages":[{"role":"user","content":"`)
	b.WriteString(bodyText)
	b.WriteString(`"}]}`)
	return b.Bytes()
}

func buildR21GatewayGemini30Turn() []byte {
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

func BenchmarkR21GatewayContentRouting(b *testing.B) {
	hasTools := true
	rt := ModelRoute{
		RouteGroupID:          "mrg_bench",
		RevisionID:            "mrr_bench",
		MemberIndexes:         []int{0, 1},
		ContentRoutingEnabled: true,
		ContentRouting: &domain.ContentRoutingPolicy{
			Rules: []domain.ContentRoutingRule{
				{ID: "r_tools", Name: "tools", HasTools: &hasTools, TargetMemberIndex: 1},
			},
		},
	}
	ordered := []route.Candidate{
		{Member: 0, ProviderID: "p0", AccountID: "a0"},
		{Member: 1, ProviderID: "p1", AccountID: "a1"},
	}
	g := &ModelGateway{}
	ctx := context.Background()

	chat1MB := buildR21GatewayChat1MB()
	var cBuf [16]wire.TopLevelField
	cn, cover, cok := wire.ScanTopLevelFields(chat1MB, cBuf[:])
	if !cok || cover {
		b.Fatal("scan chat1MB failed")
	}
	cFields := cBuf[:cn]

	b.Run("Chat_1MB_MetadataOnlyRule", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			next, _, res, _ := g.applyContentRoutingWithFeatures(ctx, nil, nil, wire.Chat, ModelCaller{}, rt, ordered, chat1MB, 1024, nil, cFields)
			if len(next) != 2 || next[0].Member != 1 || res.RuleID != "r_tools" {
				b.Fatalf("unexpected route: %+v %+v", next, res)
			}
		}
	})

	rtWithDecision := rt
	rtWithDecision.DecisionTarget = &DecisionTarget{ProviderID: "p_dec", BackendModel: "haiku"}
	b.Run("Chat_1MB_MetaRuleWithDecisionTarget", func(b *testing.B) {
		b.SetBytes(int64(len(chat1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			next, _, res, _ := g.applyContentRoutingWithFeatures(ctx, nil, nil, wire.Chat, ModelCaller{}, rtWithDecision, ordered, chat1MB, 1024, nil, cFields)
			if len(next) != 2 || next[0].Member != 1 || res.RuleID != "r_tools" {
				b.Fatalf("unexpected route: %+v %+v", next, res)
			}
		}
	})

	gemini30 := buildR21GatewayGemini30Turn()
	var gBuf [16]wire.TopLevelField
	gn, gover, gok := wire.ScanTopLevelFields(gemini30, gBuf[:])
	if !gok || gover {
		b.Fatal("scan gemini30 failed")
	}
	gFields := gBuf[:gn]

	b.Run("Gemini_30TurnCamel_MetadataOnlyRule", func(b *testing.B) {
		b.SetBytes(int64(len(gemini30)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			next, _, res, _ := g.applyContentRoutingWithFeatures(ctx, nil, nil, wire.Gemini, ModelCaller{}, rt, ordered, gemini30, 1024, nil, gFields)
			if len(next) != 2 || next[0].Member != 1 || res.RuleID != "r_tools" {
				b.Fatalf("unexpected route: %+v %+v", next, res)
			}
		}
	})
}
