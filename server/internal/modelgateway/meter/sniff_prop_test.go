package meter

import (
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type snifferSnapshot struct {
	preSettled  bool
	preEndedID  string
	preEndedOK  bool
	preFailed   bool
	preEndedRaw bool
	preHasCont  bool
	usage       Usage
	whole       bool
	truncated   bool
	failed      bool
}

func runSnifferOnChunks(proto wire.Protocol, contentType string, chunks [][]byte) snifferSnapshot {
	s := NewSniffer(proto, contentType)
	for _, ch := range chunks {
		_, _ = s.Write(ch)
	}
	endID, endOK := s.Ended()
	snap := snifferSnapshot{
		preSettled:  s.Settled(),
		preEndedID:  endID,
		preEndedOK:  endOK,
		preFailed:   s.FailedSoFar(),
		preEndedRaw: s.EndedSoFar(),
		preHasCont:  s.HasContent(),
	}
	snap.usage = s.Usage()
	snap.whole = s.Whole()
	snap.truncated = s.Truncated()
	snap.failed = s.Failed()
	return snap
}

type transcriptOutcome uint8

const (
	outcomeComplete transcriptOutcome = iota
	outcomeTruncated
	outcomeError
)

type generatedTranscript struct {
	raw        []byte
	outcome    transcriptOutcome
	wantEnded  bool
	wantRespID string
	wantServed string
	wantStop   string
	wantWS     int
}

func genSSETranscript(g *proptest.Gen, proto wire.Protocol) generatedTranscript {
	eols := []string{"\n", "\r\n", "\r"}
	eol := func() string { return proptest.OneOf(g, eols...) }
	outcome := proptest.OneOf(g, outcomeComplete, outcomeTruncated, outcomeError)

	findJSONSplit := func(s string) int {
		inStr := false
		esc := false
		var points []int
		for i := range len(s) {
			c := s[i]
			if esc {
				esc = false
				continue
			}
			if inStr {
				switch c {
				case '\\':
					esc = true
				case '"':
					inStr = false
				}
				continue
			}
			if c == '"' {
				inStr = true
				continue
			}
			if (c == ',' || c == ':') && i+1 < len(s) {
				points = append(points, i+1)
			}
		}
		if len(points) == 0 {
			return -1
		}
		return proptest.OneOf(g, points...)
	}

	var b strings.Builder
	emit := func(event, payload string) {
		// Occasionally inject an uppercase benign key to exercise parseSlowJSON fallback parity.
		if g.Int(0, 8) == 0 && len(payload) > 2 && payload[0] == '{' && payload[len(payload)-1] == '}' {
			payload = payload[:len(payload)-1] + `,"ExtraMeta":1}`
		}
		if event != "" {
			b.WriteString("event: ")
			b.WriteString(event)
			b.WriteString(eol())
		}
		// Use the same line ending twice to guarantee an actual blank line (\r followed by \n is a single CRLF).
		blankEOL := eol()
		if g.Int(0, 5) == 0 && len(payload) > 8 && payload[0] == '{' {
			// Split JSON payload across 2 data: lines at a valid structural boundary outside quotes.
			if cut := findJSONSplit(payload); cut > 0 {
				b.WriteString("data: ")
				b.WriteString(payload[:cut])
				b.WriteString(eol())
				b.WriteString("data: ")
				b.WriteString(payload[cut:])
				b.WriteString(blankEOL)
			} else {
				b.WriteString("data: ")
				b.WriteString(payload)
				b.WriteString(blankEOL)
			}
		} else {
			b.WriteString("data: ")
			b.WriteString(payload)
			b.WriteString(blankEOL)
		}
		b.WriteString(blankEOL)
	}
	maybeComment := func() {
		if g.Int(0, 3) == 0 {
			b.WriteString(": keepalive-")
			b.WriteString(g.AlphaNum(1, 6))
			b.WriteString(eol())
		}
	}

	respID := "resp_" + g.AlphaNum(6, 12)
	served := proptest.OneOf(g, "claude-sonnet-4-5", "gpt-5", "gpt-4o-mini", "deepseek-r1")
	ws := g.Int(0, 5)

	switch proto {
	case wire.Anthropic:
		inTok := g.Int(10, 4000)
		cacheRead := g.Int(0, 2000)
		c5m := g.Int(0, 500)
		c1h := g.Int(0, 500)
		outTok := g.Int(5, 1000)
		stop := proptest.OneOf(g, "end_turn", "tool_use", "max_tokens")

		maybeComment()
		emit("message_start", fmt.Sprintf(
			`{"type":"message_start","message":{"id":%q,"model":%q,"usage":{"input_tokens":%d,"output_tokens":1,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}}}}`,
			respID, served, inTok, cacheRead, c5m+c1h, c5m, c1h,
		))
		deltas := g.Int(1, 4)
		for range deltas {
			maybeComment()
			emit("content_block_delta", fmt.Sprintf(
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`,
				g.AlphaNum(1, 12),
			))
		}
		switch outcome {
		case outcomeComplete:
			emit("message_delta", fmt.Sprintf(
				`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":%d,"server_tool_use":{"web_search_requests":%d}}}`,
				stop, outTok, ws,
			))
			emit("message_stop", `{"type":"message_stop"}`)
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantEnded:  true,
				wantRespID: respID,
				wantServed: served,
				wantStop:   stop,
				wantWS:     ws,
			}
		case outcomeTruncated:
			// Optionally include message_delta without message_stop, or cut right after content deltas.
			if g.Bool() {
				emit("message_delta", fmt.Sprintf(
					`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":%d}}`,
					stop, outTok,
				))
			}
			if g.Bool() {
				// Partial trailing line with no EOL.
				b.WriteString(`data: {"type":"content_block_delta","delta":{"text":"cut`)
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		default: // outcomeError
			if g.Bool() {
				emit("error", `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
			} else {
				// Bare JSON error line without data: prefix.
				b.WriteString(`{"error":{"type":"rate_limit_error","message":"slow down"}}`)
				b.WriteString(eol())
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		}

	case wire.Chat:
		promptTok := g.Int(100, 4000)
		cacheRead := g.Int(0, promptTok/2)
		cacheWrite := g.Int(0, promptTok/4)
		compTok := g.Int(5, 1000)
		reasonTok := g.Int(0, compTok)
		stop := proptest.OneOf(g, "stop", "tool_calls", "length")

		deltas := g.Int(1, 4)
		for range deltas {
			maybeComment()
			emit("", fmt.Sprintf(
				`{"id":%q,"model":%q,"choices":[{"index":0,"delta":{"content":%q}}],"usage":null}`,
				respID, served, g.AlphaNum(1, 12),
			))
		}
		switch outcome {
		case outcomeComplete:
			// Emit finish_reason chunk (sometimes with usage, sometimes followed by usage + [DONE]).
			emit("", fmt.Sprintf(
				`{"id":%q,"model":%q,"choices":[{"index":0,"delta":{},"finish_reason":%q}]}`,
				respID, served, stop,
			))
			// Optionally repeat a partial usage chunk before final usage to exercise promptCount deduplication.
			if g.Bool() {
				emit("", fmt.Sprintf(
					`{"id":%q,"model":%q,"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d}}}`,
					respID, served, promptTok, max(1, compTok/2), cacheRead,
				))
			}
			emit("", fmt.Sprintf(
				`{"id":%q,"model":%q,"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d,"cache_write_tokens":%d},"completion_tokens_details":{"reasoning_tokens":%d},"server_tool_use":{"web_search_requests":%d}}}`,
				respID, served, promptTok, compTok, cacheRead, cacheWrite, reasonTok, ws,
			))
			hasDone := g.Int(0, 4) != 0
			if hasDone {
				emit("", "[DONE]")
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantEnded:  hasDone,
				wantRespID: respID,
				wantServed: served,
				wantStop:   stop,
				wantWS:     ws,
			}
		case outcomeTruncated:
			if g.Bool() {
				b.WriteString(`data: {"id":"` + respID + `","choices":[{"delta":{"content":"cut`)
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		default: // outcomeError
			if g.Bool() {
				emit("", `{"error":{"type":"server_error","message":"boom"}}`)
			} else {
				b.WriteString(`{"error":{"type":"server_error","message":"bare boom"}}`)
				b.WriteString(eol())
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		}

	case wire.Gemini:
		inTok := g.Int(10, 4000)
		cacheRead := g.Int(0, inTok)
		outTok := g.Int(5, 1000)
		reasonTok := g.Int(0, 500)
		stop := proptest.OneOf(g, "STOP", "MAX_TOKENS", "SAFETY")

		deltas := g.Int(1, 4)
		for range deltas {
			emit("", fmt.Sprintf(
				`{"responseId":%q,"modelVersion":%q,"candidates":[{"content":{"role":"model","parts":[{"text":%q}]},"index":0}]}`,
				respID, served, g.AlphaNum(1, 12),
			))
		}
		switch outcome {
		case outcomeComplete:
			emit("", fmt.Sprintf(
				`{"responseId":%q,"modelVersion":%q,"candidates":[{"content":{"role":"model","parts":[]},"finishReason":%q,"index":0}],"usageMetadata":{"promptTokenCount":%d,"candidatesTokenCount":%d,"cachedContentTokenCount":%d,"thoughtsTokenCount":%d}}`,
				respID, served, stop, inTok, outTok, cacheRead, reasonTok,
			))
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantEnded:  true,
				wantRespID: respID,
				wantServed: served,
				wantStop:   stop,
			}
		case outcomeTruncated:
			if g.Bool() {
				b.WriteString(`data: {"responseId":"cut`)
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		default: // outcomeError
			emit("", `{"error":{"code":500,"message":"failed","status":"INTERNAL"}}`)
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		}

	default: // wire.Responses
		inTok := g.Int(100, 4000)
		cacheRead := g.Int(0, inTok/2)
		cacheWrite := g.Int(0, inTok/4)
		outTok := g.Int(5, 1000)
		reasonTok := g.Int(0, outTok)
		termEv := proptest.OneOf(g, "response.completed", "response.incomplete")

		maybeComment()
		emit("response.created", fmt.Sprintf(
			`{"type":"response.created","response":{"id":%q,"model":%q}}`,
			respID, served,
		))
		deltas := g.Int(1, 4)
		for range deltas {
			maybeComment()
			emit("response.output_text.delta", fmt.Sprintf(
				`{"type":"response.output_text.delta","delta":%q}`,
				g.AlphaNum(1, 12),
			))
		}
		switch outcome {
		case outcomeComplete:
			emit(termEv, fmt.Sprintf(
				`{"type":%q,"response":{"id":%q,"model":%q,"usage":{"input_tokens":%d,"output_tokens":%d,"input_tokens_details":{"cached_tokens":%d,"cache_write_tokens":%d},"output_tokens_details":{"reasoning_tokens":%d},"server_tool_use":{"web_search_requests":%d}}}}`,
				termEv, respID, served, inTok, outTok, cacheRead, cacheWrite, reasonTok, ws,
			))
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantEnded:  true,
				wantRespID: respID,
				wantServed: served,
				wantWS:     ws,
			}
		case outcomeTruncated:
			if g.Bool() {
				b.WriteString(`data: {"type":"response.output_text.delta","delta":"cut`)
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		default: // outcomeError
			errEv := proptest.OneOf(g, "response.failed", "error")
			if errEv == "response.failed" {
				emit("response.failed", fmt.Sprintf(`{"type":"response.failed","response":{"id":%q,"status":"failed"}}`, respID))
			} else {
				emit("error", `{"type":"error","error":{"type":"server_error","message":"failed"}}`)
			}
			return generatedTranscript{
				raw:        []byte(b.String()),
				outcome:    outcome,
				wantRespID: respID,
				wantServed: served,
			}
		}
	}
}

func TestPropSnifferSSEChunkSplitInvarianceAndSettlement(t *testing.T) {
	protocols := wire.Protocols()
	contentTypes := []string{
		"text/event-stream",
		"text/event-stream; charset=utf-8",
		"TEXT/EVENT-STREAM; charset=UTF-8",
	}

	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		proto := proptest.OneOf(g, protocols...)
		ct := proptest.OneOf(g, contentTypes...)
		tr := genSSETranscript(g, proto)

		// Whole-buffer reference.
		whole := runSnifferOnChunks(proto, ct, [][]byte{tr.raw})

		// Arbitrary ChunkSplit(1..64) runs must produce 100% identical Sniffer state.
		for range 3 {
			minChunk := g.Int(1, 8)
			maxChunk := g.Int(minChunk, 64)
			chunks := g.ChunkSplit(tr.raw, minChunk, maxChunk)
			got := runSnifferOnChunks(proto, ct, chunks)
			if got != whole {
				t.Fatalf("proto=%s chunk[%d..%d] diverged from whole:\n  got:  %+v\n  want: %+v\n  raw:  %q",
					proto, minChunk, maxChunk, got, whole, tr.raw)
			}
		}

		// Also verify 1-byte chunking on a subset of runs to hammer split CRLF and split tokens.
		if g.Int(0, 4) == 0 {
			oneByte := g.ChunkSplit(tr.raw, 1, 1)
			got := runSnifferOnChunks(proto, ct, oneByte)
			if got != whole {
				t.Fatalf("proto=%s 1-byte chunking diverged from whole:\n  got:  %+v\n  want: %+v\n  raw:  %q",
					proto, got, whole, tr.raw)
			}
		}

		// Settlement & metadata invariants.
		if whole.usage.ResponseID != tr.wantRespID {
			t.Fatalf("proto=%s ResponseID=%q want %q", proto, whole.usage.ResponseID, tr.wantRespID)
		}
		if whole.usage.Served != tr.wantServed {
			t.Fatalf("proto=%s Served=%q want %q", proto, whole.usage.Served, tr.wantServed)
		}
		if !whole.preHasCont {
			t.Fatalf("proto=%s expected HasContent=true for transcript with content deltas", proto)
		}

		switch tr.outcome {
		case outcomeComplete:
			if !whole.preSettled {
				t.Fatalf("proto=%s complete stream MUST report Settled==true (snap=%+v)", proto, whole)
			}
			if whole.preEndedOK != tr.wantEnded {
				t.Fatalf("proto=%s complete stream Ended ok=%v want %v (id=%q)",
					proto, whole.preEndedOK, tr.wantEnded, whole.preEndedID)
			}
			if tr.wantEnded && whole.preEndedID != tr.wantRespID {
				t.Fatalf("proto=%s complete stream Ended id=%q want %q", proto, whole.preEndedID, tr.wantRespID)
			}
			if whole.failed || whole.truncated || (tr.wantEnded && !whole.whole) {
				t.Fatalf("proto=%s complete stream flags invalid: whole=%v truncated=%v failed=%v",
					proto, whole.whole, whole.truncated, whole.failed)
			}
			if whole.usage.Stop != tr.wantStop {
				t.Fatalf("proto=%s Stop=%q want %q", proto, whole.usage.Stop, tr.wantStop)
			}
			if whole.usage.WebSearchRequests != tr.wantWS {
				t.Fatalf("proto=%s WebSearchRequests=%d want %d", proto, whole.usage.WebSearchRequests, tr.wantWS)
			}
			if whole.usage.Input < 0 || whole.usage.Output <= 0 {
				t.Fatalf("proto=%s invalid token counts on complete stream: %+v", proto, whole.usage)
			}

		case outcomeTruncated:
			if whole.preSettled {
				t.Fatalf("proto=%s non-terminal truncated stream MUST NEVER report Settled==true (snap=%+v)", proto, whole)
			}
			if whole.preEndedOK {
				t.Fatalf("proto=%s non-terminal truncated stream MUST NEVER report Ended==true (snap=%+v)", proto, whole)
			}
			if proto.EndsWithEvent() && !whole.truncated {
				t.Fatalf("proto=%s non-terminal stream MUST report Truncated==true", proto)
			}
			if whole.failed {
				t.Fatalf("proto=%s truncated non-error stream reported Failed==true", proto)
			}

		case outcomeError:
			if !whole.failed {
				t.Fatalf("proto=%s error stream MUST report Failed==true (snap=%+v)", proto, whole)
			}
			if whole.preSettled || whole.preEndedOK {
				t.Fatalf("proto=%s error stream MUST NOT report Settled or Ended ok: settled=%v endedOK=%v",
					proto, whole.preSettled, whole.preEndedOK)
			}
		}
	})
}
