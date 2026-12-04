// Package loopguard detects runaway repetition loops in model replies (D-122).
//
// Source: rewritten from yetone/magpie internal/gateway/loop_guard.go@588ad98b8aa48abc55f40be551b080d777732a10
// (MIT, see ../LICENSE.magpie and ../UPSTREAM.md).
//
// OpenGent privacy boundary (D-078 / D-122):
//   - Only enabled when the tenant explicitly enables model_gateway_loop_guard (default off).
//   - Retains NO reply text snippets in its state or return values: the sliding window stores
//     only 64-bit FNV-1a hashes and integer counts, and detection returns only a boolean.
//   - Runs purely in memory per request with bounded buffers; nothing is persisted or logged.
package loopguard

import (
	"bytes"
	"encoding/json"
	"hash/fnv"
	"strings"
	"unicode"
)

const (
	// loopWindow is the sliding window of units examined per channel (~600 tokens of short
	// repeated lines).
	loopWindow = 256
	// loopDistinct is the maximum number of distinct unit hashes in a full window that still
	// counts as a low-diversity loop.
	loopDistinct = 24
	// unitMost caps how long a single unit grows without a line/sentence break before it is
	// split and checked for run-on repetition.
	unitMost = 4096
	// unitKept caps the normalized prefix hashed for low-diversity comparison.
	unitKept = 256
	// pendingMost caps the incomplete SSE line/event buffer on passthrough streams.
	pendingMost = 1 << 20
	// runOnUnits is how many consecutive unitMost chunks repeating the same few words trip
	// the run-on detector (~2,000 tokens).
	runOnUnits = 2
	// runOnDistinct is the maximum distinct words allowed in a run-on repetition unit.
	runOnDistinct = 8
)

// Guard watches a single reply's reasoning and text channels and reports when either enters
// a runaway repetition loop. All state is bounded, in-memory, and retains no reply text.
type Guard struct {
	pending []byte
	think   unitRun
	text    unitRun
	tripped bool
}

// New returns a fresh per-request loop guard.
func New() *Guard { return &Guard{} }

// Tripped reports whether the guard has already detected a loop.
func (g *Guard) Tripped() bool { return g.tripped }

// FeedThink feeds a chunk of reasoning/thinking text and returns true if a loop is detected.
func (g *Guard) FeedThink(s string) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.think.add(s) {
		g.tripped = true
	}
	return g.tripped
}

// FeedText feeds a chunk of assistant output text and returns true if a loop is detected.
func (g *Guard) FeedText(s string) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.text.add(s) {
		g.tripped = true
	}
	return g.tripped
}

// FeedSSE feeds raw SSE bytes from a passthrough stream (Anthropic, Chat Completions, or
// Responses), extracting thinking and text deltas in memory and returning true on loop trip.
func (g *Guard) FeedSSE(b []byte) bool {
	if g.tripped || len(b) == 0 {
		return g.tripped
	}
	g.pending = append(g.pending, b...)
	for {
		end := sseLineEnd(g.pending)
		if end < 0 {
			break
		}
		line := bytes.TrimSuffix(g.pending[:end], []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		g.pending = g.pending[end:]
		if think, text := sseLineDeltas(line); think != "" || text != "" {
			if g.FeedThink(think) || g.FeedText(text) {
				clear(g.pending)
				g.pending = nil
				return true
			}
		}
	}
	if len(g.pending) == 0 {
		g.pending = nil
	} else if len(g.pending) > pendingMost {
		clear(g.pending)
		g.pending = nil
	}
	return g.tripped
}

func sseLineEnd(b []byte) int {
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		return -1
	}
	return i + 1
}

// sseLineDeltas extracts thinking and text deltas from a single SSE `data:` line across
// Anthropic Messages, OpenAI Chat Completions, and OpenAI Responses.
func sseLineDeltas(line []byte) (think, text string) {
	rest, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return "", ""
	}
	data := bytes.TrimSpace(rest)
	if len(data) == 0 || data[0] != '{' || !bytes.Contains(data, []byte(`"delta"`)) {
		return "", ""
	}
	var v struct {
		Type    string          `json:"type"`
		Delta   json.RawMessage `json:"delta"`
		Choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
				ReasoningText    json.RawMessage `json:"reasoning_text"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &v) != nil {
		return "", ""
	}
	switch v.Type {
	case "content_block_delta": // Anthropic
		var d struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		}
		if json.Unmarshal(v.Delta, &d) == nil {
			switch d.Type {
			case "text_delta":
				return "", d.Text
			case "thinking_delta":
				return d.Thinking, ""
			}
		}
		return "", ""
	case "response.output_text.delta": // Responses
		return "", jsonString(v.Delta)
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta": // Responses
		return jsonString(v.Delta), ""
	case "":
	default:
		return "", ""
	}
	var th, tx strings.Builder
	for _, c := range v.Choices { // Chat Completions
		th.WriteString(firstNonEmpty(
			jsonString(c.Delta.ReasoningContent),
			jsonString(c.Delta.Reasoning),
			jsonString(c.Delta.ReasoningText),
		))
		tx.WriteString(jsonString(c.Delta.Content))
	}
	return th.String(), tx.String()
}

func jsonString(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// unitRun tracks one channel's (thinking or text) sliding window of unit hashes.
type unitRun struct {
	cur      strings.Builder
	stop     bool
	lettered bool
	ring     [loopWindow]uint64
	n        int
	counts   map[uint64]int
	cycle    unitCycle
	runOn    int
}

func (r *unitRun) add(s string) bool {
	for _, c := range s {
		switch {
		case c == '\n':
			if r.end() {
				return true
			}
			continue
		case r.stop && unicode.IsSpace(c):
			if r.end() {
				return true
			}
			continue
		}
		r.cur.WriteRune(c)
		switch c {
		case '.', '!', '?':
			// Sentence terminator only after a letter (avoids "1." or decimals).
			r.stop = r.lettered
		case '。', '！', '？':
			if r.end() {
				return true
			}
			continue
		default:
			r.stop = false
			r.lettered = r.lettered || unicode.IsLetter(c)
		}
		if r.cur.Len() >= unitMost {
			if isRunOnLoop(r.cur.String()) {
				if r.runOn++; r.runOn >= runOnUnits {
					r.cur.Reset()
					return true
				}
			} else {
				r.runOn = 0
			}
			if r.end() {
				return true
			}
			continue
		}
	}
	return false
}

func (r *unitRun) end() bool {
	raw := r.cur.String()
	if r.cur.Len() < unitMost {
		if len(raw) < unitMost/8 {
			r.runOn = 0
		} else if !isRunOnLoop(raw) {
			r.runOn = 0
		}
	}
	r.cur.Reset()
	r.stop, r.lettered = false, false

	key, ok := unitKey(raw)
	r.cycle.add(raw, ok)
	if !ok {
		return false
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	sum := h.Sum64()
	if r.counts == nil {
		r.counts = map[uint64]int{}
	}
	slot := r.n % loopWindow
	if r.n >= loopWindow {
		old := r.ring[slot]
		if n := r.counts[old]; n <= 1 {
			delete(r.counts, old)
		} else {
			r.counts[old] = n - 1
		}
	}
	r.ring[slot] = sum
	r.counts[sum]++
	r.n++
	if len(r.counts) > loopDistinct {
		return r.cycle.hasPeriod()
	}
	return r.n >= loopWindow
}

// unitCycle detects exact repeating multi-unit blocks (at least 128 units repeating a block
// at least 4 times, with at least half being word-bearing units so numeric/code/delimiter
// lines do not false-positive).
type unitCycle struct {
	ring  [loopWindow]uint64
	words [loopWindow]bool
	n     int
}

func (c *unitCycle) add(raw string, word bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	slot := c.n % loopWindow
	c.ring[slot], c.words[slot] = h.Sum64(), word
	c.n++
}

func (c *unitCycle) hasPeriod() bool {
	for p := 1; p <= loopWindow/4; p++ {
		window := max(loopWindow/2, 4*p)
		if c.n < window {
			continue
		}
		matched := true
		for i := 0; i < window-p; i++ {
			if c.ring[(c.n-1-i)%loopWindow] != c.ring[(c.n-1-i-p)%loopWindow] {
				matched = false
				break
			}
		}
		if matched {
			words := 0
			for j := 0; j < window; j++ {
				if c.words[(c.n-1-j)%loopWindow] {
					words++
				}
			}
			if words >= window/2 {
				return true
			}
		}
	}
	return false
}

// isRunOnLoop reports whether a long unbroken unit consists of either an exact byte-level
// periodic repeat (at least 4 rounds, checked in O(n) via KMP prefix function) or at most
// runOnDistinct distinct words repeated densely.
func isRunOnLoop(s string) bool {
	if !hasWord(s) {
		return false
	}
	if n := len(s); n >= 4 {
		// KMP prefix function finds the shortest period p where s[i] == s[i-p] for all i >= p.
		pi := make([]int, n)
		for i := 1; i < n; i++ {
			j := pi[i-1]
			for j > 0 && s[i] != s[j] {
				j = pi[j-1]
			}
			if s[i] == s[j] {
				j++
			}
			pi[i] = j
		}
		if p := n - pi[n-1]; p > 0 && 4*p <= n {
			return true
		}
	}
	seen := make(map[string]struct{}, runOnDistinct+1)
	words := 0
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsDigit(c) && c != '_'
	}) {
		words++
		seen[w] = struct{}{}
		if len(seen) > runOnDistinct {
			return false
		}
	}
	return words*32 >= len(s)
}

// unitKey normalizes a unit for low-diversity hashing and returns false for non-word units
// (braces, rules, hex dumps, numeric rows).
func unitKey(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimRightFunc(s, func(c rune) bool {
		return strings.ContainsRune(".!?。！？,，;；:：…", c) || unicode.IsSpace(c)
	})
	if !hasWord(s) {
		return "", false
	}
	s = strings.ToLower(s)
	if len(s) > unitKept {
		s = s[:unitKept]
	}
	return s, true
}

// hasWord reports whether s contains at least one word made of letters/underscores without
// digits (e.g. "Now", "Writing", "好"), skipping hex/numeric/version tokens like 0x00 or v2.
func hasWord(s string) bool {
	letters, digits := false, false
	for _, c := range s {
		if unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' {
			letters = letters || unicode.IsLetter(c)
			digits = digits || unicode.IsDigit(c)
			continue
		}
		if letters && !digits {
			return true
		}
		letters, digits = false, false
	}
	return letters && !digits
}
