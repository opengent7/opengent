package translate

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func decodeJSONUseNumber(t *testing.T, raw []byte) (any, bool) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

func TestGeminiCamelDifferentialBoundaryMatrix(t *testing.T) {
	deep63Camel := strings.Repeat(`{"a":`, 63) + `{"text":"hello_world"}` + strings.Repeat(`}`, 63)
	deep64Camel := strings.Repeat(`{"a":`, 64) + `{"text":"hello_world"}` + strings.Repeat(`}`, 64)
	deep65Camel := strings.Repeat(`{"a":`, 65) + `{"text":"hello_world"}` + strings.Repeat(`}`, 65)
	deep65Snake := strings.Repeat(`{"a":`, 65) + `{"snake_leaf":1}` + strings.Repeat(`}`, 65)
	deep80Snake := strings.Repeat(`{"a":`, 80) + `{"snake_leaf":1}` + strings.Repeat(`}`, 80)

	var wide35 bytes.Buffer
	wide35.WriteByte('{')
	for i := range 35 {
		if i > 0 {
			wide35.WriteByte(',')
		}
		wide35.WriteString(`"k`)
		wide35.WriteByte(byte('a' + (i % 26)))
		wide35.WriteByte(byte('0' + (i / 26)))
		wide35.WriteString(`":1`)
	}
	wide35.WriteString(`,"max_output_tokens":99}`)

	cases := []struct {
		name           string
		in             string
		wantZeroCopy   bool
		nondetTwoSnake bool
	}{
		{
			name:         "no_underscore_at_all",
			in:           `{"model":"gemini-2.5-pro","contents":[{"role":"user","parts":[{"text":"hello"}]}]}`,
			wantZeroCopy: true,
		},
		{
			name:         "underscore_only_in_string_values",
			in:           `{"model":"gemini-2.5-pro","contents":[{"role":"user","parts":[{"text":"func my_func(user_id string)"}]}]}`,
			wantZeroCopy: true,
		},
		{
			name:         "escaped_underscore_only_in_string_value",
			in:           `{"model":"gemini-2.5-pro","contents":[{"role":"user","parts":[{"text":"a\u005fb"}]}]}`,
			wantZeroCopy: true,
		},
		{
			name:         "underscore_only_inside_all_geminiOwn_subtrees",
			in:           `{"labels":{"env_name":"prod_1"},"tools":[{"functionDeclarations":[{"name":"fn_1","parameters":{"type":"object","properties":{"file_path":{"type":"string"}}},"parametersJsonSchema":{"type":"object","properties":{"line_num":{"type":"integer"}}}}]}],"generationConfig":{"responseSchema":{"properties":{"out_field":{"type":"string"}}},"responseJsonSchema":{"properties":{"out_two":{"type":"string"}}}},"contents":[{"role":"model","parts":[{"functionCall":{"name":"fn_1","args":{"file_path":"a_b.go"}}}]},{"role":"user","parts":[{"functionResponse":{"name":"fn_1","response":{"tool_out":"val_1","nested_obj":{"inner_key":1}}}}]}]}`,
			wantZeroCopy: true,
		},
		{
			name:         "escaped_geminiOwn_key_skips_inner_snake",
			in:           `{"param\u0065ters":{"inner_snake":1}}`,
			wantZeroCopy: true,
		},
		{
			name:         "outer_snake_keys_basic",
			in:           `{"system_instruction":{"parts":[{"text":"sys_prompt"}]},"generation_config":{"max_output_tokens":1024,"thinking_config":{"thinking_budget":2048,"include_thoughts":true}},"contents":[{"role":"user","parts":[{"text":"code_with_snake"}]}]}`,
			wantZeroCopy: false,
		},
		{
			name:         "outer_snake_converting_to_geminiOwn_preserves_inner_snake",
			in:           `{"tools":[{"function_declarations":[{"name":"t_1","parameters_json_schema":{"type":"object","properties":{"my_param":{"type":"string"}}}}]}],"generation_config":{"response_schema":{"properties":{"res_a":{"type":"string"}}},"response_json_schema":{"properties":{"res_b":{"type":"string"}}}},"labels_":{"team_id":"eng_1"}}`,
			wantZeroCopy: false,
		},
		{
			name:         "escaped_u005f_outer_key_without_literal_underscore",
			in:           `{"generationConfig":{"max\u005foutput\u005ftokens":256}}`,
			wantZeroCopy: false,
		},
		{
			name:         "escaped_u005F_uppercase_hex_outer_key",
			in:           `{"max\u005Foutput\u005Ftokens":128}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_camel_before_snake",
			in:           `{"generationConfig":{"maxOutputTokens":100,"max_output_tokens":200}}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_snake_before_camel",
			in:           `{"generationConfig":{"max_output_tokens":200,"maxOutputTokens":100}}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_three_fields_middle_dropped",
			in:           `{"a":1,"max_output_tokens":200,"maxOutputTokens":100,"z":3}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_nested_objects_camel_wins_and_recurses",
			in:           `{"generation_config":{"max_output_tokens":1},"generationConfig":{"max_output_tokens":2}}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_nested_objects_camel_first",
			in:           `{"generationConfig":{"max_output_tokens":2},"generation_config":{"max_output_tokens":1}}`,
			wantZeroCopy: false,
		},
		{
			name:         "collision_parameters_json_schema_both_orders",
			in:           `{"parameters_json_schema":{"snake_a":1},"parametersJsonSchema":{"snake_b":2}}`,
			wantZeroCopy: false,
		},
		{
			name:         "duplicate_raw_snake_key_last_wins",
			in:           `{"max_output_tokens":1,"max_output_tokens":2}`,
			wantZeroCopy: false,
		},
		{
			name:         "duplicate_raw_camel_key_with_other_snake_key",
			in:           `{"a":1,"a":2,"max_output_tokens":3}`,
			wantZeroCopy: false,
		},
		{
			name:           "two_distinct_snake_keys_colliding_to_same_camel",
			in:             `{"a_b":1,"a__b":2}`,
			wantZeroCopy:   false,
			nondetTwoSnake: true,
		},
		{
			name:         "underscore_edge_patterns",
			in:           `{"_":1,"_a":2,"a_":3,"__foo__bar__":4,"foo__bar":5,"a_1b":6,"FOO_bar":7}`,
			wantZeroCopy: false,
		},
		{
			name:         "non_ascii_snake_key_fallback",
			in:           `{"café_bar":1,"a_é":2}`,
			wantZeroCopy: false,
		},
		{
			name:         "folded_capital_Response_normalizes_and_camelCases",
			in:           `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"stat","Response":{"nested_obj":{"inner_key":"\u0041"},"n":1}}}]}]}`,
			wantZeroCopy: false,
		},
		{
			name:         "function_response_simple_output_and_complex_object",
			in:           `{"contents":[{"role":"user","parts":[{"function_response":{"name":"s1","response":{"output":"hello_world"}}},{"function_response":{"name":"s2","response":{"status": "ok", "value": "\u0041"}}}]}]}`,
			wantZeroCopy: false,
		},
		{
			name:         "root_array_of_objects",
			in:           `[{"max_output_tokens":1},{"nested_arr":[{"inner_key":2}]}]`,
			wantZeroCopy: false,
		},
		{
			name:         "root_array_clean",
			in:           `[{"text":"hello_world"},{"args":{"k_v":1}}]`,
			wantZeroCopy: true,
		},
		{
			name:         "root_primitives_and_empty",
			in:           `"hello_world"`,
			wantZeroCopy: true,
		},
		{
			name:         "deep_63_camel",
			in:           deep63Camel,
			wantZeroCopy: true,
		},
		{
			name:         "deep_64_camel",
			in:           deep64Camel,
			wantZeroCopy: false,
		},
		{
			name:         "deep_65_camel",
			in:           deep65Camel,
			wantZeroCopy: false,
		},
		{
			name:         "deep_65_snake",
			in:           deep65Snake,
			wantZeroCopy: false,
		},
		{
			name:         "deep_80_snake",
			in:           deep80Snake,
			wantZeroCopy: false,
		},
		{
			name:         "wide_35_fields_with_snake",
			in:           wide35.String(),
			wantZeroCopy: false,
		},
		{
			name:         "trailing_tokens_after_valid_object",
			in:           `{"max_output_tokens":1} trailing`,
			wantZeroCopy: false,
		},
		{
			name:         "invalid_json_after_snake_key",
			in:           `{"max_output_tokens":1, broken}`,
			wantZeroCopy: true,
		},
		{
			name:         "invalid_json_no_snake_key",
			in:           `{"text":"a_b", broken}`,
			wantZeroCopy: true,
		},
		{
			name:         "truncated_json",
			in:           `{"max_output_tokens":[1,2`,
			wantZeroCopy: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.in)
			got := GeminiCamel(in)
			want := geminiCamelSlow(in)

			if tc.wantZeroCopy {
				if !bytes.Equal(got, in) {
					t.Fatalf("expected input returned unchanged, got %s", got)
				}
				if len(in) > 0 && &got[0] != &in[0] {
					t.Fatalf("expected zero-copy return of input slice")
				}
			}

			if tc.nondetTwoSnake {
				gv, gok := decodeJSONUseNumber(t, got)
				if !gok {
					t.Fatalf("got invalid json: %s", got)
				}
				m, _ := gv.(map[string]any)
				if len(m) != 1 || m["aB"] == nil {
					t.Fatalf("unexpected collision result: %v", m)
				}
				return
			}

			gv, gok := decodeJSONUseNumber(t, got)
			wv, wok := decodeJSONUseNumber(t, want)
			if gok != wok {
				t.Fatalf("valid mismatch: got ok=%v (%s), want ok=%v (%s)", gok, got, wok, want)
			}
			if !gok {
				if !bytes.Equal(got, want) {
					t.Fatalf("invalid-json mismatch:\n got:  %q\n want: %q", got, want)
				}
				return
			}
			if !reflect.DeepEqual(gv, wv) {
				t.Fatalf("semantic JSON mismatch:\n got:  %s\n want: %s", got, want)
			}
		})
	}

	t.Run("2mb_camelCase_payload_zero_allocs", func(t *testing.T) {
		payload := buildPerf10WHGeminiPayload(false)
		allocs := testing.AllocsPerRun(10, func() {
			out := GeminiCamel(payload)
			if &out[0] != &payload[0] {
				t.Fatalf("expected zero-copy return on camelCase 2MB payload")
			}
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs on camelCase 2MB payload, got %.1f", allocs)
		}
	})
}

func TestGeminiOpenAPIToJSONSchemaDifferentialBoundaryMatrix(t *testing.T) {
	deep80 := strings.Repeat(`{"properties":{"a":`, 80) + `{"type":"STRING"}` + strings.Repeat(`}}`, 80)

	cases := []struct {
		name         string
		in           string
		wantZeroCopy bool
	}{
		{
			name:         "clean_lowercase_object_schema",
			in:           `{"type":"object","properties":{"path":{"type":"string"},"lines":{"type":"array","items":{"type":"integer"}}},"required":["path"]}`,
			wantZeroCopy: true,
		},
		{
			name:         "clean_array_type_lowercase",
			in:           `{"type":["string","null"],"description":"opt"}`,
			wantZeroCopy: true,
		},
		{
			name:         "clean_property_names_matching_openapi_keywords",
			in:           `{"type":"object","properties":{"nullable":{"type":"boolean"},"example":{"type":"string"},"propertyOrdering":{"type":"array","items":{"type":"string"}}}}`,
			wantZeroCopy: true,
		},
		{
			name:         "clean_default_const_enum_examples_untouched",
			in:           `{"type":"object","default":{"nullable":true,"type":"STRING","example":"x"},"const":{"type":"OBJECT"},"enum":["STRING","OBJECT"],"examples":[{"nullable":true}]}`,
			wantZeroCopy: true,
		},
		{
			name:         "clean_defs_and_patternProperties",
			in:           `{"type":"object","$defs":{"nullable":{"type":"string"}},"definitions":{"example":{"type":"integer"}},"patternProperties":{"^example$":{"type":"boolean"}}}`,
			wantZeroCopy: true,
		},
		{
			name:         "uppercase_type_scalar",
			in:           `{"type":"OBJECT","properties":{"id":{"type":"INTEGER","default":9007199254740993}}}`,
			wantZeroCopy: false,
		},
		{
			name:         "uppercase_type_in_array",
			in:           `{"type":["STRING","NULL"]}`,
			wantZeroCopy: false,
		},
		{
			name:         "nullable_true_scalar_type",
			in:           `{"type":"STRING","nullable":true}`,
			wantZeroCopy: false,
		},
		{
			name:         "nullable_true_already_null",
			in:           `{"type":"null","nullable":true}`,
			wantZeroCopy: false,
		},
		{
			name:         "nullable_true_with_anyOf",
			in:           `{"anyOf":[{"type":"string"},{"type":"integer"}],"nullable":true}`,
			wantZeroCopy: false,
		},
		{
			name:         "nullable_false_stripped",
			in:           `{"type":"string","nullable":false}`,
			wantZeroCopy: false,
		},
		{
			name:         "propertyOrdering_and_example_stripped",
			in:           `{"type":"object","propertyOrdering":["a","b"],"example":{"a":"x"},"properties":{"a":{"type":"string","example":"hi"}}}`,
			wantZeroCopy: false,
		},
		{
			name:         "escaped_key_nullable",
			in:           `{"type":"string","null\u0061ble":true}`,
			wantZeroCopy: false,
		},
		{
			name:         "escaped_type_value",
			in:           `{"type":"\u0053TRING"}`,
			wantZeroCopy: false,
		},
		{
			name:         "deep_exceeds_depth_limit",
			in:           deep80,
			wantZeroCopy: false,
		},
		{
			name:         "invalid_json",
			in:           `{"type":"OBJECT", broken}`,
			wantZeroCopy: true,
		},
		{
			name:         "trailing_tokens",
			in:           `{"type":"STRING"} extra`,
			wantZeroCopy: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := json.RawMessage(tc.in)
			got := geminiOpenAPIToJSONSchema(in)
			want := geminiOpenAPIToJSONSchemaSlow(in)

			if tc.wantZeroCopy {
				if !bytes.Equal(got, in) {
					t.Fatalf("expected input unchanged, got %s", got)
				}
				if len(in) > 0 && &got[0] != &in[0] {
					t.Fatalf("expected zero-copy return")
				}
			}

			gv, gok := decodeJSONUseNumber(t, got)
			wv, wok := decodeJSONUseNumber(t, want)
			if gok != wok {
				t.Fatalf("valid mismatch: got ok=%v (%s), want ok=%v (%s)", gok, got, wok, want)
			}
			if !gok {
				if !bytes.Equal(got, want) {
					t.Fatalf("invalid mismatch: got %q want %q", got, want)
				}
				return
			}
			if !reflect.DeepEqual(gv, wv) {
				t.Fatalf("schema mismatch:\n got:  %s\n want: %s", got, want)
			}
		})
	}

	t.Run("40_clean_tools_zero_allocs", func(t *testing.T) {
		schemas := buildPerf10WH40ToolSchemas()
		allocs := testing.AllocsPerRun(20, func() {
			for _, s := range schemas {
				out := geminiOpenAPIToJSONSchema(s)
				if &out[0] != &s[0] {
					t.Fatalf("expected zero-copy return for clean schema")
				}
			}
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs across 40 clean schemas, got %.1f", allocs)
		}
	})
}

func TestObjectSchemaFastExitBoundaryMatrix(t *testing.T) {
	t.Run("50_mcp_tools_nested_anyOf_zero_allocs", func(t *testing.T) {
		schemas := buildPerf10WH50MCPToolSchemasNestedAnyOf()
		allocs := testing.AllocsPerRun(20, func() {
			for _, s := range schemas {
				out := objectSchema(s)
				if &out[0] != &s[0] {
					t.Fatalf("expected zero-copy return for top-level object with nested anyOf")
				}
			}
		})
		if allocs != 0 {
			t.Fatalf("expected 0 allocs across 50 nested-anyOf schemas, got %.1f", allocs)
		}
	})

	t.Run("escaped_top_level_anyOf_still_flattens", func(t *testing.T) {
		in := json.RawMessage(`{"any\u004ff":[{"type":"object","properties":{"a":{"type":"string"}}},{"type":"object","properties":{"b":{"type":"integer"}}}]}`)
		out := objectSchema(in)
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if parsed["type"] != "object" {
			t.Fatalf("expected flattened type=object, got %s", out)
		}
		if _, hasAny := parsed["anyOf"]; hasAny {
			t.Fatalf("anyOf still present: %s", out)
		}
	})

	t.Run("duplicate_type_last_wins_not_object", func(t *testing.T) {
		in := json.RawMessage(`{"type":"object","type":"string","properties":{"x":{"anyOf":[{"type":"string"}]}}}`)
		out := objectSchema(in)
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if parsed["type"] != "object" {
			t.Fatalf("expected objectRoot to normalize type=object, got %s", out)
		}
	})

	t.Run("empty_object_without_Of_untouched", func(t *testing.T) {
		in := json.RawMessage(`{}`)
		out := objectSchema(in)
		if &out[0] != &in[0] {
			t.Fatalf("expected {} untouched, got %s", out)
		}
	})
}

func TestAnthropicBlockMarshalAndToolOutputParity(t *testing.T) {
	t.Run("aBlock_thinking_always_emits_thinking_key", func(t *testing.T) {
		empty := ""
		b := aBlock{Type: "thinking", Thinking: &empty, Signature: "sig_empty"}
		raw := marshal(b)
		if !bytes.Contains(raw, []byte(`"thinking":""`)) {
			t.Fatalf("expected explicit empty thinking key, got %s", raw)
		}
		textBlock := aBlock{Type: "text", Text: "hello"}
		textRaw := marshal(textBlock)
		if bytes.Contains(textRaw, []byte(`"thinking"`)) || bytes.Contains(textRaw, []byte(`"content"`)) {
			t.Fatalf("unexpected thinking/content on text block: %s", textRaw)
		}
		emptyToolRes := aBlock{Type: "tool_result", ToolUseID: "t1", Content: ""}
		trRaw := marshal(emptyToolRes)
		if !bytes.Contains(trRaw, []byte(`"content":""`)) {
			t.Fatalf("expected empty content string on tool_result, got %s", trRaw)
		}
	})

	t.Run("toolOutput_single_pass_parity", func(t *testing.T) {
		baseStringOrText := func(raw json.RawMessage) string {
			if len(raw) == 0 {
				return ""
			}
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return s
			}
			var blocks []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ToolName string `json:"tool_name"`
			}
			if json.Unmarshal(raw, &blocks) == nil {
				var b strings.Builder
				for _, x := range blocks {
					switch x.Type {
					case "text", "input_text", "output_text":
						b.WriteString(x.Text)
					case "tool_reference":
						if b.Len() > 0 {
							b.WriteString("\n")
						}
						b.WriteString("Tool " + x.ToolName + " is loaded and can be called now.")
					}
				}
				return b.String()
			}
			return ""
		}
		baseToolOutput := func(raw json.RawMessage) (string, []Part) {
			text := baseStringOrText(raw)
			var blocks []struct {
				Type   string `json:"type"`
				Source *struct {
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
					URL       string `json:"url"`
				} `json:"source"`
				ImageURL json.RawMessage `json:"image_url"`
			}
			if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &blocks) != nil {
				return text, nil
			}
			var images []Part
			for _, b := range blocks {
				switch b.Type {
				case "image":
					if s := b.Source; s != nil && s.Data != "" {
						images = append(images, Part{Kind: Image, MediaType: s.MediaType, Data: s.Data})
					} else if s != nil && s.URL != "" {
						images = append(images, Part{Kind: Image, URL: s.URL})
					}
				case "input_image", "image_url":
					var u string
					if json.Unmarshal(b.ImageURL, &u) != nil {
						var o struct {
							URL string `json:"url"`
						}
						_ = json.Unmarshal(b.ImageURL, &o)
						u = o.URL
					}
					if u != "" {
						images = append(images, imagePart(u))
					}
				}
			}
			return text, images
		}

		cases := []struct {
			name       string
			raw        string
			wantText   string
			wantImages int
		}{
			{"plain_string", `"hello world"`, "hello world", 0},
			{"leading_space_string", `  "spaced"`, "spaced", 0},
			{"leading_space_array_matches_base_raw0_check", `  [{"type":"text","text":"spaced"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}}]`, "spaced", 0},
			{"null_input", `null`, "", 0},
			{"leading_space_null", `  null`, "", 0},
			{"empty_input", ``, "", 0},
			{"object_input", `{"type":"text","text":"ignored"}`, "", 0},
			{"number_input", `42`, "", 0},
			{
				name:       "mixed_text_ref_and_images",
				raw:        `[{"type":"text","text":"part1"},{"type":"tool_reference","tool_name":"grep"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}},{"type":"input_image","image_url":"data:image/jpeg;base64,BB=="}]`,
				wantText:   "part1\nTool grep is loaded and can be called now.",
				wantImages: 3,
			},
			{
				name:       "malformed_source_still_preserves_text",
				raw:        `[{"type":"text","text":"kept"},{"type":"image","source":"bad_type"}]`,
				wantText:   "kept",
				wantImages: 0,
			},
			{
				name:       "malformed_text_type_still_preserves_image",
				raw:        `[{"type":"text","text":1},{"type":"image","source":{"media_type":"image/png","data":"AA=="}}]`,
				wantText:   "",
				wantImages: 1,
			},
			{
				name:       "malformed_tool_name_still_preserves_image_url",
				raw:        `[{"type":"tool_reference","tool_name":123},{"type":"image_url","image_url":"https://example.com/a.png"}]`,
				wantText:   "",
				wantImages: 1,
			},
			{
				name:       "valid_text_and_image_before_malformed_text_block",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"text","text":999}]`,
				wantText:   "",
				wantImages: 1,
			},
			{
				name:       "valid_text_and_image_before_malformed_source_block",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"image","source":999}]`,
				wantText:   "first",
				wantImages: 0,
			},
			{
				name:       "valid_text_and_image_before_non_object_element",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},"not-an-object"]`,
				wantText:   "",
				wantImages: 0,
			},
			{
				name:       "valid_text_and_image_before_wrong_type_field",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":123}]`,
				wantText:   "",
				wantImages: 0,
			},
			{
				name:       "valid_text_and_image_before_both_fields_malformed",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"image","text":1,"source":2}]`,
				wantText:   "",
				wantImages: 0,
			},
			{
				name:       "valid_text_and_image_before_truncated_trailing_element",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"text"`,
				wantText:   "",
				wantImages: 0,
			},
			{
				name:       "valid_text_and_image_before_corrupt_json_tail",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},broken]`,
				wantText:   "",
				wantImages: 0,
			},
			{
				name:       "malformed_image_url_object_still_preserves_valid_blocks",
				raw:        `[{"type":"text","text":"ok"},{"type":"image_url","image_url":{"url":123}},{"type":"image_url","image_url":null},{"type":"image","source":{"url":"https://example.com/b.png"}}]`,
				wantText:   "ok",
				wantImages: 1,
			},
			{
				name:       "valid_text_and_image_before_malformed_nested_source_field",
				raw:        `[{"type":"text","text":"first"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"image","source":{"media_type":123}}]`,
				wantText:   "first",
				wantImages: 0,
			},
			{
				name:       "image_url_duplicate_url_partial_object_error",
				raw:        `[{"type":"text","text":"ok"},{"type":"image","source":{"media_type":"image/png","data":"AA=="}},{"type":"image_url","image_url":{"url":"https://example.com/kept.png","url":123}}]`,
				wantText:   "ok",
				wantImages: 2,
			},
			{
				name:       "folded_uppercase_keys_parity",
				raw:        `[{"TYPE":"text","TEXT":"upper"},{"TYPE":"image","SOURCE":{"MEDIA_TYPE":"image/png","DATA":"AA=="}},{"TYPE":"image_url","IMAGE_URL":"https://example.com/u.png"}]`,
				wantText:   "upper",
				wantImages: 2,
			},
			{
				name:       "whitespace_padded_image_url_and_non_object_image_url",
				raw:        `[{"type":"text","text":"ok"},{"type":"image_url","image_url":  "https://example.com/s.png"},{"type":"image_url","image_url":  {"url":"https://example.com/o.png"}},{"type":"image_url","image_url":123}]`,
				wantText:   "ok",
				wantImages: 2,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := json.RawMessage(tc.raw)
				gotText, gotImgs := toolOutput(raw)
				wantText, wantImgs := baseToolOutput(raw)
				if gotText != wantText || !reflect.DeepEqual(gotImgs, wantImgs) {
					t.Fatalf("base parity mismatch for %s:\n got:  (%q, %+v)\n want: (%q, %+v)", tc.raw, gotText, gotImgs, wantText, wantImgs)
				}
				if gotText != tc.wantText || len(gotImgs) != tc.wantImages {
					t.Fatalf("toolOutput(%s) = (%q, %d imgs), want (%q, %d imgs)", tc.raw, gotText, len(gotImgs), tc.wantText, tc.wantImages)
				}
				if gotStr := stringOrText(raw); gotStr != baseStringOrText(raw) {
					t.Fatalf("stringOrText(%s) = %q, want %q", tc.raw, gotStr, baseStringOrText(raw))
				}
			})
		}

		t.Run("combinatorial_partial_decode_matrix", func(t *testing.T) {
			elems := []string{
				`{"type":"text","text":"alpha"}`,
				`{"type":"tool_reference","tool_name":"search"}`,
				`{"type":"image","source":{"media_type":"image/png","data":"AA=="}}`,
				`{"type":"image_url","image_url":{"url":"https://example.com/x.png"}}`,
				`{"type":"input_image","image_url":"data:image/png;base64,CC=="}`,
				`{"type":"text","text":123}`,
				`{"type":"tool_reference","tool_name":456}`,
				`{"type":"image","source":789}`,
				`{"type":"image","source":{"media_type":1,"data":"AA=="}}`,
				`{"type":"image_url","image_url":{"url":123}}`,
				`{"type":42,"text":"x"}`,
				`"non-object"`,
				`null`,
				`123`,
			}
			for i, a := range elems {
				for j, b := range elems {
					for _, prefix := range []string{"", " ", "\t\n"} {
						raw := json.RawMessage(prefix + "[" + a + "," + b + "]")
						gotText, gotImgs := toolOutput(raw)
						wantText, wantImgs := baseToolOutput(raw)
						if gotText != wantText || !reflect.DeepEqual(gotImgs, wantImgs) {
							t.Fatalf("pair(%d,%d,prefix=%q) mismatch for %s:\n got:  (%q, %+v)\n want: (%q, %+v)", i, j, prefix, raw, gotText, gotImgs, wantText, wantImgs)
						}
						if gotStr := stringOrText(raw); gotStr != baseStringOrText(raw) {
							t.Fatalf("pair(%d,%d,prefix=%q) stringOrText mismatch: got %q want %q", i, j, prefix, gotStr, baseStringOrText(raw))
						}
					}
				}
			}
			triples := []string{
				`[` + elems[0] + `,` + elems[2] + `,` + elems[5] + `]`,
				`[` + elems[0] + `,` + elems[2] + `,` + elems[7] + `]`,
				`[` + elems[0] + `,` + elems[2] + `,` + elems[10] + `]`,
				`[` + elems[0] + `,` + elems[2] + `,` + elems[11] + `]`,
				`[` + elems[5] + `,` + elems[2] + `,` + elems[0] + `]`,
				`[` + elems[7] + `,` + elems[0] + `,` + elems[2] + `]`,
				`[` + elems[0] + `,` + elems[2] + `,{"type":"text"`,
				`[` + elems[0] + `,` + elems[2] + `,invalid]`,
			}
			for _, s := range triples {
				raw := json.RawMessage(s)
				gotText, gotImgs := toolOutput(raw)
				wantText, wantImgs := baseToolOutput(raw)
				if gotText != wantText || !reflect.DeepEqual(gotImgs, wantImgs) {
					t.Fatalf("triple mismatch for %s:\n got:  (%q, %+v)\n want: (%q, %+v)", s, gotText, gotImgs, wantText, wantImgs)
				}
			}
		})
	})

	t.Run("parseAnthropic_rejects_malformed_cache_control", func(t *testing.T) {
		bad := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":42}]}]}`)
		if _, err := ParseRequest(wire.Anthropic, bad); err != ErrInvalidRequest {
			t.Fatalf("expected ErrInvalidRequest for malformed cache_control, got %v", err)
		}
		good := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
		req, err := ParseRequest(wire.Anthropic, good)
		if err != nil || len(req.Messages) != 1 || len(req.Messages[0].Parts) != 1 || req.Messages[0].Parts[0].Text != "hi" {
			t.Fatalf("expected valid cache_control accepted, got req=%+v err=%v", req, err)
		}
	})

	t.Run("chat_to_anthropic_roundtrip_preserves_content_and_tools", func(t *testing.T) {
		payload := buildPerf10WH2MBChatRequest()
		req, err := ParseRequest(wire.Chat, payload)
		if err != nil {
			t.Fatalf("ParseRequest: %v", err)
		}
		out, err := BuildRequest(wire.Anthropic, req, "claude-sonnet-4-5", "api.anthropic.com")
		if err != nil {
			t.Fatalf("BuildRequest: %v", err)
		}
		reparsed, err := ParseRequest(wire.Anthropic, out)
		if err != nil {
			t.Fatalf("reparse BuildRequest output: %v", err)
		}
		if len(reparsed.Tools) != 50 {
			t.Fatalf("tools = %d, want 50", len(reparsed.Tools))
		}
		if len(reparsed.Messages) == 0 {
			t.Fatalf("expected non-empty messages")
		}
	})
}

func countRawJSONObjectMembers(t *testing.T, raw []byte) int {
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

func TestGeminiCamelCaseFoldedKeyCollisionsAndDuplicateOwnKeys(t *testing.T) {
	t.Run("sf4_case_folded_collisions_parseGemini_parity_both_orders", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{
				name: "snake_parent_camel_then_capital",
				body: `{"generation_config":{"maxOutputTokens":5,"MaxOutputTokens":8},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "snake_parent_capital_then_camel",
				body: `{"generation_config":{"MaxOutputTokens":8,"maxOutputTokens":5},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "snake_leaf_then_capital",
				body: `{"generation_config":{"max_output_tokens":5,"MaxOutputTokens":8},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "capital_then_snake_leaf",
				body: `{"generation_config":{"MaxOutputTokens":8,"max_output_tokens":5},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "outer_snake_elsewhere_camel_then_capital",
				body: `{"system_instruction":{"parts":[{"text":"sys"}]},"generationConfig":{"maxOutputTokens":5,"MaxOutputTokens":8},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "outer_snake_elsewhere_capital_then_camel",
				body: `{"system_instruction":{"parts":[{"text":"sys"}]},"generationConfig":{"MaxOutputTokens":8,"maxOutputTokens":5},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
			{
				name: "camel_snake_and_capital_triple",
				body: `{"generation_config":{"max_output_tokens":1,"maxOutputTokens":5,"MaxOutputTokens":8},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(tc.body)
				gotCamel := GeminiCamel(raw)
				wantCamel := geminiCamelSlow(raw)

				var gotReq, wantReq gRequest
				if err := json.Unmarshal(gotCamel, &gotReq); err != nil {
					t.Fatalf("unmarshal got: %v (%s)", err, gotCamel)
				}
				if err := json.Unmarshal(wantCamel, &wantReq); err != nil {
					t.Fatalf("unmarshal want: %v (%s)", err, wantCamel)
				}
				if gotReq.GenerationConfig == nil || wantReq.GenerationConfig == nil {
					t.Fatalf("missing generationConfig: got=%+v want=%+v", gotReq.GenerationConfig, wantReq.GenerationConfig)
				}
				if gotReq.GenerationConfig.MaxOutputTokens != wantReq.GenerationConfig.MaxOutputTokens {
					t.Fatalf("MaxOutputTokens mismatch: got=%d (%s), want=%d (%s)",
						gotReq.GenerationConfig.MaxOutputTokens, gotCamel,
						wantReq.GenerationConfig.MaxOutputTokens, wantCamel)
				}
				parsed, err := ParseRequest(wire.Gemini, raw)
				if err != nil {
					t.Fatalf("ParseRequest: %v", err)
				}
				if parsed.MaxTokens != wantReq.GenerationConfig.MaxOutputTokens {
					t.Fatalf("ParseRequest MaxTokens=%d, want %d", parsed.MaxTokens, wantReq.GenerationConfig.MaxOutputTokens)
				}
			})
		}
	})

	t.Run("sf5_duplicate_keys_in_geminiOwn_subtrees_deduplicated_on_splice", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
		}{
			{
				name: "duplicate_key_in_args",
				in:   `{"generation_config":{"max_output_tokens":1},"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a":1,"a":2}}}]}]}`,
			},
			{
				name: "escaped_duplicate_key_in_args",
				in:   `{"generation_config":{"max_output_tokens":1},"contents":[{"role":"model","parts":[{"functionCall":{"name":"f","args":{"a":1,"\u0061":2}}}]}]}`,
			},
			{
				name: "duplicate_key_in_parameters_json_schema",
				in:   `{"tools":[{"function_declarations":[{"name":"f","parameters_json_schema":{"type":"object","properties":{"x":{"type":"string"},"x":{"type":"integer"}}}}]}]}`,
			},
			{
				name: "duplicate_key_in_response",
				in:   `{"contents":[{"role":"user","parts":[{"function_response":{"name":"f","response":{"output":"a","output":"b"}}}]}]}`,
			},
			{
				name: "nested_array_duplicate_key_in_labels",
				in:   `{"max_output_tokens":1,"labels":{"arr":[{"k":1,"k":2}]}}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(tc.in)
				got := GeminiCamel(raw)
				want := geminiCamelSlow(raw)
				gotCount := countRawJSONObjectMembers(t, got)
				wantCount := countRawJSONObjectMembers(t, want)
				if gotCount != wantCount {
					t.Fatalf("raw object member count mismatch: got=%d (%s), want=%d (%s)", gotCount, got, wantCount, want)
				}
				gv, _ := decodeJSONUseNumber(t, got)
				wv, _ := decodeJSONUseNumber(t, want)
				if !reflect.DeepEqual(gv, wv) {
					t.Fatalf("decoded mismatch:\n got:  %s\n want: %s", got, want)
				}
			})
		}
	})

	t.Run("sf5_duplicate_keys_in_geminiOpenAPIToJSONSchema_deduplicated", func(t *testing.T) {
		cases := []struct {
			name string
			in   string
		}{
			{
				name: "duplicate_root_key",
				in:   `{"type":"object","type":"object"}`,
			},
			{
				name: "duplicate_property_key",
				in:   `{"type":"object","properties":{"x":{"type":"string"},"x":{"type":"integer"}}}`,
			},
			{
				name: "escaped_duplicate_property_key",
				in:   `{"type":"object","properties":{"x":{"type":"string"},"\u0078":{"type":"integer"}}}`,
			},
			{
				name: "duplicate_key_in_default_object",
				in:   `{"type":"object","default":{"a":1,"a":2}}`,
			},
			{
				name: "escaped_duplicate_key_in_default_object",
				in:   `{"type":"object","default":{"a":1,"\u0061":2}}`,
			},
			{
				name: "duplicate_key_in_const_array_element",
				in:   `{"type":"object","const":[{"k":1,"k":2}]}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := json.RawMessage(tc.in)
				got := geminiOpenAPIToJSONSchema(raw)
				want := geminiOpenAPIToJSONSchemaSlow(raw)
				gotCount := countRawJSONObjectMembers(t, got)
				wantCount := countRawJSONObjectMembers(t, want)
				if gotCount != wantCount {
					t.Fatalf("raw object member count mismatch: got=%d (%s), want=%d (%s)", gotCount, got, wantCount, want)
				}
				gv, _ := decodeJSONUseNumber(t, got)
				wv, _ := decodeJSONUseNumber(t, want)
				if !reflect.DeepEqual(gv, wv) {
					t.Fatalf("decoded mismatch:\n got:  %s\n want: %s", got, want)
				}
			})
		}
	})
}
