package meter

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func sniffSlowReference(proto wire.Protocol, sse bool, payloads [][]byte) (Usage, bool, bool, bool) {
	ct := "application/json"
	if sse {
		ct = "text/event-stream"
	}
	s := NewSniffer(proto, ct)
	for _, p := range payloads {
		if json.Valid(p) {
			s.parseSlowJSON(p)
		}
	}
	return s.Usage(), s.Whole(), s.Failed(), s.HasContent()
}

func TestSnifferGeminiBoundaryMatrixParity(t *testing.T) {
	bigText := strings.Repeat("gemini streaming payload text ", 70000)
	cases := []struct {
		name     string
		sse      bool
		payloads []string
	}{
		{
			name: "top_level_stream_with_thoughts_and_cache",
			sse:  true,
			payloads: []string{
				`{"responseId":"gem_1","modelVersion":"gemini-2.5-pro","candidates":[{"content":{"role":"model","parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":10,"cachedContentTokenCount":400,"thoughtsTokenCount":50}}`,
				`{"responseId":"gem_1","modelVersion":"gemini-2.5-pro","candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":" world"}]}}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":25,"cachedContentTokenCount":400,"thoughtsTokenCount":60}}`,
			},
		},
		{
			name: "response_wrapped_stream_function_call",
			sse:  true,
			payloads: []string{
				`{"response":{"responseId":"gem_w1","modelVersion":"gemini-2.5-flash","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"NYC"}}}]}}],"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":12}}}`,
				`{"response":{"responseId":"gem_w1","modelVersion":"gemini-2.5-flash","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":30,"cachedContentTokenCount":100}}}`,
			},
		},
		{
			name:     "escaped_keys_fallback",
			sse:      true,
			payloads: []string{`{"\u0072esponseId":"gem_esc","modelVersion":"gem-1","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`},
		},
		{
			name:     "case_folded_keys_fallback",
			sse:      true,
			payloads: []string{`{"RESPONSEID":"gem_fold","MODELVERSION":"gem-fold","CANDIDATES":[{"FINISHREASON":"MAX_TOKENS","CONTENT":{"PARTS":[{"TEXT":"hi"}]}}],"USAGEMETADATA":{"PROMPTTOKENCOUNT":20,"CANDIDATESTOKENCOUNT":8}}`},
		},
		{
			name:     "unicode_and_unknown_camelcase_fields",
			sse:      true,
			payloads: []string{`{"responseId":"gem_uni","modelVersion":"gemini-2.5-pro","avgLogprobs":-0.12,"safetyRatings":[{"category":"HARM"}],"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"你好 🚀"}]}}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":9}}`},
		},
		{
			name:     "duplicate_keys_last_wins",
			sse:      true,
			payloads: []string{`{"responseId":"first","responseId":"second","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"candidatesTokenCount":7}}`},
		},
		{
			name:     "duplicate_usageMetadata_objects_merge",
			sse:      true,
			payloads: []string{`{"responseId":"gem_merge","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100},"usageMetadata":{"candidatesTokenCount":7,"thoughtsTokenCount":3}}`},
		},
		{
			name:     "usageMetadata_scalar_then_null_preserves_scalar",
			sse:      true,
			payloads: []string{`{"responseId":"gem_null","responseId":null,"modelVersion":"gem-v1","modelVersion":null,"candidates":[{"finishReason":"STOP","finishReason":null}],"usageMetadata":{"promptTokenCount":100,"promptTokenCount":null,"candidatesTokenCount":7,"candidatesTokenCount":null}}`},
		},
		{
			name:     "duplicate_response_and_content_merge",
			sse:      true,
			payloads: []string{`{"response":{"responseId":"gem_r1","usageMetadata":{"promptTokenCount":80}},"response":{"modelVersion":"gem-2","candidates":[{"content":{"parts":[{"text":"hi"}]},"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":9}}}`},
		},
		{
			name:     "error_payload",
			sse:      true,
			payloads: []string{`{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`},
		},
		{
			name:     "non_sse_json",
			sse:      false,
			payloads: []string{`{"responseId":"gem_json","modelVersion":"gemini-2.5-pro","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"answer"}]}}],"usageMetadata":{"promptTokenCount":200,"candidatesTokenCount":40,"cachedContentTokenCount":50,"thoughtsTokenCount":10}}`},
		},
		{
			name:     "gt16_fields_overflow",
			sse:      true,
			payloads: []string{`{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"f10":10,"f11":11,"f12":12,"f13":13,"f14":14,"f15":15,"f16":16,"f17":17,"responseId":"gem_big","modelVersion":"gemini-2.5","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20}}`},
		},
		{
			name:     "null_and_missing_fields",
			sse:      true,
			payloads: []string{`{"responseId":null,"modelVersion":null,"candidates":null,"usageMetadata":null}`},
		},
		{
			name:     "malformed_types_graceful",
			sse:      true,
			payloads: []string{`{"responseId":123,"candidates":"bad","usageMetadata":"bad"}`},
		},
		{
			name:     "invalid_content_type_in_second_candidate",
			sse:      true,
			payloads: []string{`{"responseId":"gem_invalid","candidates":[{"content":{"parts":[{"text":"ok"}]}},{"content":42,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100}}`},
		},
		{
			name: "invalid_content_type_in_second_sse_chunk_after_content_seen",
			sse:  true,
			payloads: []string{
				`{"responseId":"gem_c1","candidates":[{"content":{"parts":[{"text":"first"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`,
				`{"responseId":"gem_c2","candidates":[{"content":42,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":99}}`,
			},
		},
		{
			name:     "invalid_content_type_in_non_sse_json",
			sse:      false,
			payloads: []string{`{"responseId":"gem_non_sse_bad","candidates":[{"content":42,"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":7}}`},
		},
		{
			name:     "large_2mb_gemini_chunk",
			sse:      true,
			payloads: []string{`{"responseId":"gem_2m","modelVersion":"gemini-2.5-pro","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"` + bigText + `"}]}}],"usageMetadata":{"promptTokenCount":8000,"candidatesTokenCount":1200,"cachedContentTokenCount":2000}}`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raws := make([][]byte, len(tc.payloads))
			for i, p := range tc.payloads {
				raws[i] = []byte(p)
			}
			wantUsage, wantWhole, wantFailed, wantContent := sniffSlowReference(wire.Gemini, tc.sse, raws)

			ct := "application/json"
			if tc.sse {
				ct = "text/event-stream"
			}
			s := NewSniffer(wire.Gemini, ct)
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

func TestSnifferResponsesBoundaryMatrixParity(t *testing.T) {
	completed512 := buildResponsesCompleted512KB()
	_, json512, _ := bytes.Cut(completed512, []byte("data: "))
	json512 = bytes.TrimSpace(json512)

	big2MB := `{"type":"response.completed","response":{"id":"resp_2mb","model":"gpt-5.4","status":"completed","instructions":"` + strings.Repeat("x", 2<<20) + `","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]},{"type":"function_call","name":"run"}],"usage":{"input_tokens":5000,"output_tokens":300,"input_tokens_details":{"cached_tokens":1000,"cache_write_tokens":200},"output_tokens_details":{"reasoning_tokens":50},"server_tool_use":{"web_search_requests":3}}}}`

	cases := []struct {
		name    string
		sse     bool
		payload string
	}{
		{
			name:    "completed_512kb_function_call",
			sse:     true,
			payload: string(json512),
		},
		{
			name:    "completed_2mb_with_all_usage_fields",
			sse:     true,
			payload: big2MB,
		},
		{
			name:    "completed_message_only_end_turn",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"resp_msg","model":"gpt-5.4","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":100,"output_tokens":20}}}`,
		},
		{
			name:    "incomplete_max_output_tokens",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"resp_inc1","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[],"usage":{"input_tokens":50,"output_tokens":4096}}}`,
		},
		{
			name:    "incomplete_content_filter_underscore",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"resp_inc2","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"content_filter"}}}`,
		},
		{
			name:    "incomplete_content_filter_hyphen",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"resp_inc3","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"content-filter"}}}`,
		},
		{
			name:    "escaped_keys_inside_response",
			sse:     true,
			payload: `{"type":"response.completed","response":{"\u0069d":"resp_esc","model":"gpt-5.4","status":"completed","output":[{"\u0074ype":"function_call"}],"usage":{"input_tokens":10,"output_tokens":4}}}`,
		},
		{
			name:    "case_folded_keys_inside_response",
			sse:     true,
			payload: `{"type":"response.completed","response":{"ID":"resp_fold","MODEL":"gpt-5.4","STATUS":"completed","OUTPUT":[{"TYPE":"function_call"}],"USAGE":{"INPUT_TOKENS":20,"OUTPUT_TOKENS":6}}}`,
		},
		{
			name:    "duplicate_keys_last_wins",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"r1","id":"r2","model":"m1","model":"m2","status":"in_progress","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":2,"output_tokens":8}}}`,
		},
		{
			name:    "duplicate_usage_objects_merge",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"r_um","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":20}},"usage":{"output_tokens":7,"server_tool_use":{"web_search_requests":2}}}}`,
		},
		{
			name:    "duplicate_top_level_usage_objects_merge",
			sse:     false,
			payload: `{"id":"r_tum","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":100},"usage":{"output_tokens":7}}`,
		},
		{
			name:    "duplicate_server_tool_use_and_scalar_null",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"r_sn","id":null,"model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":50,"input_tokens":null,"output_tokens":5,"server_tool_use":{"web_search_requests":4},"server_tool_use":{}}}}`,
		},
		{
			name:    "output_valid_function_call_then_invalid_type_rejected",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"r_mixbad","model":"gpt-5.4","status":"completed","output":[{"type":"function_call"},{"type":123}],"usage":{"input_tokens":10,"output_tokens":2}}}`,
		},
		{
			name:    "status_incomplete_with_invalid_output_item_type_rejected",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"r_incbad","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":123}],"usage":{"input_tokens":10,"output_tokens":2}}}`,
		},
		{
			name:    "incomplete_details_duplicate_reason_then_null",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"r_incnull","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"max_output_tokens","reason":null},"usage":{"input_tokens":10,"output_tokens":2}}}`,
		},
		{
			name:    "non_sse_json_completed_function_call",
			sse:     false,
			payload: `{"id":"resp_json_1","model":"gpt-5.4","status":"completed","output":[{"type":"reasoning"},{"type":"function_call","name":"bash"}],"usage":{"input_tokens":80,"output_tokens":15,"input_tokens_details":{"cached_tokens":20}}}`,
		},
		{
			name:    "non_sse_json_incomplete",
			sse:     false,
			payload: `{"id":"resp_json_2","model":"gpt-5.4","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":80,"output_tokens":100}}`,
		},
		{
			name:    "malformed_output_element_type",
			sse:     true,
			payload: `{"type":"response.completed","response":{"id":"resp_bad","status":"completed","output":[123],"usage":{"input_tokens":10,"output_tokens":2}}}`,
		},
		{
			name:    "malformed_incomplete_details_type",
			sse:     true,
			payload: `{"type":"response.incomplete","response":{"id":"resp_bad2","status":"incomplete","incomplete_details":"bad"}}`,
		},
		{
			name:    "response_failed_event",
			sse:     true,
			payload: `{"type":"response.failed","response":{"id":"resp_fail","status":"failed"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.payload)
			wantUsage, wantWhole, wantFailed, wantContent := sniffSlowReference(wire.Responses, tc.sse, [][]byte{raw})

			ct := "application/json"
			if tc.sse {
				ct = "text/event-stream"
			}
			s := NewSniffer(wire.Responses, ct)
			if tc.sse {
				_, _ = s.Write([]byte("data: "))
				_, _ = s.Write(raw)
				_, _ = s.Write([]byte("\n\n"))
			} else {
				_, _ = s.Write(raw)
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

func TestSnifferGeminiAndResponsesArbitrarySSEChunkSplits(t *testing.T) {
	geminiStream := "data: {\"response\":{\"responseId\":\"gem_split\",\"modelVersion\":\"gemini-2.5-pro\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hel\"}]}}],\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":5}}}\r\n\r\n" +
		"data: {\"response\":{\"responseId\":\"gem_split\",\"modelVersion\":\"gemini-2.5-pro\",\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"parts\":[{\"text\":\"lo\"}]}}],\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":12,\"cachedContentTokenCount\":40}}}\r\n\r\n"

	for _, step := range []int{1, 3, 7, 17, 64} {
		s := NewSniffer(wire.Gemini, "text/event-stream")
		for i := 0; i < len(geminiStream); i += step {
			end := min(i+step, len(geminiStream))
			_, _ = s.Write([]byte(geminiStream[i:end]))
		}
		got := s.Usage()
		if got != (Usage{Input: 60, Output: 12, CacheRead: 40, Served: "gemini-2.5-pro", ResponseID: "gem_split", Stop: "STOP"}) || !s.Whole() || s.Failed() || !s.HasContent() {
			t.Fatalf("step=%d unexpected gemini result: usage=%+v whole=%v failed=%v content=%v", step, got, s.Whole(), s.Failed(), s.HasContent())
		}
	}

	respStream := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_sp\",\"status\":\"in_progress\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sp\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"output\":[{\"type\":\"function_call\"}],\"usage\":{\"input_tokens\":50,\"output_tokens\":9,\"input_tokens_details\":{\"cached_tokens\":10}}}}\n\n"

	for _, step := range []int{1, 5, 13, 41} {
		s := NewSniffer(wire.Responses, "text/event-stream")
		for i := 0; i < len(respStream); i += step {
			end := min(i+step, len(respStream))
			_, _ = s.Write([]byte(respStream[i:end]))
		}
		got := s.Usage()
		if got != (Usage{Input: 40, Output: 9, CacheRead: 10, Served: "gpt-5.4", ResponseID: "resp_sp", Stop: "tool_calls"}) || !s.Whole() || s.Failed() || !s.HasContent() {
			t.Fatalf("step=%d unexpected responses result: usage=%+v whole=%v failed=%v content=%v", step, got, s.Whole(), s.Failed(), s.HasContent())
		}
	}
}

func TestSnifferEndedWaitsForCompleteValidTerminalJSON(t *testing.T) {
	t.Run("header_then_data_split_does_not_fire_early", func(t *testing.T) {
		s := NewSniffer(wire.Responses, "text/event-stream")
		_, _ = s.Write([]byte("event: response.completed\n"))
		if id, ok := s.Ended(); ok || id != "" {
			t.Fatalf("Ended() fired on header alone: id=%q ok=%v", id, ok)
		}
		_, _ = s.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_final\"}}\n\n"))
		if id, ok := s.Ended(); !ok || id != "resp_final" {
			t.Fatalf("Ended() after data = (%q, %v), want (resp_final, true)", id, ok)
		}
	})

	t.Run("byte_by_byte_split_fires_with_final_id", func(t *testing.T) {
		raw := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_byte_1\"}}\n\n"
		s := NewSniffer(wire.Responses, "text/event-stream")
		var gotID string
		for i := range len(raw) {
			_, _ = s.Write([]byte{raw[i]})
			if id, ok := s.Ended(); ok {
				if id == "" {
					t.Fatalf("Ended() fired with empty id at byte %d", i)
				}
				gotID = id
				break
			}
		}
		if gotID != "resp_byte_1" {
			t.Fatalf("gotID = %q, want resp_byte_1", gotID)
		}
	})

	t.Run("truncated_or_malformed_or_failed_after_header_never_fires", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			chunks []string
		}{
			{"header_only_truncated", []string{"event: response.completed\n"}},
			{"malformed_data", []string{"event: response.completed\n", "data: {broken\n\n"}},
			{"failed_data_after_completed_header", []string{"event: response.completed\n", "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_x\"}}\n\n"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := NewSniffer(wire.Responses, "text/event-stream")
				for _, ch := range tc.chunks {
					_, _ = s.Write([]byte(ch))
					if id, ok := s.Ended(); ok {
						t.Fatalf("Ended() unexpectedly returned (%q, true)", id)
					}
				}
			})
		}
	})

	t.Run("prior_created_id_never_bound_on_missing_terminal_id_done_or_header_only_eof", func(t *testing.T) {
		created := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_old\"}}\n\n"
		for _, tc := range []struct {
			name      string
			tail      string
			wantWhole bool
		}{
			{"completed_missing_id", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n", true},
			{"done_marker_only", "data: [DONE]\n\n", false},
			{"header_only_eof", "event: response.completed\n", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := NewSniffer(wire.Responses, "text/event-stream")
				_, _ = s.Write([]byte(created))
				_, _ = s.Write([]byte(tc.tail))
				if id, ok := s.Ended(); ok {
					t.Fatalf("Ended() unexpectedly fired with (%q, true)", id)
				}
				if gotWhole := s.Whole(); gotWhole != tc.wantWhole {
					t.Fatalf("Whole() = %v, want %v", gotWhole, tc.wantWhole)
				}
				if id, ok := s.Ended(); ok {
					t.Fatalf("Ended() after Whole/drain unexpectedly fired with (%q, true)", id)
				}
			})
		}
	})

	t.Run("trailing_created_after_completed_does_not_overwrite_terminal_id", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			chunks []string
		}{
			{
				name: "fast_path_single_write",
				chunks: []string{
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_final\",\"status\":\"completed\"}}\n\n" +
						"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_other\",\"status\":\"in_progress\"}}\n\n",
				},
			},
			{
				name: "fast_path_split_writes",
				chunks: []string{
					"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_final\",\"status\":\"completed\"}}\n\n",
					"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_other\",\"status\":\"in_progress\"}}\n\n",
				},
			},
			{
				name: "slow_path_escaped_key_single_write",
				chunks: []string{
					"data: {\"\\u0074ype\":\"response.completed\",\"response\":{\"id\":\"resp_final\",\"status\":\"completed\"}}\n\n" +
						"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_other\",\"status\":\"in_progress\"}}\n\n",
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := NewSniffer(wire.Responses, "text/event-stream")
				for _, ch := range tc.chunks {
					_, _ = s.Write([]byte(ch))
				}
				id, ok := s.Ended()
				if !ok || id != "resp_final" {
					t.Fatalf("Ended() = (%q, %v), want (\"resp_final\", true)", id, ok)
				}
			})
		}
	})
}

func TestSnifferAnthropicContentBlockStartBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name        string
		payload     string
		wantContent bool
	}{
		{
			name:        "tool_use_within_8_keys",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"id":"toolu_1","name":"bash","input":{},"type":"tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "server_tool_use_within_8_keys",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"id":"srvtoolu_1","name":"web_search","type":"server_tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "text_within_8_keys",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			wantContent: false,
		},
		{
			name:        "tool_use_after_8_keys_overflow",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"id":"toolu_over","type":"tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "server_tool_use_after_8_keys_overflow",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"type":"server_tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "text_after_8_keys_overflow",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"type":"text"}}`,
			wantContent: false,
		},
		{
			name:        "overflow_without_type_key",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9}}`,
			wantContent: false,
		},
		{
			name:        "duplicate_type_last_wins_text",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","type":"text"}}`,
			wantContent: false,
		},
		{
			name:        "duplicate_type_last_wins_tool_use",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"type":"text","type":"tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "duplicate_type_tool_use_then_null",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","type":null}}`,
			wantContent: true,
		},
		{
			name:        "case_folded_type_tool_use",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"TYPE":"tool_use"}}`,
			wantContent: true,
		},
		{
			name:        "exact_type_beats_case_folded_alias",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"TYPE":"tool_use","type":"text"}}`,
			wantContent: false,
		},
		{
			name:        "escaped_key_and_value",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"\u0074ype":"tool\u005fuse"}}`,
			wantContent: true,
		},
		{
			name:        "non_string_type_rejected",
			payload:     `{"type":"content_block_start","index":0,"content_block":{"type":123}}`,
			wantContent: false,
		},
		{
			name:        "null_content_block",
			payload:     `{"type":"content_block_start","index":0,"content_block":null}`,
			wantContent: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.payload)
			wantUsage, wantWhole, wantFailed, wantContent := sniffSlowReference(wire.Anthropic, true, [][]byte{raw})
			if wantContent != tc.wantContent {
				t.Fatalf("slow reference HasContent() = %v, want %v", wantContent, tc.wantContent)
			}

			s := NewSniffer(wire.Anthropic, "text/event-stream")
			_, _ = s.Write([]byte("event: content_block_start\ndata: "))
			_, _ = s.Write(raw)
			_, _ = s.Write([]byte("\n\n"))
			gotUsage := s.Usage()
			if gotUsage != wantUsage || s.Whole() != wantWhole || s.Failed() != wantFailed || s.HasContent() != wantContent {
				t.Fatalf("parity mismatch:\n got:  usage=%+v whole=%v failed=%v content=%v\n want: usage=%+v whole=%v failed=%v content=%v",
					gotUsage, s.Whole(), s.Failed(), s.HasContent(),
					wantUsage, wantWhole, wantFailed, wantContent)
			}
		})
	}
}
