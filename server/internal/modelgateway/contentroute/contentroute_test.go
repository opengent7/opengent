package contentroute

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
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
	bad := []byte(`{"id":"msg_d","content":[{"type":"text","text":"{\"member_index\":5}"}]}`)
	if _, ok := ParseDecisionReply(wire.Anthropic, bad, 2); ok {
		t.Fatalf("out-of-range member index must be rejected")
	}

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

func TestApplyReasoningEffortStripsFoldedAliases(t *testing.T) {
	cases := []struct {
		name    string
		proto   wire.Protocol
		effort  string
		in      string
		forbids []string
		check   func(t *testing.T, m map[string]any)
	}{
		{
			name:    "responses none strips uppercase and long-s reasoning",
			proto:   wire.Responses,
			effort:  "none",
			in:      `{"model":"gpt-5","REASONING":{"effort":"xhigh"},"rea\u017foning":{"EFFORT":"high"},"input":"hi"}`,
			forbids: []string{"REASONING", "rea\u017foning", "xhigh"},
			check: func(t *testing.T, m map[string]any) {
				if _, ok := m["reasoning"]; ok {
					t.Fatalf("expected reasoning removed for effort=none: %+v", m)
				}
			},
		},
		{
			name:    "responses low strips aliases and writes canonical effort",
			proto:   wire.Responses,
			effort:  "low",
			in:      `{"model":"gpt-5","REASONING":{"effort":"xhigh"},"reasoning":{"EFFORT":"high","summary":"auto"},"input":"hi"}`,
			forbids: []string{"REASONING", "EFFORT", "xhigh"},
			check: func(t *testing.T, m map[string]any) {
				r, _ := m["reasoning"].(map[string]any)
				if r["effort"] != "low" || r["summary"] != "auto" {
					t.Fatalf("unexpected canonical reasoning: %+v", r)
				}
			},
		},
		{
			name:    "anthropic none strips kelvin THINKING and OUTPUT_CONFIG",
			proto:   wire.Anthropic,
			effort:  "none",
			in:      `{"model":"claude-5","THINKING":{"type":"enabled","budget_tokens":4096},"thin\u212aing":{"type":"enabled"},"OUTPUT_CONFIG":{"effort":"high"},"messages":[]}`,
			forbids: []string{"THINKING", "thin\u212aing", "OUTPUT_CONFIG"},
			check: func(t *testing.T, m map[string]any) {
				if _, ok := m["thinking"]; ok {
					t.Fatalf("expected thinking removed: %+v", m)
				}
				if _, ok := m["output_config"]; ok {
					t.Fatalf("expected output_config removed: %+v", m)
				}
			},
		},
		{
			name:    "chat none strips folded reasoning_effort and writes canonical none",
			proto:   wire.Chat,
			effort:  "none",
			in:      `{"model":"o3","REASONING_EFFORT":"high","rea\u017foning_effort":"xhigh","messages":[]}`,
			forbids: []string{"REASONING_EFFORT", "rea\u017foning_effort", "xhigh"},
			check: func(t *testing.T, m map[string]any) {
				if m["reasoning_effort"] != "none" {
					t.Fatalf("expected canonical reasoning_effort=none: %+v", m)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := ApplyReasoningEffort(tc.proto, []byte(tc.in), tc.effort)
			for _, f := range tc.forbids {
				if strings.Contains(string(out), f) {
					t.Fatalf("forbidden token %q still present in %s", f, out)
				}
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("unmarshal output: %v (%s)", err, out)
			}
			tc.check(t, m)
		})
	}
}

func TestRuleIDAndDecisionConfidence(t *testing.T) {
	hasTools := true
	dec, idx, ok := MatchRuleWithIndex([]domain.ContentRoutingRule{
		{Name: "tool-heavy", HasTools: &hasTools, TargetMemberIndex: 1, ReasoningEffort: "high"},
	}, Features{HasTools: true})
	if !ok || idx != 0 {
		t.Fatalf("expected rule match, got ok=%v idx=%d", ok, idx)
	}
	if !strings.HasPrefix(dec.RuleID, "crr_") || dec.Confidence != domain.ContentRouteConfidenceExactRule {
		t.Fatalf("unexpected rule metadata: %+v", dec)
	}

	explicit, _, ok := MatchRuleWithIndex([]domain.ContentRoutingRule{
		{ID: "rule_custom_1", Name: "custom", HasTools: &hasTools, TargetMemberIndex: 0},
	}, Features{HasTools: true})
	if !ok || explicit.RuleID != "rule_custom_1" || explicit.Confidence != domain.ContentRouteConfidenceExactRule {
		t.Fatalf("expected explicit rule ID, got %+v", explicit)
	}

	hi, ok := ParseDecisionReply(wire.Chat, []byte(`{"choices":[{"message":{"content":"{\"member_index\":1,\"confidence\":\"high\"}"}}]}`), 2)
	if !ok || hi.Confidence != domain.ContentRouteConfidenceHigh {
		t.Fatalf("expected high confidence, got %+v ok=%v", hi, ok)
	}
	lo, ok := ParseDecisionReply(wire.Chat, []byte(`{"choices":[{"message":{"content":"{\"member_index\":0,\"confidence\":\"LOW\"}"}}]}`), 2)
	if !ok || lo.Confidence != domain.ContentRouteConfidenceLow {
		t.Fatalf("expected low confidence, got %+v ok=%v", lo, ok)
	}
	def, ok := ParseDecisionReply(wire.Chat, []byte(`{"choices":[{"message":{"content":"{\"member_index\":0,\"confidence\":\"free-text-injection\"}"}}]}`), 2)
	if !ok || def.Confidence != domain.ContentRouteConfidenceMedium {
		t.Fatalf("unrecognized confidence must coerce to medium, got %+v ok=%v", def, ok)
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

func TestExtractFeaturesMultiProtocolLastUserAndEdgeCases(t *testing.T) {
	cases := []struct {
		name         string
		proto        wire.Protocol
		body         string
		wantTools    bool
		wantImages   bool
		wantLastUser string
		minChars     int
	}{
		{
			name:  "anthropic tool_result after user keeps last real user text",
			proto: wire.Anthropic,
			body: `{
				"model":"claude-sonnet-4-5",
				"tools":[{"name":"bash","input_schema":{"type":"object"}}],
				"messages":[
					{"role":"user","content":"first turn"},
					{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","input":{}}]},
					{"content":[{"type":"text","text":"second \"escaped\" \u0041"},{"type":"text","text":"part two"}],"role":"user"},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}
				]
			}`,
			wantTools:    true,
			wantLastUser: "second \"escaped\" A\npart two",
			minChars:     30,
		},
		{
			name:  "chat tool message does not overwrite last user text",
			proto: wire.Chat,
			body: `{
				"model":"gpt-5",
				"messages":[
					{"role":"system","content":"sys"},
					{"role":"user","content":"refactor module X"},
					{"role":"assistant","content":"calling tool"},
					{"role":"tool","tool_call_id":"c1","content":"tool output"}
				]
			}`,
			wantLastUser: "refactor module X",
			minChars:     30,
		},
		{
			name:  "responses merges consecutive user turns and handles string input",
			proto: wire.Responses,
			body: `{
				"model":"gpt-5",
				"input":[
					{"type":"message","role":"user","content":"old"},
					{"type":"message","role":"assistant","content":"reply"},
					{"type":"message","role":"user","content":[{"type":"input_text","text":"alpha"}]},
					{"type":"message","role":"user","content":[{"type":"input_text","text":"beta"}]}
				]
			}`,
			wantLastUser: "alpha\nbeta",
			minChars:     15,
		},
		{
			name:         "responses string input",
			proto:        wire.Responses,
			body:         `{"model":"gpt-5","instructions":"be brief","input":"hello\nresponses"}`,
			wantLastUser: "hello\nresponses",
			minChars:     len("be brief") + len("hello\nresponses"),
		},
		{
			name:  "gemini skips thought parts and model turns",
			proto: wire.Gemini,
			body: `{
				"contents":[
					{"role":"user","parts":[{"thought":true,"text":"hidden"},{"text":"visible question"}]},
					{"role":"model","parts":[{"text":"model answer"}]}
				]
			}`,
			wantLastUser: "visible question",
			minChars:     20,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := ExtractFeatures(tc.proto, []byte(tc.body))
			if f.HasTools != tc.wantTools || f.HasImages != tc.wantImages || f.LastUserText != tc.wantLastUser || f.MessageChars < tc.minChars {
				t.Fatalf("ExtractFeatures=%+v, want tools=%v img=%v lastUser=%q minChars=%d",
					f, tc.wantTools, tc.wantImages, tc.wantLastUser, tc.minChars)
			}
			obj, ok := wire.ParseTopLevelObject([]byte(tc.body))
			if !ok {
				t.Fatalf("ParseTopLevelObject failed")
			}
			f2 := ExtractFeaturesFromFields(tc.proto, obj.Src, obj.Fields)
			if f2 != f {
				t.Fatalf("ExtractFeaturesFromFields=%+v != ExtractFeatures=%+v", f2, f)
			}
		})
	}
}

func baselineExtractFeatures(proto wire.Protocol, body []byte) Features {
	var f Features
	if pf, ok := mgpolicy.ExtractFeatures(proto, body); ok {
		f.HasTools = pf.HasTools
		f.HasImages = pf.HasImages
		f.MessageChars = pf.MessageChars
	}
	ir, err := translate.ParseRequest(proto, body)
	if err != nil || ir == nil {
		return f
	}
	if len(ir.Tools) > 0 {
		f.HasTools = true
	}
	irChars := len(ir.System)
	for _, m := range ir.Messages {
		var userBuf strings.Builder
		for _, p := range m.Parts {
			switch p.Kind {
			case translate.Text:
				irChars += len(p.Text)
				if m.Role == "user" {
					if userBuf.Len() > 0 {
						userBuf.WriteByte('\n')
					}
					userBuf.WriteString(p.Text)
				}
			case translate.Image, translate.File:
				f.HasImages = true
			case translate.ToolResult:
				irChars += len(p.Text)
			}
		}
		if m.Role == "user" && userBuf.Len() > 0 {
			f.LastUserText = userBuf.String()
		}
	}
	if irChars > f.MessageChars {
		f.MessageChars = irChars
	}
	return f
}

func TestExtractFeaturesExactParityAgainstIRBaseline(t *testing.T) {
	cases := []struct {
		name      string
		proto     wire.Protocol
		body      string
		wantChars int
	}{
		{
			name:  "gemini functionResponse output string",
			proto: wire.Gemini,
			body: `{
				"contents":[
					{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"output":"file body line 1\nline 2"}}}]}
				]
			}`,
			wantChars: len("file body line 1\nline 2"),
		},
		{
			name:  "gemini functionResponse error string",
			proto: wire.Gemini,
			body: `{
				"contents":[
					{"role":"user","parts":[{"functionResponse":{"name":"bash","response":{"error":"permission denied\u0021"}}}]}
				]
			}`,
			wantChars: len("permission denied!"),
		},
		{
			name:      "gemini functionResponse multi-key object camelCase preserves raw bytes",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","response":{"status": "ok", "count": 42}}}]}]}`,
			wantChars: len(`{"status": "ok", "count": 42}`),
		},
		{
			name:      "gemini snake_case function_response multi-key object matches GeminiCamel",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":{"status": "ok", "count": 42}}}]}]}`,
			wantChars: len(`{"status":"ok","count":42}`),
		},
		{
			name:  "gemini functionResponse plain string and nested parts with separator and thought",
			proto: wire.Gemini,
			body: `{
				"systemInstruction":{"parts":[{"text":"sys1"},{"text":"sys2"}]},
				"contents":[
					{"role":"user","parts":[
						{"text":"check"},
						{"functionResponse":{
							"name":"tool_a",
							"parts":[{"text":"part1"},{"thought":true,"text":"skip-thought"},{"text":"part2"}],
							"response":{"output":"resp-out"}
						}}
					]}
				]
			}`,
			wantChars: len("sys1\n\nsys2") + len("check") + len("resp-out\n\npart1\n\npart2"),
		},
		{
			name:      "gemini functionResponse null and output null yield zero",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"noop","response":null}},{"functionResponse":{"name":"noop2","response":{"output":null}}}]}]}`,
			wantChars: 0,
		},
		{
			name:      "gemini thought text longer than functionResponse keeps policy max",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"thought":true,"text":"0123456789abcdef"}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"output":"hi"}}}]}]}`,
			wantChars: len("0123456789abcdef"),
		},
		{
			name:  "chat two pre-reply system messages include double-newline separator",
			proto: wire.Chat,
			body: `{
				"model":"gpt-5",
				"messages":[
					{"role":"system","content":"sys one"},
					{"role":"system","content":"sys two"},
					{"role":"user","content":"hello"}
				]
			}`,
			wantChars: len("sys one\n\nsys two") + len("hello"),
		},
		{
			name:  "chat three system and developer messages including empty content",
			proto: wire.Chat,
			body: `{
				"model":"gpt-5",
				"messages":[
					{"role":"system","content":"alpha"},
					{"role":"developer","content":""},
					{"role":"system","content":[{"type":"text","text":"be"},{"type":"text","text":"ta"}]},
					{"role":"user","content":"go"}
				]
			}`,
			wantChars: len("alpha\n\n\n\nbeta") + len("go"),
		},
		{
			name:  "chat system message after assistant reply does not add system join separator",
			proto: wire.Chat,
			body: `{
				"model":"gpt-5",
				"messages":[
					{"role":"system","content":"s1"},
					{"role":"assistant","content":"ack"},
					{"role":"system","content":"s2"},
					{"role":"user","content":"next"}
				]
			}`,
			wantChars: len("s1") + len("ack") + len("s2") + len("next"),
		},
		{
			name:  "responses instructions plus pre-reply system and post-reply reminder",
			proto: wire.Responses,
			body: `{
				"model":"gpt-5",
				"instructions":"base",
				"input":[
					{"type":"message","role":"system","content":"extra"},
					{"type":"message","role":"assistant","content":"ok"},
					{"type":"message","role":"system","content":"remind"},
					{"type":"message","role":"user","content":"hi"}
				]
			}`,
			wantChars: len("base\n\nextra") + len("ok") + len("<system-reminder>\nremind\n</system-reminder>") + len("hi"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			want := baselineExtractFeatures(tc.proto, raw)
			if want.MessageChars != tc.wantChars {
				t.Fatalf("sanity check: baseline MessageChars=%d, expected fixture wantChars=%d (baseline=%+v)", want.MessageChars, tc.wantChars, want)
			}

			got := ExtractFeatures(tc.proto, raw)
			if got != want {
				t.Fatalf("ExtractFeatures=%+v != baseline=%+v", got, want)
			}

			obj, ok := wire.ParseTopLevelObject(raw)
			if !ok {
				t.Fatalf("ParseTopLevelObject failed")
			}
			gotFields := ExtractFeaturesFromFields(tc.proto, obj.Src, obj.Fields)
			if gotFields != want {
				t.Fatalf("ExtractFeaturesFromFields=%+v != baseline=%+v", gotFields, want)
			}
		})
	}
}
