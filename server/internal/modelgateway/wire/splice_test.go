package wire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseTopLevelObjectValidityParity(t *testing.T) {
	validCases := []string{
		`{}`,
		`  { }  `,
		`{"a":1,"b":true,"c":false,"d":null,"e":"hello","f":[1,2,{"x":"y"}],"g":{"nested":[]}}`,
		`{"num1":0,"num2":-0,"num3":1.0,"num4":-12.34e+5,"num5":1E-20}`,
		`{"esc":"\"\\\/\b\f\n\r\t\u0041\uD83D\uDE00","utf8":"中文🚀"}`,
		`{"k\u212a":1,"s\u017f":2}`,
		`{"x":"<&>","max_tokens":1.0}`,
	}
	for _, tc := range validCases {
		if !json.Valid([]byte(tc)) {
			t.Fatalf("fixture %q is not valid JSON", tc)
		}
		if _, ok := ParseTopLevelObject([]byte(tc)); !ok {
			t.Fatalf("ParseTopLevelObject rejected valid object %q", tc)
		}
	}

	invalidCases := []string{
		``,
		`[]`,
		`"str"`,
		`123`,
		`null`,
		`{`,
		`{"a":1`,
		`{"a":1,}`,
		`{"a":}`,
		`{1:2}`,
		`{"a":1 "b":2}`,
		`{"a":01}`,
		`{"a":1.}`,
		`{"a":.5}`,
		`{"a":1e}`,
		`{"a":1e+}`,
		`{"a":truee}`,
		`{"a":"unterminated}`,
		"{\"a\":\"raw\nnewline\"}",
		`{"a":"\x20"}`,
		`{"a":"\u123"}`,
		`{"a":"\u123g"}`,
		`{"a":[1,]}`,
		`{"a":[1 2]}`,
		`{"a":1}{"b":2}`,
		`{"a":1} trailing`,
		`{"a":` + strings.Repeat("[", maxJSONDepth+2) + strings.Repeat("]", maxJSONDepth+2) + `}`,
		`{"a":` + strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth) + `}`,
		`{"a":` + strings.Repeat(`{"k":`, maxJSONDepth-1) + `{}` + strings.Repeat("}", maxJSONDepth-1) + `}`,
	}
	for _, tc := range invalidCases {
		if _, ok := ParseTopLevelObject([]byte(tc)); ok {
			t.Fatalf("ParseTopLevelObject accepted invalid input %q", tc)
		}
	}
}

func TestTopLevelObjectSplice(t *testing.T) {
	t.Run("replace in place preserves raw floats and html chars", func(t *testing.T) {
		in := []byte(`{"model":"a","max_tokens":1.0,"x":"<&>"}`)
		obj, ok := ParseTopLevelObject(in)
		if !ok {
			t.Fatal("parse failed")
		}
		got := string(obj.Splice(SpliceOp{
			Kind:     SpliceSetExact,
			Key:      "model",
			RawValue: AppendJSONString(nil, "b"),
		}))
		want := `{"model":"b","max_tokens":1.0,"x":"<&>"}`
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})

	t.Run("append absent key", func(t *testing.T) {
		in := []byte(`{"model":"a","stream":true}`)
		obj, ok := ParseTopLevelObject(in)
		if !ok {
			t.Fatal("parse failed")
		}
		got := string(obj.Splice(SpliceOp{
			Kind:     SpliceSetExact,
			Key:      "stream_options",
			RawValue: []byte(`{"include_usage":true}`),
		}))
		want := `{"model":"a","stream":true,"stream_options":{"include_usage":true}}`
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})

	t.Run("set folded deduplicates unicode aliases", func(t *testing.T) {
		in := []byte(`{"model":"m","MAX_TOKENS":16000,"max_to\u212aens":9999,"messages":[{"role":"user","content":"hi"}]}`)
		obj, ok := ParseTopLevelObject(in)
		if !ok {
			t.Fatal("parse failed")
		}
		got := string(obj.Splice(SpliceOp{
			Kind:     SpliceSetFolded,
			Key:      "max_tokens",
			RawValue: []byte(`512`),
		}))
		want := `{"model":"m","max_tokens":512,"messages":[{"role":"user","content":"hi"}]}`
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})

	t.Run("delete all keys yields empty object", func(t *testing.T) {
		in := []byte(`{"effort":"high","EFFORT":"low"}`)
		obj, ok := ParseTopLevelObject(in)
		if !ok {
			t.Fatal("parse failed")
		}
		got := string(obj.Splice(SpliceOp{Kind: SpliceDeleteFolded, Key: "effort"}))
		if got != `{}` {
			t.Fatalf("got %s, want {}", got)
		}
	})

	t.Run("empty object add key", func(t *testing.T) {
		obj, ok := ParseTopLevelObject([]byte(`{}`))
		if !ok {
			t.Fatal("parse failed")
		}
		got := string(obj.Splice(SpliceOp{
			Kind:     SpliceSetExact,
			Key:      "effort",
			RawValue: []byte(`"high"`),
		}))
		if got != `{"effort":"high"}` {
			t.Fatalf("got %s", got)
		}
	})

	t.Run("append json string handles escapes without html escaping", func(t *testing.T) {
		for _, s := range []string{"plain", `a"b\c`, "<&>", "line1\nline2", "unicode\u2028中文"} {
			got := AppendJSONString(nil, s)
			if strings.Contains(string(got), `\u003c`) || strings.Contains(string(got), `\u0026`) {
				t.Fatalf("HTML escaped %q -> %s", s, got)
			}
			var decoded string
			if err := json.Unmarshal(got, &decoded); err != nil || decoded != s {
				t.Fatalf("round-trip failed for %q -> %s -> %q (err=%v)", s, got, decoded, err)
			}
		}
	})
}

func TestScanArraySpansAndForEach(t *testing.T) {
	arr := []byte(` [ {"role":"user","content":"a"} , {"role":"assistant","content":"b"} , "tail" ] `)
	var buf [8]Span
	spans, ok := ScanArraySpansBuf(arr, buf[:0])
	if !ok || len(spans) != 3 {
		t.Fatalf("spans=%+v ok=%v", spans, ok)
	}
	if string(arr[spans[0].Start:spans[0].End]) != `{"role":"user","content":"a"}` {
		t.Fatalf("span[0]=%q", arr[spans[0].Start:spans[0].End])
	}
	if string(arr[spans[2].Start:spans[2].End]) != `"tail"` {
		t.Fatalf("span[2]=%q", arr[spans[2].Start:spans[2].End])
	}

	var first []byte
	ok = ForEachArrayElement(arr, func(elem []byte) bool {
		first = elem
		return true
	})
	if !ok || !bytes.Equal(first, []byte(`{"role":"user","content":"a"}`)) {
		t.Fatalf("first=%q ok=%v", first, ok)
	}
}

func TestSWARStringScanAndDecodeParity(t *testing.T) {
	for bVal := range 256 {
		for pad := range 16 {
			raw := make([]byte, 0, pad+4)
			raw = append(raw, '"')
			for range pad {
				raw = append(raw, 'a')
			}
			raw = append(raw, byte(bVal))
			raw = append(raw, 'z', '"')

			_, ok := skipJSONString(raw, 0)
			_, _, okLen := ScanJSONStringDecodedLen(raw, 0)
			switch {
			case bVal < 0x20:
				if ok || okLen {
					t.Fatalf("byte 0x%02x pad=%d must be rejected as control char (ok=%v okLen=%v)", bVal, pad, ok, okLen)
				}
			case bVal == '"':
				end, ok2 := skipJSONString(raw, 0)
				end2, dlen, ok3 := ScanJSONStringDecodedLen(raw, 0)
				if !ok2 || !ok3 || end != pad+2 || end2 != pad+2 || dlen != pad {
					t.Fatalf("quote at pad=%d: end=%d end2=%d dlen=%d ok=%v/%v", pad, end, end2, dlen, ok2, ok3)
				}
			case bVal == '\\':
				if ok || okLen {
					t.Fatalf("invalid escape \\z at pad=%d must be rejected", pad)
				}
			default:
				if !ok || !okLen {
					t.Fatalf("byte 0x%02x pad=%d must be accepted (ok=%v okLen=%v)", bVal, pad, ok, okLen)
				}
			}
		}
	}

	samples := []string{
		`""`,
		`"plain ascii text 0123456789"`,
		`"line1\nline2\t\"quoted\"\\slash\/end"`,
		`"\u0041\u0062\u4e2d\u6587"`,
		`"emoji:\uD83D\uDE00 and lone:\uD800 tail"`,
		`"surrogate pair at end:\uD83D\uDE80"`,
		`"mixed UTF-8 中文🚀 and \u003cscript\u003e"`,
		`"` + strings.Repeat(`abc\ndef\"ghi\u0020`, 300) + `"`,
	}
	for _, rawStr := range samples {
		raw := []byte(rawStr)
		var want string
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatalf("fixture %q invalid: %v", rawStr, err)
		}
		end, dlen, ok := ScanJSONStringDecodedLen(raw, 0)
		if !ok || end != len(raw) || dlen != len(want) {
			t.Fatalf("ScanJSONStringDecodedLen(%q) = (%d, %d, %v), want (%d, %d, true)", rawStr, end, dlen, ok, len(raw), len(want))
		}
		dlen2, ok2 := JSONStringDecodedLen(raw)
		if !ok2 || dlen2 != len(want) {
			t.Fatalf("JSONStringDecodedLen(%q) = (%d, %v), want (%d, true)", rawStr, dlen2, ok2, len(want))
		}
		var sb strings.Builder
		if !WriteUnescapedJSONString(&sb, raw, 0) || sb.String() != want {
			t.Fatalf("WriteUnescapedJSONString(%q) = %q, want %q", rawStr, sb.String(), want)
		}
		out, ok3 := AppendUnescapedJSONString(nil, raw, 0)
		if !ok3 || string(out) != want {
			t.Fatalf("AppendUnescapedJSONString(%q) = %q, want %q", rawStr, out, want)
		}
		if len(want) > 5 {
			var trunc strings.Builder
			if !WriteUnescapedJSONString(&trunc, raw, 5) || trunc.String() != want[:5] {
				t.Fatalf("WriteUnescapedJSONString(%q, max=5) = %q, want %q", rawStr, trunc.String(), want[:5])
			}
		}
	}
}

func TestWireScannersTruncatedAndMalformedNoPanic(t *testing.T) {
	samples := []string{
		`{"a":1,"b":[1,{"c":"x\n\u0041"},true,null],"d":{"e":false}}`,
		`[{"role":"user","content":"hello"}, {"role":"assistant","content":["a","b"]}]`,
	}
	for _, s := range samples {
		full := []byte(s)
		for cut := 0; cut < len(full); cut++ {
			p := full[:cut]
			var fBuf [8]TopLevelField
			if _, _, ok := ScanTopLevelFields(p, fBuf[:]); ok {
				t.Fatalf("ScanTopLevelFields accepted truncated %q", p)
			}
			if _, ok := ParseTopLevelObject(p); ok {
				t.Fatalf("ParseTopLevelObject accepted truncated %q", p)
			}
			if VisitObjectFields(p, func(TopLevelField) bool { return true }) {
				t.Fatalf("VisitObjectFields accepted truncated %q", p)
			}
			if VisitArraySpans(p, func(int, int) bool { return true }) {
				t.Fatalf("VisitArraySpans accepted truncated %q", p)
			}
			var sBuf [8]Span
			if _, _, ok := ScanArraySpans(p, sBuf[:]); ok {
				t.Fatalf("ScanArraySpans accepted truncated %q", p)
			}
			if _, ok := ScanArraySpansBuf(p, sBuf[:0]); ok {
				t.Fatalf("ScanArraySpansBuf accepted truncated %q", p)
			}
			if ForEachArrayElement(p, func([]byte) bool { return false }) {
				t.Fatalf("ForEachArrayElement accepted truncated %q", p)
			}
			_, _ = SkipJSONValue(p, 0)
			_, _, _ = ScanJSONStringDecodedLen(p, 0)
		}
	}
	for _, bad := range []string{`[1,`, `[1, `, `{"a":1,`, `{"a":1, `, `{"a":`, `"\`, `"\u12`} {
		b := []byte(bad)
		if VisitArraySpans(b, func(int, int) bool { return true }) {
			t.Fatalf("VisitArraySpans accepted %q", bad)
		}
		if VisitObjectFields(b, func(TopLevelField) bool { return true }) {
			t.Fatalf("VisitObjectFields accepted %q", bad)
		}
		if _, ok := ParseTopLevelObject(b); ok {
			t.Fatalf("ParseTopLevelObject accepted %q", bad)
		}
	}
}
