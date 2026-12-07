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
