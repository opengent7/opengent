package loopguard

import (
	"fmt"
	"strings"
	"testing"
)

func TestLoopGuardToolArgRepetitionAndBoundaries(t *testing.T) {
	t.Run("detects sustained repeating lines in tool arguments", func(t *testing.T) {
		g := New()
		chunk := strings.Repeat(`{"key":"repeated line of text here"}\n`, 4)
		tripped := false
		for i := 0; i < 300; i++ {
			if g.FeedToolArgs(chunk, false) {
				tripped = true
				break
			}
		}
		if !tripped {
			t.Fatal("expected FeedToolArgs to trip on sustained repeating lines")
		}
	})

	t.Run("resets arg state across Anthropic content_block_start boundaries", func(t *testing.T) {
		g := New()
		for call := 0; call < 6; call++ {
			g.FeedSSE([]byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"write\"}}\n\n"))
			for i := 0; i < 120; i++ {
				line := `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"repeated line of text here\\n"}}` + "\n\n"
				if g.FeedSSE([]byte(line)) {
					t.Fatalf("false positive on separate tool call %d iteration %d", call, i)
				}
			}
			g.FeedSSE([]byte("data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"))
		}
	})

	t.Run("isolates parallel Chat tool_calls indices", func(t *testing.T) {
		g := New()
		for i := 0; i < 400; i++ {
			ev := fmt.Sprintf(
				"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"alpha line %d\\\\n\"}},{\"index\":1,\"function\":{\"arguments\":\"same repeated clause forever\\\\n\"}}]}}]}\n\n",
				i,
			)
			if g.FeedSSE([]byte(ev)) {
				t.Fatalf("unexpected trip before threshold at i=%d", i)
			}
		}
		tripped := false
		for i := 0; i < 400; i++ {
			ev := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"function\":{\"arguments\":\"same repeated clause forever\\\\n\"}}]}}]}\n\n"
			if g.FeedSSE([]byte(ev)) {
				tripped = true
				break
			}
		}
		if !tripped {
			t.Fatal("expected index 1 repeating tool call arguments to trip")
		}
	})
}

func TestLoopGuardMarkupWithChangingNumbersDoesNotFalseTrip(t *testing.T) {
	t.Run("HTML table with changing numeric cells is not a loop", func(t *testing.T) {
		g := New()
		var sb strings.Builder
		for i := 0; i < 120; i++ {
			fmt.Fprintf(&sb, "<tr>\n<td>\n%d\n</td>\n</tr>\n", i*17+3)
		}
		if g.FeedText(sb.String()) {
			t.Fatal("false positive on HTML table with distinct numeric lines")
		}
	})

	t.Run("HTML tags around identical constant number still trips", func(t *testing.T) {
		g := New()
		var sb strings.Builder
		for i := 0; i < 160; i++ {
			sb.WriteString("<tr>\n<td>\n0\n</td>\n</tr>\n")
		}
		if !g.FeedText(sb.String()) {
			t.Fatal("expected repeated tags around constant 0 to trip")
		}
	})
}

func TestLoopGuardOpenResponsesReasoningDelta(t *testing.T) {
	g := New()
	tripped := false
	for i := 0; i < 300; i++ {
		if g.FeedSSE([]byte("data: {\"type\":\"response.reasoning.delta\",\"delta\":\"Repeating thought sentence.\\n\"}\n\n")) {
			tripped = true
			break
		}
	}
	if !tripped {
		t.Fatal("expected OpenResponses response.reasoning.delta loop to trip")
	}
}
