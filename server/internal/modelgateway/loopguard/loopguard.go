// Source: rewritten from yetone/magpie internal/gateway/loop_guard.go@36f6f507ae873249e3bde3d482147e6a5dc80e01
// (MIT, see ../LICENSE.magpie and ../UPSTREAM.md).
// Privacy invariant: sliding window stores only 64-bit FNV-1a hashes and counts; never retains, logs, or persists reply text.
package loopguard

import (
	"bytes"
	"encoding/json"
	"hash/fnv"
	"strings"
	"unicode"
)

const (
	loopWindow    = 256
	loopDistinct  = 24
	unitMost      = 4096
	unitKept      = 256
	pendingMost   = 1 << 20
	runOnUnits    = 2
	runOnDistinct = 8
	// argsBlankMost terminates runaway whitespace-only tool-call arguments (Magpie 44c7220 / #7511).
	argsBlankMost = 1 << 15
)

type Guard struct {
	pending []byte
	think   unitRun
	text    unitRun
	args    blankRun
	tripped bool
}

func New() *Guard { return &Guard{} }

func (g *Guard) Tripped() bool { return g.tripped }

// FeedToolArgs checks streamed tool-call arguments for runaway blank whitespace (raw=true for custom tool input, raw=false for JSON-escaped args).
func (g *Guard) FeedToolArgs(s string, raw bool) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.args.add(s, !raw) {
		g.tripped = true
	}
	return g.tripped
}

type blankRun struct {
	n   int
	esc bool
	u   int
	hex rune
}

func (r *blankRun) add(s string, js bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case r.u > 0:
			v := hexDigit(c)
			if v < 0 {
				r.u, r.n = 0, 0
				continue
			}
			r.hex = r.hex<<4 | rune(v) //nolint:gosec // v is a 0..15 hex digit from hexVal
			if r.u++; r.u <= 4 {
				continue
			}
			r.u = 0
			switch r.hex {
			case ' ', '\t', '\n', '\r':
				r.n++
			default:
				r.n = 0
			}
		case r.esc:
			r.esc = false
			switch c {
			case 'n', 't', 'r':
				r.n++
			case 'u':
				r.u, r.hex = 1, 0
				continue
			default:
				r.n = 0
			}
		case js && c == '\\':
			r.esc = true
			continue
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			r.n++
		default:
			r.n = 0
		}
		if r.n >= argsBlankMost {
			return true
		}
	}
	return false
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (g *Guard) FeedThink(s string) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.think.add(s) {
		g.tripped = true
	}
	return g.tripped
}

func (g *Guard) FeedText(s string) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.text.add(s) {
		g.tripped = true
	}
	return g.tripped
}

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
		if think, text, args, rawArgs := sseLineDeltas(line); think != "" || text != "" || args != "" {
			if (args != "" && g.FeedToolArgs(args, rawArgs)) || g.FeedThink(think) || g.FeedText(text) {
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

func sseLineDeltas(line []byte) (think, text, args string, rawArgs bool) {
	rest, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return "", "", "", false
	}
	data := bytes.TrimSpace(rest)
	if len(data) == 0 || data[0] != '{' || !bytes.Contains(data, []byte(`"delta"`)) {
		return "", "", "", false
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
				ToolCalls        []struct {
					Function struct {
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &v) != nil {
		return "", "", "", false
	}
	switch v.Type {
	case "content_block_delta":
		var d struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		}
		if json.Unmarshal(v.Delta, &d) == nil {
			switch d.Type {
			case "text_delta":
				return "", d.Text, "", false
			case "thinking_delta":
				return d.Thinking, "", "", false
			case "input_json_delta":
				return "", "", d.PartialJSON, false
			}
		}
		return "", "", "", false
	case "response.output_text.delta":
		return "", jsonString(v.Delta), "", false
	case "response.reasoning_text.delta", "response.reasoning_summary_text.delta":
		return jsonString(v.Delta), "", "", false
	case "response.function_call_arguments.delta":
		return "", "", jsonString(v.Delta), false
	case "response.custom_tool_call_input.delta":
		return "", "", jsonString(v.Delta), true
	case "":
	default:
		return "", "", "", false
	}
	var th, tx, ag strings.Builder
	for _, c := range v.Choices {
		th.WriteString(firstNonEmpty(
			jsonString(c.Delta.ReasoningContent),
			jsonString(c.Delta.Reasoning),
			jsonString(c.Delta.ReasoningText),
		))
		tx.WriteString(jsonString(c.Delta.Content))
		for _, tc := range c.Delta.ToolCalls {
			ag.WriteString(jsonString(tc.Function.Arguments))
		}
	}
	return th.String(), tx.String(), ag.String(), false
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

// Requires >=128 units (>=4 rounds) with >=50% word-bearing units to avoid false positives on code/tables.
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

func isRunOnLoop(s string) bool {
	if !hasWord(s) {
		return false
	}
	if n := len(s); n >= 4 {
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

// Skips tokens containing digits (e.g. hex 0x00, v2) to avoid false positives on dumps/tables.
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
