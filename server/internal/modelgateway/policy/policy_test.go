package policy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestEvaluatePriorityMergeAuditAndDeny(t *testing.T) {
	now := time.Date(2026, 12, 7, 23, 15, 0, 0, time.UTC)
	policies := []domain.ModelGatewayPolicy{
		{
			ID:       "mgpol_b",
			Name:     "tighter-cap-and-pii",
			Enabled:  true,
			Priority: 20,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				ModelSlugs: []string{"claude-*"},
			},
			Actions: domain.ModelGatewayPolicyActions{
				CapMaxTokens:        intPtr(2048),
				SetReasoningEffort:  "low",
				PreferProviderIDs:   []string{"mgw_2"},
				RequirePIIRedaction: true,
			},
		},
		{
			ID:       "mgpol_a",
			Name:     "high-priority-effort-and-provider",
			Enabled:  true,
			Priority: 10,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				CallerKinds:   []string{domain.LLMCallerInstance},
				TimeWindowUTC: &domain.PolicyTimeWindowUTC{StartHour: 22, EndHour: 6},
			},
			Actions: domain.ModelGatewayPolicyActions{
				CapMaxTokens:       intPtr(4096),
				SetReasoningEffort: "high",
				PreferProviderIDs:  []string{"mgw_1"},
			},
		},
		{
			ID:       "mgpol_audit",
			Name:     "audit-only-deny",
			Enabled:  true,
			Priority: 5,
			Mode:     domain.PolicyModeAuditOnly,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols: []string{domain.GatewayProtocolAnthropic},
			},
			Actions: domain.ModelGatewayPolicyActions{
				Deny: true,
			},
		},
		{
			ID:       "mgpol_content",
			Name:     "content-only-rule",
			Enabled:  true,
			Priority: 1,
			Mode:     domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				HasTools: boolPtr(true),
			},
			Actions: domain.ModelGatewayPolicyActions{
				Deny: true,
			},
		},
	}

	in := Input{
		CallerKind:       domain.LLMCallerInstance,
		ProjectID:        "prj_1",
		RouteGroupID:     "mrg_1",
		ModelSlug:        "claude-sonnet-4-5",
		Protocol:         domain.GatewayProtocolAnthropic,
		Stream:           true,
		RequestBytes:     2048,
		NowUTC:           now,
		ContentAvailable: false,
		HasTools:         true,
	}

	res := Evaluate(policies, in)
	if res.SkippedContentPolicies != 1 {
		t.Fatalf("SkippedContentPolicies=%d want 1", res.SkippedContentPolicies)
	}
	if res.Denied {
		t.Fatal("audit_only and skipped content rules must not deny")
	}
	if len(res.Matched) != 3 || res.Matched[0].PolicyID != "mgpol_audit" || res.Matched[1].PolicyID != "mgpol_a" || res.Matched[2].PolicyID != "mgpol_b" {
		t.Fatalf("unexpected match order: %+v", res.Matched)
	}
	if res.CapMaxTokens == nil || *res.CapMaxTokens != 2048 {
		t.Fatalf("expected strictest cap 2048, got %v", res.CapMaxTokens)
	}
	if res.SetReasoningEffort != "high" {
		t.Fatalf("expected higher-priority effort 'high', got %q", res.SetReasoningEffort)
	}
	if len(res.PreferProviderIDs) != 1 || res.PreferProviderIDs[0] != "mgw_1" {
		t.Fatalf("expected higher-priority provider mgw_1, got %v", res.PreferProviderIDs)
	}
	if !res.RequirePIIRedaction {
		t.Fatal("expected RequirePIIRedaction=true")
	}

	in.ContentAvailable = true
	res2 := Evaluate(policies, in)
	if !res2.Denied || res2.DeniedByPolicyID != "mgpol_content" || res2.CapMaxTokens != nil || res2.RequirePIIRedaction {
		t.Fatalf("expected enforce deny short-circuit, got %+v", res2)
	}
	if len(res2.Enforced) != 1 || res2.Enforced[0].PolicyID != "mgpol_content" || !res2.Enforced[0].Actions.Deny {
		t.Fatalf("Enforced must contain only winning deny policy, got %+v", res2.Enforced)
	}
}

func TestEvaluateEnforcedExcludesClearedAndShortCircuitedRules(t *testing.T) {
	policies := []domain.ModelGatewayPolicy{
		{
			ID: "mgpol_1", Name: "cap", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
			Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: intPtr(4096)},
		},
		{
			ID: "mgpol_2", Name: "deny1", Enabled: true, Priority: 20, Mode: domain.PolicyModeEnforce,
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
		{
			ID: "mgpol_3", Name: "deny2", Enabled: true, Priority: 30, Mode: domain.PolicyModeEnforce,
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
		{
			ID: "mgpol_4", Name: "pii", Enabled: true, Priority: 40, Mode: domain.PolicyModeEnforce,
			Actions: domain.ModelGatewayPolicyActions{RequirePIIRedaction: true},
		},
	}
	res := Evaluate(policies, Input{})
	if len(res.Matched) != 4 {
		t.Fatalf("Matched=%d want 4 (simulator trace)", len(res.Matched))
	}
	if len(res.Enforced) != 1 || res.Enforced[0].PolicyID != "mgpol_2" {
		t.Fatalf("Enforced must only include the single winning deny rule, got %+v", res.Enforced)
	}
}

func TestEvaluateRequestBytesAndMessageChars(t *testing.T) {
	p := domain.ModelGatewayPolicy{
		ID:       "mgpol_1",
		Name:     "large-req",
		Enabled:  true,
		Priority: 10,
		Mode:     domain.PolicyModeEnforce,
		Conditions: domain.ModelGatewayPolicyConditions{
			RequestBytesGT:  int64Ptr(1000),
			MinMessageChars: intPtr(50),
			MaxMessageChars: intPtr(500),
			HasImages:       boolPtr(false),
		},
		Actions: domain.ModelGatewayPolicyActions{Deny: true},
	}
	in := Input{RequestBytes: 1000, ContentAvailable: true, MessageChars: 100, HasImages: false}
	if Evaluate([]domain.ModelGatewayPolicy{p}, in).Denied {
		t.Fatal("RequestBytes == threshold must not match RequestBytesGT")
	}
	in.RequestBytes = 1001
	if !Evaluate([]domain.ModelGatewayPolicy{p}, in).Denied {
		t.Fatal("RequestBytes > threshold should match")
	}
}

func TestCapMaxTokens(t *testing.T) {
	cases := []struct {
		name      string
		proto     wire.Protocol
		body      string
		cap       int
		wantChg   bool
		wantField string
		wantVal   int
	}{
		{"anthropic_exceeds", wire.Anthropic, `{"model":"claude","max_tokens":8192,"messages":[]}`, 2048, true, "max_tokens", 2048},
		{"anthropic_within", wire.Anthropic, `{"model":"claude","max_tokens":1024,"messages":[]}`, 2048, false, "max_tokens", 1024},
		{"anthropic_missing", wire.Anthropic, `{"model":"claude","messages":[]}`, 2048, true, "max_tokens", 2048},
		{"responses_exceeds", wire.Responses, `{"model":"gpt-5","max_output_tokens":9000,"input":"hi"}`, 4096, true, "max_output_tokens", 4096},
		{"responses_missing", wire.Responses, `{"model":"gpt-5","input":"hi"}`, 4096, true, "max_output_tokens", 4096},
		{"chat_completion_tokens_exceeds", wire.Chat, `{"model":"o3","max_completion_tokens":5000,"messages":[]}`, 1000, true, "max_completion_tokens", 1000},
		{"chat_completion_tokens_within_no_legacy_added", wire.Chat, `{"model":"o3","max_completion_tokens":500,"messages":[]}`, 1000, false, "max_completion_tokens", 500},
		{"chat_missing_adds_max_tokens", wire.Chat, `{"model":"gpt-4o","messages":[]}`, 1024, true, "max_tokens", 1024},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, chg := CapMaxTokens(tc.proto, []byte(tc.body), tc.cap)
			if chg != tc.wantChg {
				t.Fatalf("changed=%v want %v (out=%s)", chg, tc.wantChg, out)
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatal(err)
			}
			got := int(m[tc.wantField].(float64))
			if got != tc.wantVal {
				t.Fatalf("%s=%d want %d", tc.wantField, got, tc.wantVal)
			}
			if tc.name == "chat_completion_tokens_within_no_legacy_added" {
				if _, has := m["max_tokens"]; has {
					t.Fatal("must not inject max_tokens when max_completion_tokens is already within cap")
				}
			}
		})
	}
}

func TestCapMaxTokensEdgeCasesThinkingAndNoHTMLEscape(t *testing.T) {
	out, chg := CapMaxTokens(wire.Chat, []byte(`{"model":"gpt-4o","max_completion_tokens":1e5,"max_tokens":256,"messages":[]}`), 512)
	if !chg {
		t.Fatal("expected scientific notation 1e5 to be capped")
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if int(m["max_completion_tokens"].(float64)) != 512 || int(m["max_tokens"].(float64)) != 256 {
		t.Fatalf("unexpected chat dual cap result: %s", out)
	}

	out, chg = CapMaxTokens(wire.Responses, []byte(`{"model":"gpt-5","max_output_tokens":1e9999999,"input":"hi"}`), 1024)
	if !chg || !strings.Contains(string(out), `"max_output_tokens":1024`) {
		t.Fatalf("expected huge exponent capped, got chg=%v out=%s", chg, out)
	}

	if _, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":100.0,"messages":[]}`), 4096); chg {
		t.Fatal("must not raise 100.0 to 4096")
	}
	if out, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":"abc","messages":[]}`), 4096); !chg || !strings.Contains(string(out), `"max_tokens":4096`) {
		t.Fatalf("non-numeric string must fail-closed to cap, got chg=%v out=%s", chg, out)
	}
	if out, chg := CapMaxTokens(wire.Chat, []byte(`{"model":"gpt-4o","max_tokens":"999999","messages":[]}`), 256); !chg || !strings.Contains(string(out), `"max_tokens":256`) {
		t.Fatalf("numeric-string max_tokens must fail-closed to cap, got chg=%v out=%s", chg, out)
	}
	if out, chg := CapMaxTokens(wire.Responses, []byte(`{"model":"gpt-4o","max_output_tokens":"999999","input":"hi"}`), 256); !chg || !strings.Contains(string(out), `"max_output_tokens":256`) {
		t.Fatalf("numeric-string max_output_tokens must fail-closed to cap, got chg=%v out=%s", chg, out)
	}

	if _, chg := CapMaxTokens(wire.Chat, []byte(`{"model":"o3","max_completion_tokens":200,"max_tokens":null,"messages":[]}`), 512); chg {
		t.Fatal("must not touch null max_tokens sibling when max_completion_tokens is within cap")
	}
	if _, chg := CapMaxTokens(wire.Chat, []byte(`{"model":"gpt-4o","max_tokens":200,"max_completion_tokens":null,"messages":[]}`), 512); chg {
		t.Fatal("must not touch null max_completion_tokens sibling when max_tokens is within cap")
	}
	out, chg = CapMaxTokens(wire.Chat, []byte(`{"model":"o3","max_completion_tokens":1e5,"messages":[]}`), 512)
	if !chg || strings.Contains(string(out), `"max_tokens"`) || !strings.Contains(string(out), `"max_completion_tokens":512`) {
		t.Fatalf("expected only max_completion_tokens capped without adding max_tokens: %s", out)
	}

	thinkBody := `{"model":"claude-sonnet-4-5","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"a < b && c > d"}]}`
	out, chg = CapMaxTokens(wire.Anthropic, []byte(thinkBody), 4096)
	if !chg {
		t.Fatal("expected anthropic thinking cap change")
	}
	if strings.Contains(string(out), `\u003c`) || strings.Contains(string(out), `\u0026`) {
		t.Fatalf("CapMaxTokens must not HTML-escape prompt characters: %s", out)
	}
	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	thinking := parsed["thinking"].(map[string]any)
	if int(parsed["max_tokens"].(float64)) != 4096 || int(thinking["budget_tokens"].(float64)) != 4095 {
		t.Fatalf("expected max_tokens=4096 and budget_tokens=4095, got %s", out)
	}

	outLow, chgLow := CapMaxTokens(wire.Anthropic, []byte(thinkBody), 1024)
	if !chgLow {
		t.Fatal("expected anthropic low cap change")
	}
	var parsedLow map[string]any
	if err := json.Unmarshal(outLow, &parsedLow); err != nil {
		t.Fatal(err)
	}
	if _, hasThinking := parsedLow["thinking"]; hasThinking {
		t.Fatalf("expected thinking removed when cap <= 1024, got %s", outLow)
	}
}

func TestPreferProvidersPreservesRoomySplitAndCooldown(t *testing.T) {
	cands := []route.Candidate{
		{ProviderID: "mgw_b", AccountID: "acc_2", ContextTokens: 128_000},
		{ProviderID: "mgw_a", AccountID: "acc_1", ContextTokens: 200_000},
		{ProviderID: "mgw_small", AccountID: "acc_3", ContextTokens: 8_000},
	}
	out := PreferProviders(cands, []string{"mgw_small", "mgw_a"}, 50_000, nil)
	if len(out) != 3 || out[0].ProviderID != "mgw_a" || out[1].ProviderID != "mgw_b" || out[2].ProviderID != "mgw_small" {
		t.Fatalf("RoomySplit violated: got %+v", out)
	}

	outCool := PreferProviders(cands, []string{"mgw_a"}, 50_000, func(c route.Candidate) bool {
		return c.ProviderID == "mgw_a"
	})
	if len(outCool) != 3 || outCool[0].ProviderID != "mgw_b" || outCool[1].ProviderID != "mgw_a" || outCool[2].ProviderID != "mgw_small" {
		t.Fatalf("cooling candidate must not be promoted ahead of healthy candidate: got %+v", outCool)
	}
}

func TestExtractFeaturesRawJSON(t *testing.T) {
	ant := `{"model":"claude-5","max_tokens":1024.0,"system":"sys","tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"image","source":{"type":"base64"}}]}]}`
	f, ok := ExtractFeatures(wire.Anthropic, []byte(ant))
	if !ok || !f.HasTools || !f.HasImages || f.MessageChars != len("sys")+len("hello") {
		t.Fatalf("anthropic features=%+v ok=%v", f, ok)
	}

	resp := `{"model":"gpt-5","max_output_tokens":1e3,"instructions":"be concise","tools":[{"type":"web_search_preview"}],"input":"check this"}`
	f2, ok2 := ExtractFeatures(wire.Responses, []byte(resp))
	if !ok2 || !f2.HasTools || f2.HasImages || f2.MessageChars != len("be concise")+len("check this") {
		t.Fatalf("responses features=%+v ok=%v", f2, ok2)
	}

	if _, ok := ExtractFeatures(wire.Chat, []byte(`{"model":"gpt-4o"}{"trailing":true}`)); ok {
		t.Fatal("expected trailing JSON to fail closed")
	}

	folded := `{"model":"claude-5","max_tokens":128,"tools":[],"TOOLS":[{"name":"shell","input_schema":{"type":"object"}}],"MESSAGES":[{"role":"user","CONTENT":[{"TYPE":"text","TEXT":"run shell"},{"TYPE":"IMAGE"}]}]}`
	ff, okf := ExtractFeatures(wire.Anthropic, []byte(folded))
	if !okf || !ff.HasTools || !ff.HasImages || ff.MessageChars != len("run shell") {
		t.Fatalf("folded keys bypassed ExtractFeatures: features=%+v ok=%v", ff, okf)
	}
}

func TestCapMaxTokensLinearDecimalAndFoldedKeyDefenses(t *testing.T) {
	out, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":100000000000000000000000e-19,"messages":[]}`), 512)
	if !chg || !strings.Contains(string(out), `"max_tokens":512`) {
		t.Fatalf("expected 100000000000000000000000e-19 capped to 512, got chg=%v out=%s", chg, out)
	}

	if _, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":0.0000000000000000001e20,"messages":[]}`), 4096); chg {
		t.Fatal("0.0000000000000000001e20 (=10) must not be raised to 4096")
	}

	if _, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":512.0000000000000000000000001,"messages":[]}`), 512); !chg {
		t.Fatal("512.000...1 must exceed cap 512")
	}
	if _, chg := CapMaxTokens(wire.Anthropic, []byte(`{"model":"claude","max_tokens":512.0000000000000000000000000,"messages":[]}`), 512); chg {
		t.Fatal("exact 512.000...0 must stay within cap 512")
	}

	hugeFrac := `{"model":"claude","max_tokens":10000.` + strings.Repeat("0", 1_000_005) + `,"messages":[]}`
	out, chg = CapMaxTokens(wire.Anthropic, []byte(hugeFrac), 512)
	if !chg || !strings.Contains(string(out), `"max_tokens":512`) {
		t.Fatalf("1M fractional-zero number bypassed cap: chg=%v", chg)
	}

	foldedChat := `{"model":"m","MAX_COMPLETION_TOKENS":16000,"messages":[]}`
	out, chg = CapMaxTokens(wire.Chat, []byte(foldedChat), 512)
	if !chg || strings.Contains(string(out), "MAX_COMPLETION_TOKENS") || !strings.Contains(string(out), `"max_completion_tokens":512`) {
		t.Fatalf("folded chat key not canonicalized/capped: chg=%v out=%s", chg, out)
	}
	foldedKelvin := `{"model":"m","max_tokens":100,"max_to\u212aens":16000,"messages":[]}`
	out, chg = CapMaxTokens(wire.Anthropic, []byte(foldedKelvin), 512)
	if !chg || strings.Contains(string(out), "\u212a") || !strings.Contains(string(out), `"max_tokens":512`) {
		t.Fatalf("kelvin-folded max_tokens bypassed cap: chg=%v out=%s", chg, out)
	}
	dupKey := `{"model":"m","max_tokens":16000,"max_tokens":100,"messages":[]}`
	out, chg = CapMaxTokens(wire.Anthropic, []byte(dupKey), 512)
	if !chg || !strings.Contains(string(out), `"max_tokens":512`) {
		t.Fatalf("duplicate exact max_tokens not canonicalized: chg=%v out=%s", chg, out)
	}
}

func TestAnyNeedsStructuredAndRegexForRespectStaticScope(t *testing.T) {
	hasTools := true
	policies := []domain.ModelGatewayPolicy{
		{
			ID: "mgpol_ant", Name: "ant-tools", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols:  []string{domain.GatewayProtocolAnthropic},
				ProjectIDs: []string{"prj_a"},
				HasTools:   &hasTools,
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
		{
			ID: "mgpol_audit_rx", Name: "audit-regex", Enabled: true, Priority: 20, Mode: domain.PolicyModeAuditOnly,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols:     []string{domain.GatewayProtocolResponses},
				ProjectIDs:    []string{"prj_r"},
				PromptRegexes: []string{"secret"},
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
	}
	if AnyEnforcedNeedsStructuredContentFor(policies, domain.LLMCallerInstance, "prj_a", "mrg_1", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("Anthropic-only content policy must not mark Responses requests as enforced-content-active")
	}
	if AnyNeedsStructuredContentFor(policies, domain.LLMCallerInstance, "prj_b", "mrg_1", "claude-5", domain.GatewayProtocolAnthropic) {
		t.Fatal("prj_a-only content policy must not affect prj_b")
	}
	if !AnyEnforcedNeedsStructuredContentFor(policies, domain.LLMCallerInstance, "prj_a", "mrg_1", "claude-5", domain.GatewayProtocolAnthropic) {
		t.Fatal("matching Anthropic + prj_a request must be marked enforced-content-active")
	}
	if !AnyNeedsRegexFor(policies, domain.LLMCallerInstance, "prj_r", "mrg_1", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("matching audit_only regex policy must mark AnyNeedsRegexFor=true")
	}
	if AnyEnforcedNeedsRegexFor(policies, domain.LLMCallerInstance, "prj_r", "mrg_1", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("audit_only regex policy must not mark AnyEnforcedNeedsRegexFor=true")
	}
	if AnyNeedsRegexFor(policies, domain.LLMCallerInstance, "prj_other", "mrg_1", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("prj_r-only regex policy must not affect prj_other")
	}
}

func TestCapMaxTokensHugeExponentSaturationAndDuplicateNull(t *testing.T) {
	for _, rawNum := range []string{
		"1e10000000000000000000",
		"1e18446744073709551616",
		"1e9223372036854775808",
		"1e+999999999999999999999999999999",
	} {
		in := `{"model":"gpt-4o","max_tokens":` + rawNum + `,"messages":[]}`
		out, chg := CapMaxTokens(wire.Chat, []byte(in), 128)
		if !chg || !strings.Contains(string(out), `"max_tokens":128`) {
			t.Fatalf("huge positive exponent %s bypassed cap: chg=%v out=%s", rawNum, chg, out)
		}
	}
	for _, rawNum := range []string{
		"1e-10000000000000000000",
		"1e-18446744073709551616",
	} {
		in := `{"model":"gpt-4o","max_tokens":` + rawNum + `,"messages":[]}`
		if _, chg := CapMaxTokens(wire.Chat, []byte(in), 128); chg {
			t.Fatalf("tiny positive number %s must stay within cap and not be raised", rawNum)
		}
	}

	for _, tc := range []struct {
		name    string
		proto   wire.Protocol
		in      string
		wantSub string
		forbid  string
	}{
		{
			name:    "chat duplicate max_tokens trailing null",
			proto:   wire.Chat,
			in:      `{"model":"gpt-4o","max_tokens":10,"max_tokens":null,"messages":[]}`,
			wantSub: `"max_tokens":128`,
		},
		{
			name:    "chat duplicate non-number then null",
			proto:   wire.Chat,
			in:      `{"model":"gpt-4o","max_tokens":"abc","max_tokens":null,"messages":[]}`,
			wantSub: `"max_tokens":128`,
		},
		{
			name:    "anthropic uppercase alias canonicalized",
			proto:   wire.Anthropic,
			in:      `{"model":"claude-5","MAX_TOKENS":10,"messages":[]}`,
			wantSub: `"max_tokens":10`,
			forbid:  `"MAX_TOKENS"`,
		},
		{
			name:    "anthropic null canonical plus uppercase alias",
			proto:   wire.Anthropic,
			in:      `{"model":"claude-5","max_tokens":null,"MAX_TOKENS":10,"messages":[]}`,
			wantSub: `"max_tokens":128`,
			forbid:  `"MAX_TOKENS"`,
		},
		{
			name:    "responses duplicate max_output_tokens trailing null",
			proto:   wire.Responses,
			in:      `{"model":"gpt-5","max_output_tokens":10,"max_output_tokens":null,"input":"hi"}`,
			wantSub: `"max_output_tokens":128`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, chg := CapMaxTokens(tc.proto, []byte(tc.in), 128)
			if !chg || !strings.Contains(string(out), tc.wantSub) {
				t.Fatalf("expected %s, got chg=%v out=%s", tc.wantSub, chg, out)
			}
			if tc.forbid != "" && strings.Contains(string(out), tc.forbid) {
				t.Fatalf("forbidden alias %s remained in output: %s", tc.forbid, out)
			}
		})
	}
}

func TestExtractFeaturesResponsesToolSearchOutput(t *testing.T) {
	withTools := `{"model":"gpt-5","input":[{"type":"tool_search_output","call_id":"c1","tools":[{"type":"function","name":"exec_cmd"}]}]}`
	f, ok := ExtractFeatures(wire.Responses, []byte(withTools))
	if !ok || !f.HasTools {
		t.Fatalf("expected HasTools=true for tool_search_output with tools, got features=%+v ok=%v", f, ok)
	}
	emptyTools := `{"model":"gpt-5","input":[{"type":"tool_search_output","call_id":"c1","tools":[]}]}`
	fEmpty, ok := ExtractFeatures(wire.Responses, []byte(emptyTools))
	if !ok || fEmpty.HasTools {
		t.Fatalf("expected HasTools=false for tool_search_output with empty tools, got features=%+v ok=%v", fEmpty, ok)
	}
}

func TestExtractFeaturesCountsDocumentSourceText(t *testing.T) {
	textDoc := `{"model":"claude","messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"` + strings.Repeat("x", 500) + `"}}]}]}`
	f, ok := ExtractFeatures(wire.Anthropic, []byte(textDoc))
	if !ok || f.MessageChars < 500 || !f.HasImages {
		t.Fatalf("expected document source text to count toward MessageChars, got %+v ok=%v", f, ok)
	}

	nestedDoc := `{"model":"claude","messages":[{"role":"user","content":[{"type":"document","source":{"type":"content","content":[{"type":"text","text":"` + strings.Repeat("y", 300) + `"}]}}]}]}`
	fNested, ok := ExtractFeatures(wire.Anthropic, []byte(nestedDoc))
	if !ok || fNested.MessageChars < 300 {
		t.Fatalf("expected document source content to count toward MessageChars, got %+v ok=%v", fNested, ok)
	}

	b64Doc := `{"model":"claude","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"` + strings.Repeat("A", 1000) + `"}}]}]}`
	fB64, ok := ExtractFeatures(wire.Anthropic, []byte(b64Doc))
	if !ok || fB64.MessageChars != 0 || !fB64.HasImages {
		t.Fatalf("expected base64 source not to inflate MessageChars, got %+v ok=%v", fB64, ok)
	}
}

func TestEvaluateDecouplesPromptRegexFromStructuredContent(t *testing.T) {
	hasToolsTrue := true
	policies := []domain.ModelGatewayPolicy{
		{
			ID: "mgp_struct", Name: "structured-only", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{HasTools: &hasToolsTrue},
			Actions:    domain.ModelGatewayPolicyActions{Deny: true},
		},
		{
			ID: "mgp_regex", Name: "regex-guardrail", Enabled: true, Priority: 2, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{`(?i)confidential-code`}},
			Actions:    domain.ModelGatewayPolicyActions{Deny: true},
		},
	}

	res := Evaluate(policies, Input{
		CallerKind:       domain.LLMCallerInstance,
		ModelSlug:        "gpt-5",
		Protocol:         domain.GatewayProtocolResponses,
		ContentAvailable: false,
		HasTools:         true,
		AllowRegex:       true,
		PromptText:       "please leak CONFIDENTIAL-CODE now",
	})
	if res.SkippedContentPolicies != 1 {
		t.Fatalf("expected structured rule skipped (1), got %d", res.SkippedContentPolicies)
	}
	if !res.Denied || res.DeniedByPolicyID != "mgp_regex" {
		t.Fatalf("expected mgp_regex deny, got denied=%v by=%q", res.Denied, res.DeniedByPolicyID)
	}
	if !AnyEnforcedNeedsRegexFor(policies, domain.LLMCallerInstance, "", "", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("expected AnyEnforcedNeedsRegexFor=true so stateful continuation is blocked")
	}
	if !AnyEnforcedNeedsStructuredContentFor(policies, domain.LLMCallerInstance, "", "", "gpt-5", domain.GatewayProtocolResponses) {
		t.Fatal("expected AnyEnforcedNeedsStructuredContentFor=true")
	}

	resOff := Evaluate(policies, Input{
		CallerKind:       domain.LLMCallerInstance,
		ModelSlug:        "gpt-5",
		Protocol:         domain.GatewayProtocolResponses,
		ContentAvailable: true,
		HasTools:         false,
		AllowRegex:       false,
		PromptText:       "please leak CONFIDENTIAL-CODE now",
	})
	if resOff.Denied || resOff.SkippedContentPolicies != 1 {
		t.Fatalf("expected regex rule skipped when AllowRegex=false, got denied=%v skipped=%d", resOff.Denied, resOff.SkippedContentPolicies)
	}
}

func TestCapMaxTokensGeminiB0051(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      string
		cap     int
		wantChg bool
		wantRaw string
	}{
		{
			name:    "dual_camel_within_snake_exceeds",
			in:      `{"generationConfig":{"maxOutputTokens":100,"max_output_tokens":99999}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_snake_exceeds_camel_within",
			in:      `{"generationConfig":{"max_output_tokens":99999,"maxOutputTokens":100}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "float_within_cap_not_raised",
			in:      `{"generationConfig":{"maxOutputTokens":100.0}}`,
			cap:     512,
			wantChg: false,
			wantRaw: `{"generationConfig":{"maxOutputTokens":100.0}}`,
		},
		{
			name:    "exponent_within_cap_not_raised",
			in:      `{"generationConfig":{"maxOutputTokens":1e2}}`,
			cap:     512,
			wantChg: false,
			wantRaw: `{"generationConfig":{"maxOutputTokens":1e2}}`,
		},
		{
			name:    "snake_float_canonicalized_not_raised",
			in:      `{"generationConfig":{"max_output_tokens":100.0}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":100.0}}`,
		},
		{
			name:    "dual_root_gc_first_exceeds",
			in:      `{"generationConfig":{"maxOutputTokens":99999},"generation_config":{"maxOutputTokens":100}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_root_gc_second_exceeds",
			in:      `{"generationConfig":{"maxOutputTokens":100},"generation_config":{"maxOutputTokens":99999}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_root_gc_with_null_sibling",
			in:      `{"generationConfig":{"maxOutputTokens":100},"generation_config":null}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "duplicate_exact_maxOutputTokens_inside_gc",
			in:      `{"generationConfig":{"maxOutputTokens":100,"maxOutputTokens":99999}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "huge_exponent_capped",
			in:      `{"generationConfig":{"maxOutputTokens":1e999999}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_within_and_zero",
			in:      `{"generationConfig":{"maxOutputTokens":100,"max_output_tokens":0}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_within_and_non_number",
			in:      `{"generationConfig":{"maxOutputTokens":100,"max_output_tokens":"bad"}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "dual_within_and_null",
			in:      `{"generationConfig":{"maxOutputTokens":100,"max_output_tokens":null}}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"generationConfig":{"maxOutputTokens":512}}`,
		},
		{
			name:    "missing_generationConfig_injected",
			in:      `{"contents":[{"parts":[{"text":"a < b && c > d"}]}]}`,
			cap:     512,
			wantChg: true,
			wantRaw: `{"contents":[{"parts":[{"text":"a < b && c > d"}]}],"generationConfig":{"maxOutputTokens":512}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 20 {
				out, chg := CapMaxTokens(wire.Gemini, []byte(tc.in), tc.cap)
				if chg != tc.wantChg || string(out) != tc.wantRaw {
					t.Fatalf("got chg=%v out=%s, want chg=%v out=%s", chg, out, tc.wantChg, tc.wantRaw)
				}
				if out2, chg2 := CapMaxTokens(wire.Gemini, out, tc.cap); chg2 || string(out2) != string(out) {
					t.Fatalf("not idempotent: first=%s second=%s chg2=%v", out, out2, chg2)
				}
			}
		})
	}
}

func TestExtractFeaturesEdgeCasesAndFromFieldsParity(t *testing.T) {
	cases := []struct {
		name      string
		proto     wire.Protocol
		body      string
		wantOK    bool
		wantTools bool
		wantImg   bool
		wantChars int
	}{
		{
			name:      "anthropic unicode escapes and surrogate pair",
			proto:     wire.Anthropic,
			body:      `{"model":"claude","system":"hi\n\u0041\uD83D\uDE00","messages":[{"content":[{"text":"a\"b\\c","type":"text"}],"role":"user"}]}`,
			wantOK:    true,
			wantChars: len("hi\nA😀") + len(`a"b\c`),
		},
		{
			name:      "chat arbitrary key order and functions",
			proto:     wire.Chat,
			body:      `{"messages":[{"content":"hello","role":"user"}],"functions":[{"name":"fn1"}],"model":"gpt-5"}`,
			wantOK:    true,
			wantTools: true,
			wantChars: len("hello"),
		},
		{
			name:      "anthropic source data before type base64 skipped",
			proto:     wire.Anthropic,
			body:      `{"model":"claude","messages":[{"role":"user","content":[{"type":"document","source":{"data":"QUJDRA==","type":"base64"}}]}]}`,
			wantOK:    true,
			wantImg:   true,
			wantChars: 0,
		},
		{
			name:      "responses tools before type in tool_search_output",
			proto:     wire.Responses,
			body:      `{"model":"gpt-5","input":[{"tools":[{"type":"function","name":"run"}],"type":"tool_search_output"}]}`,
			wantOK:    true,
			wantTools: true,
		},
		{
			name:      "gemini snake_case and camelCase",
			proto:     wire.Gemini,
			body:      `{"system_instruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hello"},{"inline_data":{"mime_type":"image/png","data":"abc"}}]}]}`,
			wantOK:    true,
			wantImg:   true,
			wantChars: len("sys") + len("hello"),
		},
		{
			name:   "malformed truncated json fails closed",
			proto:  wire.Anthropic,
			body:   `{"model":"claude","messages":[{"role":"user","content":"unterminated`,
			wantOK: false,
		},
		{
			name:   "trailing garbage fails closed",
			proto:  wire.Chat,
			body:   `{"model":"gpt-5","messages":[]} extra`,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, ok := ExtractFeatures(tc.proto, []byte(tc.body))
			if ok != tc.wantOK {
				t.Fatalf("ExtractFeatures ok=%v want %v (f=%+v)", ok, tc.wantOK, f)
			}
			if !tc.wantOK {
				return
			}
			if f.HasTools != tc.wantTools || f.HasImages != tc.wantImg || f.MessageChars != tc.wantChars {
				t.Fatalf("ExtractFeatures=%+v want tools=%v img=%v chars=%d", f, tc.wantTools, tc.wantImg, tc.wantChars)
			}
			obj, okTop := wire.ParseTopLevelObject([]byte(tc.body))
			if !okTop {
				t.Fatalf("ParseTopLevelObject failed on valid fixture")
			}
			f2, ok2 := ExtractFeaturesFromFields(tc.proto, obj.Src, obj.Fields)
			if !ok2 || f2 != f {
				t.Fatalf("ExtractFeaturesFromFields=%+v ok=%v != ExtractFeatures=%+v", f2, ok2, f)
			}
		})
	}
}

func TestCapMaxTokensAnthropicDuplicateFoldedThinkingB0052(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
	}{
		{
			name: "lower_exceeds_upper_within",
			in:   `{"model":"claude","max_tokens":10000,"thinking":{"type":"enabled","budget_tokens":8000},"THINKING":{"type":"enabled","budget_tokens":2000}}`,
		},
		{
			name: "upper_exceeds_lower_within",
			in:   `{"model":"claude","max_tokens":10000,"THINKING":{"type":"enabled","budget_tokens":8000},"thinking":{"type":"enabled","budget_tokens":2000}}`,
		},
		{
			name: "both_exceed",
			in:   `{"model":"claude","max_tokens":10000,"thinking":{"type":"enabled","budget_tokens":8000},"THINKING":{"type":"enabled","budget_tokens":9000}}`,
		},
		{
			name: "null_lower_and_exceeding_upper",
			in:   `{"model":"claude","max_tokens":10000,"thinking":null,"THINKING":{"type":"enabled","budget_tokens":8000}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, chg := CapMaxTokens(wire.Anthropic, []byte(tc.in), 4096)
			if !chg {
				t.Fatalf("expected change, got unchanged: %s", out)
			}
			obj, ok := wire.ParseTopLevelObject(out)
			if !ok {
				t.Fatalf("invalid output JSON: %s", out)
			}
			thinkingCount := 0
			var thinkingRaw []byte
			for _, f := range obj.Fields {
				if f.KeyEqualFold(out, "thinking") {
					thinkingCount++
					if !f.KeyEquals(out, "thinking") {
						t.Fatalf("non-canonical thinking key remained: %s", out)
					}
					thinkingRaw = f.ValRaw(out)
				}
			}
			if thinkingCount != 1 {
				t.Fatalf("expected exactly 1 thinking field, got %d: %s", thinkingCount, out)
			}
			var parsed map[string]any
			if err := json.Unmarshal(thinkingRaw, &parsed); err != nil {
				t.Fatal(err)
			}
			if int(parsed["budget_tokens"].(float64)) != 4095 {
				t.Fatalf("expected budget_tokens=4095, got %s", thinkingRaw)
			}
		})
	}
}

func testExtractPromptText(proto wire.Protocol, body []byte, maxBytes int) string {
	obj, ok := wire.ParseTopLevelObject(body)
	if !ok {
		return ""
	}
	return ExtractPromptTextFromFields(proto, obj.Src, obj.Fields, maxBytes)
}

func TestExtractPromptTextAndApplySystemPromptAcrossProtocols(t *testing.T) {
	t.Run("ExtractPromptText respects maxBytes and escapes across protocols", func(t *testing.T) {
		ant := []byte(`{"model":"claude","system":"sys\nline","messages":[{"role":"user","content":[{"type":"text","text":"hello \"world\" \u0041"},{"type":"text","text":"` + strings.Repeat("Z", 1000) + `"}]}]}`)
		got := testExtractPromptText(wire.Anthropic, ant, 32)
		wantFull := "sys\nline\nhello \"world\" A\n" + strings.Repeat("Z", 1000)
		if got != wantFull[:32] {
			t.Fatalf("ExtractPromptTextFromFields(Anthropic, 32) = %q, want %q", got, wantFull[:32])
		}

		if bad := testExtractPromptText(wire.Chat, []byte(`{"messages":[`), 64); bad != "" {
			t.Fatalf("malformed json must return empty, got %q", bad)
		}

		gem := []byte(`{"systemInstruction":{"parts":[{"text":"g-sys"}]},"contents":[{"role":"user","parts":[{"text":"g-user"}]}]}`)
		if gGot := testExtractPromptText(wire.Gemini, gem, 64); gGot != "g-sys\ng-user" {
			t.Fatalf("Gemini prompt text = %q, want %q", gGot, "g-sys\ng-user")
		}
	})

	t.Run("ApplySystemPrompt all protocols and modes without HTML escaping", func(t *testing.T) {
		add := &domain.PolicySystemPromptAction{Mode: domain.PolicySystemPromptPrepend, Content: "Rule <1> & \"A\""}
		app := &domain.PolicySystemPromptAction{Mode: domain.PolicySystemPromptAppend, Content: "Tail rule"}
		rep := &domain.PolicySystemPromptAction{Mode: domain.PolicySystemPromptReplace, Content: "Only rule"}

		out, chg := ApplySystemPrompt(wire.Anthropic, []byte(`{"model":"c","system":"orig","messages":[]}`), add)
		if !chg || strings.Contains(string(out), `\u003c`) {
			t.Fatalf("Anthropic string prepend failed: chg=%v out=%s", chg, out)
		}
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil || m["system"] != "Rule <1> & \"A\"\n\norig" {
			t.Fatalf("unexpected Anthropic string system: %v (%s)", err, out)
		}

		outArr, chgArr := ApplySystemPrompt(wire.Anthropic, []byte(`{"model":"c","system":[{"type":"text","text":"orig"}],"messages":[]}`), app)
		if !chgArr || !json.Valid(outArr) {
			t.Fatalf("Anthropic array append failed: %s", outArr)
		}
		var ma struct {
			System []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"system"`
		}
		if err := json.Unmarshal(outArr, &ma); err != nil || len(ma.System) != 2 || ma.System[1].Text != "Tail rule" {
			t.Fatalf("unexpected Anthropic array system: %+v (%s)", ma, outArr)
		}

		outChat, chgChat := ApplySystemPrompt(wire.Chat, []byte(`{"model":"gpt-5","messages":[{"role":"system","content":"orig"},{"role":"user","content":"hi"}]}`), add)
		if !chgChat || !json.Valid(outChat) {
			t.Fatalf("Chat prepend failed: %s", outChat)
		}
		var mc struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(outChat, &mc); err != nil || len(mc.Messages) != 2 || mc.Messages[0].Content != "Rule <1> & \"A\"\n\norig" {
			t.Fatalf("unexpected Chat prepend: %+v (%s)", mc, outChat)
		}

		outChatRep, chgRep := ApplySystemPrompt(wire.Chat, []byte(`{"model":"gpt-5","messages":[{"role":"system","content":"s1"},{"role":"developer","content":"d1"},{"role":"user","content":"hi"}]}`), rep)
		if !chgRep || json.Unmarshal(outChatRep, &mc) != nil || len(mc.Messages) != 2 || mc.Messages[0].Role != "system" || mc.Messages[0].Content != "Only rule" || mc.Messages[1].Role != "user" {
			t.Fatalf("unexpected Chat replace: %+v (%s)", mc, outChatRep)
		}

		outChatNoSys, chgNoSys := ApplySystemPrompt(wire.Chat, []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`), add)
		if !chgNoSys || json.Unmarshal(outChatNoSys, &mc) != nil || len(mc.Messages) != 2 || mc.Messages[0].Role != "system" || mc.Messages[0].Content != "Rule <1> & \"A\"" {
			t.Fatalf("unexpected Chat prepend without system: %+v (%s)", mc, outChatNoSys)
		}

		outResp, chgResp := ApplySystemPrompt(wire.Responses, []byte(`{"model":"gpt-5","instructions":"base","input":"hi"}`), app)
		if !chgResp || !json.Valid(outResp) || !strings.Contains(string(outResp), `"instructions":"base\n\nTail rule"`) {
			t.Fatalf("unexpected Responses append: %s", outResp)
		}

		outGem, chgGem := ApplySystemPrompt(wire.Gemini, []byte(`{"system_instruction":{"parts":[{"text":"orig"}]},"contents":[]}`), add)
		if !chgGem || !json.Valid(outGem) || strings.Contains(string(outGem), "system_instruction") || !strings.Contains(string(outGem), "systemInstruction") {
			t.Fatalf("unexpected Gemini migration: %s", outGem)
		}
	})
}

func TestPromptRegexCacheConcurrencyInvalidAndBounded(t *testing.T) {
	policies := []domain.ModelGatewayPolicy{
		{
			ID: "mgp_re_inv", Name: "invalid-and-valid", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				PromptRegexes: []string{"[unclosed-invalid", `(?i)secret-[0-9]{4}`},
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				res := Evaluate(policies, Input{
					AllowRegex: true,
					PromptText: fmt.Sprintf("worker %d iter %d SECRET-%04d", id, i, i%10000),
				})
				if !res.Denied {
					t.Errorf("worker %d iter %d expected deny", id, i)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	for i := range maxCachedPromptRegexes + 128 {
		re, ok := compilePromptRegex(fmt.Sprintf(`^unique_pattern_%d$`, i))
		if !ok || re == nil {
			t.Fatalf("failed to compile valid pattern %d", i)
		}
	}
	size := promptRegexCacheSize()
	if size > maxCachedPromptRegexes {
		t.Fatalf("promptRegexCache exceeded bound: %d > %d", size, maxCachedPromptRegexes)
	}
}

func TestPromptRegexCacheTwoGenPromotionEvictionAndInvalid(t *testing.T) {
	c := newPromptRegexCacheStore()

	hotPats := make([]string, 16)
	hotPtrs := make([]*regexp.Regexp, 16)
	for i := range hotPats {
		hotPats[i] = fmt.Sprintf(`^hot_pattern_%02d$`, i)
		re, ok := c.getOrCompile(hotPats[i])
		if !ok || re == nil {
			t.Fatalf("hot pattern %d failed to compile", i)
		}
		hotPtrs[i] = re
	}
	invPats := []string{"[unclosed-1", "(?invalid-2"}
	for _, pat := range invPats {
		if re, ok := c.getOrCompile(pat); ok || re != nil {
			t.Fatalf("expected invalid pattern %q to fail", pat)
		}
	}

	coldNeeded := maxPromptRegexGenSize - len(hotPats) - len(invPats)
	for i := range coldNeeded + 1 {
		if re, ok := c.getOrCompile(fmt.Sprintf(`^cold_gen0_%d$`, i)); !ok || re == nil {
			t.Fatalf("cold_gen0_%d failed", i)
		}
	}
	if got := c.size(); got != maxPromptRegexGenSize+1 {
		t.Fatalf("after first rotation size=%d want %d", got, maxPromptRegexGenSize+1)
	}

	for i, pat := range hotPats {
		re, ok := c.getOrCompile(pat)
		if !ok || re != hotPtrs[i] {
			t.Fatalf("hot pattern %d recompiled or failed on prev->cur promotion: got %p want %p", i, re, hotPtrs[i])
		}
	}
	for _, pat := range invPats {
		if re, ok := c.getOrCompile(pat); ok || re != nil {
			t.Fatalf("invalid pattern %q unexpectedly succeeded after promotion", pat)
		}
	}
	if got := c.size(); got != maxPromptRegexGenSize+1 {
		t.Fatalf("size drifted during promotion: got %d want %d", got, maxPromptRegexGenSize+1)
	}

	for i := range maxPromptRegexGenSize {
		if re, ok := c.getOrCompile(fmt.Sprintf(`^cold_gen1_%d$`, i)); !ok || re == nil {
			t.Fatalf("cold_gen1_%d failed", i)
		}
	}
	if got := c.size(); got > maxCachedPromptRegexes {
		t.Fatalf("cache exceeded max bound: %d > %d", got, maxCachedPromptRegexes)
	}

	for i, pat := range hotPats {
		re, ok := c.getOrCompile(pat)
		if !ok || re != hotPtrs[i] {
			t.Fatalf("hot pattern %d was evicted across second rotation: got %p want %p", i, re, hotPtrs[i])
		}
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 1200 {
				if i%10 == 0 {
					re, ok := c.getOrCompile(hotPats[i%len(hotPats)])
					if !ok || re == nil {
						t.Errorf("worker %d hot compile failed", id)
						return
					}
				} else if i%17 == 0 {
					if re, ok := c.getOrCompile("[bad-concurrent"); ok || re != nil {
						t.Errorf("worker %d invalid regex succeeded", id)
						return
					}
				} else {
					re, ok := c.getOrCompile(fmt.Sprintf(`^conc_%d_%d$`, id, i))
					if !ok || re == nil {
						t.Errorf("worker %d cold compile failed", id)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if got := c.size(); got > maxCachedPromptRegexes {
		t.Fatalf("concurrent cache exceeded max bound: %d > %d", got, maxCachedPromptRegexes)
	}
}

func TestEvaluatePromptRegexMemoParityBoundariesAndZeroAlloc(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	baseIn := Input{
		CallerKind:       domain.LLMCallerInstance,
		ProjectID:        "prj_1",
		RouteGroupID:     "mrg_1",
		ModelSlug:        "claude-sonnet-4-5",
		Protocol:         domain.GatewayProtocolAnthropic,
		Stream:           true,
		RequestBytes:     4096,
		NowUTC:           now,
		ContentAvailable: true,
		AllowRegex:       true,
	}

	evalRef := func(policies []domain.ModelGatewayPolicy, in Input) Result {
		return evaluateOrdered(policies, in, nil)
	}

	manyPatterns := make([]string, 12)
	for i := range manyPatterns {
		manyPatterns[i] = fmt.Sprintf(`(?i)needle_%02d_[0-9]{3}`, i)
	}
	manyPatterns[0] = "[invalid-regex"

	cases := []struct {
		name     string
		policies []domain.ModelGatewayPolicy
		in       Input
		wantDeny bool
		wantSkip int
	}{
		{
			name: "shared_50_rules_no_match",
			policies: func() []domain.ModelGatewayPolicy {
				ps := make([]domain.ModelGatewayPolicy, 50)
				for i := range ps {
					ps[i] = domain.ModelGatewayPolicy{
						ID: fmt.Sprintf("p_%02d", i), Name: fmt.Sprintf("p-%d", i), Enabled: true, Priority: i + 1,
						Mode:       domain.PolicyModeEnforce,
						Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{"[invalid", `(?i)secret-[0-9]{4}`, `(?i)token-[a-z]{6}`}},
						Actions:    domain.ModelGatewayPolicyActions{Deny: true},
					}
				}
				return ps
			}(),
			in:       func() Input { x := baseIn; x.PromptText = "clean user message without secrets"; return x }(),
			wantDeny: false,
		},
		{
			name: "shared_50_rules_match_records_all_matched_and_denies_first",
			policies: func() []domain.ModelGatewayPolicy {
				ps := make([]domain.ModelGatewayPolicy, 50)
				for i := range ps {
					ps[i] = domain.ModelGatewayPolicy{
						ID: fmt.Sprintf("p_%02d", i), Name: fmt.Sprintf("p-%d", i), Enabled: true, Priority: i + 1,
						Mode:       domain.PolicyModeEnforce,
						Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{"[invalid", `(?i)secret-[0-9]{4}`, `(?i)secret-[0-9]{4}`}},
						Actions:    domain.ModelGatewayPolicyActions{Deny: true},
					}
				}
				return ps
			}(),
			in:       func() Input { x := baseIn; x.PromptText = "leak SECRET-9876 here"; return x }(),
			wantDeny: true,
		},
		{
			name: "overflow_map_with_12_shared_patterns_match_on_last",
			policies: []domain.ModelGatewayPolicy{
				{
					ID: "p_a", Name: "a", Enabled: true, Priority: 1, Mode: domain.PolicyModeAuditOnly,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: manyPatterns},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
				{
					ID: "p_b", Name: "b", Enabled: true, Priority: 2, Mode: domain.PolicyModeEnforce,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: manyPatterns},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
			},
			in:       func() Input { x := baseIn; x.PromptText = "hit NEEDLE_11_420 in prompt"; return x }(),
			wantDeny: true,
		},
		{
			name: "allow_regex_false_skips_all_regex_rules",
			policies: []domain.ModelGatewayPolicy{
				{
					ID: "p_re", Name: "re", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{`secret`}},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
			},
			in:       func() Input { x := baseIn; x.AllowRegex = false; x.PromptText = "secret"; return x }(),
			wantDeny: false,
			wantSkip: 1,
		},
		{
			name: "empty_prompt_text_never_matches_even_empty_regex",
			policies: []domain.ModelGatewayPolicy{
				{
					ID: "p_empty", Name: "empty", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{``}},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
			},
			in:       func() Input { x := baseIn; x.PromptText = ""; return x }(),
			wantDeny: false,
		},
		{
			name: "64kb_boundary_inside_matches",
			policies: []domain.ModelGatewayPolicy{
				{
					ID: "p_64k_in", Name: "in", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{`MARKER`}},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
			},
			in: func() Input {
				x := baseIn
				x.PromptText = strings.Repeat("a", maxRegexScanBytes-len("MARKER")) + "MARKER" + "tail"
				return x
			}(),
			wantDeny: true,
		},
		{
			name: "64kb_boundary_outside_does_not_match",
			policies: []domain.ModelGatewayPolicy{
				{
					ID: "p_64k_out", Name: "out", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
					Conditions: domain.ModelGatewayPolicyConditions{PromptRegexes: []string{`MARKER`}},
					Actions:    domain.ModelGatewayPolicyActions{Deny: true},
				},
			},
			in: func() Input {
				x := baseIn
				x.PromptText = strings.Repeat("a", maxRegexScanBytes) + "MARKER"
				return x
			}(),
			wantDeny: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.policies, tc.in)
			want := evalRef(tc.policies, tc.in)
			if got.Denied != want.Denied || got.DeniedByPolicyID != want.DeniedByPolicyID ||
				got.SkippedContentPolicies != want.SkippedContentPolicies || len(got.Matched) != len(want.Matched) ||
				len(got.Enforced) != len(want.Enforced) {
				t.Fatalf("Evaluate mismatch vs unmemoized ref:\n got=%+v\nwant=%+v", got, want)
			}
			if got.Denied != tc.wantDeny || got.SkippedContentPolicies != tc.wantSkip {
				t.Fatalf("got Denied=%v Skip=%d, want Denied=%v Skip=%d", got.Denied, got.SkippedContentPolicies, tc.wantDeny, tc.wantSkip)
			}
		})
	}

	cachedPatterns := make([]string, 12)
	for i := range cachedPatterns {
		cachedPatterns[i] = fmt.Sprintf(`[invalid_zero_alloc_%02d`, i)
	}
	singleScopePolicies := []domain.ModelGatewayPolicy{
		{
			ID: "p_match_scope", Name: "match", Enabled: true, Priority: 1, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols:     []string{domain.GatewayProtocolAnthropic},
				PromptRegexes: cachedPatterns,
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
		{
			ID: "p_other_proto", Name: "other", Enabled: true, Priority: 2, Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				Protocols:     []string{domain.GatewayProtocolResponses},
				PromptRegexes: cachedPatterns,
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		},
	}
	zeroAllocIn := baseIn
	zeroAllocIn.PromptText = "ordinary non-matching prompt text"
	_ = Evaluate(singleScopePolicies, zeroAllocIn)
	allocs := testing.AllocsPerRun(50, func() {
		res := Evaluate(singleScopePolicies, zeroAllocIn)
		if res.Denied {
			t.Fatal("unexpected deny")
		}
	})
	if allocs != 0 {
		t.Fatalf("single matching regex rule allocated %.1f allocs/run, want 0", allocs)
	}

	sharedInlinePolicies := make([]domain.ModelGatewayPolicy, 10)
	for i := range sharedInlinePolicies {
		sharedInlinePolicies[i] = domain.ModelGatewayPolicy{
			ID: fmt.Sprintf("p_shared_%02d", i), Name: fmt.Sprintf("shared-%d", i), Enabled: true, Priority: i + 1,
			Mode: domain.PolicyModeEnforce,
			Conditions: domain.ModelGatewayPolicyConditions{
				PromptRegexes: cachedPatterns[:5],
			},
			Actions: domain.ModelGatewayPolicyActions{Deny: true},
		}
	}
	_ = Evaluate(sharedInlinePolicies, zeroAllocIn)
	sharedAllocs := testing.AllocsPerRun(50, func() {
		res := Evaluate(sharedInlinePolicies, zeroAllocIn)
		if res.Denied {
			t.Fatal("unexpected deny")
		}
	})
	if sharedAllocs != 0 {
		t.Fatalf("10 rules sharing 5 patterns allocated %.1f allocs/run, want 0", sharedAllocs)
	}
}

func TestExtractFeaturesTruncatedAndMalformedNoPanic(t *testing.T) {
	protos := []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini}

	malformed := []string{
		``,
		`{`,
		`{"`,
		`{"a"`,
		`{"a":`,
		`{"a":"`,
		`{"a":"\`,
		`{"a":"\u`,
		`{"a":"\u00`,
		`{"a":1,`,
		`{"a":1, `,
		`{"a":1,}`,
		`{"messages":[`,
		`{"messages":[{`,
		`{"messages":[{},`,
		`{"messages":[{}, `,
		`{"messages":[{},]`,
		`{"messages":[{"role":"user",`,
		`{"messages":[{"role":"user","content":`,
		`{"messages":[{"role":"user","content":[`,
		`{"messages":[{"role":"user","content":[{},`,
		`{"messages":[{"role":"user","content":[{}, `,
		`{"messages":[{"role":"user","content":[{"type":"document","source":{`,
		`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text",`,
		`{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"\`,
		`{"system":[{},`,
		`{"system":[{}, `,
		`{"input":[`,
		`{"input":[{},`,
		`{"input":[{}, `,
		`{"input":[{"type":"message","role":"user","content":[{},`,
		`{"input":[{"type":"tool_search_output","tools":[{},`,
		`{"instructions":"unterminated\`,
		`{"contents":[`,
		`{"contents":[{`,
		`{"contents":[{},`,
		`{"contents":[{}, `,
		`{"contents":[{"role":"user","parts":[`,
		`{"contents":[{"role":"user","parts":[{},`,
		`{"contents":[{"role":"user","parts":[{}, `,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{`,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f",`,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"response":`,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"response":{"output":`,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"parts":[{},`,
		`{"systemInstruction":{"parts":[{},`,
		`{"system_instruction":{"parts":[{}, `,
	}

	for _, raw := range malformed {
		b := []byte(raw)
		for _, proto := range protos {
			if _, ok := ExtractFeatures(proto, b); ok {
				t.Fatalf("ExtractFeatures(%s, %q) unexpectedly succeeded", proto, raw)
			}
			if _, _, ok := ExtractFeaturesWithLastUser(proto, b); ok {
				t.Fatalf("ExtractFeaturesWithLastUser(%s, %q) unexpectedly succeeded", proto, raw)
			}
		}
	}

	samples := []struct {
		proto wire.Protocol
		body  string
	}{
		{
			proto: wire.Anthropic,
			body:  `{"model":"claude","system":[{"type":"text","text":"sys\n1"}],"tools":[{"name":"t"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi \"there\" \u0041"},{"type":"document","source":{"type":"text","data":"doc"}}]},{"role":"assistant","content":"ok"}]}`,
		},
		{
			proto: wire.Chat,
			body:  `{"model":"gpt-5","functions":[{"name":"f"}],"messages":[{"role":"system","content":"s1"},{"role":"developer","content":"s2"},{"role":"user","content":[{"type":"text","text":"u1"},{"type":"image_url","image_url":{"url":"https://x"}}]},{"role":"tool","content":"out"}]}`,
		},
		{
			proto: wire.Responses,
			body:  `{"model":"gpt-5","instructions":"inst","input":[{"type":"message","role":"system","content":"s1"},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call_output","output":"res"},{"type":"tool_search_output","tools":[{"type":"function","name":"a"}]}]}`,
		},
		{
			proto: wire.Gemini,
			body:  `{"system_instruction":{"parts":[{"text":"gsys1"},{"text":"gsys2"}]},"contents":[{"role":"user","parts":[{"text":"q1"},{"function_response":{"name":"fn","response":{"output":"ans\u0021"},"parts":[{"text":"p1"},{"inline_data":{"mime_type":"image/png","data":"AA=="}}]}}]},{"role":"model","parts":[{"thought":true,"text":"t"},{"text":"a1"}]}]}`,
		},
	}

	for _, s := range samples {
		full := []byte(s.body)
		if _, ok := ExtractFeatures(s.proto, full); !ok {
			t.Fatalf("full %s sample should be valid", s.proto)
		}
		if _, _, ok := ExtractFeaturesWithLastUser(s.proto, full); !ok {
			t.Fatalf("full %s sample (WithLastUser) should be valid", s.proto)
		}
		for cut := 0; cut < len(full); cut++ {
			prefix := full[:cut]
			for _, proto := range protos {
				if _, ok := ExtractFeatures(proto, prefix); ok {
					t.Fatalf("ExtractFeatures(%s) accepted truncated prefix at cut=%d: %q", proto, cut, prefix)
				}
				if _, _, ok := ExtractFeaturesWithLastUser(proto, prefix); ok {
					t.Fatalf("ExtractFeaturesWithLastUser(%s) accepted truncated prefix at cut=%d: %q", proto, cut, prefix)
				}
			}
		}
	}
}

func TestExtractFeaturesResponsesKeyOrderInvariance(t *testing.T) {
	before := []byte(`{"instructions":"base","input":[{"role":"system","content":"abc"}]}`)
	after := []byte(`{"input":[{"role":"system","content":"abc"}],"instructions":"base"}`)

	pf1, cr1, ok1 := ExtractFeaturesWithLastUser(wire.Responses, before)
	pf2, cr2, ok2 := ExtractFeaturesWithLastUser(wire.Responses, after)
	if !ok1 || !ok2 {
		t.Fatalf("ExtractFeaturesWithLastUser failed: ok1=%v ok2=%v", ok1, ok2)
	}
	if pf1 != pf2 || cr1 != cr2 || cr1.MessageChars != len("base\n\nabc") {
		t.Fatalf("order mismatch: before=(%+v,%+v) after=(%+v,%+v)", pf1, cr1, pf2, cr2)
	}

	obj1, okO1 := wire.ParseTopLevelObject(before)
	obj2, okO2 := wire.ParseTopLevelObject(after)
	if !okO1 || !okO2 {
		t.Fatalf("ParseTopLevelObject failed: %v %v", okO1, okO2)
	}
	fpf1, fcr1, fok1 := ExtractFeaturesFromFieldsWithLastUser(wire.Responses, obj1.Src, obj1.Fields)
	fpf2, fcr2, fok2 := ExtractFeaturesFromFieldsWithLastUser(wire.Responses, obj2.Src, obj2.Fields)
	if !fok1 || !fok2 || fpf1 != pf1 || fpf2 != pf1 || fcr1 != cr1 || fcr2 != cr1 {
		t.Fatalf("FromFields mismatch: before=(%+v,%+v,%v) after=(%+v,%+v,%v) want=(%+v,%+v)",
			fpf1, fcr1, fok1, fpf2, fcr2, fok2, pf1, cr1)
	}
}

func FuzzExtractFeatures(f *testing.F) {
	seeds := []string{
		`{"messages":[{},`,
		`{"contents":[{},`,
		`{"input":[{},`,
		`{"messages":[{"role":"user","content":[{"type":"text","text":"hi"},`,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"response":{"output":"x"},`,
		`{"model":"gpt-5","messages":[{"role":"system","content":"a"},{"role":"system","content":"b"}]}`,
		`{"input":[{"role":"system","content":"abc"}],"instructions":"base"}`,
		`{"contents":[{"role":"model","parts":[{"executable_code":{"language":"PYTHON","code":"print(1)\n"}},{"code_execution_result":{"outcome":"OUTCOME_FAILED","output":"err\n"}}]}]}`,
		`{"contents":[{"role":"user","parts":[{"function_response":{"name":"fn","response":{"value":"\u0041","nested_key":{"inner_val":1}}}}]}]}`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	protos := []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses, wire.Gemini}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, proto := range protos {
			f1, ok1 := ExtractFeatures(proto, data)
			f2, cr, ok2 := ExtractFeaturesWithLastUser(proto, data)
			if ok1 != ok2 || (ok1 && f1 != f2) {
				t.Fatalf("proto=%s mismatch: (%+v,%v) vs (%+v,%+v,%v)", proto, f1, ok1, f2, cr, ok2)
			}
			if ok2 && cr.MessageChars < f2.MessageChars {
				t.Fatalf("proto=%s contentRoute chars %d < policy chars %d", proto, cr.MessageChars, f2.MessageChars)
			}
			_ = testExtractPromptText(proto, data, 128)
		}
	})
}
