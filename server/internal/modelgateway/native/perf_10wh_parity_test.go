package native

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func countBedrockRawMembers(t *testing.T, raw []byte) int {
	t.Helper()
	var walk func(b []byte) int
	walk = func(b []byte) int {
		b = bytes.TrimSpace(b)
		if len(b) == 0 {
			return 0
		}
		switch b[0] {
		case '{':
			total := 0
			ok := wire.VisitObjectFields(b, func(f wire.TopLevelField) bool {
				total++
				total += walk(f.ValRaw(b))
				return true
			})
			if !ok {
				t.Fatalf("invalid JSON object: %s", b)
			}
			return total
		case '[':
			total := 0
			ok := wire.VisitArraySpans(b, func(start, end int) bool {
				total += walk(b[start:end])
				return true
			})
			if !ok {
				t.Fatalf("invalid JSON array: %s", b)
			}
			return total
		default:
			return 0
		}
	}
	return walk(raw)
}

func TestTransformChatToBedrockConverseRawJSONPassThroughParity(t *testing.T) {
	cases := []struct {
		name            string
		in              string
		want            string
		checkExactCount bool
	}{
		{
			name: "valid_tool_schema_and_object_args",
			in: `{
				"model":"anthropic.claude-sonnet-4-5-v1:0",
				"max_completion_tokens":2048,
				"temperature":0.2,
				"stop":["DONE"],
				"tools":[{
					"type":"function",
					"function":{
						"name":"edit_file",
						"description":"Edit a file",
						"parameters":{"type":"object","properties":{"path":{"type":"string"},"mode":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["path"]}
					}
				}],
				"tool_choice":{"type":"function","function":{"name":"edit_file"}},
				"messages":[
					{"role":"system","content":"sys prompt"},
					{"role":"user","content":"update a.go"},
					{"role":"assistant","content":"ok","tool_calls":[{"id":"c1","type":"function","function":{"name":"edit_file","arguments":"  {\"path\": \"a.go\", \"count\": 2}  "}}]},
					{"role":"tool","tool_call_id":"c1","content":"done"}
				]
			}`,
			want: `{
				"system":[{"text":"sys prompt"}],
				"inferenceConfig":{"maxTokens":2048,"temperature":0.2,"stopSequences":["DONE"]},
				"toolConfig":{
					"tools":[{"toolSpec":{"name":"edit_file","description":"Edit a file","inputSchema":{"json":{"type":"object","properties":{"path":{"type":"string"},"mode":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["path"]}}}}],
					"toolChoice":{"tool":{"name":"edit_file"}}
				},
				"messages":[
					{"role":"user","content":[{"text":"update a.go"}]},
					{"role":"assistant","content":[{"text":"ok"},{"toolUse":{"toolUseId":"c1","name":"edit_file","input":{"path":"a.go","count":2}}}]},
					{"role":"user","content":[{"toolResult":{"toolUseId":"c1","content":[{"text":"done"}]}}]}
				]
			}`,
			checkExactCount: true,
		},
		{
			name: "non_object_and_invalid_tool_args_and_null_schema_fallback",
			in: `{
				"model":"anthropic.claude-sonnet-4-5-v1:0",
				"stop":"END",
				"tools":[
					{"type":"function","function":{"name":"t_null","parameters":null}},
					{"type":"function","function":{"name":"t_missing"}}
				],
				"tool_choice":"required",
				"messages":[
					{"role":"user","content":[{"type":"text","text":"go"}]},
					{"role":"assistant","tool_calls":[
						{"id":"c_arr","type":"function","function":{"name":"t_null","arguments":"[1,2,3]"}},
						{"id":"c_str","type":"function","function":{"name":"t_null","arguments":"\"hello\""}},
						{"id":"c_num","type":"function","function":{"name":"t_null","arguments":"42"}},
						{"id":"c_bad","type":"function","function":{"name":"t_null","arguments":"{broken"}},
						{"id":"c_trail","type":"function","function":{"name":"t_null","arguments":"{\"a\":1} extra"}},
						{"id":"c_empty","type":"function","function":{"name":"t_null","arguments":"   "}}
					]}
				]
			}`,
			want: `{
				"inferenceConfig":{"stopSequences":["END"]},
				"toolConfig":{
					"tools":[
						{"toolSpec":{"name":"t_null","inputSchema":{"json":{"properties":{},"type":"object"}}}},
						{"toolSpec":{"name":"t_missing","inputSchema":{"json":{"properties":{},"type":"object"}}}}
					],
					"toolChoice":{"any":{}}
				},
				"messages":[
					{"role":"user","content":[{"text":"go"}]},
					{"role":"assistant","content":[
						{"toolUse":{"toolUseId":"c_arr","name":"t_null","input":{}}},
						{"toolUse":{"toolUseId":"c_str","name":"t_null","input":{}}},
						{"toolUse":{"toolUseId":"c_num","name":"t_null","input":{}}},
						{"toolUse":{"toolUseId":"c_bad","name":"t_null","input":{}}},
						{"toolUse":{"toolUseId":"c_trail","name":"t_null","input":{}}},
						{"toolUse":{"toolUseId":"c_empty","name":"t_null","input":{}}}
					]}
				]
			}`,
			checkExactCount: true,
		},
		{
			name: "sf6_overflow_underflow_large_int_and_duplicate_keys_parity",
			in: `{
				"model":"anthropic.claude-sonnet-4-5-v1:0",
				"tools":[
					{"type":"function","function":{"name":"t_overflow","parameters":{"type":"object","default":1e400}}},
					{"type":"function","function":{"name":"t_underflow","parameters":{"type":"object","default":1e-400}}},
					{"type":"function","function":{"name":"t_dup","parameters":{"type":"object","properties":{"a":{"type":"string"},"a":{"type":"integer"},"b":{"type":"number","default":9007199254740993}}}}},
					{"type":"function","function":{"name":"t_esc_dup","parameters":{"type":"object","properties":{"a":{"type":"string"},"\u0061":{"type":"boolean"}}}}}
				],
				"messages":[
					{"role":"user","content":"go"},
					{"role":"assistant","tool_calls":[
						{"id":"c_ovf","type":"function","function":{"name":"t_overflow","arguments":"{\"n\":1e400}"}},
						{"id":"c_unf","type":"function","function":{"name":"t_underflow","arguments":"{\"n\":1e-400}"}},
						{"id":"c_big","type":"function","function":{"name":"t_dup","arguments":"{\"id\":9007199254740993,\"neg\":-0}"}},
						{"id":"c_dup","type":"function","function":{"name":"t_dup","arguments":"{\"k\":1,\"k\":2,\"nested\":{\"x\":1,\"\u0078\":3}}"}}
					]}
				]
			}`,
			want: `{
				"toolConfig":{
					"tools":[
						{"toolSpec":{"name":"t_overflow","inputSchema":{"json":{"properties":{},"type":"object"}}}},
						{"toolSpec":{"name":"t_underflow","inputSchema":{"json":{"type":"object","default":0}}}},
						{"toolSpec":{"name":"t_dup","inputSchema":{"json":{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"number","default":9007199254740992}}}}}},
						{"toolSpec":{"name":"t_esc_dup","inputSchema":{"json":{"type":"object","properties":{"a":{"type":"boolean"}}}}}}
					]
				},
				"messages":[
					{"role":"user","content":[{"text":"go"}]},
					{"role":"assistant","content":[
						{"toolUse":{"toolUseId":"c_ovf","name":"t_overflow","input":{}}},
						{"toolUse":{"toolUseId":"c_unf","name":"t_underflow","input":{"n":0}}},
						{"toolUse":{"toolUseId":"c_big","name":"t_dup","input":{"id":9007199254740992,"neg":-0}}},
						{"toolUse":{"toolUseId":"c_dup","name":"t_dup","input":{"k":2,"nested":{"x":3}}}}
					]}
				]
			}`,
			checkExactCount: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotBytes, err := transformChatToBedrockConverse([]byte(tc.in))
			if err != nil {
				t.Fatalf("transformChatToBedrockConverse: %v", err)
			}
			if tc.checkExactCount {
				gotMembers := countBedrockRawMembers(t, gotBytes)
				wantMembers := countBedrockRawMembers(t, []byte(tc.want))
				if gotMembers != wantMembers {
					t.Fatalf("raw object member count mismatch: got=%d (%s), want=%d (%s)", gotMembers, gotBytes, wantMembers, tc.want)
				}
			}
			var got, want any
			decG := json.NewDecoder(bytes.NewReader(gotBytes))
			decG.UseNumber()
			if err := decG.Decode(&got); err != nil {
				t.Fatalf("decode got: %v (%s)", err, gotBytes)
			}
			decW := json.NewDecoder(bytes.NewReader([]byte(tc.want)))
			decW.UseNumber()
			if err := decW.Decode(&want); err != nil {
				t.Fatalf("decode want: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("mismatch:\n got:  %s\n want: %s", gotBytes, tc.want)
			}
		})
	}
}
