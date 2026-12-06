package policy

import (
	"encoding/json"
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
		ContentAvailable: false, // content rule must be skipped!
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

	// Now enable content inspection: priority-1 content deny rule must fire and clear mutating actions.
	in.ContentAvailable = true
	res2 := Evaluate(policies, in)
	if !res2.Denied || res2.DeniedByPolicyID != "mgpol_content" || res2.CapMaxTokens != nil || res2.RequirePIIRedaction {
		t.Fatalf("expected enforce deny short-circuit, got %+v", res2)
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

func TestPreferProvidersPreservesRoomySplit(t *testing.T) {
	cands := []route.Candidate{
		{ProviderID: "mgw_a", AccountID: "acc_1", ContextTokens: 200_000},
		{ProviderID: "mgw_b", AccountID: "acc_2", ContextTokens: 128_000},
		{ProviderID: "mgw_small", AccountID: "acc_3", ContextTokens: 8_000},
	}
	// Request needs 50,000 tokens: mgw_small does not fit! Even if policy prefers mgw_small first,
	// mgw_b (which fits) must come before mgw_a, and mgw_small must stay behind fits.
	out := PreferProviders(cands, []string{"mgw_small", "mgw_b"}, 50_000)
	if len(out) != 3 || out[0].ProviderID != "mgw_b" || out[1].ProviderID != "mgw_a" || out[2].ProviderID != "mgw_small" {
		t.Fatalf("RoomySplit violated: got %+v", out)
	}
}
