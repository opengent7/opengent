package contentroute

import (
	"encoding/json"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestExtractFeaturesAndMatchRule(t *testing.T) {
	body := []byte(`{
		"model":"auto",
		"max_tokens":1024,
		"tools":[{"name":"bash","description":"run shell","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":"Please refactor this architecture carefully"}]
	}`)
	f := ExtractFeatures(wire.Anthropic, body)
	if !f.HasTools || f.HasImages || f.MessageChars == 0 {
		t.Fatalf("unexpected features: %+v", f)
	}
	rules := []domain.ContentRoutingRule{
		{Name: "vision", HasImages: boolPtr(true), TargetMemberIndex: 2},
		{Name: "deep-refactor", HasTools: boolPtr(true), Keywords: []string{"refactor", "architecture"}, TargetMemberIndex: 1, ReasoningEffort: "high"},
		{Name: "short-default", MaxMessageChars: intPtr(500), TargetMemberIndex: 0, ReasoningEffort: "low"},
	}
	dec, ok := MatchRule(rules, f)
	if !ok || dec.MemberIndex != 1 || dec.ReasoningEffort != "high" {
		t.Fatalf("got decision %+v ok=%v, want member=1 effort=high", dec, ok)
	}
}

func TestPromoteMember(t *testing.T) {
	cands := []route.Candidate{
		{Member: 0, ProviderID: "p0", AccountID: "a0"},
		{Member: 1, ProviderID: "p1", AccountID: "a1"},
		{Member: 1, ProviderID: "p1", AccountID: "a2"},
	}
	// Snapshot indexes: filtered member 0 -> snapshot 0, filtered member 1 -> snapshot 2.
	promoted := PromoteMember(cands, []int{0, 2}, 2)
	if len(promoted) != 3 || promoted[0].AccountID != "a1" || promoted[1].AccountID != "a2" || promoted[2].AccountID != "a0" {
		t.Fatalf("unexpected promoted order: %+v", promoted)
	}
}

func TestDecisionPromptParseAndEffortRewrite(t *testing.T) {
	req := BuildDecisionRequest(wire.Anthropic, "claude-haiku", Features{HasTools: true, MessageChars: 200, LastUserText: "hi"}, 2, []string{"fast", "deep"})
	if len(req) == 0 {
		t.Fatalf("empty decision request")
	}
	reply := []byte(`{"id":"msg_d","content":[{"type":"text","text":"{\"member_index\":1,\"reasoning_effort\":\"high\"}"}]}`)
	dec, ok := ParseDecisionReply(wire.Anthropic, reply, 2)
	if !ok || dec.MemberIndex != 1 || dec.ReasoningEffort != "high" {
		t.Fatalf("parse decision: %+v ok=%v", dec, ok)
	}
	// Out-of-range member index rejected safely.
	bad := []byte(`{"id":"msg_d","content":[{"type":"text","text":"{\"member_index\":5}"}]}`)
	if _, ok := ParseDecisionReply(wire.Anthropic, bad, 2); ok {
		t.Fatalf("out-of-range member index must be rejected")
	}

	// Effort rewrite across protocols.
	for _, tc := range []struct {
		proto wire.Protocol
		in    string
		check func(map[string]any) bool
	}{
		{
			wire.Anthropic, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
			func(m map[string]any) bool {
				oc, _ := m["output_config"].(map[string]any)
				return oc["effort"] == "high"
			},
		},
		{
			wire.Chat, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
			func(m map[string]any) bool { return m["reasoning_effort"] == "high" },
		},
		{
			wire.Responses, `{"model":"m","input":"hi"}`,
			func(m map[string]any) bool {
				r, _ := m["reasoning"].(map[string]any)
				return r["effort"] == "high"
			},
		},
	} {
		out := ApplyReasoningEffort(tc.proto, []byte(tc.in), "high")
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil || !tc.check(m) {
			t.Fatalf("%s effort rewrite failed: %s", tc.proto, string(out))
		}
	}
}

func FuzzParseDecisionReply(f *testing.F) {
	f.Add([]byte(`{"content":[{"type":"text","text":"{\"member_index\":0,\"reasoning_effort\":\"low\"}"}]}`))
	f.Add([]byte(`{"choices":[{"message":{"content":"{\"member_index\":1}"}}]}`))
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, proto := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
			dec, ok := ParseDecisionReply(proto, data, 3)
			if ok && (dec.MemberIndex < 0 || dec.MemberIndex >= 3) {
				t.Fatalf("out of bounds decision: %+v", dec)
			}
		}
	})
}
