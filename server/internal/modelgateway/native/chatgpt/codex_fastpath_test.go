package chatgpt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func applyHeadersSlowReference(h http.Header, body []byte, isResponses bool) {
	h.Del("session_id")
	h.Del("conversation_id")
	var v struct {
		Key string `json:"prompt_cache_key"`
	}
	if json.Unmarshal(body, &v) == nil && v.Key != "" {
		h.Set("session-id", v.Key)
		h.Set("thread-id", v.Key)
	}
	if isResponses {
		h.Del(RoutingHintHeader)
		if h.Get("X-Codex-Guardian") == "reviewer" {
			return
		}
		var fields struct {
			Model       string `json:"model"`
			ServiceTier string `json:"service_tier"`
		}
		if json.Unmarshal(body, &fields) != nil || fields.Model == "" {
			return
		}
		val := "model=" + fields.Model
		if fields.ServiceTier != "" {
			val += ";tier=" + fields.ServiceTier
		}
		for i := 0; i < len(val); i++ {
			if val[i] < 0x20 || val[i] > 0x7e {
				return
			}
		}
		h.Set(RoutingHintHeader, val)
	}
}

func TestCodexHeaderExtractionBoundaryMatrixParity(t *testing.T) {
	big2MB := buildBenchCodexBody(2 << 20)
	cases := []struct {
		name     string
		body     []byte
		guardian string
	}{
		{"normal_all_fields", []byte(`{"model":"gpt-6.2-sol","service_tier":"priority","prompt_cache_key":"key-123"}`), ""},
		{"missing_service_tier", []byte(`{"model":"gpt-5.4","prompt_cache_key":"key-123"}`), ""},
		{"missing_model", []byte(`{"service_tier":"priority","prompt_cache_key":"key-123"}`), ""},
		{"missing_all", []byte(`{"input":"hello"}`), ""},
		{"null_fields", []byte(`{"model":null,"service_tier":null,"prompt_cache_key":null}`), ""},
		{"escaped_keys", []byte(`{"\u006dodel":"gpt-5.4","\u0073ervice_tier":"priority","\u0070rompt_cache_key":"k-esc"}`), ""},
		{"escaped_values", []byte(`{"model":"gpt-\u0035.4","service_tier":"priority","prompt_cache_key":"k-\u0031"}`), ""},
		{"case_folded_keys", []byte(`{"MODEL":"gpt-fold","Service_Tier":"priority","PROMPT_CACHE_KEY":"k-fold"}`), ""},
		{"duplicate_keys_last_wins", []byte(`{"model":"m1","model":"m2","service_tier":"t1","service_tier":"t2","prompt_cache_key":"k1","prompt_cache_key":"k2"}`), ""},
		{"duplicate_key_then_null_preserves_value", []byte(`{"model":"gpt-5.4","model":null,"service_tier":"priority","service_tier":null,"prompt_cache_key":"k-keep","prompt_cache_key":null}`), ""},
		{"model_non_string_still_sets_session", []byte(`{"model":123,"prompt_cache_key":"k-still"}`), ""},
		{"tier_non_string_drops_routing_hint", []byte(`{"model":"gpt-5.4","service_tier":123,"prompt_cache_key":"k-ok"}`), ""},
		{"key_non_string_still_sets_routing_hint", []byte(`{"model":"gpt-5.4","service_tier":"priority","prompt_cache_key":999}`), ""},
		{"unicode_non_ascii_model_rejected_by_hint", []byte(`{"model":"gpt-🚀","prompt_cache_key":"k-u"}`), ""},
		{"control_char_in_model_rejected_by_hint", []byte(`{"model":"gpt\n5.4","prompt_cache_key":"k-c"}`), ""},
		{"guardian_reviewer_skips_routing_hint", []byte(`{"model":"gpt-5.4","service_tier":"priority","prompt_cache_key":"k-g"}`), "reviewer"},
		{"malformed_json", []byte(`{"model":"gpt-5.4"`), ""},
		{"non_object_json", []byte(`["gpt-5.4"]`), ""},
		{"large_2mb_body", big2MB, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			incoming := http.Header{}
			if tc.guardian != "" {
				incoming.Set("X-Codex-Guardian", tc.guardian)
			}
			got := http.Header{"Session_id": {"old"}, "Conversation_id": {"old"}, RoutingHintHeader: {"stale"}}
			ApplyRequestHeaders(got, "tok", "acct", tc.body, incoming, true)

			want := http.Header{"Session_id": {"old"}, "Conversation_id": {"old"}, RoutingHintHeader: {"stale"}}
			if tc.guardian != "" {
				want.Set("X-Codex-Guardian", tc.guardian)
			}
			applyHeadersSlowReference(want, tc.body, true)

			for _, hdr := range []string{"session-id", "thread-id", "session_id", "conversation_id", RoutingHintHeader} {
				if got.Get(hdr) != want.Get(hdr) {
					t.Fatalf("header %q = %q, want %q", hdr, got.Get(hdr), want.Get(hdr))
				}
			}

			gotHint := http.Header{RoutingHintHeader: {"stale"}}
			if tc.guardian != "" {
				gotHint.Set("X-Codex-Guardian", tc.guardian)
			}
			metaHint, _, okHint := extractCodexHeaderMeta(tc.body, false, true)
			applyRoutingHintValues(gotHint, metaHint.Model, metaHint.ServiceTier, okHint)
			if gotHint.Get(RoutingHintHeader) != want.Get(RoutingHintHeader) {
				t.Fatalf("applyRoutingHintValues = %q, want %q", gotHint.Get(RoutingHintHeader), want.Get(RoutingHintHeader))
			}
		})
	}
}

func TestRewriteResponsesBodyWithMetaMatchesApplyRequestHeaders(t *testing.T) {
	cases := []struct {
		name          string
		raw           string
		modelOverride string
	}{
		{"normal_fast_tier", `{"model":"gpt-6.2-sol","service_tier":"fast","input":"hello world"}`, ""},
		{"uppercase_keys", `{"MODEL":"gpt-6.2-sol","SERVICE_TIER":"priority","PROMPT_CACHE_KEY":"k-up","input":"hello"}`, ""},
		{"mixed_case_conflict", `{"model":"gpt-5.4","MODEL":"gpt-6.2-sol","Service_Tier":"priority","input":"hello"}`, ""},
		{"mixed_case_with_override", `{"MODEL":"gpt-5.4","PROMPT_CACHE_KEY":"k-ov","input":"hello"}`, "gpt-6.2-sol"},
		{"non_string_model", `{"model":123,"prompt_cache_key":"k-num","input":"hello"}`, ""},
		{"non_string_prompt_cache_key", `{"model":"gpt-5.4","prompt_cache_key":999,"input":"hello"}`, ""},
		{"invalid_json_passthrough", `{broken`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rewritten, meta, ok := RewriteResponsesBodyWithMeta([]byte(tc.raw), tc.modelOverride)
			hSub := http.Header{}
			if ok {
				ApplyRequestHeadersWithMeta(hSub, "tok_1", "acct_1", true, meta, nil, true)
			} else {
				ApplyRequestHeaders(hSub, "tok_1", "acct_1", rewritten, nil, true)
			}
			hScan := http.Header{}
			ApplyRequestHeaders(hScan, "tok_1", "acct_1", rewritten, nil, true)

			for _, k := range []string{"session-id", "thread-id", RoutingHintHeader, "Authorization", "chatgpt-account-id", "Accept"} {
				if hSub.Get(k) != hScan.Get(k) {
					t.Fatalf("header %q mismatch (ok=%v): sub=%q scan=%q", k, ok, hSub.Get(k), hScan.Get(k))
				}
			}
		})
	}
}

func TestCodexRewriteFastVsSlowDifferentialParity(t *testing.T) {
	longID := strings.Repeat("call_long_id_", 8)
	veryLongBadName := strings.Repeat("bad:tool name/", 6)
	manyProps := `{"a":{"type":"string"},"b":{"type":"string"},"c":{"type":"string"},"d":{"type":"string"},"e":{"type":"string"},"f":{"type":"string"},"g":{"type":"string"},"h":{"type":"string"},"i":{"type":"string"}}`
	manyReqAll := `["a","b","c","d","e","f","g","h","i"]`
	manyReqMissing := `["a","b","c","d","e","f","g","h"]`

	cases := []struct {
		name          string
		raw           string
		modelOverride string
	}{
		{
			name: "full_gpt62_oneof_orphan_longid_badname_websearch_ultra",
			raw: `{
				"model": "gpt-6.2-sol",
				"instructions": "Be terse.",
				"temperature": 0.4,
				"max_output_tokens": 500,
				"previous_response_id": "resp_prev",
				"user": "u1",
				"safety_identifier": "s1",
				"prompt_cache_options": {"mode": "explicit"},
				"service_tier": "fast",
				"stream": false,
				"input": [
					{"type": "message", "role": "system", "id": "msg_1", "status": "completed", "content": [{"type": "input_text", "text": "sys"}]},
					{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
					{"type": "item_reference", "id": "ref_1"},
					{"type": "function_call", "call_id": "` + longID + `", "name": "` + veryLongBadName + `", "arguments": "{}"},
					{"type": "function_call_output", "call_id": "` + longID + `", "output": "ok"},
					{"type": "function_call_output", "call_id": "", "id": "keep_empty", "output": "empty_cid"},
					{"type": "function_call_output", "call_id": null, "id": "keep_null", "output": "null_cid"},
					{"type": "function_call_output", "call_id": 123, "name": "numcid", "output": "num_cid"},
					{"type": "function_call_output", "call_id": "orphan_1", "name": "shell", "output": "done"},
					{"type": "local_shell_call", "call_id": "sh_1", "action": {}},
					{"type": "function_call_output", "call_id": "sh_1", "output": "shell_ok"},
					{"type": "custom_tool_call", "call_id": "ct_1", "name": "", "input": "patch"},
					{"type": "web_search_call", "status": "completed"}
				],
				"tools": [
					{"type": "function", "name": "` + veryLongBadName + `", "strict": true, "parameters": {"type": "object", "properties": {"x": {"oneOf": [{"type": "string"}, {"oneOf": [{"type": "number"}, {"type": "boolean"}]}]}}, "required": ["x"], "additionalProperties": false}},
					{"type": "function", "name": "oneof_and_anyof", "strict": true, "parameters": {"type": "object", "oneOf": [{"type": "string"}], "anyOf": [{"type": "number"}], "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": false}},
					{"type": "function", "name": "oneof_with_allof", "strict": true, "parameters": {"type": "object", "properties": {"x": {"oneOf": [{"type": "string"}]}, "y": {"allOf": [{"type": "string"}]}}, "required": ["x", "y"], "additionalProperties": false}},
					{"type": "function", "name": "lookaround_pat", "strict": true, "parameters": {"type": "object", "properties": {"x": {"type": "string", "pattern": "(?=abc)"}}, "required": ["x"], "additionalProperties": false}},
					{"type": "function", "name": "many_props_valid", "strict": true, "parameters": {"type": "object", "properties": ` + manyProps + `, "required": ` + manyReqAll + `, "additionalProperties": false}},
					{"type": "function", "name": "many_props_missing_req", "strict": true, "parameters": {"type": "object", "properties": ` + manyProps + `, "required": ` + manyReqMissing + `, "additionalProperties": false}},
					{"type": "function", "name": "missing_strict", "parameters": {"type": "object"}},
					{"type": "function", "name": "strict_false", "strict": false, "parameters": {"type": "object", "allOf": []}},
					{"type": "namespace", "name": "ns1", "tools": [{"type": "function", "name": "bad:ns", "strict": true, "parameters": {"type": "object", "properties": {"k": {"oneOf": [{"type": "string"}]}}, "required": ["k"], "additionalProperties": false}}]}
				],
				"tool_choice": {"type": "allowed_tools", "mode": "auto", "tools": [{"type": "function", "name": "` + veryLongBadName + `"}]},
				"reasoning": {"effort": "ultra"}
			}`,
		},
		{
			name: "codex_own_body_preserves_ids_and_reasoning_encrypted",
			raw: `{
				"model": "gpt-5.4",
				"client_metadata": {"x-codex-installation-id": "inst_1"},
				"input": [
					{"id": "m1", "type": "message", "role": "user", "status": "completed", "content": [{"type": "input_text", "text": "hello"}]},
					{"id": "r1", "type": "reasoning", "encrypted_content": "enc_data", "summary": []},
					{"id": "r2", "type": "reasoning", "summary": []}
				],
				"reasoning": {"effort": "none"},
				"include": ["reasoning.encrypted_content"]
			}`,
		},
		{
			name: "lite_mode_all_turns_web_search_without_tools_sets_tool_choice_none",
			raw: `{
				"model": "gpt-6.2-sol",
				"reasoning": {"context": "all_turns", "effort": "medium"},
				"input": [
					{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "search"}]},
					{"type": "web_search_call", "status": "completed"}
				]
			}`,
		},
		{
			name: "additional_tools_appends_cached_search",
			raw: `{
				"model": "gpt-5.4",
				"input": [
					{"type": "additional_tools", "role": "developer", "tools": [{"type": "function", "name": "bad:name", "strict": true, "parameters": {"type": "object", "properties": {}, "additionalProperties": false}}]},
					{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "search"}]},
					{"type": "web_search_call", "status": "completed"}
				]
			}`,
		},
		{
			name: "string_input_and_model_override_and_invalid_tier",
			raw: `{
				"model": 123,
				"service_tier": "invalid_tier",
				"prompt_cache_key": 999,
				"input": "hello world",
				"tool_choice": ""
			}`,
			modelOverride: "gpt-6.2-sol",
		},
		{
			name: "instructions_matching_default_first_line_kept_as_instructions_on_gpt54",
			raw: `{
				"model": "gpt-5.4",
				"instructions": "` + DefaultInstructions + `\nExtra line.",
				"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}]
			}`,
		},
		{
			name: "escaped_and_case_conflict_keys_fallback",
			raw: `{
				"\u006dodel": "gpt-5.4",
				"MODEL": "gpt-6.2-sol",
				"input": "hi"
			}`,
		},
		{
			name: "invalid_json_passthrough",
			raw:  `{broken`,
		},
	}

	decodeAny := func(t *testing.T, b []byte) (any, bool) {
		t.Helper()
		var v any
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		return v, true
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for pass := range 2 {
				gotOut, gotMeta, gotOK := RewriteResponsesBodyWithMeta([]byte(tc.raw), tc.modelOverride)
				wantOut, wantMeta, wantOK := rewriteResponsesBodySlow([]byte(tc.raw), tc.modelOverride)
				if gotOK != wantOK || gotMeta != wantMeta {
					t.Fatalf("pass %d: meta mismatch: got=(%+v, %v) want=(%+v, %v)", pass, gotMeta, gotOK, wantMeta, wantOK)
				}
				gv, gValid := decodeAny(t, gotOut)
				wv, wValid := decodeAny(t, wantOut)
				if gValid != wValid {
					t.Fatalf("pass %d: JSON validity mismatch: got=%v want=%v\ngot=%s\nwant=%s", pass, gValid, wValid, gotOut, wantOut)
				}
				if !gValid {
					if string(gotOut) != string(wantOut) {
						t.Fatalf("pass %d: invalid JSON passthrough diverged", pass)
					}
					continue
				}
				if !reflect.DeepEqual(gv, wv) {
					t.Fatalf("pass %d: semantic mismatch:\n got=%s\nwant=%s", pass, gotOut, wantOut)
				}
			}
		})
	}

	t.Run("concurrent_warm_and_cold_cache_race_free", func(t *testing.T) {
		warm := buildBenchCodexBodyWith100Tools(10, 20, 777)
		wantOut, wantMeta, wantOK := rewriteResponsesBodySlow(warm, "")
		wv, _ := decodeAny(t, wantOut)
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 10 {
					body := warm
					if i%3 == 0 {
						body = buildBenchCodexBodyWith100Tools(4, 5, 1000+id*100+i)
					}
					out, meta, ok := RewriteResponsesBodyWithMeta(body, "")
					if !ok || len(out) == 0 {
						t.Errorf("goroutine %d iter %d failed", id, i)
						return
					}
					if i%3 != 0 {
						if meta != wantMeta || ok != wantOK {
							t.Errorf("meta mismatch: %+v vs %+v", meta, wantMeta)
							return
						}
						gv, gValid := decodeAny(t, out)
						if !gValid || !reflect.DeepEqual(gv, wv) {
							t.Errorf("warm output mismatch")
							return
						}
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

func TestCodexGlobalCachesRetainZeroTenantPayloadBytes(t *testing.T) {
	entryType := reflect.TypeOf(codexToolCacheEntry{})
	var assertNoStringOrBytes func(typ reflect.Type, path string)
	assertNoStringOrBytes = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.String:
			t.Fatalf("codexToolCacheEntry retains string field at %s", path)
		case reflect.Slice:
			if typ.Elem().Kind() == reflect.Uint8 {
				t.Fatalf("codexToolCacheEntry retains []byte field at %s", path)
			}
			assertNoStringOrBytes(typ.Elem(), path+"[]")
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				assertNoStringOrBytes(f.Type, path+"."+f.Name)
			}
		case reflect.Pointer:
			assertNoStringOrBytes(typ.Elem(), "*"+path)
		case reflect.Map:
			assertNoStringOrBytes(typ.Key(), path+".key")
			assertNoStringOrBytes(typ.Elem(), path+".val")
		}
	}
	assertNoStringOrBytes(entryType, "codexToolCacheEntry")

	const sentinel = "TENANT_SECRET_DESC_XYZ_987654"
	raw := []byte(`{
		"model": "gpt-6.2-sol",
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}],
		"tools": [
			{"type": "function", "name": "cache_oneof", "description": "` + sentinel + `_oneof", "strict": true, "parameters": {"type": "object", "additionalProperties": false, "required": ["x"], "properties": {"x": {"oneOf": [{"type": "string"}, {"type": "integer"}]}}}},
			{"type": "function", "name": "cache_missing_strict", "description": "` + sentinel + `_missing", "parameters": {"type": "object"}},
			{"type": "function", "name": "cache_bad_strict", "description": "` + sentinel + `_bad", "strict": true, "parameters": {"type": "object", "allOf": [{"type": "string"}]}},
			{"type": "function", "name": "cache_unchanged", "description": "` + sentinel + `_unchanged", "strict": false, "parameters": {"type": "object"}},
			{"type": "function", "name": "bad:tool ` + sentinel + `", "description": "` + sentinel + `_badname", "strict": true, "parameters": {"type": "object", "additionalProperties": false, "required": ["a"], "properties": {"a": {"type": "string"}}}},
			{"type": "namespace", "name": "ns_sentinel", "tools": [{"type": "function", "name": "ns_fn", "description": "` + sentinel + `_ns", "strict": true, "parameters": {"type": "object", "additionalProperties": false, "required": ["a"], "properties": {"a": {"oneOf": [{"type": "string"}]}}}}]}
		]
	}`)

	for pass := range 2 {
		got, gotMeta, gotOK := RewriteResponsesBodyWithMeta(raw, "")
		want, wantMeta, wantOK := rewriteResponsesBodySlow(raw, "")
		if gotOK != wantOK || gotMeta != wantMeta {
			t.Fatalf("pass %d: meta mismatch got=(%+v,%v) want=(%+v,%v)", pass, gotMeta, gotOK, wantMeta, wantOK)
		}
		var gv, wv any
		if err := json.Unmarshal(got, &gv); err != nil {
			t.Fatalf("pass %d: invalid got JSON: %v", pass, err)
		}
		if err := json.Unmarshal(want, &wv); err != nil {
			t.Fatalf("pass %d: invalid want JSON: %v", pass, err)
		}
		if !reflect.DeepEqual(gv, wv) {
			t.Fatalf("pass %d: semantic mismatch:\n got=%s\nwant=%s", pass, got, want)
		}
	}

	checkCache := func(name string, c *codexToolCache) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		for _, e := range c.entries {
			dumped := fmt.Sprintf("%#v", e)
			if strings.Contains(dumped, sentinel) {
				t.Fatalf("%s retained sentinel string in entry: %s", name, dumped)
			}
		}
	}
	checkCache("globalCodexToolCache", globalCodexToolCache)
	checkCache("globalCodexToolsArrayCache", globalCodexToolsArrayCache)
}

func TestCodexUnicodeFoldedHeaderConflictsParity(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "literal_kelvin_prompt_cache_key",
			raw:  `{"model":"gpt-5.4","prompt_cache_key":"k1","prompt_cache_` + "\u212a" + `ey":"k2","input":"hi"}`,
		},
		{
			name: "escaped_kelvin_prompt_cache_key",
			raw:  `{"model":"gpt-5.4","prompt_cache_key":"k1","prompt_cache_\u212aey":"k2","input":"hi"}`,
		},
		{
			name: "literal_long_s_service_tier",
			raw:  `{"model":"gpt-5.4","service_tier":"priority","` + "\u017f" + `ervice_tier":"priority","input":"hi"}`,
		},
		{
			name: "escaped_long_s_service_tier",
			raw:  `{"model":"gpt-5.4","service_tier":"priority","\u017fervice_tier":"priority","input":"hi"}`,
		},
		{
			name: "literal_kelvin_without_canonical_key",
			raw:  `{"model":"gpt-5.4","prompt_cache_` + "\u212a" + `ey":"k2","input":"hi"}`,
		},
		{
			name: "literal_long_s_without_canonical_tier",
			raw:  `{"model":"gpt-5.4","` + "\u017f" + `ervice_tier":"priority","input":"hi"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotOut, gotMeta, gotOK := RewriteResponsesBodyWithMeta([]byte(tc.raw), "")
			wantOut, wantMeta, wantOK := rewriteResponsesBodySlow([]byte(tc.raw), "")
			if gotOK != wantOK || gotMeta != wantMeta {
				t.Fatalf("meta mismatch: got=(%+v, %v) want=(%+v, %v)", gotMeta, gotOK, wantMeta, wantOK)
			}
			if gotOK {
				t.Fatalf("expected metaOK=false on unicode-folded header conflict, got true")
			}
			var gv, wv any
			if err := json.Unmarshal(gotOut, &gv); err != nil {
				t.Fatalf("invalid got JSON: %v", err)
			}
			if err := json.Unmarshal(wantOut, &wv); err != nil {
				t.Fatalf("invalid want JSON: %v", err)
			}
			if !reflect.DeepEqual(gv, wv) {
				t.Fatalf("semantic mismatch:\n got=%s\nwant=%s", gotOut, wantOut)
			}
			hGot := http.Header{}
			ApplyRequestHeaders(hGot, "tok", "acct", gotOut, nil, true)
			hWant := http.Header{}
			ApplyRequestHeaders(hWant, "tok", "acct", wantOut, nil, true)
			for _, hdr := range []string{"session-id", "thread-id", RoutingHintHeader} {
				if hGot.Get(hdr) != hWant.Get(hdr) {
					t.Fatalf("header %q mismatch: got=%q want=%q", hdr, hGot.Get(hdr), hWant.Get(hdr))
				}
			}
		})
	}
}

func TestCodexWideSchemaParity(t *testing.T) {
	buildWide := func(propCount int, dropLastReq bool, addDupProp bool) []byte {
		var b bytes.Buffer
		b.WriteString(`{"model":"gpt-6.2-sol","prompt_cache_key":"01234567-89ab-cdef-0123-456789abcdef","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[{"type":"function","name":"wide_tool","strict":true,"parameters":{"type":"object","additionalProperties":false,"properties":{`)
		for i := range propCount {
			if i > 0 {
				b.WriteByte(',')
			}
			if i == propCount-1 {
				fmt.Fprintf(&b, `"p_%04d":{"oneOf":[{"type":"string"},{"type":"integer"}]}`, i)
			} else {
				fmt.Fprintf(&b, `"p_%04d":{"type":"string"}`, i)
			}
		}
		if addDupProp {
			b.WriteString(`,"p_0000":{"type":"integer"}`)
		}
		b.WriteString(`},"required":[`)
		reqLimit := propCount
		if dropLastReq {
			reqLimit--
		}
		for i := range reqLimit {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"p_%04d"`, i)
		}
		b.WriteString(`]}}],"stream":false}`)
		return b.Bytes()
	}

	for _, tc := range []struct {
		name        string
		dropLastReq bool
		addDupProp  bool
	}{
		{"valid_2000_props_with_oneOf", false, false},
		{"missing_required_2000_props", true, false},
		{"duplicate_prop_key_2000_props", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildWide(2000, tc.dropLastReq, tc.addDupProp)
			got, gotMeta, gotOK := RewriteResponsesBodyWithMeta(raw, "")
			want, wantMeta, wantOK := rewriteResponsesBodySlow(raw, "")
			if gotOK != wantOK || gotMeta != wantMeta {
				t.Fatalf("meta mismatch: got=(%+v,%v) want=(%+v,%v)", gotMeta, gotOK, wantMeta, wantOK)
			}
			var gv, wv any
			if err := json.Unmarshal(got, &gv); err != nil {
				t.Fatalf("invalid got JSON: %v", err)
			}
			if err := json.Unmarshal(want, &wv); err != nil {
				t.Fatalf("invalid want JSON: %v", err)
			}
			if !reflect.DeepEqual(gv, wv) {
				t.Fatalf("wide schema parity mismatch")
			}
		})
	}
}

func TestCodexNestedOneOfEditOrderingColdAndWarm(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "child_oneof_before_parent_oneof_with_subsequent_tools",
			raw: `{
				"model": "gpt-6.2-sol",
				"prompt_cache_key": "01234567-89ab-cdef-0123-456789abcdef",
				"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}],
				"tools": [
					{
						"type": "function",
						"name": "child_before_parent_oneof",
						"strict": true,
						"parameters": {
							"type": "object",
							"additionalProperties": false,
							"properties": {
								"a": {"oneOf": [{"type": "string"}, {"type": "integer"}]},
								"b": {"type": "array", "items": {"oneOf": [{"type": "boolean"}, {"type": "number"}]}}
							},
							"required": ["a", "b"],
							"oneOf": [
								{"type": "object", "additionalProperties": false, "properties": {"a": {"type": "string"}, "b": {"type": "array", "items": {"type": "boolean"}}}, "required": ["a", "b"]}
							]
						}
					},
					{
						"type": "function",
						"name": "second_tool_oneof",
						"strict": true,
						"parameters": {
							"type": "object",
							"additionalProperties": false,
							"properties": {"x": {"oneOf": [{"type": "string"}, {"type": "null"}]}},
							"required": ["x"]
						}
					},
					{
						"type": "function",
						"name": "third_tool_missing_strict",
						"parameters": {"type": "object"}
					},
					{
						"type": "function",
						"name": "fourth_tool_bad_strict",
						"strict": true,
						"parameters": {"type": "object", "allOf": [{"type": "string"}]}
					}
				],
				"stream": false
			}`,
		},
		{
			name: "parent_oneof_before_child_oneof_with_subsequent_tools",
			raw: `{
				"model": "gpt-6.2-sol",
				"prompt_cache_key": "01234567-89ab-cdef-0123-456789abcdef",
				"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}],
				"tools": [
					{
						"type": "function",
						"name": "parent_before_child_oneof",
						"strict": true,
						"parameters": {
							"oneOf": [
								{"type": "object", "additionalProperties": false, "properties": {"a": {"type": "string"}}, "required": ["a"]}
							],
							"type": "object",
							"additionalProperties": false,
							"properties": {
								"a": {"oneOf": [{"type": "string"}, {"type": "integer"}]}
							},
							"required": ["a"]
						}
					},
					{
						"type": "function",
						"name": "second_tool_oneof_b",
						"strict": true,
						"parameters": {
							"type": "object",
							"additionalProperties": false,
							"properties": {"y": {"oneOf": [{"type": "string"}, {"type": "integer"}]}},
							"required": ["y"]
						}
					},
					{
						"type": "function",
						"name": "third_tool_missing_strict_b",
						"parameters": {"type": "object"}
					}
				],
				"stream": false
			}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantOut, wantMeta, wantOK := rewriteResponsesBodySlow([]byte(tc.raw), "")
			var wv any
			if err := json.Unmarshal(wantOut, &wv); err != nil {
				t.Fatalf("slow invalid JSON: %v", err)
			}
			for pass := range 2 {
				gotOut, gotMeta, gotOK := RewriteResponsesBodyWithMeta([]byte(tc.raw), "")
				if gotOK != wantOK || gotMeta != wantMeta {
					t.Fatalf("pass %d: meta mismatch: got=(%+v,%v) want=(%+v,%v)", pass, gotMeta, gotOK, wantMeta, wantOK)
				}
				if bytes.Contains(gotOut, []byte(`"oneOf"`)) {
					t.Fatalf("pass %d: unrewritten oneOf remained in output: %s", pass, gotOut)
				}
				var gv any
				if err := json.Unmarshal(gotOut, &gv); err != nil {
					t.Fatalf("pass %d: invalid got JSON: %v", pass, err)
				}
				if !reflect.DeepEqual(gv, wv) {
					t.Fatalf("pass %d: semantic mismatch:\n got=%s\nwant=%s", pass, gotOut, wantOut)
				}
			}
		})
	}
}
