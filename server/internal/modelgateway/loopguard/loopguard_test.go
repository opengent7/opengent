package loopguard

import (
	"fmt"
	"strings"
	"testing"
)

func TestLoopGuardDetectsLoops(t *testing.T) {
	t.Run("low-diversity reasoning loop", func(t *testing.T) {
		g := New()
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
		// Privacy redline: no retained text in Guard struct after tripping.
		if dump := fmt.Sprintf("%+v", g); strings.Contains(dump, "SECRET_") {
			t.Fatalf("guard retained secret text: %s", dump)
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
		// 30 distinct sentences (> loopDistinct = 24), repeated 6 times (180 units >= 4*30 = 120, >= 128).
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

// TestLoopGuardZeroFalsePositives verifies realistic large code files, Markdown tables,
// structured logs, numeric/hex dumps, and long single-line JSON/base64 payloads do NOT trip.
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
	})
}
