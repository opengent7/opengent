package loopguard

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestLoopGuardDetectsLoops(t *testing.T) {
	t.Run("low-diversity reasoning loop", func(t *testing.T) {
		g := New()
		secret := []byte("SECRET_")
		if g.FeedThink("Let me write SECRET_LOOP_PARTIAL") {
			t.Fatal("partial think must not trip")
		}
		thinkBacking := g.think.cur.buf[:cap(g.think.cur.buf)]
		if !bytes.Contains(thinkBacking, secret) {
			t.Fatal("expected think.cur.buf backing array to contain secret prior to trip")
		}
		if g.FeedThink(".\n") {
			t.Fatal("single line must not trip")
		}
		lines := []string{
			"Now.\n", "Writing.\n", "Go.\n", "Let me write SECRET_LOOP_TEXT.\n",
			"OK.\n", "Producing.\n", "Here.\n", "Final.\n",
		}
		tripped := false
		for i := 0; i < 60 && !tripped; i++ {
			for _, l := range lines {
				if g.FeedThink(l) {
					tripped = true
					break
				}
			}
		}
		if !tripped || !g.Tripped() {
			t.Fatalf("expected low-diversity reasoning loop to trip")
		}
		if g.think.cur.buf != nil {
			t.Fatal("expected think.cur.buf to be nil after trip")
		}
		if bytes.Contains(thinkBacking, secret) || bytes.Contains(g.unescBuf[:], secret) {
			t.Fatal("guard backing buffers retained secret text after trip")
		}
	})

	t.Run("low-diversity text loop", func(t *testing.T) {
		g := New()
		tripped := false
		for i := 0; i < 300 && !tripped; i++ {
			if g.FeedText("I will now proceed with the answer.\n") {
				tripped = true
			}
		}
		if !tripped {
			t.Fatalf("expected low-diversity text loop to trip")
		}
	})

	t.Run("run-on loop without line breaks", func(t *testing.T) {
		g := New()
		chunk := strings.Repeat("mcp ", 64)
		tripped := false
		for i := 0; i < 64 && !tripped; i++ {
			if g.FeedText(chunk) {
				tripped = true
			}
		}
		if !tripped {
			t.Fatalf("expected run-on word loop to trip")
		}
	})

	t.Run("run-on exact chinese repeat without spaces", func(t *testing.T) {
		g := New()
		chunk := strings.Repeat("正在思考中", 64)
		tripped := false
		for i := 0; i < 64 && !tripped; i++ {
			if g.FeedThink(chunk) {
				tripped = true
			}
		}
		if !tripped {
			t.Fatalf("expected run-on exact periodic loop to trip")
		}
	})

	t.Run("exact multi-sentence cycle exceeding loopDistinct", func(t *testing.T) {
		g := New()
		var block strings.Builder
		for i := 0; i < 30; i++ {
			fmt.Fprintf(&block, "Sentence number %d explains step %c clearly.\n", i, rune('A'+(i%26)))
		}
		b := block.String()
		tripped := false
		for i := 0; i < 8 && !tripped; i++ {
			if g.FeedText(b) {
				tripped = true
			}
		}
		if !tripped {
			t.Fatalf("expected exact multi-sentence cycle to trip")
		}
	})
}

func TestLoopGuardSSEProtocols(t *testing.T) {
	cases := []struct {
		name  string
		event func(i int) string
	}{
		{
			name: "anthropic thinking_delta",
			event: func(i int) string {
				phrases := []string{"Now.\\n", "Writing.\\n", "Go.\\n", "OK.\\n"}
				return fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"%s\"}}\n\n", phrases[i%len(phrases)])
			},
		},
		{
			name: "anthropic text_delta",
			event: func(_ int) string {
				return "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Let me try again.\\n\"}}\n\n"
			},
		},
		{
			name: "chat reasoning_content",
			event: func(i int) string {
				phrases := []string{"Step one.\\n", "Step two.\\n", "Step three.\\n"}
				return fmt.Sprintf("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"%s\"}}]}\n\n", phrases[i%len(phrases)])
			},
		},
		{
			name: "responses output_text",
			event: func(_ int) string {
				return "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Repeating output line.\\n\"}\n\n"
			},
		},
		{
			name: "responses reasoning_text",
			event: func(_ int) string {
				return "event: response.reasoning_text.delta\ndata: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"Repeating reasoning line.\\n\"}\n\n"
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stream strings.Builder
			for i := 0; i < 300; i++ {
				stream.WriteString(tc.event(i))
			}
			raw := []byte(stream.String())
			for _, chunkSize := range []int{7, 64, 512} {
				g := New()
				tripped := false
				for off := 0; off < len(raw) && !tripped; off += chunkSize {
					if g.FeedSSE(raw[off:min(off+chunkSize, len(raw))]) {
						tripped = true
					}
				}
				if !tripped {
					t.Fatalf("chunk %d: expected SSE loop to trip", chunkSize)
				}
			}
		})
	}
}

func TestLoopGuardZeroFalsePositives(t *testing.T) {
	t.Run("large Go source code with repeated idioms", func(t *testing.T) {
		g := New()
		var code strings.Builder
		code.WriteString("package service\n\nimport (\n\t\"context\"\n\t\"fmt\"\n)\n\n")
		for i := 0; i < 120; i++ {
			fmt.Fprintf(&code, "func HandleItem%d(ctx context.Context, id string) error {\n", i)
			fmt.Fprintf(&code, "\titem, err := loadRecord%d(ctx, id)\n", i)
			code.WriteString("\tif err != nil {\n")
			fmt.Fprintf(&code, "\t\treturn fmt.Errorf(\"load item %d: %%w\", err)\n", i)
			code.WriteString("\t}\n")
			fmt.Fprintf(&code, "\tif err := validateRecord%d(item); err != nil {\n", i)
			code.WriteString("\t\treturn err\n")
			code.WriteString("\t}\n")
			fmt.Fprintf(&code, "\treturn saveRecord%d(ctx, item)\n", i)
			code.WriteString("}\n\n")
		}
		if g.FeedText(code.String()) {
			t.Fatalf("false positive on realistic Go code")
		}
	})

	t.Run("large Markdown table with 400 rows", func(t *testing.T) {
		g := New()
		var md strings.Builder
		md.WriteString("| ID | Service | Region | Status | Latency |\n")
		md.WriteString("|---|---|---|---|---|\n")
		regions := []string{"us-east-1", "eu-west-1", "ap-southeast-1", "us-west-2"}
		for i := 0; i < 400; i++ {
			fmt.Fprintf(&md, "| svc-%04d | worker-pool-%d | %s | healthy | %dms |\n",
				i, i%37, regions[i%len(regions)], 10+(i*7)%250)
		}
		if g.FeedText(md.String()) {
			t.Fatalf("false positive on Markdown table")
		}
	})

	t.Run("structured access logs with 400 lines", func(t *testing.T) {
		g := New()
		var logs strings.Builder
		for i := 0; i < 400; i++ {
			fmt.Fprintf(&logs, "2026-12-04T12:%02d:%02dZ INFO request_id=req_%06x tenant=tnt_%d path=/api/v1/projects/%d status=200 duration_ms=%d\n",
				(i/60)%60, i%60, i*7919, i%15, i, 5+(i*13)%300)
		}
		if g.FeedText(logs.String()) {
			t.Fatalf("false positive on access logs")
		}
	})

	t.Run("non-word braces rules hex and numeric rows", func(t *testing.T) {
		g := New()
		var buf strings.Builder
		for i := 0; i < 400; i++ {
			buf.WriteString("}\n")
			buf.WriteString("----------------\n")
			buf.WriteString("0x00 0x01 0x02 0xff\n")
			buf.WriteString("12345 67890 0.001\n")
		}
		if g.FeedText(buf.String()) {
			t.Fatalf("false positive on non-word delimiter/numeric/hex lines")
		}
	})

	t.Run("long unbroken JSON and base64 lines", func(t *testing.T) {
		g := New()
		var line strings.Builder
		line.WriteString(`{"items":[`)
		for i := 0; i < 600; i++ {
			if i > 0 {
				line.WriteByte(',')
			}
			fmt.Fprintf(&line, `{"id":"item_%d","name":"alpha_%d_beta_%d","score":%d}`, i, i, i*3, i*17)
		}
		line.WriteString("]}\n")
		if g.FeedText(line.String()) {
			t.Fatalf("false positive on long unbroken JSON line")
		}
	})
}

func FuzzLoopGuard(f *testing.F) {
	f.Add([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\\n\"}}\n\n"))
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"repeat.\"}}]}\n\n"))
	f.Add([]byte(strings.Repeat("mcp ", 256)))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			data = data[:64<<10]
		}
		g1 := New()
		g1.FeedSSE(data)
		if len(g1.pending) > pendingMost {
			t.Fatalf("pending exceeded cap: %d", len(g1.pending))
		}
		g2 := New()
		g2.FeedText(string(data))
		g3 := New()
		g3.FeedThink(string(data))
		g4 := New()
		g4.FeedToolArgs(string(data), false)
	})
}

func TestLoopGuardBlankToolArguments(t *testing.T) {
	t.Run("responses function_call_arguments blank runaway trips", func(t *testing.T) {
		g := New()
		chunk := fmt.Sprintf("event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":%q}\n\n", strings.Repeat(" ", 1024))
		tripped := false
		for i := 0; i < 40 && !tripped; i++ {
			if g.FeedSSE([]byte(chunk)) {
				tripped = true
			}
		}
		if !tripped {
			t.Fatal("expected runaway blank function_call_arguments to trip")
		}
	})

	t.Run("json escaped newlines and unicode spaces trip", func(t *testing.T) {
		g := New()
		chunk := strings.Repeat(`\n\t\u0020`, 1024)
		tripped := false
		for i := 0; i < 20 && !tripped; i++ {
			if g.FeedToolArgs(chunk, false) {
				tripped = true
			}
		}
		if !tripped {
			t.Fatal("expected JSON-escaped whitespace runaway to trip")
		}
	})

	t.Run("escaped backslash before n does not count as blank", func(t *testing.T) {
		g := New()
		chunk := strings.Repeat(`\\n`, 20000)
		if g.FeedToolArgs(chunk, false) {
			t.Fatal("escaped literal backslash-n must not trip blank guard")
		}
	})

	t.Run("anthropic input_json_delta and chat tool_calls trip", func(t *testing.T) {
		ga := New()
		achunk := fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%q}}\n\n", strings.Repeat("\t", 2048))
		for i := 0; i < 20 && !ga.Tripped(); i++ {
			ga.FeedSSE([]byte(achunk))
		}
		if !ga.Tripped() {
			t.Fatal("expected Anthropic input_json_delta blank runaway to trip")
		}

		gc := New()
		cchunk := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":%q}}]}}]}\n\n", strings.Repeat(" ", 2048))
		for i := 0; i < 20 && !gc.Tripped(); i++ {
			gc.FeedSSE([]byte(cchunk))
		}
		if !gc.Tripped() {
			t.Fatal("expected Chat tool_calls arguments blank runaway to trip")
		}
	})
}

func TestLoopGuardSSEEdgeCasesUnicodeKeyOrderAndDroppedStream(t *testing.T) {
	t.Run("unicode escapes and arbitrary key order trip without retaining secrets", func(t *testing.T) {
		g := New()
		secret := []byte("SECRET_TOKEN")

		if g.FeedThink("partial SECRET_TOKEN_THINK") {
			t.Fatal("partial think seed must not trip")
		}
		if cap(g.think.cur.buf) == 0 {
			t.Fatal("expected think.cur.buf to be allocated")
		}
		thinkBacking := g.think.cur.buf[:cap(g.think.cur.buf)]
		if !bytes.Contains(thinkBacking, secret) {
			t.Fatal("expected think.cur.buf backing array to contain secret before trip")
		}

		pair := "data: {\"delta\":{\"text\":\"SECRET_TOKEN_\\u0041 \",\"type\":\"text_delta\"},\"type\":\"content_block_delta\"}\n\n" +
			"data: {\"delta\":{\"text\":\"repeat.\\n\",\"type\":\"text_delta\"},\"type\":\"content_block_delta\"}\n\n"
		raw := []byte(strings.Repeat(pair, 300))

		var (
			pendingBacking []byte
			textBacking    []byte
			sawPending     bool
			sawText        bool
			tripped        bool
		)
		for i := 0; i < len(raw) && !tripped; i++ {
			if g.FeedSSE(raw[i : i+1]) {
				tripped = true
				break
			}
			if cap(g.pending) > 0 {
				pendingBacking = g.pending[:cap(g.pending)]
				if bytes.Contains(pendingBacking, secret) {
					sawPending = true
				}
			}
			if cap(g.text.cur.buf) > 0 {
				textBacking = g.text.cur.buf[:cap(g.text.cur.buf)]
				if bytes.Contains(textBacking, secret) {
					sawText = true
				}
			}
			if bytes.Contains(g.unescBuf[:], secret) {
				t.Fatal("unescBuf retained secret bytes between SSE chunks")
			}
		}
		if !tripped || !g.Tripped() {
			t.Fatal("expected 1-byte fragmented unicode-escaped SSE loop to trip")
		}
		if !sawPending || !sawText {
			t.Fatalf("expected backing arrays to observe secret prior to trip (sawPending=%v sawText=%v)", sawPending, sawText)
		}
		if g.pending != nil || g.text.cur.buf != nil || g.think.cur.buf != nil {
			t.Fatalf("expected guard buffers to be nil after trip: pending=%v text=%v think=%v",
				g.pending != nil, g.text.cur.buf != nil, g.think.cur.buf != nil)
		}
		if bytes.Contains(g.unescBuf[:], secret) {
			t.Fatalf("unescBuf backing array retained secret after trip")
		}
		if bytes.Contains(pendingBacking, secret) {
			t.Fatalf("pending backing array retained secret after trip")
		}
		if bytes.Contains(textBacking, secret) {
			t.Fatalf("text.cur backing array retained secret after trip")
		}
		if bytes.Contains(thinkBacking, secret) {
			t.Fatalf("think.cur backing array retained secret after trip")
		}
	})

	t.Run("dropped mid-stream partial SSE frame does not panic or false-trip", func(t *testing.T) {
		g := New()
		g.FeedSSE([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"normal sentence one.\\n\"}}]}\n"))
		g.FeedSSE([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"truncated mid-frame"))
		if g.Tripped() {
			t.Fatal("dropped mid-stream frame must not false-trip")
		}
		if len(g.pending) == 0 || len(g.pending) > pendingMost {
			t.Fatalf("unexpected pending length: %d", len(g.pending))
		}
	})
}

func TestLoopGuardPendingAndCurBufBoundedGrowthPrivacy(t *testing.T) {
	t.Run("pending reallocation zeroes abandoned backing array and caps at pendingMost", func(t *testing.T) {
		g := New()
		secret := []byte("SECRET_PENDING_REALLOC")
		first := append([]byte("data: "), secret...)
		g.FeedSSE(first)
		if len(g.pending) != len(first) || cap(g.pending) != 256 {
			t.Fatalf("unexpected initial pending len=%d cap=%d", len(g.pending), cap(g.pending))
		}
		oldBacking := g.pending[:cap(g.pending)]
		if !bytes.Contains(oldBacking, secret) {
			t.Fatal("expected initial pending backing array to contain secret")
		}

		g.FeedSSE(bytes.Repeat([]byte("a"), 300))
		if bytes.Contains(oldBacking, secret) {
			t.Fatal("abandoned pending backing array retained secret after reallocation")
		}
		if cap(g.pending) > pendingMost {
			t.Fatalf("pending cap=%d exceeded pendingMost=%d", cap(g.pending), pendingMost)
		}

		secondBacking := g.pending[:cap(g.pending)]
		if !bytes.Contains(secondBacking, secret) {
			t.Fatal("expected second pending backing array to contain secret before overflow drop")
		}
		g.FeedSSE(bytes.Repeat([]byte("b"), pendingMost))
		if g.pending != nil {
			t.Fatalf("expected pending to be nil after exceeding pendingMost, got len=%d", len(g.pending))
		}
		if bytes.Contains(secondBacking, secret) {
			t.Fatal("pending backing array retained secret after oversized drop")
		}
	})

	t.Run("oversized split line with newline zeroes pending and still scans trailing lines", func(t *testing.T) {
		g := New()
		secret := []byte("SECRET_OVERSIZED_SPLIT")
		g.FeedSSE(append([]byte("data: "), secret...))
		oldBacking := g.pending[:cap(g.pending)]

		var tail strings.Builder
		tail.WriteString(strings.Repeat("x", pendingMost))
		tail.WriteByte('\n')
		for range 300 {
			tail.WriteString("data: {\"type\":\"response.output_text.delta\",\"delta\":\"Repeating tail line.\\n\"}\n\n")
		}
		if !g.FeedSSE([]byte(tail.String())) {
			t.Fatal("expected loop in trailing SSE lines after oversized split line to trip")
		}
		if bytes.Contains(oldBacking, secret) {
			t.Fatal("pending backing array retained secret after oversized split line")
		}
	})

	t.Run("exact pendingMost split line and split CRLF are processed cleanly", func(t *testing.T) {
		g := New()
		pair := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Split crlf line.\\n\"}\r\n\r\n"
		for range 300 {
			if g.FeedSSE([]byte(pair[:len(pair)-3])) {
				break
			}
			if g.FeedSSE([]byte(pair[len(pair)-3:])) {
				break
			}
		}
		if !g.Tripped() {
			t.Fatal("expected split CRLF SSE loop to trip")
		}

		g2 := New()
		half := pendingMost / 2
		g2.FeedSSE(bytes.Repeat([]byte("x"), half))
		if len(g2.pending) != half || cap(g2.pending) > pendingMost {
			t.Fatalf("unexpected half pending len=%d cap=%d", len(g2.pending), cap(g2.pending))
		}
		g2.FeedSSE(append(bytes.Repeat([]byte("y"), pendingMost-half), '\n'))
		if g2.pending != nil {
			t.Fatalf("expected large cap pending to be released after newline, got cap=%d", cap(g2.pending))
		}
	})

	t.Run("curBuf grow zeroes abandoned backing array and guards overflow", func(t *testing.T) {
		var cb curBuf
		secret := []byte("SECRET_CURBUF_TOKEN")
		for _, c := range secret {
			cb.appendByte(c)
		}
		if cap(cb.buf) != 64 {
			t.Fatalf("expected initial curBuf cap 64, got %d", cap(cb.buf))
		}
		oldBacking := cb.buf[:cap(cb.buf)]
		if !bytes.Contains(oldBacking, secret) {
			t.Fatal("expected curBuf backing array to contain secret")
		}
		for range 80 {
			cb.appendByte('z')
		}
		if bytes.Contains(oldBacking, secret) {
			t.Fatal("abandoned curBuf backing array retained secret after grow")
		}
		if cap(cb.buf) > curBufMax {
			t.Fatalf("curBuf cap=%d exceeded curBufMax=%d", cap(cb.buf), curBufMax)
		}

		for _, badExtra := range []int{math.MaxInt, curBufMax + 1} {
			func(extra int) {
				defer func() {
					if recover() == nil {
						t.Fatalf("expected curBuf.grow(%d) to panic on capacity limit breach", extra)
					}
				}()
				cb.grow(extra)
			}(badExtra)
		}
		cb.Clear()
	})
}

func TestFastPathBoundaryEquivalence(t *testing.T) {
	t.Run("runOn resets on non-periodic medium line for text and tool args", func(t *testing.T) {
		periodicUnit := strings.Repeat("alpha beta gamma ", 260)
		var nonPeriodic strings.Builder
		for i := range 90 {
			fmt.Fprintf(&nonPeriodic, "tok%d_%d ", i, i*31+7)
		}
		medLine := nonPeriodic.String()

		g := New()
		if g.FeedText(periodicUnit) {
			t.Fatal("first periodic unit should not trip alone")
		}
		if g.text.runOn != 1 {
			t.Fatalf("expected text.runOn=1, got %d", g.text.runOn)
		}
		if g.FeedText(medLine + "\n") {
			t.Fatal("medium non-periodic line should not trip")
		}
		if g.text.runOn != 0 {
			t.Fatalf("expected text.runOn reset to 0, got %d", g.text.runOn)
		}
		if g.FeedText(periodicUnit) {
			t.Fatal("single periodic unit after reset should not trip")
		}
		if !g.FeedText(periodicUnit) {
			t.Fatal("two consecutive periodic units must trip")
		}

		g2 := New()
		for i := range argRunOnUnits - 1 {
			if g2.FeedToolArgs(periodicUnit, true) {
				t.Fatalf("tool args tripped too early at unit %d", i)
			}
		}
		if g2.argLoop.runOn != argRunOnUnits-1 {
			t.Fatalf("expected argLoop.runOn=%d, got %d", argRunOnUnits-1, g2.argLoop.runOn)
		}
		if g2.FeedToolArgs(medLine+"\n", true) {
			t.Fatal("medium non-periodic tool arg line should not trip")
		}
		if g2.argLoop.runOn != 0 {
			t.Fatalf("expected argLoop.runOn reset to 0, got %d", g2.argLoop.runOn)
		}
		tripped := false
		for range argRunOnUnits {
			if g2.FeedToolArgs(periodicUnit, true) {
				tripped = true
				break
			}
		}
		if !tripped {
			t.Fatal("argRunOnUnits consecutive periodic tool arg units must trip")
		}
	})

	t.Run("unescDyn scrubs plaintext immediately after FeedSSE", func(t *testing.T) {
		g := New()
		secret := "SUPER_SECRET_PAYLOAD_999"
		body := strings.Repeat("x", 600) + secret + `\n`
		ev := []byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + body + `"}}` + "\n\n")
		if g.FeedSSE(ev) {
			t.Fatal("unexpected trip")
		}
		if cap(g.unescDyn) == 0 {
			t.Fatal("expected unescDyn to be allocated for >512B escaped delta")
		}
		backing := g.unescDyn[:cap(g.unescDyn)]
		if bytes.Contains(backing, []byte(secret)) {
			t.Fatal("unescDyn retained plaintext secret after FeedSSE returned")
		}
		for i, b := range backing {
			if b != 0 {
				t.Fatalf("unescDyn byte %d not zeroed: %d", i, b)
			}
		}
	})

	t.Run("unescDyn and unescBuf preallocate exact invalid-UTF8 upper bound with zero intermediate reallocation", func(t *testing.T) {
		marker := []byte("SECRET_UTF8_REALLOC_MARKER_42")

		for _, tc := range []struct {
			name      string
			ffCount   int
			tail      string
			expectOK  bool
			expectDyn bool
		}{
			{name: "medium_valid_tail_480xff", ffCount: 480, tail: `\n`, expectOK: true, expectDyn: true},
			{name: "medium_error_tail_480xff", ffCount: 480, tail: `\x`, expectOK: false, expectDyn: true},
			{name: "small_boundary_220xff", ffCount: 220, tail: `\n`, expectOK: true, expectDyn: true},
			{name: "tiny_stack_buf_40xff", ffCount: 40, tail: `\n`, expectOK: true, expectDyn: false},
			{name: "huge_over_retain_24000xff", ffCount: 24000, tail: `\n`, expectOK: true, expectDyn: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rawStr := make([]byte, 0, len(marker)+tc.ffCount+8)
				rawStr = append(rawStr, '"')
				rawStr = append(rawStr, marker...)
				rawStr = append(rawStr, bytes.Repeat([]byte{0xff}, tc.ffCount)...)
				rawStr = append(rawStr, tc.tail...)
				rawStr = append(rawStr, '"')

				inner := rawStr[1 : len(rawStr)-1]
				need := unescapedMaxLen(inner)
				orig := make([]byte, 0, need)
				unesc, ok := wire.AppendUnescapedJSONString(orig, rawStr, 0)
				if ok != tc.expectOK {
					t.Fatalf("AppendUnescapedJSONString ok=%v want %v", ok, tc.expectOK)
				}
				if cap(unesc) != cap(orig) || &orig[:1][0] != &unesc[:1][0] {
					t.Fatalf("unexpected reallocation during invalid UTF-8 unescape: cap(orig)=%d cap(out)=%d", cap(orig), cap(unesc))
				}
				scrubPair(orig, unesc)
				for i, b := range orig[:cap(orig)] {
					if b != 0 {
						t.Fatalf("byte %d not zeroed after scrubPair: %d", i, b)
					}
				}

				g := New()
				if tc.expectOK {
					ev := make([]byte, 0, len(rawStr)+128)
					ev = append(ev, `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`...)
					ev = append(ev, rawStr...)
					ev = append(ev, "}}\n\n"...)
					if g.FeedSSE(ev) {
						t.Fatal("unexpected trip")
					}
				} else if g.feedJSONString(rawStr, feedKindText, 0) {
					t.Fatal("unexpected trip on malformed escape")
				}
				if tc.expectDyn && cap(g.unescDyn) < need {
					t.Fatalf("expected unescDyn cap >= %d, got %d", need, cap(g.unescDyn))
				}
				if cap(g.unescDyn) > 0 {
					dynBacking := g.unescDyn[:cap(g.unescDyn)]
					if bytes.Contains(dynBacking, marker) {
						t.Fatal("unescDyn retained plaintext marker after FeedSSE")
					}
					for i, b := range dynBacking {
						if b != 0 {
							t.Fatalf("unescDyn byte %d not zeroed: %d", i, b)
						}
					}
				}
				if bytes.Contains(g.unescBuf[:], marker) {
					t.Fatal("unescBuf retained plaintext marker after FeedSSE")
				}
				for i, b := range g.unescBuf {
					if b != 0 {
						t.Fatalf("unescBuf byte %d not zeroed: %d", i, b)
					}
				}
			})
		}
	})

	t.Run("reused argLoop still isolates and detects loops across tool boundaries", func(t *testing.T) {
		g := New()
		for call := range 10 {
			g.FeedSSE([]byte(fmt.Sprintf("data: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t_%d\",\"name\":\"write\"}}\n\n", call, call)))
			for i := range 20 {
				ev := fmt.Sprintf("data: {\"type\":\"content_block_delta\",\"index\":%d,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"repeated tool line forever\\\\n\"}}\n\n", call)
				if g.FeedSSE([]byte(ev)) {
					t.Fatalf("false trip on tool call %d iter %d", call, i)
				}
			}
			g.FeedSSE([]byte(fmt.Sprintf("data: {\"type\":\"content_block_stop\",\"index\":%d}\n\n", call)))
		}
		if g.argLoop == nil || g.argLoop.n != 0 || g.argActive {
			t.Fatalf("expected reused reset argLoop, got argLoop=%v active=%v", g.argLoop != nil, g.argActive)
		}
		tripped := false
		for range 700 {
			ev := `data: {"type":"content_block_delta","index":10,"delta":{"type":"input_json_delta","partial_json":"repeated tool line forever\\n"}}` + "\n\n"
			if g.FeedSSE([]byte(ev)) {
				tripped = true
				break
			}
		}
		if !tripped {
			t.Fatal("expected reused argLoop to trip on sustained repeating tool args")
		}
		if g.argLoop != nil {
			t.Fatal("expected argLoop released on trip")
		}
	})
}
