package native

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestTransformChatToBedrockConverseRawJSONPassThroughParity(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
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
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotBytes, err := transformChatToBedrockConverse([]byte(tc.in))
			if err != nil {
				t.Fatalf("transformChatToBedrockConverse: %v", err)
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
