package wire

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// Exhaustive proof over all 1,112,064 Unicode scalar values (0..0x10FFFF minus surrogates):
// foldCanonical(a) == foldCanonical(b) <=> strings.EqualFold(a, b).
func TestInvariantFoldCanonicalExhaustiveUnicode(t *testing.T) {
	const expectedScalars = 1_112_064

	reps := make([]rune, unicode.MaxRune+1)
	first := make(map[rune]rune, expectedScalars)
	multi := make(map[rune][]rune, 2048)
	scalarCount := 0

	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		scalarCount++
		s := string(r)
		repStr := foldCanonical(s)
		rep, size := utf8.DecodeRuneInString(repStr)
		if size != len(repStr) || rep == utf8.RuneError && size <= 1 {
			t.Fatalf("U+%04X: foldCanonical(%q) = %q is not a single valid rune", r, s, repStr)
		}
		if foldCanonical(repStr) != repStr {
			t.Fatalf("U+%04X: foldCanonical is not idempotent: foldCanonical(%q) = %q", r, repStr, foldCanonical(repStr))
		}
		reps[r] = rep
		if prev, exists := first[rep]; exists {
			if _, hasMulti := multi[rep]; !hasMulti {
				multi[rep] = []rune{prev, r}
			} else {
				multi[rep] = append(multi[rep], r)
			}
		} else {
			first[rep] = r
		}
	}
	if scalarCount != expectedScalars {
		t.Fatalf("checked %d scalar values, want %d", scalarCount, expectedScalars)
	}

	// Soundness: foldCanonical(a) == foldCanonical(b) => strings.EqualFold(a, b).
	for rep, members := range multi {
		for _, a := range members {
			sa := string(a)
			for _, b := range members {
				sb := string(b)
				if !strings.EqualFold(sa, sb) {
					t.Fatalf("soundness violation in class U+%04X: U+%04X and U+%04X collide in foldCanonical but EqualFold is false", rep, a, b)
				}
			}
		}
	}

	// Completeness: strings.EqualFold(a, b) => foldCanonical(a) == foldCanonical(b).
	// Verify every scalar's SimpleFold / case-mapping neighbors share the same representative,
	// and explicitly cross-check every ASCII rune against all multi-member fold classes.
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		f := unicode.SimpleFold(r)
		if reps[r] != reps[f] {
			t.Fatalf("completeness violation: U+%04X (rep U+%04X) and SimpleFold U+%04X (rep U+%04X) differ", r, reps[r], f, reps[f])
		}
		if f != r && !strings.EqualFold(string(r), string(f)) {
			t.Fatalf("stdlib invariant broken: EqualFold(U+%04X, SimpleFold=U+%04X) is false", r, f)
		}
		for _, mapped := range [3]rune{unicode.ToLower(r), unicode.ToUpper(r), unicode.ToTitle(r)} {
			if mapped != r && reps[r] != reps[mapped] && strings.EqualFold(string(r), string(mapped)) {
				t.Fatalf("completeness violation: U+%04X (rep U+%04X) and mapped U+%04X (rep U+%04X) differ", r, reps[r], mapped, reps[mapped])
			}
		}
	}

	for a := rune(0); a < 128; a++ {
		sa := string(a)
		for _, members := range multi {
			for _, b := range members {
				gotEq := reps[a] == reps[b]
				wantEq := strings.EqualFold(sa, string(b))
				if gotEq != wantEq {
					t.Fatalf("cross-check mismatch for ASCII U+%04X vs U+%04X: foldCanonical=%v EqualFold=%v", a, b, gotEq, wantEq)
				}
			}
		}
	}

	// Multi-rune homomorphism check (including ASCII, Kelvin U+212A, Long-S U+017F, Greek, Deseret non-BMP).
	pairs := [][2]string{
		{"max_tokens", "MAX_TO\u212aENS"},
		{"stream", "\u017fTREAM"},
		{"reasoning", "REA\u017fONING"},
		{"\U00010400abc", "\U00010428ABC"},
		{"\u0391\u03a3\u03c2", "\u03b1\u03c3\u03c3"},
		{"stream", "stream_options"},
		{"type", "TYPE\u017f"},
	}
	for _, p := range pairs {
		got := foldCanonical(p[0]) == foldCanonical(p[1])
		want := strings.EqualFold(p[0], p[1])
		if got != want {
			t.Fatalf("multi-rune mismatch for (%q, %q): foldCanonical=%v EqualFold=%v", p[0], p[1], got, want)
		}
	}
}

// Universal UTF-8 validity, idempotence, and MG-5 regression proof for fixText / textBody.
func TestInvariantFixTextUniversalUTF8(t *testing.T) {
	check := func(name string, in []byte) []byte {
		t.Helper()
		out := fixText(in)
		if !utf8.Valid(out) {
			t.Fatalf("%s: fixText(%x) emitted invalid UTF-8: %x", name, in, out)
		}
		if needsText(out) {
			t.Fatalf("%s: needsText(fixText(%x)) is still true (out=%x)", name, in, out)
		}
		if again := fixText(out); !bytes.Equal(again, out) {
			t.Fatalf("%s: fixText not idempotent: first=%x second=%x", name, out, again)
		}
		return out
	}

	// MG-5 exact counterexamples.
	out1 := check("mg5-backslash-0xff", []byte("{\"a\":\"\\\xff\"}"))
	if !bytes.Equal(out1, []byte("{\"a\":\"\\\uFFFD\"}")) {
		t.Fatalf("mg5-backslash-0xff unexpected output: %x", out1)
	}
	out2 := check("mg5-backslash-multibyte-and-surrogate", []byte("{\"a\":\"\\\xc3\xa9\",\"b\":\"\\uD800\"}"))
	if !bytes.Equal(out2, []byte("{\"a\":\"\\é\",\"b\":\"\\ufffd\"}")) {
		t.Fatalf("mg5-backslash-multibyte-and-surrogate unexpected output: %q (%x)", out2, out2)
	}

	// Exhaustive all 256 single-byte values across critical syntactic contexts.
	for b := range 256 {
		bb := byte(b)
		check("raw-byte", []byte{bb})
		check("escaped-byte", []byte{'\\', bb})
		check("double-escaped-byte", []byte{'\\', '\\', bb})
		check("u-prefix-byte", []byte{'\\', 'u', bb})
		check("json-escaped-byte", []byte{'{', '"', 'a', '"', ':', '"', '\\', bb, '"', '}'})
		check("json-escaped-with-surrogate", append([]byte{'{', '"', 'a', '"', ':', '"', '\\', bb, '"', ','}, []byte(`"b":"\uD800"}`)...))
	}

	// Exhaustive all 65,536 two-byte sequences following a backslash.
	var pair [3]byte
	pair[0] = '\\'
	for b1 := range 256 {
		pair[1] = byte(b1)
		for b2 := range 256 {
			pair[2] = byte(b2)
			out := fixText(pair[:])
			if !utf8.Valid(out) {
				t.Fatalf("escaped pair [%02x %02x]: invalid UTF-8 output %x", b1, b2, out)
			}
			if again := fixText(out); !bytes.Equal(again, out) {
				t.Fatalf("escaped pair [%02x %02x]: not idempotent: %x vs %x", b1, b2, out, again)
			}
		}
	}

	// Multi-byte runes, truncated sequences, and surrogate edge cases.
	edgeCases := []struct {
		name string
		in   []byte
		want []byte
	}{
		{"valid-2byte-after-slash", []byte("\\\xc3\xa9"), []byte("\\é")},
		{"valid-3byte-after-slash", []byte("\\\xe4\xb8\xad"), []byte("\\中")},
		{"valid-4byte-after-slash", []byte("\\\xf0\x9f\x9a\x80"), []byte("\\🚀")},
		{"valid-fffd-after-slash", []byte("\\\xef\xbf\xbd"), []byte("\\\uFFFD")},
		{"truncated-2byte-after-slash", []byte("\\\xc3"), []byte("\\\uFFFD")},
		{"truncated-3byte-after-slash", []byte("\\\xe4\xb8"), []byte("\\\uFFFD\uFFFD")},
		{"truncated-4byte-after-slash", []byte("\\\xf0\x9f\x98"), []byte("\\\uFFFD\uFFFD\uFFFD")},
		{"valid-surrogate-pair", []byte(`"\uD83D\uDE00"`), []byte(`"\uD83D\uDE00"`)},
		{"lone-high-surrogate", []byte(`"\uD800"`), []byte(`"\ufffd"`)},
		{"lone-low-surrogate", []byte(`"\uDC00"`), []byte(`"\ufffd"`)},
		{"high-then-valid-pair", []byte(`"\uD800\uD83D\uDE00"`), []byte(`"\ufffd\uD83D\uDE00"`)},
		{"escaped-backslash-before-surrogate", []byte(`"\\uD800"`), []byte(`"\\uD800"`)},
		{"triple-backslash-before-surrogate", []byte(`"\\\uD800"`), []byte(`"\\\ufffd"`)},
		{"trailing-backslash", []byte(`"abc\`), []byte(`"abc\`)},
	}
	for _, tc := range edgeCases {
		got := check(tc.name, tc.in)
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("%s: got %x (%q), want %x (%q)", tc.name, got, got, tc.want, tc.want)
		}
	}

	// textBody guarantees UTF-8 validity on JSON bodies and zero-copy passthrough on already-valid bodies.
	hdr := http.Header{"Content-Type": []string{"application/json"}}
	valid := []byte(`{"model":"gpt-5","text":"hello é 中 🚀 \uD83D\uDE00"}`)
	if got := textBody(hdr, valid); !bytes.Equal(got, valid) || &got[0] != &valid[0] {
		t.Fatalf("expected zero-copy passthrough on valid JSON body")
	}
	bad := []byte("{\"a\":\"\\\xff\",\"b\":\"\\\xc3\xa9\",\"c\":\"\\uD800\"}")
	if fixed := textBody(hdr, bad); !utf8.Valid(fixed) {
		t.Fatalf("textBody emitted invalid UTF-8: %x", fixed)
	}
}

type chunkedReader struct {
	data  []byte
	chunk int
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), c.chunk, len(c.data))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

// Split-invariance proof for scanSSELines and ReadSSE across all chunk sizes 1..N.
func TestInvariantScanSSELinesSplitInvariance(t *testing.T) {
	streams := []struct {
		name string
		raw  string
	}{
		{
			name: "mixed-lf-crlf-cr-and-multiline-data",
			raw: "event: msg\r\ndata: line1\rdata: line2\n\r\n" +
				": keepalive\r\r" +
				"event: done\ndata: {\"ok\":true}\r\n\n" +
				"data: trailing-no-eol",
		},
		{
			name: "trailing-cr-at-eof-and-consecutive-breaks",
			raw:  "data: a\r\r\r\ndata: b\n\r\ndata: c\r",
		},
		{
			name: "bare-json-error-and-comments",
			raw:  ": ping\n{\"error\":{\"type\":\"rate_limit\"}}\r\nevent: end\r\ndata: [DONE]\r\n\r\n",
		},
		{
			name: "empty-data-lines-all-line-endings",
			raw:  "data:\r\ndata:\rdata: x\ndata:\r\n\r\ndata:\n\n",
		},
	}

	scanAll := func(raw string, chunk int) ([]string, error) {
		sc := bufio.NewScanner(&chunkedReader{data: []byte(raw), chunk: chunk})
		sc.Split(scanSSELines())
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		return lines, sc.Err()
	}

	type ssePair struct{ event, data string }
	readAll := func(raw string, chunk int) ([]ssePair, error) {
		var out []ssePair
		err := ReadSSE(&chunkedReader{data: []byte(raw), chunk: chunk}, func(event, data string) error {
			out = append(out, ssePair{event: event, data: data})
			return nil
		})
		return out, err
	}

	for _, tc := range streams {
		t.Run(tc.name, func(t *testing.T) {
			wantLines, err := scanAll(tc.raw, len(tc.raw)+1)
			if err != nil {
				t.Fatalf("reference scan failed: %v", err)
			}
			wantEvents, err := readAll(tc.raw, len(tc.raw)+1)
			if err != nil {
				t.Fatalf("reference ReadSSE failed: %v", err)
			}
			for chunkSize := 1; chunkSize <= len(tc.raw); chunkSize++ {
				gotLines, err := scanAll(tc.raw, chunkSize)
				if err != nil {
					t.Fatalf("chunk=%d scan error: %v", chunkSize, err)
				}
				if !slices.Equal(gotLines, wantLines) {
					t.Fatalf("chunk=%d lines mismatch:\n got: %q\nwant: %q", chunkSize, gotLines, wantLines)
				}
				gotEvents, err := readAll(tc.raw, chunkSize)
				if err != nil {
					t.Fatalf("chunk=%d ReadSSE error: %v", chunkSize, err)
				}
				if !slices.Equal(gotEvents, wantEvents) {
					t.Fatalf("chunk=%d events mismatch:\n got: %+v\nwant: %+v", chunkSize, gotEvents, wantEvents)
				}
			}
		})
	}
}
