package contentroute

import (
	"encoding/json"
	"reflect"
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
		{
			name:      "responses instructions before input with pre-reply system",
			proto:     wire.Responses,
			body:      `{"instructions":"base","input":[{"role":"system","content":"abc"}]}`,
			wantChars: len("base\n\nabc"),
		},
		{
			name:      "responses instructions after input with pre-reply system",
			proto:     wire.Responses,
			body:      `{"input":[{"role":"system","content":"abc"}],"instructions":"base"}`,
			wantChars: len("base\n\nabc"),
		},
		{
			name:  "responses instructions after input with multiple pre-reply system and post-reply reminder",
			proto: wire.Responses,
			body: `{
				"input":[
					{"type":"message","role":"system","content":"s1"},
					{"type":"message","role":"developer","content":""},
					{"type":"message","role":"developer","content":[{"type":"input_text","text":"s2"}]},
					{"type":"message","role":"assistant","content":"ok"},
					{"type":"message","role":"system","content":"rem"},
					{"type":"message","role":"user","content":"hi"}
				],
				"instructions":"base"
			}`,
			wantChars: len("base\n\ns1\n\ns2") + len("ok") + len("<system-reminder>\nrem\n</system-reminder>") + len("hi"),
		},
		{
			name:      "responses empty instructions after input with two pre-reply system messages",
			proto:     wire.Responses,
			body:      `{"input":[{"role":"system","content":"a"},{"role":"developer","content":"b"}],"instructions":""}`,
			wantChars: len("a\n\nb"),
		},
		{
			name:      "responses instructions after string input",
			proto:     wire.Responses,
			body:      `{"input":"hello","instructions":"base"}`,
			wantChars: len("base") + len("hello"),
		},
		{
			name:      "gemini executableCode camelCase",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)\n\n"}}]}]}`,
			wantChars: len("\n```python\nprint(1)\n```\n"),
		},
		{
			name:      "gemini executable_code snake_case with escaped trailing newlines and backslashes",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"executable_code":{"language":"PY\u0054HON","code":"a\\n\u000a\n"}},{"executable_code":{"language":"go","code":"x\\\n"}},{"executable_code":{"language":"sh","code":"lit\\n"}}]}]}`,
			wantChars: len("\n```python\na\\n\n```\n") + len("\n```go\nx\\\n```\n") + len("\n```sh\nlit\\n\n```\n"),
		},
		{
			name:      "gemini executableCode empty object",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"executableCode":{}}]}]}`,
			wantChars: len("\n```\n\n```\n"),
		},
		{
			name:      "gemini codeExecutionResult camelCase OUTCOME_OK",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"42\n"}}]}]}`,
			wantChars: len("\n```\n42\n```\n"),
		},
		{
			name:      "gemini code_execution_result snake_case OUTCOME_FAILED",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"code_execution_result":{"outcome":"OUTCOME_FAILED","output":"err\n\n"}}]}]}`,
			wantChars: len("\nOUTCOME_FAILED:\n```\nerr\n```\n"),
		},
		{
			name:      "gemini code_execution_result non-OK outcome with empty output",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"code_execution_result":{"outcome":"OUTCOME_DEADLINE_EXCEEDED","output":""}}]}]}`,
			wantChars: len("\nOUTCOME_DEADLINE_EXCEEDED:"),
		},
		{
			name:      "gemini executableCode takes precedence over codeExecutionResult and camel over snake",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"model","parts":[{"executable_code":{"language":"sh","code":"ignored"},"executableCode":{"language":"PYTHON","code":"x=1\n"},"codeExecutionResult":{"outcome":"OUTCOME_FAILED","output":"nope"}}]}]}`,
			wantChars: len("\n```python\nx=1\n```\n"),
		},
		{
			name:      "gemini executable_code and code_execution_result in user turn parity for MessageChars and LastUserText",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"executable_code":{"language":"PYTHON","code":"1+1\n"}},{"code_execution_result":{"outcome":"OUTCOME_OK","output":"2\n"}}]}]}`,
			wantChars: len("\n```python\n1+1\n```\n") + len("\n```\n2\n```\n"),
		},
		{
			name:      "gemini function_response raw json with unicode escape matches GeminiCamel marshal",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":{"value":"\u0041","n":1}}}]}]}`,
			wantChars: len(`{"n":1,"value":"A"}`),
		},
		{
			name:      "gemini functionResponse camelCase raw json with unicode escape preserves raw bytes",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","response":{"value":"\u0041","n":1}}}]}]}`,
			wantChars: len(`{"value":"\u0041","n":1}`),
		},
		{
			name:      "gemini function_response with nested snake_case keys preserves inner snake_case and normalizes escapes",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":{"nested_obj": {"inner_key": "\u0041"}, "top_key": 1}}}]}]}`,
			wantChars: len(`{"nested_obj":{"inner_key":"A"},"top_key":1}`),
		},
		{
			name:      "gemini functionResponse camelCase with nested snake_case keys inside response preserves raw bytes",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","response":{"nested_obj": {"inner_key": "\u0041"}, "top_key": 1}}}]}]}`,
			wantChars: len(`{"nested_obj": {"inner_key": "\u0041"}, "top_key": 1}`),
		},
		{
			name:      "gemini functionResponse camelCase with outer snake_case in generationConfig normalizes response",
			proto:     wire.Gemini,
			body:      `{"generationConfig":{"max_output_tokens":100},"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","response":{"value":"\u0041","n":1}}}]}]}`,
			wantChars: len(`{"n":1,"value":"A"}`),
		},
		{
			name:      "gemini function_response sole output object with nested snake_case and escape",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":{"output": {"nested_key": "\u0041", "n": 1}}}}]}]}`,
			wantChars: len(`{"n":1,"nested_key":"A"}`),
		},
		{
			name:      "gemini function_response html characters are not escaped by marshal",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":{"expr": "a < b & c > d", "esc": "\u003c"}}}]}]}`,
			wantChars: len(`{"esc":"<","expr":"a < b & c > d"}`),
		},
		{
			name:      "gemini functionResponse folded capital Response camelCases nested snake_case keys",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","Response":{"nested_obj": {"inner_key": "\u0041"}, "n": 1}}}]}]}`,
			wantChars: len(`{"n":1,"nestedObj":{"innerKey":"A"}}`),
		},
		{
			name:      "gemini function_response raw U+2028 expands under marshal",
			proto:     wire.Gemini,
			body:      "{\"contents\":[{\"role\":\"user\",\"parts\":[{\"function_response\":{\"name\":\"stat\",\"response\":{\"a\":\"\u2028\",\"b\":1}}}]}]}",
			wantChars: len(`{"a":"\u2028","b":1}`),
		},
		{
			name:      "gemini function_response array response with escape and nested snake_case",
			proto:     wire.Gemini,
			body:      `{"contents":[{"role":"user","parts":[{"function_response":{"name":"stat","response":[1, "\u0041", {"k_1": 2}]}}]}]}`,
			wantChars: len(`[1,"A",{"k_1":2}]`),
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

func TestExtractFeaturesResponsesFieldOrderInvariance(t *testing.T) {
	pairs := []struct {
		name  string
		first string
		after string
	}{
		{
			name:  "single system message",
			first: `{"instructions":"base","input":[{"role":"system","content":"abc"}]}`,
			after: `{"input":[{"role":"system","content":"abc"}],"instructions":"base"}`,
		},
		{
			name:  "multiple pre-reply system messages plus assistant and reminder",
			first: `{"model":"gpt-5","instructions":"base","input":[{"role":"system","content":"s1"},{"role":"developer","content":"s2"},{"role":"assistant","content":"ok"},{"role":"system","content":"rem"},{"role":"user","content":"u"}]}`,
			after: `{"model":"gpt-5","input":[{"role":"system","content":"s1"},{"role":"developer","content":"s2"},{"role":"assistant","content":"ok"},{"role":"system","content":"rem"},{"role":"user","content":"u"}],"instructions":"base"}`,
		},
		{
			name:  "empty instructions with pre-reply system messages",
			first: `{"instructions":"","input":[{"role":"system","content":"a"},{"role":"system","content":"b"}]}`,
			after: `{"input":[{"role":"system","content":"a"},{"role":"system","content":"b"}],"instructions":""}`,
		},
	}

	for _, p := range pairs {
		t.Run(p.name, func(t *testing.T) {
			b1, b2 := []byte(p.first), []byte(p.after)
			want1 := baselineExtractFeatures(wire.Responses, b1)
			want2 := baselineExtractFeatures(wire.Responses, b2)
			if want1 != want2 {
				t.Fatalf("baseline itself differed: %+v vs %+v", want1, want2)
			}
			got1 := ExtractFeatures(wire.Responses, b1)
			got2 := ExtractFeatures(wire.Responses, b2)
			if got1 != want1 || got2 != want2 || got1 != got2 {
				t.Fatalf("ExtractFeatures order mismatch: got1=%+v got2=%+v want=%+v", got1, got2, want1)
			}
			obj1, ok1 := wire.ParseTopLevelObject(b1)
			obj2, ok2 := wire.ParseTopLevelObject(b2)
			if !ok1 || !ok2 {
				t.Fatalf("ParseTopLevelObject failed: ok1=%v ok2=%v", ok1, ok2)
			}
			f1 := ExtractFeaturesFromFields(wire.Responses, obj1.Src, obj1.Fields)
			f2 := ExtractFeaturesFromFields(wire.Responses, obj2.Src, obj2.Fields)
			if f1 != want1 || f2 != want2 || f1 != f2 {
				t.Fatalf("ExtractFeaturesFromFields order mismatch: f1=%+v f2=%+v want=%+v", f1, f2, want1)
			}
		})
	}
}

func TestApplyReasoningEffortGeminiBoundaryMatrixAndParity(t *testing.T) {
	decodeJSON := func(t *testing.T, raw []byte) any {
		t.Helper()
		var v any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("invalid JSON %q: %v", string(raw), err)
		}
		return v
	}

	var wideGC strings.Builder
	wideGC.WriteString(`{"generationConfig":{`)
	for i := range 20 {
		if i > 0 {
			wideGC.WriteByte(',')
		}
		wideGC.WriteString(`"f`)
		wideGC.WriteByte(byte('a' + i))
		wideGC.WriteString(`":`)
		wideGC.WriteByte(byte('0' + (i % 10)))
	}
	wideGC.WriteString(`,"thinkingConfig":{"thinkingBudget":2048}},"contents":[]}`)

	parityCases := []struct {
		name   string
		body   string
		effort string
	}{
		{"missing_gc_high", `{"contents":[{"role":"user","parts":[{"text":"a < b && c > d"}]}]}`, "high"},
		{"missing_gc_none", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "none"},
		{"missing_gc_max_maps_xhigh", `{"contents":[]}`, "max"},
		{"missing_gc_low", `{"contents":[]}`, "low"},
		{"missing_gc_medium", `{"contents":[]}`, "medium"},
		{"missing_gc_xhigh", `{"contents":[]}`, "xhigh"},
		{"missing_gc_trimmed_upper", `{"contents":[]}`, "  MaX  "},
		{"missing_gc_custom_html_quote", `{"contents":[]}`, `custom<1>&"x"`},
		{"empty_object_body", `{}`, "high"},
		{"empty_gc_object", `{"generationConfig":{},"contents":[]}`, "high"},
		{"gc_preserves_siblings_and_adds_tc", `{"generationConfig":{"temperature":0.7,"maxOutputTokens":4096,"stopSequences":["END"]},"contents":[]}`, "medium"},
		{"gc_replaces_existing_tc_budget_with_level", `{"generationConfig":{"temperature":0.5,"thinkingConfig":{"thinkingBudget":1024}},"contents":[]}`, "high"},
		{"gc_replaces_existing_tc_level_with_none_budget0", `{"generationConfig":{"temperature":0.5,"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"high"}},"contents":[]}`, "none"},
		{"gc_snake_case_and_tc_snake_case", `{"generation_config":{"max_output_tokens":2048,"thinking_config":{"thinking_budget":512}},"contents":[]}`, "low"},
		{"gc_uppercase_and_tc_uppercase", `{"GENERATIONCONFIG":{"temperature":0.2,"THINKINGCONFIG":{"thinkingLevel":"low"}},"contents":[]}`, "high"},
		{"gc_escaped_key_and_tc_escaped_key", `{"generation\u0043onfig":{"topP":0.9,"thinking\u0043onfig":{"thinkingBudget":100}},"contents":[]}`, "high"},
		{"gc_tc_unicode_kelvin_fold", `{"generationConfig":{"topP":0.9,"thin\u212aingConfig":{"thinkingBudget":100}},"contents":[]}`, "none"},
		{"gc_duplicate_tc_and_snake_tc_collapsed", `{"generationConfig":{"temperature":0.3,"thinkingConfig":{"thinkingBudget":100},"thinking_config":{"thinkingLevel":"low"},"THINKINGCONFIG":null},"contents":[]}`, "high"},
		{"gc_tc_non_object_values", `{"generationConfig":{"temperature":0.3,"thinkingConfig":null},"contents":[]}`, "high"},
		{"gc_nested_thinkingConfig_inside_responseSchema_untouched", `{"generationConfig":{"responseSchema":{"type":"object","properties":{"thinkingConfig":{"type":"string"}}},"thinkingConfig":{"thinkingBudget":0}},"contents":[]}`, "high"},
		{"gc_null_replaced", `{"generationConfig":null,"contents":[]}`, "high"},
		{"gc_number_replaced", `{"generationConfig":123,"contents":[]}`, "none"},
		{"gc_string_replaced", `{"generationConfig":"bad","contents":[]}`, "low"},
		{"gc_bool_replaced", `{"generationConfig":true,"contents":[]}`, "medium"},
		{"gc_array_replaced", `{"generationConfig":[1,2,3],"contents":[]}`, "high"},
		{"dup_exact_gc_object_then_null_last_wins", `{"generationConfig":{"a":1},"generationConfig":null,"contents":[]}`, "high"},
		{"dup_exact_gc_escaped_then_null_last_wins", `{"generation\u0043onfig":{"a":1},"generationConfig":null,"contents":[]}`, "high"},
		{"dup_exact_gc_object_then_object_last_wins", `{"generationConfig":{"a":1},"generationConfig":{"b":2},"contents":[]}`, "high"},
		{"dup_gc_null_and_snake_object_keeps_snake", `{"generationConfig":null,"generation_config":{"b":2},"contents":[]}`, "high"},
		{"dup_snake_object_and_gc_null_keeps_snake", `{"generation_config":{"b":2},"generationConfig":null,"contents":[]}`, "none"},
		{"wide_gc_over_16_fields", wideGC.String(), "high"},
		{"pretty_printed_json_and_large_int", "{\n  \"generationConfig\" : {\n    \"seed\" : 9007199254740993,\n    \"thinkingConfig\" : { \"thinkingBudget\" : 1 }\n  },\n  \"contents\" : [ { \"parts\" : [ { \"text\" : \"a < b & c > d\" } ] } ]\n}", "high"},
	}

	for _, tc := range parityCases {
		t.Run(tc.name, func(t *testing.T) {
			got := ApplyReasoningEffort(wire.Gemini, []byte(tc.body), tc.effort)
			normEffort := strings.ToLower(strings.TrimSpace(tc.effort))
			want := applyGeminiReasoningEffortFallback([]byte(tc.body), normEffort)

			gotVal := decodeJSON(t, got)
			wantVal := decodeJSON(t, want)
			if !reflect.DeepEqual(gotVal, wantVal) {
				t.Fatalf("semantic mismatch:\n got=%s\nwant=%s", string(got), string(want))
			}
			if strings.Contains(tc.body, "<") && strings.Contains(string(got), `\u003c`) {
				t.Fatalf("HTML-escaped '<' in output: %s", got)
			}
			obj, ok := wire.ParseTopLevelObject(got)
			if !ok {
				t.Fatalf("output failed ParseTopLevelObject: %s", got)
			}
			gcCount := 0
			var gcRaw []byte
			for i := range obj.Fields {
				if isGeminiGenerationConfigKey(&obj.Fields[i], got) {
					gcCount++
					if !obj.Fields[i].KeyEquals(got, "generationConfig") {
						t.Fatalf("non-canonical generationConfig key in output: %s", got)
					}
					gcRaw = obj.Fields[i].ValRaw(got)
				}
			}
			if gcCount != 1 {
				t.Fatalf("expected exactly 1 generationConfig, got %d: %s", gcCount, got)
			}
			gcObj, ok := wire.ParseTopLevelObject(gcRaw)
			if !ok {
				t.Fatalf("generationConfig is not a valid object: %s", gcRaw)
			}
			tcCount := 0
			for i := range gcObj.Fields {
				if isGeminiThinkingConfigKey(&gcObj.Fields[i], gcRaw) {
					tcCount++
					if !gcObj.Fields[i].KeyEquals(gcRaw, "thinkingConfig") {
						t.Fatalf("non-canonical thinkingConfig key in output: %s", gcRaw)
					}
				}
			}
			if tcCount != 1 {
				t.Fatalf("expected exactly 1 thinkingConfig, got %d: %s", tcCount, gcRaw)
			}
			got2 := ApplyReasoningEffort(wire.Gemini, got, tc.effort)
			if !reflect.DeepEqual(decodeJSON(t, got2), gotVal) {
				t.Fatalf("not idempotent:\nfirst=%s\nsecond=%s", got, got2)
			}
		})
	}

	t.Run("dup_both_camel_and_snake_objects_deterministic_canonical_wins", func(t *testing.T) {
		in := []byte(`{"generation_config":{"from":"snake"},"generationConfig":{"from":"camel","thinking_config":{"thinkingBudget":10}},"contents":[]}`)
		for range 20 {
			out := ApplyReasoningEffort(wire.Gemini, in, "high")
			if strings.Contains(string(out), "generation_config") || strings.Contains(string(out), "thinking_config") {
				t.Fatalf("alias key remained: %s", out)
			}
			m := decodeJSON(t, out).(map[string]any)
			gc := m["generationConfig"].(map[string]any)
			if gc["from"] != "camel" {
				t.Fatalf("expected canonical generationConfig to win, got %+v", gc)
			}
			tc := gc["thinkingConfig"].(map[string]any)
			if tc["includeThoughts"] != true || tc["thinkingLevel"] != "high" {
				t.Fatalf("unexpected thinkingConfig: %+v", tc)
			}
		}
	})

	t.Run("noop_and_malformed_inputs_unchanged", func(t *testing.T) {
		for _, tc := range []struct {
			body   string
			effort string
		}{
			{`{"contents":[]}`, ""},
			{`{"contents":[]}`, "   "},
			{``, "high"},
			{`{`, "high"},
			{`[]`, "high"},
			{`null`, "high"},
			{`123`, "high"},
			{`"hello"`, "high"},
			{`{"contents":[]} trailing`, "high"},
		} {
			got := ApplyReasoningEffort(wire.Gemini, []byte(tc.body), tc.effort)
			if string(got) != tc.body {
				t.Fatalf("body=%q effort=%q: got %q, want unchanged", tc.body, tc.effort, string(got))
			}
		}
	})
}

func countWireObjectKeys(t *testing.T, raw []byte) ([]string, map[string][]json.RawMessage) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("decode open brace of %s: %v", raw, err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		t.Fatalf("expected '{', got %v in %s", tok, raw)
	}
	var order []string
	vals := make(map[string][]json.RawMessage)
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			t.Fatalf("decode key in %s: %v", raw, err)
		}
		k, ok := ktok.(string)
		if !ok {
			t.Fatalf("expected string key, got %T (%v) in %s", ktok, ktok, raw)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("decode value for key %q in %s: %v", k, raw, err)
		}
		order = append(order, k)
		vals[k] = append(vals[k], v)
	}
	tok, err = dec.Token()
	if err != nil {
		t.Fatalf("decode close brace of %s: %v", raw, err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '}' {
		t.Fatalf("expected '}', got %v in %s", tok, raw)
	}
	return order, vals
}

func TestApplyReasoningEffortGeminiWireLevelTokenCountsAndDedup(t *testing.T) {
	t.Run("duplicate_sibling_temperature_collapses_last_wins_on_wire", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"exact_dup", `{"generationConfig":{"temperature":0.2,"temperature":0.8},"contents":[]}`},
			{"escaped_dup", `{"generationConfig":{"temperature":0.2,"temp\u0065rature":0.8},"contents":[]}`},
			{"escaped_first_dup", `{"generationConfig":{"temp\u0065rature":0.2,"temperature":0.8},"contents":[]}`},
			{"dup_with_thinking_config", `{"generationConfig":{"temperature":0.2,"thinkingConfig":{"thinkingBudget":64},"temperature":0.8,"thinking_config":{"thinkingLevel":"low"}},"contents":[]}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				out := ApplyReasoningEffort(wire.Gemini, []byte(tc.body), "high")
				_, rootVals := countWireObjectKeys(t, out)
				if len(rootVals["generationConfig"]) != 1 || len(rootVals["contents"]) != 1 || len(rootVals) != 2 {
					t.Fatalf("unexpected root wire keys: %v (out=%s)", rootVals, out)
				}
				_, gcVals := countWireObjectKeys(t, rootVals["generationConfig"][0])
				if len(gcVals["temperature"]) != 1 {
					t.Fatalf("expected exactly 1 temperature on wire, got %d (%s)", len(gcVals["temperature"]), out)
				}
				if strings.TrimSpace(string(gcVals["temperature"][0])) != "0.8" {
					t.Fatalf("temperature=%s want 0.8 (out=%s)", gcVals["temperature"][0], out)
				}
				if len(gcVals["thinkingConfig"]) != 1 {
					t.Fatalf("expected exactly 1 thinkingConfig on wire, got %d (%s)", len(gcVals["thinkingConfig"]), out)
				}
				if len(gcVals) != 2 {
					t.Fatalf("unexpected extra keys in generationConfig: %v (out=%s)", gcVals, out)
				}
			})
		}
	})

	t.Run("case_distinct_siblings_preserved_and_multi_dups_last_wins", func(t *testing.T) {
		body := `{"generationConfig":{"temperature":0.2,"Temperature":0.9,"a":1,"b":2,"a":3,"c":4,"b":5,"a":6},"contents":[]}`
		out := ApplyReasoningEffort(wire.Gemini, []byte(body), "none")
		_, rootVals := countWireObjectKeys(t, out)
		_, gcVals := countWireObjectKeys(t, rootVals["generationConfig"][0])
		wantVals := map[string]string{
			"temperature": "0.2",
			"Temperature": "0.9",
			"a":           "6",
			"b":           "5",
			"c":           "4",
		}
		for k, want := range wantVals {
			if len(gcVals[k]) != 1 || strings.TrimSpace(string(gcVals[k][0])) != want {
				t.Fatalf("key %q wire values=%q want [%s] (out=%s)", k, gcVals[k], want, out)
			}
		}
		if len(gcVals["thinkingConfig"]) != 1 {
			t.Fatalf("expected 1 thinkingConfig on wire, got %d (out=%s)", len(gcVals["thinkingConfig"]), out)
		}
	})

	t.Run("many_duplicate_thinkingConfig_and_root_generationConfig_emit_single_wire_keys", func(t *testing.T) {
		var tcBuf strings.Builder
		tcBuf.WriteString(`{"generationConfig":{"temperature":0.1`)
		for i := range 64 {
			if i%2 == 0 {
				tcBuf.WriteString(`,"thinkingConfig":{"thinkingBudget":10}`)
			} else {
				tcBuf.WriteString(`,"thinking_config":{"thinkingLevel":"low"}`)
			}
		}
		tcBuf.WriteString(`,"temperature":0.7},"contents":[]}`)
		outTC := ApplyReasoningEffort(wire.Gemini, []byte(tcBuf.String()), "high")
		_, rootValsTC := countWireObjectKeys(t, outTC)
		_, gcValsTC := countWireObjectKeys(t, rootValsTC["generationConfig"][0])
		if len(gcValsTC["thinkingConfig"]) != 1 || len(gcValsTC["temperature"]) != 1 || strings.TrimSpace(string(gcValsTC["temperature"][0])) != "0.7" || len(gcValsTC) != 2 {
			t.Fatalf("unexpected dup thinkingConfig wire layout: %v (out=%s)", gcValsTC, outTC)
		}

		var onlyTC strings.Builder
		onlyTC.WriteString(`{"generationConfig":{`)
		for i := range 32 {
			if i > 0 {
				onlyTC.WriteByte(',')
			}
			onlyTC.WriteString(`"thinking_config":{"thinkingBudget":1}`)
		}
		onlyTC.WriteString(`},"contents":[]}`)
		outOnlyTC := ApplyReasoningEffort(wire.Gemini, []byte(onlyTC.String()), "none")
		_, rootValsOnly := countWireObjectKeys(t, outOnlyTC)
		_, gcValsOnly := countWireObjectKeys(t, rootValsOnly["generationConfig"][0])
		if len(gcValsOnly) != 1 || len(gcValsOnly["thinkingConfig"]) != 1 {
			t.Fatalf("expected only thinkingConfig, got %v (out=%s)", gcValsOnly, outOnlyTC)
		}

		var rootBuf strings.Builder
		rootBuf.WriteString(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]`)
		for i := range 64 {
			if i%2 == 0 {
				rootBuf.WriteString(`,"generation_config":{"temperature":0.2}`)
			} else {
				rootBuf.WriteString(`,"generationConfig":{"temperature":0.3,"temperature":0.9,"thinking_config":{"thinkingBudget":1}}`)
			}
		}
		rootBuf.WriteByte('}')
		outRoot := ApplyReasoningEffort(wire.Gemini, []byte(rootBuf.String()), "high")
		rootOrder, rootVals := countWireObjectKeys(t, outRoot)
		if len(rootOrder) != 2 || len(rootVals["generationConfig"]) != 1 || len(rootVals["contents"]) != 1 {
			t.Fatalf("expected 1 generationConfig and 1 contents on root wire, got order=%v (out=%s)", rootOrder, outRoot)
		}
		_, gcVals := countWireObjectKeys(t, rootVals["generationConfig"][0])
		if len(gcVals["temperature"]) != 1 || strings.TrimSpace(string(gcVals["temperature"][0])) != "0.9" || len(gcVals["thinkingConfig"]) != 1 || len(gcVals) != 2 {
			t.Fatalf("unexpected surviving generationConfig wire keys: %v (out=%s)", gcVals, outRoot)
		}

		allGC := `{"generationConfig":{"a":1},"generation_config":{"b":2},"generationConfig":null,"generation_config":null}`
		outAllGC := ApplyReasoningEffort(wire.Gemini, []byte(allGC), "none")
		allOrder, allVals := countWireObjectKeys(t, outAllGC)
		if len(allOrder) != 1 || len(allVals["generationConfig"]) != 1 {
			t.Fatalf("expected single generationConfig root key, got %v (out=%s)", allOrder, outAllGC)
		}
		_, gcAllVals := countWireObjectKeys(t, allVals["generationConfig"][0])
		if len(gcAllVals) != 1 || len(gcAllVals["thinkingConfig"]) != 1 {
			t.Fatalf("expected default thinkingConfig only, got %v (out=%s)", gcAllVals, outAllGC)
		}
	})
}
