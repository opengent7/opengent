package wire

import (
	"errors"
	"strings"
	"testing"
)

func TestRejectAmbiguousRequestKeys(t *testing.T) {
	rejectCases := []struct {
		name  string
		proto Protocol
		body  string
	}{
		{
			name:  "exact duplicate max_tokens with trailing null",
			proto: Chat,
			body:  `{"model":"gpt-4o","max_tokens":10,"max_tokens":null,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "case-folded duplicate stream",
			proto: Chat,
			body:  `{"model":"gpt-4o","stream":true,"STREAM":false,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "unicode long-s folded duplicate stream",
			proto: Anthropic,
			body:  `{"model":"claude-5","stream":true,"\u017ftream":false,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "case-folded duplicate previous_response_id",
			proto: Responses,
			body:  `{"model":"gpt-5","previous_response_id":"resp_1","PREVIOUS_RESPONSE_ID":"","input":"hi"}`,
		},
		{
			name:  "unicode kelvin folded duplicate max_tokens",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":100,"max_to\u212aens":16000,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "non-canonical protocol top key MAX_TOKENS",
			proto: Anthropic,
			body:  `{"model":"claude-5","MAX_TOKENS":10,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "non-canonical unicode folded reasoning",
			proto: Responses,
			body:  `{"model":"gpt-5","rea\u017foning":{"effort":"high"},"input":"hi"}`,
		},
		{
			name:  "non-canonical TOOLS top key",
			proto: Chat,
			body:  `{"model":"gpt-4o","TOOLS":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "non-canonical MESSAGES top key",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":64,"MESSAGES":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "mixed type and TYPE inside anthropic content block",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","TYPE":"thinking","text":"secret"}]}]}`,
		},
		{
			name:  "duplicate text inside content block",
			proto: Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","text":"safe","text":"secret"}]}]}`,
		},
		{
			name:  "non-canonical TOOLS inside responses tool_search_output",
			proto: Responses,
			body:  `{"model":"gpt-5","input":[{"type":"tool_search_output","TOOLS":[{"type":"function","name":"exec"}]}]}`,
		},
		{
			name:  "non-canonical EFFORT inside reasoning",
			proto: Responses,
			body:  `{"model":"gpt-5","reasoning":{"EFFORT":"xhigh"},"input":"hi"}`,
		},
		{
			name:  "duplicate budget_tokens inside thinking",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024,"budget_tokens":9999},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "non-canonical INPUT key on tool_use block",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":64,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"fn","INPUT":{"a":1}}]}]}`,
		},
		{
			name:  "trailing second JSON object",
			proto: Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}{"extra":true}`,
		},
		{
			name:  "excessive structural content nesting",
			proto: Chat,
			body:  `{"model":"gpt-4o","messages":[{"role":"user","content":` + strings.Repeat(`{"content":`, 18) + `"x"` + strings.Repeat(`}`, 18) + `}]}`,
		},
		{
			name:  "folded duplicate type inside tools item",
			proto: Chat,
			body:  `{"model":"gpt-4o","tools":[{"type":"function","TYPE":"web_search","function":{"name":"f"}}],"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "folded duplicate type inside responses namespace tools",
			proto: Responses,
			body:  `{"model":"gpt-5","tools":[{"type":"namespace","name":"ns","tools":[{"type":"function","TYPE":"web_search","name":"f"}]}],"input":"hi"}`,
		},
		{
			name:  "folded duplicate name inside tools function",
			proto: Chat,
			body:  `{"model":"gpt-4o","tools":[{"type":"function","function":{"name":"safe","NAME":"evil"}}],"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "folded duplicate name inside legacy functions",
			proto: Chat,
			body:  `{"model":"gpt-4o","functions":[{"name":"safe","NAME":"evil"}],"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "folded duplicate include_usage inside stream_options",
			proto: Chat,
			body:  `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true,"INCLUDE_USAGE":false},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "non-canonical INCLUDE_USAGE inside stream_options",
			proto: Chat,
			body:  `{"model":"gpt-4o","stream":true,"stream_options":{"INCLUDE_USAGE":true},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name:  "folded duplicate type inside anthropic document source",
			proto: Anthropic,
			body:  `{"model":"claude-5","max_tokens":64,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","TYPE":"base64","data":"secret"}}]}]}`,
		},
	}

	for _, tc := range rejectCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			err := RejectAmbiguousRequestKeys(tc.proto, []byte(tc.body))
			if !errors.Is(err, ErrAmbiguousRequestJSON) {
				t.Fatalf("expected ErrAmbiguousRequestJSON, got %v", err)
			}
		})
	}

	allowCases := []struct {
		name  string
		proto Protocol
		body  string
	}{
		{
			name:  "valid anthropic with tool_use user payload containing uppercase keys",
			proto: Anthropic,
			body: `{
				"model":"claude-5",
				"max_tokens":1024,
				"system":[{"type":"text","text":"Be helpful"}],
				"tools":[{"name":"search","input_schema":{"type":"object","properties":{"Type":{"type":"string"},"Content":{"type":"string"}}}}],
				"messages":[
					{"role":"assistant","content":[
						{"type":"thinking","thinking":"step 1","signature":"sig_1"},
						{"type":"tool_use","id":"tu_1","name":"search","input":{"Type":"Custom","Content":"hello","Input":"nested"}}
					]},
					{"role":"user","content":[
						{"type":"tool_result","tool_use_id":"tu_1","content":[{"type":"text","text":"done"}]}
					]}
				]
			}`,
		},
		{
			name:  "valid chat with tool_calls and metadata",
			proto: Chat,
			body: `{
				"model":"gpt-4o",
				"stream":true,
				"max_completion_tokens":512,
				"metadata":{"Type":"Audit","Content":"Custom"},
				"messages":[
					{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"{\"Type\":\"x\"}"}}]},
					{"role":"tool","tool_call_id":"c1","content":"ok"}
				]
			}`,
		},
		{
			name:  "valid responses with reasoning and tool_search_output",
			proto: Responses,
			body: `{
				"model":"gpt-5",
				"max_output_tokens":512,
				"reasoning":{"effort":"medium"},
				"input":[
					{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},
					{"type":"tool_search_output","call_id":"call_1","tools":[{"type":"function","name":"exec"}]}
				]
			}`,
		},
		{
			name:  "valid chat with stream_options and legacy functions schema uppercase properties",
			proto: Chat,
			body: `{
				"model":"gpt-4o",
				"stream":true,
				"stream_options":{"include_usage":true},
				"functions":[{"name":"lookup","parameters":{"type":"object","properties":{"Name":{"type":"string"},"Type":{"type":"string"}}}}],
				"messages":[{"role":"user","content":"hi"}]
			}`,
		},
		{
			name:  "valid anthropic document text source",
			proto: Anthropic,
			body: `{
				"model":"claude-5",
				"max_tokens":64,
				"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"hello"}}]}]
			}`,
		},
		{
			name:  "non-object malformed JSON defers to downstream ReadRequestMeta",
			proto: Chat,
			body:  `not json at all`,
		},
	}

	for _, tc := range allowCases {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if err := RejectAmbiguousRequestKeys(tc.proto, []byte(tc.body)); err != nil {
				t.Fatalf("expected valid payload allowed, got %v", err)
			}
		})
	}
}
