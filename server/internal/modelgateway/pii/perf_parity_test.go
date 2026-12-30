package pii

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
	"unsafe"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestSSEPayloadMayNeedRestoreBoundaryMatrix(t *testing.T) {
	pad := strings.Repeat("a", 600)

	mustTrigger := []struct {
		name    string
		payload string
	}{
		{"trailing_1_underscore", `{"delta":{"text":"hello _"}}`},
		{"trailing_2_underscores", `{"delta":{"text":"hello __"}}`},
		{"trailing_3_underscores", `{"delta":{"text":"hello ___"}}`},
		{"trailing___O", `{"delta":{"text":"hello __O"}}`},
		{"trailing___OG", `{"delta":{"text":"hello __OG"}}`},
		{"trailing___OG_", `{"delta":{"text":"hello __OG_"}}`},
		{"trailing___OG_P", `{"delta":{"text":"hello __OG_P"}}`},
		{"trailing___OG_PI", `{"delta":{"text":"hello __OG_PI"}}`},
		{"trailing___OG_PII", `{"delta":{"text":"hello __OG_PII"}}`},
		{"full_prefix_mid_string", `{"delta":{"text":"hi __OG_PII_EMAIL_0123456789ab__ end"}}`},
		{"triple_underscore_before_prefix", `{"delta":{"text":"hi ___OG_PII_EMAIL_0123456789ab__ end"}}`},
		{"fake_prefix_then_trailing_2_underscores", `{"delta":{"text":"__OG___"}}`},
		{"dunder_then_trailing_underscore", `{"delta":{"text":"__foo_"}}`},
		{"escape_underscore_lower", `{"delta":{"text":"a \u005f b"}}`},
		{"escape_underscore_upper", `{"delta":{"text":"a \u005F b"}}`},
		{"escape_O_lower", `{"delta":{"text":"a \u004f b"}}`},
		{"escape_O_upper", `{"delta":{"text":"a \u004F b"}}`},
		{"escape_G", `{"delta":{"text":"a \u0047 b"}}`},
		{"escape_P", `{"delta":{"text":"a \u0050 b"}}`},
		{"escape_I", `{"delta":{"text":"a \u0049 b"}}`},
		{"escaped_backslash_then_escape_underscore", `{"delta":{"text":"a \\\u005f b"}}`},
		{"html_escape_then_underscore_escape", `{"delta":{"text":"a \u003c b \u005f c"}}`},
		{"long_payload_escape_underscore", `{"delta":{"text":"` + pad + `\u005f"}}`},
		{"long_payload_escaped_backslash_then_escape", `{"delta":{"text":"` + pad + `\\\u004f"}}`},
	}
	for _, tc := range mustTrigger {
		if !ssePayloadMayNeedRestore([]byte(tc.payload)) {
			t.Errorf("%s: ssePayloadMayNeedRestore(%s) = false, want true", tc.name, tc.payload)
		}
	}

	mustSkip := []struct {
		name    string
		payload string
	}{
		{"python_dunder_init", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"def __init__(self, x): "}}`},
		{"js_dunder_proto", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"obj.__proto__ = null; "}}`},
		{"markdown_bold_and_name", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"**__bold__** and __name__ == '__main__' "}}`},
		{"node_dirname", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"const __dirname = '/app'; "}}`},
		{"go_json_html_escapes", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"if a \u003c b \u0026\u0026 c \u003e d { "}}`},
		{"cjk_unicode_escape", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello \u4e2d\u6587 world"}}`},
		{"escaped_quote_after_underscore", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"foo_\"bar\""}}`},
		{"escaped_quote_after_dunder", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"foo__\"bar\""}}`},
		{"literal_backslash_u005f_short", `{"delta":{"text":"literal \\u005f not escape"}}`},
		{"literal_double_backslash_u005f_short", `{"delta":{"text":"literal \\\\u005f not escape"}}`},
		{"literal_backslash_u005f_long", `{"delta":{"text":"` + pad + ` \\u005f not escape"}}`},
		{"literal_double_backslash_u005f_long", `{"delta":{"text":"` + pad + ` \\\\u005f not escape"}}`},
		{"prefix_O_not_at_end", `{"delta":{"text":"__Options and __OG_other"}}`},
	}
	for _, tc := range mustSkip {
		if ssePayloadMayNeedRestore([]byte(tc.payload)) {
			t.Errorf("%s: ssePayloadMayNeedRestore(%s) = true, want false (fast path should apply)", tc.name, tc.payload)
		}
	}
}

func TestCodingSSESplitAndEscapedPlaceholderZeroFalseNegatives(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_sse_code_zfn")
	defer sess.Clear()
	tok, _ := MaskText("alice@corp.example", sess)

	for splitAt := 1; splitAt < len(tok); splitAt++ {
		t.Run(fmt.Sprintf("anthropic_split_at_%d", splitAt), func(t *testing.T) {
			rec := httptest.NewRecorder()
			rw := NewResponseWriter(rec, wire.Anthropic, sess)
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(http.StatusOK)

			chunks := []string{
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"def __init__(self): a \\u003c b \"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"email=" + tok[:splitAt] + "\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tok[splitAt:] + " obj.__proto__\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for i, ch := range chunks {
				if _, err := rw.Write([]byte(ch)); err != nil {
					t.Fatal(err)
				}
				if i == 1 && len(rw.streams) != 0 {
					t.Fatalf("clean coding chunk unexpectedly created held stream")
				}
			}
			if err := rw.Finish(); err != nil {
				t.Fatal(err)
			}
			var gotText strings.Builder
			if err := wire.ReadSSE(strings.NewReader(rec.Body.String()), func(_, data string) error {
				var m map[string]any
				if err := json.Unmarshal([]byte(data), &m); err != nil {
					return err
				}
				if m["type"] == "content_block_delta" {
					gotText.WriteString(m["delta"].(map[string]any)["text"].(string))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			want := "def __init__(self): a < b email=alice@corp.example obj.__proto__"
			if gotText.String() != want {
				t.Fatalf("splitAt=%d: got %q, want %q", splitAt, gotText.String(), want)
			}
		})
	}

	escapedCases := []struct {
		name  string
		part1 string
		part2 string
	}{
		{"u005f_first_underscore_split", `def __init__ \u005f`, tok[1:]},
		{"u005F_second_underscore_split", `_\u005F`, tok[2:]},
		{"u004f_O_split", `__\u004f`, tok[3:]},
		{"u0047_G_split", `__O\u0047`, tok[4:]},
		{"u0050_P_split", `__OG_\u0050`, tok[6:]},
		{"u0049_I_split", `__OG_P\u0049`, tok[7:]},
		{"u004F_full_single_chunk", `code \u003c __\u004fG_PII_` + tok[9:], ` done`},
		{"u005f_full_single_chunk", `code \u005f` + tok[1:], ` done`},
	}
	for _, tc := range escapedCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rw := NewResponseWriter(rec, wire.Anthropic, sess)
			rw.Header().Set("Content-Type", "text/event-stream")
			rw.WriteHeader(http.StatusOK)
			chunks := []string{
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tc.part1 + "\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tc.part2 + "\"}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for _, ch := range chunks {
				if _, err := rw.Write([]byte(ch)); err != nil {
					t.Fatal(err)
				}
			}
			if err := rw.Finish(); err != nil {
				t.Fatal(err)
			}
			out := rec.Body.String()
			if strings.Contains(out, placeholderPrefix) || !strings.Contains(out, "alice@corp.example") {
				t.Fatalf("%s: failed to restore escaped placeholder: %s", tc.name, out)
			}
		})
	}

	t.Run("unclosed_8byte_prefix_adjacent_to_real_placeholder", func(t *testing.T) {
		in := "trailing __OG_PII" + tok + " end"
		want := "trailing __OG_PIIalice@corp.example end"
		if got := RestoreText(in, sess); got != want {
			t.Fatalf("RestoreText(%q) = %q, want %q", in, got, want)
		}
		for cs := 1; cs <= len(in); cs++ {
			rep := streamReplacer{sess: sess}
			var sb strings.Builder
			for off := 0; off < len(in); off += cs {
				sb.WriteString(rep.push(in[off:min(off+cs, len(in))]))
			}
			sb.WriteString(rep.flush())
			if sb.String() != want {
				t.Fatalf("streamReplacer chunk=%d got %q, want %q", cs, sb.String(), want)
			}
		}
		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Anthropic, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"trailing __OG_PII\"}}\n\n"))
		_, _ = rw.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + tok + " end\"}}\n\n"))
		_, _ = rw.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
		if err := rw.Finish(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rec.Body.String(), tok) || !strings.Contains(rec.Body.String(), "alice@corp.example") {
			t.Fatalf("SSE failed to restore placeholder adjacent to __OG_PII: %s", rec.Body.String())
		}
	})
}

func assertJSONSemanticEqual(t *testing.T, label string, got, want []byte) {
	t.Helper()
	var gv, wv any
	gdec := json.NewDecoder(bytes.NewReader(got))
	gdec.UseNumber()
	gerr := gdec.Decode(&gv)
	wdec := json.NewDecoder(bytes.NewReader(want))
	wdec.UseNumber()
	werr := wdec.Decode(&wv)
	if (gerr == nil) != (werr == nil) {
		t.Fatalf("%s: JSON validity mismatch: gotErr=%v wantErr=%v\ngot=%s\nwant=%s", label, gerr, werr, got, want)
	}
	if gerr != nil {
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: invalid JSON output diverged:\ngot=%q\nwant=%q", label, got, want)
		}
		return
	}
	var gExtra, wExtra any
	gTrailErr := gdec.Decode(&gExtra)
	wTrailErr := wdec.Decode(&wExtra)
	if (gTrailErr == io.EOF) != (wTrailErr == io.EOF) {
		t.Fatalf("%s: JSON trailing-token mismatch: gotTrail=%v wantTrail=%v\ngot=%q\nwant=%q", label, gTrailErr, wTrailErr, got, want)
	}
	if gTrailErr != io.EOF && !bytes.Equal(got, want) {
		t.Fatalf("%s: trailing-token output diverged:\ngot=%q\nwant=%q", label, got, want)
	}
	if !reflect.DeepEqual(gv, wv) {
		t.Fatalf("%s: JSON semantic mismatch:\n got: %#v\nwant: %#v\n gotRaw=%s\nwantRaw=%s", label, gv, wv, got, want)
	}
}

func TestRestoreJSONBodyFastSlowDifferentialParity(t *testing.T) {
	reg := NewRegistry(8)
	sess := reg.NewSession("tnt_json_parity")
	defer sess.Clear()

	tokEmail := sess.placeholder("EMAIL", "alice@corp.example")
	tokSpecial := sess.placeholder("CUSTOM", "Quote\"Slash\\NL\nCR\rTab\tBS\bFF\fCtrl\x00\x01HTML<script>&U2028\u2028U2029\u2029中文🚀")
	tokInvalidUTF8 := sess.placeholder("CUSTOM", "bad\xff\xfeutf8")
	tokUnder := sess.placeholder("CUSTOM", "trailing_")

	cases := []struct {
		name string
		body string
		sess *Session
	}{
		{"root_string", `"` + tokEmail + `"`, sess},
		{"root_array", `["a","` + tokEmail + `",123,-0.5e+2,true,false,null,{},[]]`, sess},
		{"object_key_untouched_value_restored", `{"` + tokEmail + `":"key untouched","val":"` + tokEmail + `"}`, sess},
		{"placeholder_only_in_key", `{"` + tokEmail + `":"plain value"}`, sess},
		{"special_chars_in_orig", `{"msg":"before ` + tokSpecial + ` after"}`, sess},
		{"invalid_utf8_in_orig", `{"msg":"before ` + tokInvalidUTF8 + ` after"}`, sess},
		{"orig_with_trailing_underscore", `{"msg":"` + tokUnder + `OG_PII_x"}`, sess},
		{"escapes_around_placeholder", `{"msg":"a\"` + tokEmail + `\\` + tokEmail + `\n\t\u003c\\u005f"}`, sess},
		{"escaped_backslash_and_u005f_mixed_with_literal", `{"a":"` + tokEmail + `","b":"\\\u005f` + tokEmail[1:] + `"}`, sess},
		{"unicode_escaped_only_u004f", `{"a":"__\u004f` + tokEmail[3:] + `"}`, sess},
		{"unicode_escaped_only_u005F", `{"a":"\u005F` + tokEmail[1:] + `"}`, sess},
		{"unissued_placeholder_only", `{"a":"__OG_PII_FAKE_000000000000__"}`, sess},
		{"fake_prefix_before_real_placeholder", `{"a":"__OG_PII___OG_PII_` + tokEmail + `"}`, sess},
		{"unclosed_8byte_prefix_before_real_placeholder", `{"a":"__OG_PII` + tokEmail + `"}`, sess},
		{"more_than_8_edits_extra_spill", `{"arr":["` + strings.Repeat(tokEmail+`","`, 12) + `end"]}`, sess},
		{"trailing_whitespace_allowed", "  {\"a\":\"" + tokEmail + "\"} \r\n\t ", sess},
		{"nested_512_levels", nestJSON(512, `"`+tokEmail+`"`), sess},
		{"invalid_truncated_json", `{"a":"` + tokEmail, sess},
		{"invalid_unescaped_ctrl", "{\"a\":\"bad\x01" + tokEmail + "\"}", sess},
		{"invalid_escape_seq", `{"a":"\q ` + tokEmail + `"}`, sess},
		{"invalid_number_leading_zero", `{"n":01,"a":"` + tokEmail + `"}`, sess},
		{"invalid_number_trailing_dot", `{"n":1.,"a":"` + tokEmail + `"}`, sess},
		{"invalid_html_markup", `<html>` + tokEmail + `</html>`, sess},
		{"trailing_garbage_after_valid_json", `{"a":"` + tokEmail + `"} trailing`, sess},
		{"trailing_json_object_after_valid_json", `{"a":"` + tokEmail + `"}{"b":1}`, sess},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			got := restoreJSONBody(raw, tc.sess)
			want := restoreJSONBodySlow(raw, tc.sess)
			assertJSONSemanticEqual(t, tc.name, got, want)
		})
	}

	t.Run("fast_path_rejects_malformed_and_trailing_garbage", func(t *testing.T) {
		malformed := []struct {
			name string
			body string
		}{
			{"truncated_json", `{"a":"` + tokEmail},
			{"unescaped_ctrl", "{\"a\":\"bad\x01" + tokEmail + "\"}"},
			{"invalid_escape_seq", `{"a":"\q ` + tokEmail + `"}`},
			{"leading_zero_number", `{"n":01,"a":"` + tokEmail + `"}`},
			{"trailing_dot_number", `{"n":1.,"a":"` + tokEmail + `"}`},
			{"html_markup", `<html>` + tokEmail + `</html>`},
			{"trailing_garbage", `{"a":"` + tokEmail + `"} trailing`},
			{"trailing_json_value", `{"a":"` + tokEmail + `"}{"b":1}`},
		}
		for _, tc := range malformed {
			t.Run(tc.name, func(t *testing.T) {
				raw := []byte(tc.body)
				firstPH := bytes.Index(raw, placeholderPrefixBytes)
				if _, ok := restoreJSONBodyFast(raw, firstPH, sess); ok {
					t.Fatalf("%s: restoreJSONBodyFast unexpectedly succeeded on malformed/trailing input", tc.name)
				}
				got := restoreJSONBody(raw, sess)
				want := restoreJSONBodySlow(raw, sess)
				if !bytes.Equal(got, want) {
					t.Fatalf("%s: byte mismatch vs slow path:\ngot=%q\nwant=%q", tc.name, got, want)
				}
			})
		}
	})

	t.Run("unicode_escaped_category_and_digest_spanning_raw_window", func(t *testing.T) {
		escapeCount := func(tok string, escapeIdxs []int) string {
			escSet := make(map[int]bool, len(escapeIdxs))
			for _, idx := range escapeIdxs {
				escSet[idx] = true
			}
			var sb strings.Builder
			for i := range len(tok) {
				if escSet[i] {
					fmt.Fprintf(&sb, `\u%04x`, tok[i])
				} else {
					sb.WriteByte(tok[i])
				}
			}
			return sb.String()
		}

		tokPhone := sess.placeholder("CN_PHONE", "13812345678")
		tokCard := sess.placeholder("CARD", "4111-1111-1111-1111")
		escapedCases := []struct {
			name     string
			tok      string
			wantOrig string
			rawTok   string
			wantLen  int
		}{
			{
				name:     "raw_len_47_phone_3_escaped",
				tok:      tokPhone,
				wantOrig: "13812345678",
				rawTok:   escapeCount(tokPhone, []int{9, 10, 12}),
				wantLen:  47,
			},
			{
				name:     "raw_len_48_card_4_escaped",
				tok:      tokCard,
				wantOrig: "4111-1111-1111-1111",
				rawTok:   escapeCount(tokCard, []int{9, 10, 11, 12}),
				wantLen:  48,
			},
			{
				name:     "raw_len_49_email_4_escaped_splits_suffix_at_47_48",
				tok:      tokEmail,
				wantOrig: "alice@corp.example",
				rawTok:   escapeCount(tokEmail, []int{9, 10, 11, 13}),
				wantLen:  49,
			},
			{
				name:     "raw_len_50_custom_4_escaped",
				tok:      tokUnder,
				wantOrig: "trailing_",
				rawTok:   escapeCount(tokUnder, []int{9, 10, 11, 12}),
				wantLen:  50,
			},
			{
				name:     "raw_len_69_email_8_escaped_category_and_digest",
				tok:      tokEmail,
				wantOrig: "alice@corp.example",
				rawTok:   escapeCount(tokEmail, []int{9, 10, 11, 13, 15, 16, 17, 18}),
				wantLen:  69,
			},
			{
				name:     "raw_len_89_email_all_digest_escaped",
				tok:      tokEmail,
				wantOrig: "alice@corp.example",
				rawTok:   escapeCount(tokEmail, []int{15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26}),
				wantLen:  89,
			},
		}
		for _, tc := range escapedCases {
			t.Run(tc.name, func(t *testing.T) {
				if len(tc.rawTok) != tc.wantLen {
					t.Fatalf("rawTok len = %d, want %d (%s)", len(tc.rawTok), tc.wantLen, tc.rawTok)
				}
				raw := []byte(`{"text":"prefix ` + tc.rawTok + ` suffix","other":"` + tokEmail + `"}`)
				got := restoreJSONBody(raw, sess)
				want := restoreJSONBodySlow(raw, sess)
				assertJSONSemanticEqual(t, tc.name, got, want)
				if bytes.Contains(got, placeholderPrefixBytes) || !bytes.Contains(got, []byte(tc.wantOrig)) {
					t.Fatalf("%s: escaped placeholder was not restored: %s", tc.name, got)
				}
			})
		}
	})

	t.Run("upstream_invalid_utf8_normalized_on_restore", func(t *testing.T) {
		invalidCases := []struct {
			name string
			body []byte
			rest bool
		}{
			{
				name: "invalid_utf8_in_short_string_with_restore",
				body: []byte("{\"bad\":\"a\xff\",\"text\":\"" + tokEmail + "\"}"),
				rest: true,
			},
			{
				name: "invalid_utf8_in_long_swar_string_with_restore",
				body: []byte("{\"bad\":\"" + strings.Repeat("x", 32) + "\xff\xfe" + strings.Repeat("y", 32) + "\",\"text\":\"" + tokEmail + "\"}"),
				rest: true,
			},
			{
				name: "invalid_utf8_in_object_key_with_restore",
				body: []byte("{\"bad\xff\":\"ok\",\"text\":\"" + tokEmail + "\"}"),
				rest: true,
			},
			{
				name: "invalid_utf8_unchanged_without_issued_placeholder",
				body: []byte("{\"bad\":\"a\xff\",\"text\":\"__OG_PII_FAKE_000000000000__\"}"),
				rest: false,
			},
			{
				name: "valid_utf8_stays_on_fast_path",
				body: []byte("{\"ok\":\"中文🚀\",\"text\":\"" + tokEmail + "\"}"),
				rest: true,
			},
		}
		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				got := restoreJSONBody(tc.body, sess)
				want := restoreJSONBodySlow(tc.body, sess)
				assertJSONSemanticEqual(t, tc.name, got, want)
				if tc.rest && !utf8.Valid(got) {
					t.Fatalf("%s: restored JSON contains invalid UTF-8: %q", tc.name, got)
				}
				if !tc.rest && !bytes.Equal(got, want) {
					t.Fatalf("%s: unchanged body diverged: got=%q want=%q", tc.name, got, want)
				}
			})
		}
	})

	t.Run("nested_cyclic_and_boundary_forming_sessions", func(t *testing.T) {
		nested := &Session{orig: map[string]string{
			"__OG_PII_EMAIL_000000000001__":  "ops+__OG_PII_SECRET_000000000002__@company.com",
			"__OG_PII_SECRET_000000000002__": "AKIA1234567890ABCDEF",
			"__OG_PII_CUSTOM_000000000003__": "II_SECRET_000000000002__",
			"__OG_PII_CUSTOM_000000000004__": "__",
			"__OG_PII_CUSTOM_000000000005__": "000002__",
		}}
		bodies := []string{
			`{"a":"__OG_PII_EMAIL_000000000001__"}`,
			`{"a":"__OG_P__OG_PII_CUSTOM_000000000003__"}`,
			`{"a":"__OG_PII_CUSTOM_000000000004__OG_PII_SECRET_000000000002__"}`,
			`{"a":"__OG_PII_SECRET_000000__OG_PII_CUSTOM_000000000005__"}`,
		}
		for i, b := range bodies {
			raw := []byte(b)
			assertJSONSemanticEqual(t, fmt.Sprintf("nested_%d", i), restoreJSONBody(raw, nested), restoreJSONBodySlow(raw, nested))
		}

		cyclic := &Session{orig: map[string]string{
			"__OG_PII_A_000000000001__": "__OG_PII_B_000000000002__",
			"__OG_PII_B_000000000002__": "__OG_PII_A_000000000001__",
			"__OG_PII_C_000000000003__": "__OG_PII_C_000000000003__",
		}}
		rawCyclic := []byte(`{"a":"__OG_PII_A_000000000001__","c":"__OG_PII_C_000000000003__"}`)
		assertJSONSemanticEqual(t, "cyclic", restoreJSONBody(rawCyclic, cyclic), restoreJSONBodySlow(rawCyclic, cyclic))
	})

	t.Run("randomized_json_differential_parity", func(t *testing.T) {
		tokens := []string{tokEmail, tokSpecial, tokUnder, "__OG_PII_FAKE_000000000000__", "__OG_PII_", "plain", `a\"b\nc`, `\u003c`, `\\u005f`}
		proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
			m := make(map[string]any, 6)
			for i := range g.Int(1, 6) {
				k := fmt.Sprintf("k%d_%s", i, proptest.OneOf(g, "x", tokEmail, "key"))
				switch g.Int(0, 3) {
				case 0:
					m[k] = proptest.OneOf(g, tokens...) + " " + proptest.OneOf(g, tokens...)
				case 1:
					arr := make([]any, g.Int(0, 4))
					for j := range arr {
						arr[j] = proptest.OneOf(g, tokens...)
					}
					m[k] = arr
				case 2:
					m[k] = map[string]any{
						"inner": proptest.OneOf(g, tokens...),
						"num":   g.Int(-1000, 1000),
						"flag":  g.Bool(),
						"nil":   nil,
					}
				default:
					m[k] = g.Int(0, 99999)
				}
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			assertJSONSemanticEqual(t, "prop", restoreJSONBody(raw, sess), restoreJSONBodySlow(raw, sess))
		})
	})
}

func refCompileCustomTerms(cfg Config) []compiledCustomTerm {
	var terms []compiledCustomTerm
	for _, term := range cfg.CustomTerms {
		t := strings.TrimSpace(term)
		if t == "" || cfg.isAllowlisted(t) {
			continue
		}
		dup := false
		for j := range terms {
			if terms[j].raw == t {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		ct, _, _ := compileCustomTerm(t)
		terms = append(terms, ct)
	}
	sort.SliceStable(terms, func(i, j int) bool { return len(terms[i].raw) > len(terms[j].raw) })
	return terms
}

func TestCustomTermsACDifferentialParity(t *testing.T) {
	reg := NewRegistry(16)

	checkParity := func(t *testing.T, label string, cfg Config, input string, preMaskEmail bool) {
		t.Helper()
		sFast := reg.NewSession("tnt_ac_parity")
		sRef := reg.NewSession("tnt_ac_parity")
		defer sFast.Clear()
		defer sRef.Clear()

		text := input
		if preMaskEmail {
			tok1, _ := MaskText("alice@corp.example", sFast)
			tok2, _ := MaskText("alice@corp.example", sRef)
			text = strings.ReplaceAll(text, "{{EMAIL_TOK}}", tok1)
			if tok1 != tok2 {
				t.Fatalf("deterministic token mismatch")
			}
		}

		cc := getCompiledConfig(cfg)
		got, gn := replaceLiteralTermsCompiled(text, cc, sFast)

		refTerms := refCompileCustomTerms(cfg)
		want, wn := replaceLiteralTermsSequential(text, refTerms, sRef)

		if got != want || gn != wn {
			t.Fatalf("%s: mismatch:\n input: %q\n  got:  (%q, %d)\n  want: (%q, %d)", label, text, got, gn, want, wn)
		}
		if !reflect.DeepEqual(sFast.AuditRecords(), sRef.AuditRecords()) {
			t.Fatalf("%s: audit records mismatch:\n got:  %+v\n want: %+v", label, sFast.AuditRecords(), sRef.AuditRecords())
		}
	}

	t.Run("overlap_priority_and_stability_matrix", func(t *testing.T) {
		cases := []struct {
			name    string
			terms   []string
			allow   []string
			input   string
			preMask bool
		}{
			{"prefix_longest_first", []string{"Acme", "Acme Corp"}, nil, "Acme Corp and Acme", false},
			{"suffix_longest_first", []string{"Apollo", "Project Apollo"}, nil, "Project Apollo and Apollo", false},
			{"partial_overlap_longer_starts_later", []string{"abc", "bcdef"}, nil, "abcdef", false},
			{"partial_overlap_same_len_config_order_1", []string{"bcd", "abc"}, nil, "abcd", false},
			{"partial_overlap_same_len_config_order_2", []string{"abc", "bcd"}, nil, "abcd", false},
			{"self_overlap_aa", []string{"aa", "b"}, nil, "aaaaabaaa", false},
			{"self_overlap_aba", []string{"aba", "ba"}, nil, "abababa", false},
			{"single_char_terms", []string{"X", "XY", "Y"}, nil, "aXbXYcYd", false},
			{"single_term_adjacent_to_issued_placeholder", []string{"____"}, nil, "{{EMAIL_TOK}}____", true},
			{"multi_term_adjacent_to_issued_placeholder", []string{"____", "EMAIL", "CUSTOM", "foo__OG", "__bar"}, nil, "foo{{EMAIL_TOK}}____ and {{EMAIL_TOK}}bar EMAIL CUSTOM", true},
			{"unicode_terms_and_case_sensitivity", []string{"机密项目", "机密", "Apollo", "🔐Vault"}, nil, "机密项目 机密 apollo Apollo 🔐Vault", false},
			{"allowlist_case_fold_ascii_and_unicode", []string{"Key", "Key", "ſecret", "Secret", "Σigma", "ProjectX"}, []string{"key", "SECRET", "ςigma"}, "Key Key ſecret Secret Σigma ProjectX", false},
			{"special_json_chars", []string{`Say "Hi"`, `C:\Key`, "A/B", "L1\nL2", "Ctrl\x01T"}, nil, `Say "Hi" C:\Key A/B L1` + "\n" + `L2 Ctrl` + "\x01" + `T`, false},
			{"overflow_above_256_matches", []string{"a", "aa", "aaa", "aaaa"}, nil, strings.Repeat("a", 400), false},
		}
		for _, tc := range cases {
			cfg := Config{CustomTerms: tc.terms, AllowlistTerms: tc.allow}
			checkParity(t, tc.name, cfg, tc.input, tc.preMask)
		}
	})

	t.Run("session_max_entries_overflow_parity", func(t *testing.T) {
		terms := make([]string, 0, maxSessionEntries+20)
		var sb strings.Builder
		for i := range maxSessionEntries + 20 {
			term := fmt.Sprintf("T%04d", i)
			terms = append(terms, term)
			sb.WriteString(term)
			sb.WriteByte(' ')
		}
		terms = append(terms, "CUSTOM")
		cfg := Config{CustomTerms: terms}
		checkParity(t, "max_session_entries_overflow", cfg, sb.String(), false)
	})

	t.Run("near_full_and_full_session_double_match_parity", func(t *testing.T) {
		for _, prefill := range []int{maxSessionEntries - 1, maxSessionEntries} {
			t.Run(fmt.Sprintf("prefill_%d", prefill), func(t *testing.T) {
				sFast := reg.NewSession("tnt_full_sess_parity")
				sRef := reg.NewSession("tnt_full_sess_parity")
				defer sFast.Clear()
				defer sRef.Clear()

				for i := range prefill {
					val := fmt.Sprintf("user%04d@corp.example", i)
					sFast.placeholder("EMAIL", val)
					sRef.placeholder("EMAIL", val)
				}

				cfg := Config{CustomTerms: []string{"SecretAlpha", "SecretBeta", "CUSTOM"}}
				input := "SecretAlpha and SecretBeta"
				cc := getCompiledConfig(cfg)
				got, gn := replaceLiteralTermsCompiled(input, cc, sFast)
				want, wn := replaceLiteralTermsSequential(input, refCompileCustomTerms(cfg), sRef)
				if got != want || gn != wn {
					t.Fatalf("prefill=%d mismatch:\n got:  (%q, %d)\n want: (%q, %d)", prefill, got, gn, want, wn)
				}
				if !reflect.DeepEqual(sFast.AuditRecords(), sRef.AuditRecords()) {
					t.Fatalf("prefill=%d audit records mismatch:\n got:  %+v\n want: %+v", prefill, sFast.AuditRecords(), sRef.AuditRecords())
				}
			})
		}

		t.Run("overflow_256_matches_near_full_session_parity", func(t *testing.T) {
			sFast := reg.NewSession("tnt_ovf_full_parity")
			sRef := reg.NewSession("tnt_ovf_full_parity")
			defer sFast.Clear()
			defer sRef.Clear()

			for i := range maxSessionEntries - 1 {
				val := fmt.Sprintf("ovf%04d@corp.example", i)
				sFast.placeholder("EMAIL", val)
				sRef.placeholder("EMAIL", val)
			}
			cfg := Config{CustomTerms: []string{"SecretAlpha", "SecretBeta", "CUSTOM", "aa"}}
			input := strings.Repeat("aa", 200) + " SecretAlpha SecretBeta"
			cc := getCompiledConfig(cfg)
			got, gn := replaceLiteralTermsCompiled(input, cc, sFast)
			want, wn := replaceLiteralTermsSequential(input, refCompileCustomTerms(cfg), sRef)
			if got != want || gn != wn {
				t.Fatalf("overflow near-full mismatch:\n got:  (%q, %d)\n want: (%q, %d)", got, gn, want, wn)
			}
			if !reflect.DeepEqual(sFast.AuditRecords(), sRef.AuditRecords()) {
				t.Fatalf("overflow near-full audit mismatch")
			}
		})
	})

	t.Run("randomized_custom_terms_differential_parity", func(t *testing.T) {
		alphabet := []string{"a", "b", "c", "ab", "bc", "cd", "abc", "bcd", "bcde", "X", "_", "__", "__OG", "CUSTOM", "EMAIL", "机密", "🔐"}
		proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
			nTerms := g.Int(1, 14)
			terms := make([]string, nTerms)
			for i := range nTerms {
				terms[i] = proptest.OneOf(g, alphabet...) + proptest.OneOf(g, "", "a", "b", "_", "1")
			}
			var allow []string
			if g.Bool() {
				allow = []string{strings.ToUpper(terms[0])}
			}
			var sb strings.Builder
			for range g.Int(1, 25) {
				if g.Int(0, 8) == 0 {
					sb.WriteString("{{EMAIL_TOK}}")
				} else {
					sb.WriteString(proptest.OneOf(g, alphabet...))
				}
			}
			cfg := Config{CustomTerms: terms, AllowlistTerms: allow}
			checkParity(t, "prop_ac", cfg, sb.String(), true)
		})
	})

	t.Run("raw_body_prefilter_zero_false_negatives_all_term_shapes", func(t *testing.T) {
		terms := makeDiverseBenchTerms(200)
		terms = append(terms, "X", `Quote"Term`, `Back\Slash`, "Slash/Path", "Line\nBreak", "Ctrl\x01Byte", "中文机密")
		cfg := Config{CustomTerms: terms}
		for _, wantTerm := range []string{terms[0], terms[100], terms[199], "X", `Quote"Term`, `Back\Slash`, "Slash/Path", "Line\nBreak", "Ctrl\x01Byte", "中文机密"} {
			sess := reg.NewSession("tnt_raw_zfn")
			raw := []byte(`{"model":"claude-5","messages":[{"role":"user","content":` + mustJSON("prefix "+wantTerm+" suffix") + `}]}`)
			masked, chg := MaskRequestBodyWithConfig(wire.Anthropic, raw, sess, cfg)
			if !chg || !bytes.Contains(masked, []byte("__OG_PII_CUSTOM_")) {
				sess.Clear()
				t.Fatalf("custom term %q missed by MaskRequestBodyWithConfig: chg=%v out=%s", wantTerm, chg, masked)
			}
			restored := restoreJSONBody(masked, sess)
			var parsed map[string]any
			if err := json.Unmarshal(restored, &parsed); err != nil {
				sess.Clear()
				t.Fatalf("invalid restored JSON for %q: %v", wantTerm, err)
			}
			gotMsg := parsed["messages"].([]any)[0].(map[string]any)["content"].(string)
			sess.Clear()
			if gotMsg != "prefix "+wantTerm+" suffix" {
				t.Fatalf("round-trip mismatch for %q: got %q", wantTerm, gotMsg)
			}
		}
	})
}

func TestAllowlistUnicodeFoldParity(t *testing.T) {
	pairs := [][2]string{
		{"support@acme.example", "SUPPORT@ACME.EXAMPLE"},
		{"key", "Key"},
		{"KEY", "KEY"},
		{"secret", "ſecret"},
		{"SECRET", "ſECRET"},
		{"Σigma", "σigma"},
		{"Σigma", "ςigma"},
		{"σigma", "ςigma"},
		{"İstanbul", "istanbul"},
		{"plain", "other"},
		{"\xff", "\xfe"},
	}
	for _, p := range pairs {
		cfg := Config{AllowlistTerms: []string{p[0]}}
		cc := getCompiledConfig(cfg)
		want := cfg.isAllowlisted(p[1])
		got := cc.isAllowlisted(p[1])
		if got != want {
			t.Fatalf("isAllowlisted(%q against %q) = %v, want %v (strings.EqualFold=%v)",
				p[1], p[0], got, want, strings.EqualFold(p[1], p[0]))
		}
	}
}

func TestCompiledConfigCacheIsolationBoundedAndConcurrent(t *testing.T) {
	t.Run("distinct_configs_never_collide", func(t *testing.T) {
		c1 := Config{CustomTerms: []string{"ab", "c"}}
		c2 := Config{CustomTerms: []string{"a", "bc"}}
		c3 := Config{CustomTerms: []string{"abc"}, AllowlistTerms: []string{"d"}}
		c4 := Config{CustomTerms: []string{"abc", "d"}}
		c5 := Config{Emails: true, CustomTerms: []string{"abc"}}
		c6 := Config{Emails: false, CustomTerms: []string{"abc"}}

		cc1 := getCompiledConfig(c1)
		cc2 := getCompiledConfig(c2)
		cc3 := getCompiledConfig(c3)
		cc4 := getCompiledConfig(c4)
		cc5 := getCompiledConfig(c5)
		cc6 := getCompiledConfig(c6)

		all := []*compiledConfig{cc1, cc2, cc3, cc4, cc5, cc6}
		for i := range all {
			for j := i + 1; j < len(all); j++ {
				if all[i] == all[j] {
					t.Fatalf("distinct configs %d and %d collided on same *compiledConfig", i, j)
				}
			}
		}
		if cc1 != getCompiledConfig(cloneConfig(c1)) {
			t.Fatalf("identical config did not hit compiledConfig cache")
		}
	})

	t.Run("external_slice_mutation_does_not_corrupt_cache", func(t *testing.T) {
		terms := []string{"SecretAlpha", "SecretBeta"}
		allow := []string{"allow@corp.example"}
		cfg := Config{Emails: true, CustomTerms: terms, AllowlistTerms: allow}
		cc := getCompiledConfig(cfg)

		terms[0] = "MUTATED_TERM"
		allow[0] = "mutated@corp.example"

		reg := NewRegistry(4)
		sess := reg.NewSession("tnt_mut")
		defer sess.Clear()
		out, chg := MaskTextWithConfig("SecretAlpha and allow@corp.example", sess, Config{
			Emails:         true,
			CustomTerms:    []string{"SecretAlpha", "SecretBeta"},
			AllowlistTerms: []string{"allow@corp.example"},
		})
		if !chg || strings.Contains(out, "SecretAlpha") || !strings.Contains(out, "allow@corp.example") {
			t.Fatalf("external slice mutation corrupted cached config: out=%q", out)
		}
		if cc.cfg.CustomTerms[0] != "SecretAlpha" {
			t.Fatalf("cached compiledConfig was mutated externally: %+v", cc.cfg.CustomTerms)
		}
	})

	t.Run("cache_remains_strictly_bounded", func(t *testing.T) {
		cache := newCompiledConfigCache()
		for i := range maxCompiledConfigCacheEntries + 150 {
			cfg := Config{
				Emails:         true,
				CustomTerms:    []string{fmt.Sprintf("TenantTerm_%04d", i), fmt.Sprintf("Project_%04d", i)},
				AllowlistTerms: []string{fmt.Sprintf("allow_%04d@example.com", i)},
			}
			_ = cache.getOrCompile(cfg)
			cache.mu.RLock()
			nEntries := len(cache.order)
			totalBytes := cache.totalBytes
			bucketCount := 0
			for _, b := range cache.buckets {
				bucketCount += len(b)
			}
			cache.mu.RUnlock()
			if nEntries > maxCompiledConfigCacheEntries {
				t.Fatalf("cache entries exceeded bound: %d > %d", nEntries, maxCompiledConfigCacheEntries)
			}
			if totalBytes > maxCompiledConfigCacheBytes {
				t.Fatalf("cache bytes exceeded bound: %d > %d", totalBytes, maxCompiledConfigCacheBytes)
			}
			if bucketCount != nEntries {
				t.Fatalf("bucket count %d diverged from order len %d", bucketCount, nEntries)
			}
		}
	})

	t.Run("oversized_raw_keys_never_bypass_caps_or_evict_healthy_entries", func(t *testing.T) {
		cache := newCompiledConfigCache()
		healthy1 := Config{Emails: true, CustomTerms: []string{"HealthyAlpha", "HealthyBeta"}}
		healthy2 := Config{Emails: true, CustomTerms: []string{"HealthyGamma"}, AllowlistTerms: []string{"safe@example.com"}}
		cc1 := cache.getOrCompile(healthy1)
		cc2 := cache.getOrCompile(healthy2)

		oversized := []struct {
			name string
			cfg  Config
		}{
			{
				name: "giant_whitespace_custom_term_17mib",
				cfg:  Config{Emails: true, CustomTerms: []string{strings.Repeat(" ", 17<<20)}},
			},
			{
				name: "giant_whitespace_custom_term_5mib",
				cfg:  Config{Emails: true, CustomTerms: []string{strings.Repeat(" ", 5<<20)}},
			},
			{
				name: "giant_duplicate_custom_terms_5mib",
				cfg: func() Config {
					dup := strings.Repeat("A", 5<<10)
					terms := make([]string, 1024)
					for i := range terms {
						terms[i] = dup
					}
					return Config{Emails: true, CustomTerms: terms}
				}(),
			},
			{
				name: "giant_allowlist_5mib",
				cfg:  Config{Emails: true, AllowlistTerms: []string{strings.Repeat("x", 5<<20)}},
			},
			{
				name: "combined_raw_plus_compiled_exceeds_4mib",
				cfg: func() Config {
					terms := make([]string, 500)
					for i := range terms {
						terms[i] = fmt.Sprintf("Term_%04d_%s", i, strings.Repeat("z", 120))
					}
					return Config{
						Emails:         true,
						CustomTerms:    terms,
						AllowlistTerms: []string{strings.Repeat("w", 1500<<10)},
					}
				}(),
			},
		}

		combinedCfg := oversized[len(oversized)-1].cfg
		combinedRaw := configKeyApproxBytes(combinedCfg)
		combinedCompiled := compileConfigUncached(combinedCfg).approxBytes
		if combinedRaw > maxCompiledConfigEntryBytes || combinedCompiled > maxCompiledConfigEntryBytes || combinedRaw+combinedCompiled <= maxCompiledConfigEntryBytes {
			t.Fatalf("combined boundary test setup invalid: raw=%d compiled=%d cap=%d", combinedRaw, combinedCompiled, maxCompiledConfigEntryBytes)
		}

		for _, tc := range oversized {
			t.Run(tc.name, func(t *testing.T) {
				got := cache.getOrCompile(tc.cfg)
				if got == nil {
					t.Fatalf("expected valid uncached compiledConfig")
				}
				cache.mu.RLock()
				nEntries := len(cache.order)
				totalBytes := cache.totalBytes
				cache.mu.RUnlock()
				if nEntries != 2 {
					t.Fatalf("%s: healthy entries evicted or oversized entry cached: len(order)=%d want 2", tc.name, nEntries)
				}
				if totalBytes > maxCompiledConfigCacheBytes {
					t.Fatalf("%s: totalBytes=%d exceeded max %d", tc.name, totalBytes, maxCompiledConfigCacheBytes)
				}
				if cache.getOrCompile(healthy1) != cc1 || cache.getOrCompile(healthy2) != cc2 {
					t.Fatalf("%s: healthy cached pointers were evicted", tc.name)
				}
			})
		}
	})

	t.Run("ac_matcher_memory_accounting_single_multi_and_dual", func(t *testing.T) {
		single := compileConfigUncached(Config{CustomTerms: []string{"OnlyOneTerm"}})
		if single.rawAC == nil || single.rawAC.tables != nil {
			t.Fatalf("single-pattern acMatcher should not allocate acMultiTables")
		}
		if single.rawAC != single.jsonAC {
			t.Fatalf("non-escaped single pattern should share rawAC and jsonAC")
		}
		wantSingleMin := int(unsafe.Sizeof(acMatcher{})) + len("OnlyOneTerm")*2
		if single.rawAC.approxBytes < wantSingleMin || single.rawAC.approxBytes >= int(unsafe.Sizeof(acMultiTables{})) {
			t.Fatalf("single-pattern approxBytes=%d out of expected range [%d, %d)",
				single.rawAC.approxBytes, wantSingleMin, int(unsafe.Sizeof(acMultiTables{})))
		}

		multi := compileConfigUncached(Config{CustomTerms: []string{"AlphaOne", "BetaTwo", "GammaThree"}})
		if multi.rawAC == nil || multi.rawAC.tables == nil {
			t.Fatalf("multi-pattern acMatcher must allocate acMultiTables")
		}
		if multi.rawAC != multi.jsonAC {
			t.Fatalf("non-escaped multi-pattern should share rawAC and jsonAC")
		}
		wantMultiExact := int(unsafe.Sizeof(acMatcher{})) +
			int(unsafe.Sizeof(acMultiTables{})) +
			cap(multi.rawAC.nodes)*int(unsafe.Sizeof(acNode{})) +
			cap(multi.rawAC.edgeBytes) +
			cap(multi.rawAC.edgeNexts)*int(unsafe.Sizeof(int32(0))) +
			cap(multi.rawAC.termLens)*int(unsafe.Sizeof(int(0)))
		if multi.rawAC.approxBytes != wantMultiExact {
			t.Fatalf("multi-pattern approxBytes=%d, want %d", multi.rawAC.approxBytes, wantMultiExact)
		}
		if multi.approxBytes < multi.rawAC.approxBytes {
			t.Fatalf("compiledConfig approxBytes=%d smaller than rawAC approxBytes=%d", multi.approxBytes, multi.rawAC.approxBytes)
		}

		dual := compileConfigUncached(Config{CustomTerms: []string{`Say "Hi"`, `C:\Vault\Key`, "PlainTerm"}})
		if dual.rawAC == nil || dual.jsonAC == nil || dual.rawAC == dual.jsonAC {
			t.Fatalf("escaped custom terms should build distinct rawAC and jsonAC")
		}
		if dual.approxBytes < dual.rawAC.approxBytes+dual.jsonAC.approxBytes {
			t.Fatalf("dual-matcher compiledConfig approxBytes=%d did not account for both rawAC (%d) and jsonAC (%d)",
				dual.approxBytes, dual.rawAC.approxBytes, dual.jsonAC.approxBytes)
		}
	})

	t.Run("concurrent_race_safety", func(t *testing.T) {
		reg := NewRegistry(32)
		configs := make([]Config, 8)
		for i := range configs {
			configs[i] = Config{
				Emails:         true,
				IPs:            i%2 == 0,
				CustomTerms:    slices.Concat(makeDiverseBenchTerms(40), []string{fmt.Sprintf("TenantSecret_%d", i)}),
				AllowlistTerms: []string{"safe@corp.example", fmt.Sprintf("allow%d@corp.example", i)},
			}
		}

		var wg sync.WaitGroup
		for g := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				cfg := configs[id%len(configs)]
				secret := fmt.Sprintf("TenantSecret_%d", id%len(configs))
				body := []byte(`{"model":"claude-5","messages":[{"role":"user","content":"Email alice@corp.example and ` + secret + ` safe@corp.example"}]}`)
				for range 50 {
					sess := reg.NewSession(fmt.Sprintf("tnt_race_%d", id))
					masked, chg := MaskRequestBodyWithConfig(wire.Anthropic, body, sess, cfg)
					if !chg || bytes.Contains(masked, []byte(secret)) || !bytes.Contains(masked, []byte("safe@corp.example")) {
						t.Errorf("goroutine %d masking mismatch: chg=%v out=%s", id, chg, masked)
					}
					restored := restoreJSONBody(masked, sess)
					if !bytes.Contains(restored, []byte(secret)) || !bytes.Contains(restored, []byte("alice@corp.example")) {
						t.Errorf("goroutine %d restore mismatch: out=%s", id, restored)
					}
					sess.Clear()
				}
			}(g)
		}
		wg.Wait()
	})
}
