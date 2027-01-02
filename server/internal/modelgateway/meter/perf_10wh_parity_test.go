package meter

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestSnifferFoldMatchCompleteFieldMatrix(t *testing.T) {
	cases := []struct {
		name     string
		proto    wire.Protocol
		sse      bool
		payloads []string
	}{
		{
			name:     "chat_camelCase_extensions_no_slow_fallback",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"id":"c1","model":"gpt-5","serviceTier":"default","providerName":"openai","requestId":"req-1","traceId":"tr-1","X-Custom":"v","choices":[{"index":0,"contentFilterResults":{},"delta":{"content":"hi","reasoningDetails":[]},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"costUsd":0.01,"prompt_tokens_details":{"cached_tokens":40,"audioTokens":0},"completion_tokens_details":{"reasoning_tokens":5,"acceptedPredictionTokens":0}}}`},
		},
		{
			name:     "chat_folded_ID_MODEL_CHOICES_DELTA_CONTENT",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"ID":"c_fold","Model":"gpt-5-fold","Choices":[{"Delta":{"Content":"hello"},"Finish_Reason":"stop"}],"Usage":{"Prompt_Tokens":50,"Completion_Tokens":10}}`},
		},
		{
			name:     "chat_folded_ERROR",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"Error":{"message":"boom"}}`},
		},
		{
			name:     "chat_folded_TYPE_and_STOP_REASON",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"Type":"error","Stop_Reason":"end_turn"}`},
		},
		{
			name:     "chat_folded_delta_reasoning_and_tool_calls",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"id":"c_r","choices":[{"delta":{"Reasoning_Content":"hmm","Tool_Calls":[{"id":"1"}]}}]}`},
		},
		{
			name:     "chat_folded_delta_reasoning_short",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"id":"c_r2","choices":[{"delta":{"Reasoning":"hmm"}}]}`},
		},
		{
			name:     "chat_folded_top_delta_stop_reason_with_hint",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"stop_reason":"","Delta":{"STOP_REASON":"end_turn"}}`},
		},
		{
			name:  "anthropic_camelCase_extensions_no_slow_fallback",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"message_start","requestId":"r1","serviceTier":"standard","message":{"id":"msg_1","model":"claude-sonnet-4-5","stopSequence":null,"usage":{"input_tokens":200,"output_tokens":1,"cache_read_input_tokens":50,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":15,"ephemeral_1h_input_tokens":5,"extraKey":1},"serviceTier":"standard"}}}`,
				`{"type":"content_block_delta","index":0,"traceId":"t1","delta":{"type":"text_delta","text":"hi","deltaMeta":1}}`,
				`{"type":"content_block_delta","index":0,"traceId":"t2","delta":{"type":"text_delta","text":" there","deltaMeta":2}}`,
				`{"type":"message_delta","providerName":"anthropic","delta":{"stop_reason":"end_turn","extraField":true},"usage":{"output_tokens":42,"server_tool_use":{"web_search_requests":2,"extraTool":1}}}`,
				`{"type":"message_stop","traceId":"t3"}`,
			},
		},
		{
			name:  "anthropic_folded_all_known_keys",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"Type":"message_start","Message":{"ID":"msg_f","Model":"claude-fold","Usage":{"Input_Tokens":80,"Output_Tokens":1}}}`,
				`{"Type":"content_block_start","Content_Block":{"Type":"tool_use"}}`,
				`{"Type":"content_block_delta","Delta":{"Type":"text_delta","Text":"a","Thinking":"b","Partial_Json":"{}"}}`,
				`{"Type":"message_delta","Delta":{"stop_reason":"tool_use"},"Usage":{"Output_Tokens":19}}`,
				`{"Type":"message_stop"}`,
			},
		},
		{
			name:  "anthropic_folded_delta_content_keys_first_token",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","delta":{"TEXT":"hi"}}`,
			},
		},
		{
			name:  "anthropic_folded_delta_thinking_key_first_token",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","delta":{"THINKING":"plan"}}`,
			},
		},
		{
			name:  "anthropic_folded_delta_partial_json_key_first_token",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","delta":{"PARTIAL_JSON":"{}"}}`,
			},
		},
		{
			name:  "anthropic_folded_delta_type_key_first_token",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","delta":{"TYPE":"text_delta","text":""}}`,
			},
		},
		{
			name:     "anthropic_folded_ERROR",
			proto:    wire.Anthropic,
			sse:      true,
			payloads: []string{`{"ERROR":{"type":"api_error"}}`},
		},
		{
			name:     "anthropic_non_sse_folded_ID_MODEL_STOP_REASON",
			proto:    wire.Anthropic,
			sse:      false,
			payloads: []string{`{"ID":"msg_j","Model":"claude-4","stop_reason":"end_turn","Usage":{"Input_Tokens":10,"Output_Tokens":5}}`},
		},
		{
			name:  "responses_camelCase_extensions_no_slow_fallback",
			proto: wire.Responses,
			sse:   true,
			payloads: []string{
				`{"type":"response.created","serviceTier":"default","providerName":"openai","response":{"id":"resp_ext","model":"gpt-5.4","status":"in_progress","serviceTier":"default"}}`,
				`{"type":"response.output_text.delta","item_id":"m1","serviceTier":"default","delta":"hi"}`,
				`{"type":"response.output_text.delta","item_id":"m1","serviceTier":"default","delta":" there"}`,
				`{"type":"response.completed","serviceTier":"default","response":{"id":"resp_ext","model":"gpt-5.4","status":"completed","output":[{"type":"message"}],"usage":{"input_tokens":100,"output_tokens":30,"costUsd":0.02,"input_tokens_details":{"cached_tokens":20,"audioTokens":0},"output_tokens_details":{"reasoning_tokens":5,"audioTokens":0},"server_tool_use":{"web_search_requests":1,"extraField":0}}}}`,
			},
		},
		{
			name:  "responses_folded_all_known_keys",
			proto: wire.Responses,
			sse:   true,
			payloads: []string{
				`{"Type":"response.output_text.delta","Delta":"hi"}`,
				`{"Type":"response.completed","Response":{"ID":"resp_f","Model":"gpt-5.4","Status":"completed","Output":[{"Type":"function_call"}],"Usage":{"Input_Tokens":60,"Output_Tokens":12}}}`,
			},
		},
		{
			name:     "responses_non_sse_folded_STATUS_INCOMPLETE_DETAILS_OUTPUT",
			proto:    wire.Responses,
			sse:      false,
			payloads: []string{`{"ID":"r_inc","Model":"gpt-5","Status":"incomplete","Incomplete_Details":{"Reason":"max_output_tokens"},"Output":[],"Usage":{"Input_Tokens":10,"Output_Tokens":20}}`},
		},
		{
			name:  "responses_delta_after_first_content_with_error_and_usage",
			proto: wire.Responses,
			sse:   true,
			payloads: []string{
				`{"type":"response.output_text.delta","delta":"first"}`,
				`{"type":"response.output_text.delta","delta":"second","usage":{"input_tokens":40,"output_tokens":10}}`,
				`{"type":"response.output_text.delta","delta":"third","error":{"message":"late"}}`,
			},
		},
		{
			name:  "anthropic_delta_after_first_content_with_stop_reason_and_error",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"second","stop_reason":"end_turn"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"third"},"usage":{"output_tokens":99}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"fourth"},"error":{"type":"api_error"}}`,
			},
		},
		{
			name:  "anthropic_delta_escaped_and_utf8_after_first_content",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"line1\n\"quoted\"\t你好🚀"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"step \"1\""}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"a\":1}"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":15}}`,
				`{"type":"message_stop"}`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raws := make([][]byte, len(tc.payloads))
			for i, p := range tc.payloads {
				raws[i] = []byte(p)
			}
			wantUsage, wantWhole, wantFailed, wantContent := sniffSlowReference(tc.proto, tc.sse, raws)

			ct := "application/json"
			if tc.sse {
				ct = "text/event-stream"
			}
			s := NewSniffer(tc.proto, ct)
			if tc.sse {
				for _, p := range raws {
					_, _ = s.Write([]byte("data: "))
					_, _ = s.Write(p)
					_, _ = s.Write([]byte("\n\n"))
				}
			} else {
				for _, p := range raws {
					_, _ = s.Write(p)
				}
			}
			gotUsage := s.Usage()
			if gotUsage != wantUsage || s.Whole() != wantWhole || s.Failed() != wantFailed || s.HasContent() != wantContent {
				t.Fatalf("parity mismatch:\n got:  usage=%+v whole=%v failed=%v content=%v\n want: usage=%+v whole=%v failed=%v content=%v",
					gotUsage, s.Whole(), s.Failed(), s.HasContent(),
					wantUsage, wantWhole, wantFailed, wantContent)
			}
		})
	}
}

func TestSnifferCamelCaseExtensionsZeroAllocHotPath(t *testing.T) {
	t.Run("chat_camelCase_ext_delta_zero_allocs", func(t *testing.T) {
		s := NewSniffer(wire.Chat, "text/event-stream")
		chunk := []byte("data: {\"id\":\"chatcmpl-1\",\"model\":\"gpt-5\",\"serviceTier\":\"default\",\"providerName\":\"openai\",\"requestId\":\"req-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok \"},\"finish_reason\":null}]}\n\n")
		_, _ = s.Write(chunk)
		allocs := testing.AllocsPerRun(100, func() {
			_, _ = s.Write(chunk)
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs on Chat camelCase ext delta, got %.1f", allocs)
		}
	})

	t.Run("anthropic_delta_zero_allocs", func(t *testing.T) {
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		chunk := []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"tok \"}}\n\n")
		_, _ = s.Write(chunk)
		allocs := testing.AllocsPerRun(100, func() {
			_, _ = s.Write(chunk)
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs on Anthropic delta, got %.1f", allocs)
		}
	})

	t.Run("responses_delta_zero_allocs", func(t *testing.T) {
		s := NewSniffer(wire.Responses, "text/event-stream")
		chunk := []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"tok \"}\n\n")
		_, _ = s.Write(chunk)
		allocs := testing.AllocsPerRun(100, func() {
			_, _ = s.Write(chunk)
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs on Responses delta, got %.1f", allocs)
		}
	})
}

func TestParseChatUsageFastDifferentialMatrix(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantFast bool
	}{
		{
			name:     "full_standard_fields",
			raw:      `{"prompt_tokens":4096,"completion_tokens":512,"total_tokens":4608,"prompt_tokens_details":{"cached_tokens":2048,"cache_write_tokens":256},"completion_tokens_details":{"reasoning_tokens":128},"server_tool_use":{"web_search_requests":3}}`,
			wantFast: true,
		},
		{
			name:     "all_vendor_cache_aliases_and_extensions",
			raw:      `{"prompt_tokens":1000,"completion_tokens":100,"prompt_cache_hit_tokens":200,"cached_tokens":300,"num_cached_tokens":400,"cache_read_input_tokens":500,"cache_creation_input_tokens":600,"reasoning_tokens":50,"serviceTier":"default","costUsd":0.01}`,
			wantFast: true,
		},
		{
			name:     "null_nested_objects_and_scalar_nulls",
			raw:      `{"prompt_tokens":null,"completion_tokens":20,"prompt_tokens_details":null,"completion_tokens_details":null,"server_tool_use":null}`,
			wantFast: true,
		},
		{
			name:     "negative_and_zero_ints",
			raw:      `{"prompt_tokens":0,"completion_tokens":-5,"total_tokens":0}`,
			wantFast: true,
		},
		{
			name:     "folded_top_key_falls_back",
			raw:      `{"PROMPT_TOKENS":100,"completion_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "folded_nested_prompt_details_falls_back",
			raw:      `{"prompt_tokens":100,"prompt_tokens_details":{"CACHED_TOKENS":50}}`,
			wantFast: false,
		},
		{
			name:     "folded_nested_completion_details_falls_back",
			raw:      `{"completion_tokens":100,"completion_tokens_details":{"REASONING_TOKENS":25}}`,
			wantFast: false,
		},
		{
			name:     "folded_server_tool_use_falls_back",
			raw:      `{"prompt_tokens":10,"server_tool_use":{"WEB_SEARCH_REQUESTS":2}}`,
			wantFast: false,
		},
		{
			name:     "escaped_key_falls_back",
			raw:      `{"\u0070rompt_tokens":100,"completion_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "scientific_notation_falls_back",
			raw:      `{"prompt_tokens":1e3,"completion_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "duplicate_key_falls_back",
			raw:      `{"prompt_tokens":100,"prompt_tokens":200,"completion_tokens":5}`,
			wantFast: false,
		},
		{
			name:     "duplicate_nested_object_merge_falls_back",
			raw:      `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":10},"prompt_tokens_details":{"cache_write_tokens":20}}`,
			wantFast: false,
		},
		{
			name:     "malformed_type_falls_back",
			raw:      `{"prompt_tokens":"bad"}`,
			wantFast: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			gotFast, ok := parseChatUsageFast(raw)
			if ok != tc.wantFast {
				t.Fatalf("parseChatUsageFast ok=%v, want %v", ok, tc.wantFast)
			}
			var want ChatUsage
			wantErr := json.Unmarshal(raw, &want)
			if ok {
				if wantErr != nil {
					t.Fatalf("fast succeeded on input that failed json.Unmarshal: %v", wantErr)
				}
				if !reflect.DeepEqual(gotFast, want) {
					t.Fatalf("fast=%+v != unmarshal=%+v", gotFast, want)
				}
				if gotFast.usage() != want.usage() {
					t.Fatalf("usage mismatch: fast=%+v want=%+v", gotFast.usage(), want.usage())
				}
			}
		})
	}
}

func TestParseAnthropicUsageFastDifferentialMatrix(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantFast bool
	}{
		{
			name:     "full_fields_with_cache_creation_and_server_tool_use",
			raw:      `{"input_tokens":2048,"output_tokens":512,"cache_read_input_tokens":4096,"cache_creation_input_tokens":512,"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":112},"server_tool_use":{"web_search_requests":2},"serviceTier":"standard"}`,
			wantFast: true,
		},
		{
			name:     "input_tokens_absent",
			raw:      `{"output_tokens":100,"cache_read_input_tokens":50}`,
			wantFast: true,
		},
		{
			name:     "input_tokens_null",
			raw:      `{"input_tokens":null,"output_tokens":100,"cache_read_input_tokens":50}`,
			wantFast: true,
		},
		{
			name:     "input_tokens_zero_with_cache_counts_prompt",
			raw:      `{"input_tokens":0,"output_tokens":100,"cache_read_input_tokens":50}`,
			wantFast: true,
		},
		{
			name:     "null_cache_creation_and_server_tool_use",
			raw:      `{"input_tokens":10,"output_tokens":20,"cache_creation":null,"server_tool_use":null}`,
			wantFast: true,
		},
		{
			name:     "folded_top_key_falls_back",
			raw:      `{"INPUT_TOKENS":10,"output_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "folded_cache_creation_field_falls_back",
			raw:      `{"input_tokens":10,"cache_creation":{"EPHEMERAL_1H_INPUT_TOKENS":30}}`,
			wantFast: false,
		},
		{
			name:     "escaped_key_falls_back",
			raw:      `{"\u0069nput_tokens":10,"output_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "scientific_notation_falls_back",
			raw:      `{"input_tokens":1e2,"output_tokens":20}`,
			wantFast: false,
		},
		{
			name:     "duplicate_input_tokens_falls_back",
			raw:      `{"input_tokens":10,"input_tokens":null,"output_tokens":5}`,
			wantFast: false,
		},
		{
			name:     "malformed_type_falls_back",
			raw:      `{"input_tokens":"bad"}`,
			wantFast: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			gotFast, ok := parseAnthropicUsageFast(raw)
			if ok != tc.wantFast {
				t.Fatalf("parseAnthropicUsageFast ok=%v, want %v", ok, tc.wantFast)
			}
			var want aUsage
			wantErr := json.Unmarshal(raw, &want)
			if ok {
				if wantErr != nil {
					t.Fatalf("fast succeeded on input that failed json.Unmarshal: %v", wantErr)
				}
				if !reflect.DeepEqual(gotFast, want) {
					t.Fatalf("fast=%+v != unmarshal=%+v", gotFast, want)
				}
				if gotFast.countsPrompt() != want.countsPrompt() {
					t.Fatalf("countsPrompt mismatch: fast=%v want=%v", gotFast.countsPrompt(), want.countsPrompt())
				}
				if gotFast.usage() != want.usage() {
					t.Fatalf("usage mismatch: fast=%+v want=%+v", gotFast.usage(), want.usage())
				}
			}
		})
	}
}

func TestSnifferFoldedAndEscapedStopReasonRegression(t *testing.T) {
	cases := []struct {
		name     string
		proto    wire.Protocol
		sse      bool
		payloads []string
		wantStop string
	}{
		{
			name:     "anthropic_message_delta_uppercase_STOP_REASON",
			proto:    wire.Anthropic,
			sse:      true,
			payloads: []string{`{"type":"message_delta","delta":{"STOP_REASON":"end_turn"}}`},
			wantStop: "end_turn",
		},
		{
			name:     "anthropic_message_delta_escaped_stop_reason",
			proto:    wire.Anthropic,
			sse:      true,
			payloads: []string{`{"type":"message_delta","delta":{"stop\u005freason":"end_turn"}}`},
			wantStop: "end_turn",
		},
		{
			name:     "anthropic_message_delta_long_s_folded_stop_reason",
			proto:    wire.Anthropic,
			sse:      true,
			payloads: []string{`{"type":"message_delta","delta":{"\u017ftop_reason":"end_turn"}}`},
			wantStop: "end_turn",
		},
		{
			name:  "anthropic_content_block_delta_after_first_content_folded_STOP_REASON",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"second","STOP_REASON":"end_turn"}}`,
			},
			wantStop: "end_turn",
		},
		{
			name:  "anthropic_content_block_delta_after_first_content_escaped_stop_reason",
			proto: wire.Anthropic,
			sse:   true,
			payloads: []string{
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"second","stop\u005freason":"end_turn"}}`,
			},
			wantStop: "end_turn",
		},
		{
			name:     "anthropic_top_level_folded_STOP_REASON",
			proto:    wire.Anthropic,
			sse:      false,
			payloads: []string{`{"id":"m1","STOP_REASON":"max_tokens"}`},
			wantStop: "max_tokens",
		},
		{
			name:     "anthropic_top_level_escaped_stop_reason",
			proto:    wire.Anthropic,
			sse:      false,
			payloads: []string{`{"id":"m2","stop\u005freason":"tool_use"}`},
			wantStop: "tool_use",
		},
		{
			name:     "chat_choices_folded_FINISH_REASON",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"id":"c1","choices":[{"delta":{},"FINISH_REASON":"stop"}]}`},
			wantStop: "stop",
		},
		{
			name:     "chat_choices_escaped_finish_reason",
			proto:    wire.Chat,
			sse:      true,
			payloads: []string{`{"id":"c2","choices":[{"delta":{},"finish\u005freason":"length"}]}`},
			wantStop: "length",
		},
		{
			name:     "gemini_candidates_folded_FINISHREASON",
			proto:    wire.Gemini,
			sse:      true,
			payloads: []string{`{"responseId":"g1","candidates":[{"FINISHREASON":"STOP"}]}`},
			wantStop: "STOP",
		},
		{
			name:     "gemini_candidates_escaped_finishReason",
			proto:    wire.Gemini,
			sse:      true,
			payloads: []string{`{"responseId":"g2","candidates":[{"finish\u0052eason":"MAX_TOKENS"}]}`},
			wantStop: "MAX_TOKENS",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raws := make([][]byte, len(tc.payloads))
			for i, p := range tc.payloads {
				raws[i] = []byte(p)
			}
			wantUsage, wantWhole, wantFailed, wantContent := sniffSlowReference(tc.proto, tc.sse, raws)
			if wantUsage.Stop != tc.wantStop {
				t.Fatalf("slow reference Stop = %q, want %q", wantUsage.Stop, tc.wantStop)
			}

			ct := "application/json"
			if tc.sse {
				ct = "text/event-stream"
			}
			s := NewSniffer(tc.proto, ct)
			if tc.sse {
				for _, p := range raws {
					_, _ = s.Write([]byte("data: "))
					_, _ = s.Write(p)
					_, _ = s.Write([]byte("\n\n"))
				}
			} else {
				for _, p := range raws {
					_, _ = s.Write(p)
				}
			}
			gotUsage := s.Usage()
			if gotUsage.Stop != tc.wantStop {
				t.Fatalf("got Stop = %q, want %q", gotUsage.Stop, tc.wantStop)
			}
			if gotUsage != wantUsage || s.Whole() != wantWhole || s.Failed() != wantFailed || s.HasContent() != wantContent {
				t.Fatalf("parity mismatch:\n got:  usage=%+v whole=%v failed=%v content=%v\n want: usage=%+v whole=%v failed=%v content=%v",
					gotUsage, s.Whole(), s.Failed(), s.HasContent(),
					wantUsage, wantWhole, wantFailed, wantContent)
			}
		})
	}
}
