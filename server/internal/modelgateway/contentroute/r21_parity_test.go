package contentroute

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func naiveMatchRuleWithIndex(rules []domain.ContentRoutingRule, f Features) (Decision, int, bool) {
	lowerUser := strings.ToLower(f.LastUserText)
	for i, r := range rules {
		if r.HasTools != nil && *r.HasTools != f.HasTools {
			continue
		}
		if r.HasImages != nil && *r.HasImages != f.HasImages {
			continue
		}
		if r.MinMessageChars != nil && f.MessageChars < *r.MinMessageChars {
			continue
		}
		if r.MaxMessageChars != nil && f.MessageChars > *r.MaxMessageChars {
			continue
		}
		if len(r.Keywords) > 0 {
			matchedKW := false
			for _, kw := range r.Keywords {
				if strings.Contains(lowerUser, strings.ToLower(kw)) {
					matchedKW = true
					break
				}
			}
			if !matchedKW {
				continue
			}
		}
		ruleID := strings.TrimSpace(r.ID)
		if ruleID == "" {
			ruleID = domain.ContentRoutingRuleID(i, r.Name)
		}
		return Decision{
			MemberIndex:     r.TargetMemberIndex,
			ReasoningEffort: r.ReasoningEffort,
			RuleID:          ruleID,
			Confidence:      domain.ContentRouteConfidenceExactRule,
		}, i, true
	}
	return Decision{}, -1, false
}

func TestR21MatchRuleWithIndexLazyLowerAndParity(t *testing.T) {
	bTrue, bFalse := true, false
	min100, max500 := 100, 500
	rules := []domain.ContentRoutingRule{
		{ID: "r0", Name: "img-kw", HasImages: &bTrue, Keywords: []string{"diagram"}, TargetMemberIndex: 0},
		{ID: "r1", Name: "tools-only", HasTools: &bTrue, MinMessageChars: &min100, TargetMemberIndex: 1},
		{ID: "r2", Name: "kw-short", MaxMessageChars: &max500, Keywords: []string{"Refactor", "架构"}, TargetMemberIndex: 2, ReasoningEffort: "high"},
		{ID: "r3", Name: "kw-fallback", Keywords: []string{"DEPLOY"}, TargetMemberIndex: 3},
	}

	featureCases := []Features{
		{HasTools: true, HasImages: false, MessageChars: 200, LastUserText: "REFACTOR THE GATEWAY"},
		{HasTools: false, HasImages: true, MessageChars: 50, LastUserText: "See DIAGRAM attached"},
		{HasTools: false, HasImages: true, MessageChars: 50, LastUserText: "No match here, please DEPLOY"},
		{HasTools: false, HasImages: false, MessageChars: 300, LastUserText: "请帮我优化系统架构"},
		{HasTools: false, HasImages: false, MessageChars: 600, LastUserText: "refactor but too long"},
		{HasTools: false, HasImages: false, MessageChars: 600, LastUserText: ""},
	}

	for i, f := range featureCases {
		gotDec, gotIdx, gotOK := MatchRuleWithIndex(rules, f)
		wantDec, wantIdx, wantOK := naiveMatchRuleWithIndex(rules, f)
		if gotDec != wantDec || gotIdx != wantIdx || gotOK != wantOK {
			t.Fatalf("case %d: got=(%+v,%d,%v) want=(%+v,%d,%v)", i, gotDec, gotIdx, gotOK, wantDec, wantIdx, wantOK)
		}
	}

	largeText := strings.Repeat("UPPERCASE MIXED ASCII PROMPT CONTENT ", 2000)
	metaOnlyFeatures := Features{HasTools: true, HasImages: false, MessageChars: len(largeText), LastUserText: largeText}
	allocs := testing.AllocsPerRun(20, func() {
		dec, idx, ok := MatchRuleWithIndex(rules, metaOnlyFeatures)
		if !ok || idx != 1 || dec.MemberIndex != 1 {
			t.Fatalf("unexpected match: %+v %d %v", dec, idx, ok)
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 allocs when no keyword rule is reached, got %v", allocs)
	}

	noKwFeatures := Features{HasTools: false, HasImages: false, MessageChars: 100, LastUserText: largeText}
	skippedKwRules := []domain.ContentRoutingRule{
		{ID: "r0", Name: "tools-kw", HasTools: &bTrue, Keywords: []string{"never"}, TargetMemberIndex: 0},
		{ID: "r1", Name: "img-kw", HasImages: &bTrue, Keywords: []string{"never"}, TargetMemberIndex: 1},
		{ID: "r2", Name: "no-tools", HasTools: &bFalse, TargetMemberIndex: 2},
	}
	allocsSkipped := testing.AllocsPerRun(20, func() {
		dec, idx, ok := MatchRuleWithIndex(skippedKwRules, noKwFeatures)
		if !ok || idx != 2 || dec.MemberIndex != 2 {
			t.Fatalf("unexpected match: %+v %d %v", dec, idx, ok)
		}
	})
	if allocsSkipped != 0 {
		t.Fatalf("expected 0 allocs when keyword rules fail metadata checks, got %v", allocsSkipped)
	}
}

func TestR21BuildDecisionRequestExcerptParity(t *testing.T) {
	boundaryTexts := []string{
		strings.Repeat("a", MaxDecisionExcerptBytes+200),
		strings.Repeat("a", MaxDecisionExcerptBytes-1) + "é" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-2) + "中" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-1) + "中" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-3) + "😀" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-2) + "😀" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-1) + "😀" + "tail",
		strings.Repeat("a", MaxDecisionExcerptBytes-3) + "中" + "a",
		strings.Repeat("中", 600),
	}

	protos := []wire.Protocol{wire.Chat, wire.Anthropic, wire.Responses, wire.Gemini}
	for _, proto := range protos {
		for ti, txt := range boundaryTexts {
			var body []byte
			switch proto {
			case wire.Chat:
				body = []byte(fmt.Sprintf(`{"model":"gpt-5","messages":[{"role":"user","content":%q}]}`, txt))
			case wire.Anthropic:
				body = []byte(fmt.Sprintf(`{"model":"claude","messages":[{"role":"user","content":[{"type":"text","text":%q}]}]}`, txt))
			case wire.Responses:
				body = []byte(fmt.Sprintf(`{"model":"gpt-5","input":[{"role":"assistant","content":"ok"},{"role":"system","content":"hint"},{"role":"user","content":[{"type":"input_text","text":%q}]}]}`, txt))
			case wire.Gemini:
				body = []byte(fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, txt))
			}

			obj, ok := wire.ParseTopLevelObject(body)
			if !ok {
				t.Fatalf("proto=%s ti=%d: ParseTopLevelObject failed", proto, ti)
			}
			fullPF, fullCR, fullOK := mgpolicy.ExtractFeaturesFromFieldsWithLastUser(proto, obj.Src, obj.Fields)
			capPF, capCR, capOK := mgpolicy.ExtractFeaturesFromFieldsForContentRoute(proto, obj.Src, obj.Fields, MaxDecisionExcerptBytes)
			if !fullOK || !capOK {
				t.Fatalf("proto=%s ti=%d: extract failed", proto, ti)
			}
			fullFeat := Features{HasTools: fullPF.HasTools, HasImages: fullPF.HasImages, MessageChars: fullCR.MessageChars, LastUserText: fullCR.LastUserText}
			capFeat := Features{HasTools: capPF.HasTools, HasImages: capPF.HasImages, MessageChars: capCR.MessageChars, LastUserText: capCR.LastUserText}

			for _, decProto := range protos {
				gotReq := BuildDecisionRequest(decProto, "dec-model", capFeat, 2, []string{"fast", "deep"})
				wantReq := BuildDecisionRequest(decProto, "dec-model", fullFeat, 2, []string{"fast", "deep"})
				if !bytes.Equal(gotReq, wantReq) {
					t.Fatalf("proto=%s decProto=%s ti=%d:\n got=%s\nwant=%s", proto, decProto, ti, string(gotReq), string(wantReq))
				}
			}
		}
	}
}
