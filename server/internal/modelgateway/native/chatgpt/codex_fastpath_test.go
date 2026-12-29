package chatgpt

import (
	"encoding/json"
	"net/http"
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
