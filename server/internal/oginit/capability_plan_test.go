package oginit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func referencePlanDigest(plan json.RawMessage) string {
	var fields map[string]json.RawMessage
	if len(plan) == 0 || json.Unmarshal(plan, &fields) != nil || fields == nil {
		return ""
	}
	delete(fields, "revision")
	canonical, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func TestInspectCapabilityPlanParityMatrix(t *testing.T) {
	t.Parallel()

	deepNested65 := strings.Repeat("[", 65) + "1" + strings.Repeat("]", 65)
	manyKeysObj := func(n int) string {
		var b strings.Builder
		b.WriteByte('{')
		for i := n - 1; i >= 0; i-- {
			if i != n-1 {
				b.WriteByte(',')
			}
			b.WriteString(`"k_`)
			b.WriteString(strconv.Itoa(i))
			b.WriteString(`":`)
			b.WriteString(strconv.Itoa(i))
		}
		b.WriteByte('}')
		return b.String()
	}(24)

	cases := []struct {
		name         string
		raw          []byte
		wantFastPath bool
	}{
		{name: "nil", raw: nil, wantFastPath: false},
		{name: "empty", raw: []byte(""), wantFastPath: false},
		{name: "spaces_only", raw: []byte("   \t\r\n  "), wantFastPath: false},
		{name: "null", raw: []byte("null"), wantFastPath: false},
		{name: "null_padded", raw: []byte(" \n null \t "), wantFastPath: false},
		{name: "array_top", raw: []byte(`[1,2,3]`), wantFastPath: false},
		{name: "string_top", raw: []byte(`"hello"`), wantFastPath: false},
		{name: "number_top", raw: []byte(`42`), wantFastPath: false},
		{name: "bool_top", raw: []byte(`true`), wantFastPath: false},
		{name: "truncated_object", raw: []byte(`{"revision":1`), wantFastPath: false},
		{name: "trailing_garbage", raw: []byte(`{"revision":1,"skills":[]} trailing`), wantFastPath: false},
		{name: "trailing_comma_top", raw: []byte(`{"revision":1,}`), wantFastPath: false},
		{name: "trailing_comma_array", raw: []byte(`{"skills":[1,]}`), wantFastPath: false},
		{name: "trailing_comma_nested_obj", raw: []byte(`{"skills":{"a":1,}}`), wantFastPath: false},
		{name: "missing_colon", raw: []byte(`{"skills" []}`), wantFastPath: false},
		{name: "bad_number_leading_zero", raw: []byte(`{"a":01}`), wantFastPath: false},
		{name: "bad_number_trailing_dot", raw: []byte(`{"a":1.}`), wantFastPath: false},
		{name: "bad_number_empty_exp", raw: []byte(`{"a":1e}`), wantFastPath: false},
		{name: "bad_number_sign_only_exp", raw: []byte(`{"a":1e+}`), wantFastPath: false},
		{name: "bad_number_plus_prefix", raw: []byte(`{"a":+1}`), wantFastPath: false},
		{name: "bad_number_minus_only", raw: []byte(`{"a":-}`), wantFastPath: false},
		{name: "bad_number_alpha_suffix", raw: []byte(`{"a":123abc}`), wantFastPath: false},
		{name: "bad_literal", raw: []byte(`{"a":tru}`), wantFastPath: false},
		{name: "bad_literal_concat", raw: []byte(`{"a":truefalse}`), wantFastPath: false},
		{name: "bad_escape", raw: []byte(`{"a":"\q"}`), wantFastPath: false},
		{name: "bad_unicode_escape_short", raw: []byte(`{"a":"\u123"}`), wantFastPath: false},
		{name: "bad_unicode_escape_hex", raw: []byte(`{"a":"\u123G"}`), wantFastPath: false},
		{name: "unescaped_control_char_tab", raw: []byte("{\"a\":\"x\ty\"}"), wantFastPath: false},
		{name: "unescaped_control_char_nl", raw: []byte("{\"a\":\"x\ny\"}"), wantFastPath: false},
		{name: "unescaped_control_char_nul", raw: []byte("{\"a\":\"x\x00y\"}"), wantFastPath: false},
		{name: "vertical_tab_ws", raw: []byte("{\x0b\"a\":1}"), wantFastPath: false},
		{name: "form_feed_ws", raw: []byte("{\x0c\"a\":1}"), wantFastPath: false},
		{name: "mismatched_brackets", raw: []byte(`{"a":[1,2}}`), wantFastPath: false},
		{name: "unterminated_string", raw: []byte(`{"a":"unterminated}`), wantFastPath: false},
		{name: "unterminated_escape_eof", raw: []byte(`{"a":"abc\`), wantFastPath: false},

		{name: "empty_obj", raw: []byte(`{}`), wantFastPath: true},
		{name: "empty_obj_ws", raw: []byte(" \t\r\n { \n\t } \r\n "), wantFastPath: true},
		{name: "revision_only", raw: []byte(`{"revision":7}`), wantFastPath: true},
		{name: "empty_key_name", raw: []byte(`{"":1,"revision":2}`), wantFastPath: true},

		{name: "already_sorted", raw: []byte(`{"a":1,"b":2,"c":3}`), wantFastPath: true},
		{name: "unsorted_keys", raw: []byte(`{"skills":[],"revision":5,"mcp":[],"plugins":[]}`), wantFastPath: true},
		{name: "many_keys_gt_16", raw: []byte(manyKeysObj), wantFastPath: true},

		{
			name:         "pretty_printed_nested",
			raw:          []byte("{\n  \"revision\" : 12 ,\r\n  \"skills\" : [\n\t{\n\t  \"id\" : \"skl_1\",\n\t  \"name\" : \"keep   spaces\\tand\\nnewlines\",\n\t  \"empty_arr\" : [ \n\t ],\n\t  \"empty_obj\" : { \r\n }\n\t}\n  ],\n  \"mcp\" : [ \n\t ]\n}\n"),
			wantFastPath: true,
		},

		{
			name:         "number_representations",
			raw:          []byte(`{"revision":1,"nums":[0,-0,1,-1,1.0,1.00,1e5,1E+05,-3.14e-2]}`),
			wantFastPath: true,
		},

		{
			name:         "html_escape_in_values",
			raw:          []byte(`{"revision":3,"html":"<script>a & b > c</script>","nested":{"k<1>":"x&y"}}`),
			wantFastPath: true,
		},
		{
			name:         "u2028_and_u2029_raw_utf8",
			raw:          []byte("{\"revision\":4,\"s\":\"line\xe2\x80\xa8para\xe2\x80\xa9end\"}"),
			wantFastPath: true,
		},
		{
			name:         "e2_other_utf8_and_preceding_e2",
			raw:          []byte("{\"s\":\"euro=\xe2\x82\xac,near=\xe2\x80\xa7\xe2\x80\xaa,dbl=\xe2\xe2\x80\xa8,trail=\xe2\"}"),
			wantFastPath: true,
		},
		{
			name:         "valid_escapes_and_slashes",
			raw:          []byte(`{"s":"a\"b\\c\/d\b\f\n\r\t\u003c\u2028\uD800\\<\\\"\\\\"}`),
			wantFastPath: true,
		},
		{
			name:         "invalid_utf8_inside_nested_value_and_key",
			raw:          []byte("{\"revision\":5,\"s\":\"bad\xff\x80\xfe<tag>\",\"nested\":{\"k\xff\":\"v\xfe\"}}"),
			wantFastPath: true,
		},
		{
			name:         "invalid_utf8_in_top_level_key",
			raw:          []byte("{\"k\xff\":1,\"revision\":5}"),
			wantFastPath: false,
		},
		{
			name:         "html_char_in_top_level_key",
			raw:          []byte(`{"a<b":1,"c&d":2,"e>f":3}`),
			wantFastPath: false,
		},
		{
			name:         "non_ascii_top_level_key",
			raw:          []byte("{\"caf\xc3\xa9\":1,\"sep\xe2\x80\xa8\":2}"),
			wantFastPath: false,
		},

		{name: "escaped_revision_key", raw: []byte(`{"rev\u0069sion":9,"skills":[]}`), wantFastPath: false},
		{name: "escaped_mcp_key", raw: []byte(`{"\u006dcp":[{}],"revision":1}`), wantFastPath: false},
		{name: "escaped_other_key", raw: []byte(`{"sk\u0069lls":[]}`), wantFastPath: false},
		{name: "case_folded_revision_key", raw: []byte(`{"Revision":9,"skills":[]}`), wantFastPath: false},
		{name: "case_folded_revision_upper", raw: []byte(`{"REVISION":9,"skills":[]}`), wantFastPath: false},
		{name: "case_folded_mcp_key", raw: []byte(`{"MCP":[{}],"revision":1}`), wantFastPath: false},
		{name: "duplicate_revision_keys", raw: []byte(`{"revision":1,"revision":2,"skills":[]}`), wantFastPath: false},
		{name: "duplicate_revision_valid_then_bad", raw: []byte(`{"revision":5,"revision":"bad","skills":[]}`), wantFastPath: false},
		{name: "duplicate_revision_bad_then_valid", raw: []byte(`{"revision":"bad","revision":5,"skills":[]}`), wantFastPath: false},
		{name: "duplicate_mcp_empty_then_nonempty", raw: []byte(`{"mcp":[],"mcp":[{}]}`), wantFastPath: false},
		{name: "duplicate_mcp_nonempty_then_empty", raw: []byte(`{"mcp":[{}],"mcp":[]}`), wantFastPath: false},
		{name: "duplicate_other_key", raw: []byte(`{"a":1,"b":2,"a":3}`), wantFastPath: false},
		{name: "duplicate_other_key_adjacent", raw: []byte(`{"a":1,"a":2}`), wantFastPath: false},

		{name: "revision_missing", raw: []byte(`{"skills":[]}`), wantFastPath: true},
		{name: "revision_zero", raw: []byte(`{"revision":0,"skills":[]}`), wantFastPath: true},
		{name: "revision_neg_zero", raw: []byte(`{"revision":-0,"skills":[]}`), wantFastPath: true},
		{name: "revision_negative", raw: []byte(`{"revision":-42,"skills":[]}`), wantFastPath: true},
		{name: "revision_max_int64", raw: []byte(`{"revision":` + strconv.FormatInt(math.MaxInt64, 10) + `,"skills":[]}`), wantFastPath: true},
		{name: "revision_min_int64", raw: []byte(`{"revision":` + strconv.FormatInt(math.MinInt64, 10) + `,"skills":[]}`), wantFastPath: true},
		{name: "revision_overflow_int64", raw: []byte(`{"revision":9223372036854775808,"skills":[]}`), wantFastPath: false},
		{name: "revision_null", raw: []byte(`{"revision":null,"skills":[]}`), wantFastPath: true},
		{name: "revision_float", raw: []byte(`{"revision":1.5,"skills":[]}`), wantFastPath: false},
		{name: "revision_float_whole", raw: []byte(`{"revision":1.0,"skills":[]}`), wantFastPath: false},
		{name: "revision_sci", raw: []byte(`{"revision":1e2,"skills":[]}`), wantFastPath: false},
		{name: "revision_string", raw: []byte(`{"revision":"7","skills":[]}`), wantFastPath: false},
		{name: "revision_bool", raw: []byte(`{"revision":true,"skills":[]}`), wantFastPath: false},
		{name: "revision_array", raw: []byte(`{"revision":[1],"skills":[]}`), wantFastPath: false},
		{name: "revision_object", raw: []byte(`{"revision":{"n":1},"skills":[]}`), wantFastPath: false},

		{name: "mcp_absent", raw: []byte(`{"revision":1,"skills":[]}`), wantFastPath: true},
		{name: "mcp_null", raw: []byte(`{"revision":1,"mcp":null}`), wantFastPath: true},
		{name: "mcp_empty_array", raw: []byte(`{"revision":1,"mcp":[]}`), wantFastPath: true},
		{name: "mcp_empty_array_ws", raw: []byte("{\"revision\":1,\"mcp\":[ \n\t\r ]}"), wantFastPath: true},
		{name: "mcp_single_obj", raw: []byte(`{"revision":1,"mcp":[{"name":"a"}]}`), wantFastPath: true},
		{name: "mcp_single_null_elem", raw: []byte(`{"revision":1,"mcp":[null]}`), wantFastPath: true},
		{name: "mcp_object_invalid_type", raw: []byte(`{"revision":1,"mcp":{}}`), wantFastPath: true},
		{name: "mcp_string_invalid_type", raw: []byte(`{"revision":1,"mcp":"bad"}`), wantFastPath: true},
		{name: "mcp_number_invalid_type", raw: []byte(`{"revision":1,"mcp":123}`), wantFastPath: true},
		{name: "mcp_bool_invalid_type", raw: []byte(`{"revision":1,"mcp":false}`), wantFastPath: true},

		{name: "deep_nesting_65", raw: []byte(`{"revision":2,"deep":` + deepNested65 + `}`), wantFastPath: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := json.RawMessage(tc.raw)

			got := inspectCapabilityPlan(plan)
			want := inspectCapabilityPlanSlow(plan)
			refDigest := referencePlanDigest(plan)

			if want.digest != refDigest {
				t.Fatalf("slow path digest %q != reference %q", want.digest, refDigest)
			}
			if got != want {
				t.Fatalf("inspectCapabilityPlan mismatch:\n  got:  %+v\n  want: %+v\n  raw:  %q", got, want, tc.raw)
			}
			if gotDigest := planDigest(plan); gotDigest != refDigest {
				t.Fatalf("planDigest(%q) = %q, want %q", tc.raw, gotDigest, refDigest)
			}

			_, usedFast := inspectCapabilityPlanFast(plan)
			if usedFast != tc.wantFastPath {
				t.Fatalf("inspectCapabilityPlanFast usedFast=%v, want %v (raw=%q)", usedFast, tc.wantFastPath, tc.raw)
			}
		})
	}
}

func TestInspectCapabilityPlanLargeMultiMBParity(t *testing.T) {
	t.Parallel()

	compactPlan := buildBenchCapabilityPlan(40, 75<<10, 123, true)
	gotCompact, usedFast := inspectCapabilityPlanFast(compactPlan)
	if !usedFast {
		t.Fatal("expected large realistic compact plan to take fast path")
	}
	wantCompact := inspectCapabilityPlanSlow(compactPlan)
	if gotCompact != wantCompact {
		t.Fatalf("large compact plan mismatch: got=%+v want=%+v", gotCompact, wantCompact)
	}

	var indented bytes.Buffer
	if err := json.Indent(&indented, compactPlan, "", "  "); err != nil {
		t.Fatal(err)
	}
	prettyBytes := bytes.Replace(indented.Bytes(), []byte("Always run tests before shipping."), []byte("Always <run> & \\\"check\\\"\xe2\x80\xa8before\xe2\x80\xa9shipping!"), 1)
	prettyPlan := json.RawMessage(prettyBytes)
	gotPretty, usedFastPretty := inspectCapabilityPlanFast(prettyPlan)
	if !usedFastPretty {
		t.Fatal("expected large pretty-printed plan to take fast path")
	}
	wantPretty := inspectCapabilityPlanSlow(prettyPlan)
	if gotPretty != wantPretty {
		t.Fatalf("large pretty plan mismatch: got=%+v want=%+v", gotPretty, wantPretty)
	}
	if gotPretty.digest != referencePlanDigest(prettyPlan) {
		t.Fatalf("large pretty plan digest mismatch: got=%q want=%q", gotPretty.digest, referencePlanDigest(prettyPlan))
	}
}

func TestInspectCapabilityPlanRandomizedParity(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(20261230, 10)) //nolint:gosec // deterministic PRNG for test corpus
	keyPool := []string{
		"revision", "Revision", "rev\\u0069sion", "mcp", "MCP", "skills", "plugins",
		"instructions", "subagents", "managed_only", "a", "z", "a<b", "caf\xc3\xa9", "",
	}
	wsPool := []string{"", " ", "\t", "\n", " \r\n\t "}
	strFragments := []string{
		"abcXYZ012+/=", " ", "   ", "<", ">", "&", "<script>&</script>",
		`\"`, `\\`, `\/`, `\n`, `\t`, `\u003c`, `\u2028`, `\uD800`,
		"\xe2\x80\xa8", "\xe2\x80\xa9", "\xe2\x82\xac", "\xe2", "\xff",
	}

	var genValue func(depth int) string
	genValue = func(depth int) string {
		if depth >= 3 {
			switch rng.IntN(6) {
			case 0:
				return "null"
			case 1:
				return "true"
			case 2:
				return "false"
			case 3:
				return strconv.FormatInt(rng.Int64N(200)-100, 10)
			case 4:
				return "3.14e-2"
			default:
				var sb strings.Builder
				sb.WriteByte('"')
				for range rng.IntN(6) {
					sb.WriteString(strFragments[rng.IntN(len(strFragments))])
				}
				sb.WriteByte('"')
				return sb.String()
			}
		}
		switch rng.IntN(5) {
		case 0:
			var sb strings.Builder
			sb.WriteByte('[')
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			n := rng.IntN(4)
			for i := range n {
				if i > 0 {
					sb.WriteString(wsPool[rng.IntN(len(wsPool))])
					sb.WriteByte(',')
					sb.WriteString(wsPool[rng.IntN(len(wsPool))])
				}
				sb.WriteString(genValue(depth + 1))
			}
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			sb.WriteByte(']')
			return sb.String()
		case 1:
			var sb strings.Builder
			sb.WriteByte('{')
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			n := rng.IntN(4)
			for i := range n {
				if i > 0 {
					sb.WriteString(wsPool[rng.IntN(len(wsPool))])
					sb.WriteByte(',')
					sb.WriteString(wsPool[rng.IntN(len(wsPool))])
				}
				sb.WriteByte('"')
				sb.WriteString(strFragments[rng.IntN(len(strFragments))])
				sb.WriteByte('"')
				sb.WriteString(wsPool[rng.IntN(len(wsPool))])
				sb.WriteByte(':')
				sb.WriteString(wsPool[rng.IntN(len(wsPool))])
				sb.WriteString(genValue(depth + 1))
			}
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			sb.WriteByte('}')
			return sb.String()
		default:
			return genValue(3)
		}
	}

	for iter := range 400 {
		var sb strings.Builder
		sb.WriteString(wsPool[rng.IntN(len(wsPool))])
		sb.WriteByte('{')
		sb.WriteString(wsPool[rng.IntN(len(wsPool))])
		numFields := rng.IntN(8)
		for i := range numFields {
			if i > 0 {
				sb.WriteString(wsPool[rng.IntN(len(wsPool))])
				sb.WriteByte(',')
				sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			}
			k := keyPool[rng.IntN(len(keyPool))]
			sb.WriteByte('"')
			sb.WriteString(k)
			sb.WriteByte('"')
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			sb.WriteByte(':')
			sb.WriteString(wsPool[rng.IntN(len(wsPool))])
			sb.WriteString(genValue(0))
		}
		sb.WriteString(wsPool[rng.IntN(len(wsPool))])
		sb.WriteByte('}')
		sb.WriteString(wsPool[rng.IntN(len(wsPool))])

		raw := json.RawMessage(sb.String())
		got := inspectCapabilityPlan(raw)
		want := inspectCapabilityPlanSlow(raw)
		if got != want {
			t.Fatalf("iter %d mismatch:\n  got:  %+v\n  want: %+v\n  raw:  %q", iter, got, want, raw)
		}
		if got.digest != referencePlanDigest(raw) {
			t.Fatalf("iter %d digest mismatch: got=%q ref=%q raw=%q", iter, got.digest, referencePlanDigest(raw), raw)
		}
	}
}

func TestHandlerCapabilityPlanEdgeCasesWithProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("start_runtime_rejects_invalid_mcp_type_with_projection", func(t *testing.T) {
		t.Parallel()
		s, req := projectionServer(t)
		s.Agent = &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
		s.RuntimeReady = func(context.Context) bool { return true }
		req.Capabilities = json.RawMessage(`{"revision":0,"mcp":{}}`)
		if res := s.Handle(ctx, req); res.OK {
			t.Fatalf("expected invalid mcp type to be rejected with projection, got %+v", res)
		}
	})

	t.Run("start_runtime_accepts_null_mcp_with_projection", func(t *testing.T) {
		t.Parallel()
		s, req := projectionServer(t)
		s.Agent = &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
		s.RuntimeReady = func(context.Context) bool { return true }
		req.Capabilities = json.RawMessage(`{"revision":0,"mcp":null}`)
		if res := s.Handle(ctx, req); !res.OK {
			t.Fatalf("expected null mcp to be accepted with projection, got %+v", res)
		}
	})

	t.Run("sync_capabilities_rejects_mcp_null_element_with_projection", func(t *testing.T) {
		t.Parallel()
		s, req := projectionServer(t)
		s.Agent = &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
		s.RuntimeReady = func(context.Context) bool { return true }
		req.Capabilities = json.RawMessage(`{"revision":0,"mcp":[]}`)
		if res := s.Handle(ctx, req); !res.OK {
			t.Fatalf("start runtime failed: %+v", res)
		}
		syncReq := Request{
			Op:           OpSyncCapabilities,
			RunOpID:      req.RunOpID,
			ConfigSeq:    req.ConfigSeq,
			Capabilities: json.RawMessage(`{"revision":0,"mcp":[null]}`),
		}
		if res := s.Handle(ctx, syncReq); res.OK {
			t.Fatalf("expected non-empty mcp [null] to be rejected, got %+v", res)
		}
	})

	t.Run("reload_after_sync_handles_partial_revision_fallback", func(t *testing.T) {
		t.Parallel()
		agent := &fakeAgent{}
		s := &Server{Runtime: &fakeRuntime{running: true}, Agent: agent, Logger: quiet}
		plan := json.RawMessage(`{"revision":5,"revision":"bad","skills":[]}`)
		res := s.Handle(ctx, Request{Op: OpSyncCapabilities, Capabilities: plan})
		if !res.OK {
			t.Fatalf("sync failed: %+v", res)
		}
		if len(agent.reloads) != 1 || agent.reloads[0] != 5 {
			t.Fatalf("reloads = %v, want [5]", agent.reloads)
		}
	})

	t.Run("warm_start_digest_matches_across_key_reordering_and_pretty_printing", func(t *testing.T) {
		t.Parallel()
		baseReq := Request{
			Op:  OpStartRuntime,
			Env: map[string]string{"A": "1"},
		}
		req1 := baseReq
		req1.Capabilities = json.RawMessage(`{"revision":1,"skills":[{"name":"x<y"}],"mcp":[]}`)
		req2 := baseReq
		req2.Capabilities = json.RawMessage("{\n  \"mcp\" : [ ],\n  \"revision\" : 99,\n  \"skills\" : [ { \"name\" : \"x\\u003cy\" } ]\n}")

		d1 := warmStartDigest(req1, []string{"codex"})
		d2 := warmStartDigest(req2, []string{"codex"})
		if d1 != d2 {
			t.Fatalf("warmStartDigest mismatch across equivalent plans:\n  d1=%s\n  d2=%s", d1, d2)
		}
	})
}

func TestInspectCapabilityPlanProjectionAndRevisionSemanticParity(t *testing.T) {
	t.Parallel()

	plans := []json.RawMessage{
		nil,
		json.RawMessage(`{}`),
		json.RawMessage(`null`),
		json.RawMessage(`{"revision":7,"mcp":[]}`),
		json.RawMessage(`{"revision":7,"mcp":null}`),
		json.RawMessage(`{"revision":7,"mcp":[{}]}`),
		json.RawMessage(`{"revision":7,"mcp":{}}`),
		json.RawMessage(`{"rev\u0069sion":7,"mcp":[]}`),
		json.RawMessage(`{"Revision":7,"mcp":[]}`),
		json.RawMessage(`{"revision":7,"MCP":[{}]}`),
		json.RawMessage(`{"revision":"bad","mcp":[]}`),
	}

	p := &domain.ManagedProjection{CapabilityRevision: 7}
	for i, plan := range plans {
		info := inspectCapabilityPlan(plan)

		var refProj struct {
			Revision int64
			MCP      []json.RawMessage
		}
		refProjErr := (len(plan) > 0 && json.Unmarshal(plan, &refProj) != nil) || refProj.Revision != p.CapabilityRevision || len(refProj.MCP) != 0
		gotProjErr := !info.projectionMetaOK || info.revision != p.CapabilityRevision || info.hasMCP
		if gotProjErr != refProjErr {
			t.Fatalf("case %d (%s): projection check mismatch: got=%v want=%v (info=%+v)", i, plan, gotProjErr, refProjErr, info)
		}

		var refRev struct {
			Revision int64 `json:"revision"`
		}
		refRevErr := len(plan) > 0 && json.Unmarshal(plan, &refRev) != nil
		if info.revisionOK != !refRevErr || info.revision != refRev.Revision {
			t.Fatalf("case %d (%s): revision check mismatch: got=(ok=%v rev=%d) want=(ok=%v rev=%d)", i, plan, info.revisionOK, info.revision, !refRevErr, refRev.Revision)
		}
	}
}

func TestHasPotentialSpecialStringByte64Soundness(t *testing.T) {
	t.Parallel()

	fills := []byte{'A', '+', '/', '0', '=', 'z', 0x27, 0x3b, 0x3d, 0x5b, 0x5d, 0x7f}
	for _, fill := range fills {
		for lane := range 8 {
			for b := range 256 {
				var buf [8]byte
				for j := range 8 {
					buf[j] = fill
				}
				buf[lane] = byte(b)
				w := binary.LittleEndian.Uint64(buf[:])
				got := hasPotentialSpecialStringByte64(w)
				mustFlag := jsonStringSpecial[b] != strCharPlain
				if mustFlag && !got {
					t.Fatalf("SWAR false negative: fill=0x%02x lane=%d byte=0x%02x w=0x%016x", fill, lane, b, w)
				}
			}
		}
	}

	const base64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/="
	for i := range len(base64Alphabet) {
		var buf [8]byte
		for j := range 8 {
			buf[j] = base64Alphabet[(i+j)%len(base64Alphabet)]
		}
		if hasPotentialSpecialStringByte64(binary.LittleEndian.Uint64(buf[:])) {
			t.Fatalf("SWAR false positive on base64 word %q", string(buf[:]))
		}
	}
}
