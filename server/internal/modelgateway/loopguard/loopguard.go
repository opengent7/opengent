// Source: rewritten from yetone/magpie internal/gateway/loop_guard.go@2fb19e9dd86bf32e18699211c4e764a539a80f7e
// (MIT, see ../LICENSE.magpie and ../UPSTREAM.md).
// Privacy invariant: sliding window stores only 64-bit FNV-1a hashes and counts; never retains, logs, or persists reply text.
package loopguard

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	loopWindow       = 256
	loopDistinct     = 24
	unitMost         = 4096
	unitKept         = 256
	curBufMax        = unitMost * 2
	pendingMost      = 1 << 20
	pendingRetain    = 64 << 10
	runOnUnits       = 2
	runOnDistinct    = 8
	argsBlankMost    = 1 << 15
	argCycleWindow   = 1024
	argCycleMask     = argCycleWindow - 1
	argCycleMinLines = 512
	argCycleMaxP     = 64
	argRepeatBytes   = 16384
	argRunOnUnits    = 4
	maxArgLoopSlots  = 64
	fnvOffset64      = uint64(14695981039346656037)
	fnvPrime64       = uint64(1099511628211)
)

var (
	sseDataPrefix        = []byte("data:")
	sseDeltaKey          = []byte(`"delta"`)
	sseArgBoundBlock     = []byte("content_block_")
	sseArgBoundItem      = []byte("output_item.")
	sseArgBoundArgsDone  = []byte("arguments.done")
	sseArgBoundInputDone = []byte("input.done")
)

type Guard struct {
	pending   []byte
	unescBuf  [512]byte
	unescDyn  []byte
	think     unitRun
	text      unitRun
	args      blankRun
	argLoop   *argRepeatRun
	argLoops  map[int]*argRepeatRun
	argActive bool
	tripped   bool
}

func New() *Guard { return &Guard{} }

func (g *Guard) Tripped() bool { return g.tripped }

func (g *Guard) clearPending() {
	clear(g.pending[:cap(g.pending)])
	g.pending = nil
}

func (g *Guard) releasePending() {
	if cap(g.pending) > pendingRetain {
		g.clearPending()
		return
	}
	clear(g.pending)
	g.pending = g.pending[:0]
}

func (g *Guard) resetArgs() {
	g.args = blankRun{}
	g.argActive = false
	if g.argLoop != nil {
		g.argLoop.reset()
	}
	for k, r := range g.argLoops {
		if r != nil {
			r.cur.Clear()
		}
		delete(g.argLoops, k)
	}
}

func (g *Guard) clearOnTrip() {
	g.clearPending()
	clear(g.unescBuf[:])
	clear(g.unescDyn[:cap(g.unescDyn)])
	g.unescDyn = nil
	g.think.cur.Clear()
	g.text.cur.Clear()
	g.resetArgs()
	if g.argLoop != nil {
		g.argLoop.cur.Clear()
		g.argLoop = nil
	}
}

func (g *Guard) argRun(idx int) *argRepeatRun {
	if idx <= 0 {
		if g.argLoop == nil {
			g.argLoop = &argRepeatRun{}
		}
		return g.argLoop
	}
	if g.argLoops == nil {
		g.argLoops = map[int]*argRepeatRun{}
	}
	if r := g.argLoops[idx]; r != nil {
		return r
	}
	if len(g.argLoops) >= maxArgLoopSlots {
		return g.argRun(0)
	}
	r := &argRepeatRun{}
	g.argLoops[idx] = r
	return r
}

func (g *Guard) ResetTool() {
	if g.tripped {
		return
	}
	g.resetArgs()
}

func (g *Guard) FeedToolArgs(s string, raw bool) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	g.argActive = true
	if g.args.addString(s, !raw) || g.argRun(0).addString(s, !raw) {
		g.tripped = true
		g.clearOnTrip()
	}
	return g.tripped
}

func (g *Guard) feedToolArgsIndexBytes(idx int, b []byte, raw bool) bool {
	if g.tripped || len(b) == 0 {
		return g.tripped
	}
	g.argActive = true
	if g.args.addBytes(b, !raw) || g.argRun(idx).addBytes(b, !raw) {
		g.tripped = true
		g.clearOnTrip()
	}
	return g.tripped
}

type blankRun struct {
	n   int
	esc bool
	u   int
	hex rune
}

func (r *blankRun) addString(s string, js bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !r.esc && r.u == 0 {
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				if r.n++; r.n >= argsBlankMost {
					return true
				}
				continue
			}
			if js && c == '\\' {
				r.esc = true
				continue
			}
			r.n = 0
			continue
		}
		if r.step(c, js) {
			return true
		}
	}
	return false
}

func (r *blankRun) addBytes(b []byte, js bool) bool {
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !r.esc && r.u == 0 {
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				if r.n++; r.n >= argsBlankMost {
					return true
				}
				continue
			}
			if js && c == '\\' {
				r.esc = true
				continue
			}
			r.n = 0
			continue
		}
		if r.step(c, js) {
			return true
		}
	}
	return false
}

func (r *blankRun) step(c byte, js bool) bool {
	switch {
	case r.u > 0:
		v := hexDigit(c)
		if v < 0 {
			r.u, r.n = 0, 0
			return false
		}
		r.hex = r.hex<<4 | rune(v) //nolint:gosec // v is a 0..15 hex digit from hexDigit
		if r.u++; r.u <= 4 {
			return false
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
			return false
		default:
			r.n = 0
		}
	case js && c == '\\':
		r.esc = true
		return false
	case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		r.n++
	default:
		r.n = 0
	}
	return r.n >= argsBlankMost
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
		g.clearOnTrip()
	}
	return g.tripped
}

func (g *Guard) feedThinkBytes(b []byte) bool {
	if g.tripped || len(b) == 0 {
		return g.tripped
	}
	if g.think.addBytes(b) {
		g.tripped = true
		g.clearOnTrip()
	}
	return g.tripped
}

func (g *Guard) FeedText(s string) bool {
	if g.tripped || s == "" {
		return g.tripped
	}
	if g.text.add(s) {
		g.tripped = true
		g.clearOnTrip()
	}
	return g.tripped
}

func (g *Guard) feedTextBytes(b []byte) bool {
	if g.tripped || len(b) == 0 {
		return g.tripped
	}
	if g.text.addBytes(b) {
		g.tripped = true
		g.clearOnTrip()
	}
	return g.tripped
}

func (g *Guard) appendPending(part []byte) {
	if len(part) == 0 {
		return
	}
	if len(g.pending) > pendingMost || len(part) > pendingMost || len(part) > pendingMost-len(g.pending) {
		g.clearPending()
		return
	}
	need := len(g.pending) + len(part)
	if need < len(g.pending) || need > pendingMost {
		g.clearPending()
		return
	}
	if need > cap(g.pending) {
		old := g.pending
		newCap := 256
		for newCap < need {
			if newCap >= pendingMost/2 {
				newCap = pendingMost
				break
			}
			newCap *= 2
		}
		if newCap < len(old) || newCap > pendingMost {
			g.clearPending()
			return
		}
		next := make([]byte, len(old), newCap)
		copy(next, old)
		clear(old[:cap(old)])
		g.pending = next
	}
	g.pending = append(g.pending, part...)
}

func (g *Guard) FeedSSE(b []byte) bool {
	if g.tripped || len(b) == 0 {
		return g.tripped
	}
	if len(g.pending) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			g.appendPending(b)
			return g.tripped
		}
		part := b[:i]
		b = b[i+1:]
		if len(g.pending) <= pendingMost && len(part) <= pendingMost-len(g.pending) {
			g.appendPending(part)
			line := g.pending
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			tripped := g.feedSSELine(line)
			g.releasePending()
			if tripped {
				g.clearOnTrip()
				return true
			}
		} else {
			g.clearPending()
		}
	}

	off := 0
	for off < len(b) {
		i := bytes.IndexByte(b[off:], '\n')
		if i < 0 {
			break
		}
		line := b[off : off+i]
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		off += i + 1
		if g.feedSSELine(line) {
			g.clearOnTrip()
			return true
		}
	}
	if off < len(b) {
		rem := b[off:]
		if len(rem) <= pendingMost {
			g.appendPending(rem)
		}
	}
	return g.tripped
}

func lookupFieldRaw(src []byte, fields []wire.TopLevelField, lowerTarget string) []byte {
	var exact, alias []byte
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(src, lowerTarget) {
			continue
		}
		if f.KeyEquals(src, lowerTarget) {
			exact = f.ValRaw(src)
		} else {
			alias = f.ValRaw(src)
		}
	}
	if exact != nil {
		return exact
	}
	return alias
}

type feedKind uint8

const (
	feedKindText feedKind = iota
	feedKindThink
	feedKindToolArgs
	feedKindToolArgsRaw
)

func (g *Guard) dispatchFeedBytes(kind feedKind, idx int, b []byte) bool {
	switch kind {
	case feedKindText:
		return g.feedTextBytes(b)
	case feedKindThink:
		return g.feedThinkBytes(b)
	case feedKindToolArgs:
		return g.feedToolArgsIndexBytes(idx, b, false)
	case feedKindToolArgsRaw:
		return g.feedToolArgsIndexBytes(idx, b, true)
	default:
		return false
	}
}

func (g *Guard) unescScratch(need int) []byte {
	if need <= cap(g.unescDyn) {
		return g.unescDyn[:0]
	}
	newCap := max(1024, cap(g.unescDyn)*2)
	for newCap < need {
		if newCap >= pendingRetain/2 {
			newCap = pendingRetain
			break
		}
		newCap *= 2
	}
	if len(g.unescDyn) > 0 || cap(g.unescDyn) > 0 {
		clear(g.unescDyn[:cap(g.unescDyn)])
	}
	g.unescDyn = make([]byte, 0, newCap)
	return g.unescDyn
}

func unescapedMaxLen(inner []byte) int {
	extra := 0
	for _, c := range inner {
		if c >= utf8.RuneSelf {
			extra += 2
		}
	}
	return len(inner) + extra
}

func scrubPair(orig, out []byte) {
	clear(orig[:cap(orig)])
	if cap(out) > 0 && (cap(orig) == 0 || &out[:1][0] != &orig[:1][0]) {
		clear(out[:cap(out)])
	}
}

func (g *Guard) feedJSONString(raw []byte, kind feedKind, idx int) bool {
	if len(raw) <= 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return g.dispatchFeedBytes(kind, idx, inner)
	}
	need := unescapedMaxLen(inner)
	if need <= len(g.unescBuf) {
		orig := g.unescBuf[:0]
		unesc, ok := wire.AppendUnescapedJSONString(orig, raw, 0)
		if ok {
			tripped := g.dispatchFeedBytes(kind, idx, unesc)
			scrubPair(orig, unesc)
			return tripped
		}
		scrubPair(orig, unesc)
	} else if need <= pendingRetain {
		orig := g.unescScratch(need)
		unesc, ok := wire.AppendUnescapedJSONString(orig, raw, 0)
		if ok {
			tripped := g.dispatchFeedBytes(kind, idx, unesc)
			scrubPair(orig, unesc)
			return tripped
		}
		scrubPair(orig, unesc)
	} else {
		orig := make([]byte, 0, need)
		unesc, ok := wire.AppendUnescapedJSONString(orig, raw, 0)
		if ok {
			tripped := g.dispatchFeedBytes(kind, idx, unesc)
			scrubPair(orig, unesc)
			return tripped
		}
		scrubPair(orig, unesc)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return g.dispatchFeedBytes(kind, idx, []byte(s))
	}
	return false
}

func (g *Guard) feedSSELine(line []byte) bool {
	rest, ok := bytes.CutPrefix(line, sseDataPrefix)
	if !ok {
		return false
	}
	data := bytes.TrimSpace(rest)
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	hasDelta := bytes.Contains(data, sseDeltaKey)
	if !hasDelta {
		if !g.argActive ||
			(!bytes.Contains(data, sseArgBoundBlock) &&
				!bytes.Contains(data, sseArgBoundItem) &&
				!bytes.Contains(data, sseArgBoundArgsDone) &&
				!bytes.Contains(data, sseArgBoundInputDone)) {
			return false
		}
	}

	var topBuf [16]wire.TopLevelField
	n, overflow, valid := wire.ScanTopLevelFields(data, topBuf[:])
	if !valid {
		return false
	}
	var fields []wire.TopLevelField
	if !overflow {
		fields = topBuf[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(data)
		if !ok {
			return false
		}
		fields = obj.Fields
	}

	rawType := lookupFieldRaw(data, fields, "type")
	if g.argActive && len(rawType) > 2 && rawType[0] == '"' && isArgBoundaryType(rawType) {
		g.resetArgs()
	}
	if !hasDelta {
		return false
	}
	rawDelta := lookupFieldRaw(data, fields, "delta")

	if len(rawType) > 2 && rawType[0] == '"' {
		switch {
		case wire.JSONStringEquals(rawType, "content_block_delta"):
			return g.feedAnthropicDelta(rawDelta)
		case wire.JSONStringEquals(rawType, "response.output_text.delta"):
			return g.feedJSONString(rawDelta, feedKindText, 0)
		case wire.JSONStringEquals(rawType, "response.reasoning_text.delta"),
			wire.JSONStringEquals(rawType, "response.reasoning_summary_text.delta"),
			wire.JSONStringEquals(rawType, "response.reasoning.delta"),
			wire.JSONStringEquals(rawType, "response.reasoning_summary.delta"):
			return g.feedJSONString(rawDelta, feedKindThink, 0)
		case wire.JSONStringEquals(rawType, "response.function_call_arguments.delta"):
			return g.feedJSONString(rawDelta, feedKindToolArgs, 0)
		case wire.JSONStringEquals(rawType, "response.custom_tool_call_input.delta"):
			return g.feedJSONString(rawDelta, feedKindToolArgsRaw, 0)
		default:
			return false
		}
	}

	rawChoices := lookupFieldRaw(data, fields, "choices")
	if len(rawChoices) < 2 || rawChoices[0] != '[' {
		return false
	}
	return g.feedChatChoices(rawChoices)
}

func isArgBoundaryType(rawType []byte) bool {
	return wire.JSONStringEquals(rawType, "content_block_start") ||
		wire.JSONStringEquals(rawType, "content_block_stop") ||
		wire.JSONStringEquals(rawType, "response.output_item.added") ||
		wire.JSONStringEquals(rawType, "response.output_item.done") ||
		wire.JSONStringEquals(rawType, "response.function_call_arguments.done") ||
		wire.JSONStringEquals(rawType, "response.custom_tool_call_input.done")
}

func (g *Guard) feedAnthropicDelta(rawDelta []byte) bool {
	if len(rawDelta) < 2 || rawDelta[0] != '{' {
		return false
	}
	var dBuf [8]wire.TopLevelField
	dn, dOver, ok := wire.ScanTopLevelFields(rawDelta, dBuf[:])
	if !ok {
		return false
	}
	var fields []wire.TopLevelField
	if !dOver {
		fields = dBuf[:dn]
	} else {
		obj, ok := wire.ParseTopLevelObject(rawDelta)
		if !ok {
			return false
		}
		fields = obj.Fields
	}
	dType := lookupFieldRaw(rawDelta, fields, "type")
	switch {
	case wire.JSONStringEquals(dType, "text_delta"):
		return g.feedJSONString(lookupFieldRaw(rawDelta, fields, "text"), feedKindText, 0)
	case wire.JSONStringEquals(dType, "thinking_delta"):
		return g.feedJSONString(lookupFieldRaw(rawDelta, fields, "thinking"), feedKindThink, 0)
	case wire.JSONStringEquals(dType, "input_json_delta"):
		return g.feedJSONString(lookupFieldRaw(rawDelta, fields, "partial_json"), feedKindToolArgs, 0)
	}
	return false
}

func (g *Guard) feedChatChoices(rawChoices []byte) bool {
	tripped := false
	wire.VisitArraySpans(rawChoices, func(start, end int) bool {
		choice := rawChoices[start:end]
		if len(choice) < 2 || choice[0] != '{' {
			return true
		}
		var deltaRaw []byte
		wire.VisitObjectFields(choice, func(f wire.TopLevelField) bool {
			if !f.KeyEqualFold(choice, "delta") {
				return true
			}
			deltaRaw = f.ValRaw(choice)
			return !f.KeyEquals(choice, "delta")
		})
		if len(deltaRaw) < 2 || deltaRaw[0] != '{' {
			return true
		}

		var (
			contentRaw, contentAlias []byte
			rcRaw, rcAlias           []byte
			rRaw, rAlias             []byte
			rtRaw, rtAlias           []byte
			tcRaw, tcAlias           []byte
		)
		wire.VisitObjectFields(deltaRaw, func(f wire.TopLevelField) bool {
			val := f.ValRaw(deltaRaw)
			switch {
			case f.KeyEqualFold(deltaRaw, "content"):
				if f.KeyEquals(deltaRaw, "content") {
					contentRaw = val
				} else {
					contentAlias = val
				}
			case f.KeyEqualFold(deltaRaw, "reasoning_content"):
				if f.KeyEquals(deltaRaw, "reasoning_content") {
					rcRaw = val
				} else {
					rcAlias = val
				}
			case f.KeyEqualFold(deltaRaw, "reasoning"):
				if f.KeyEquals(deltaRaw, "reasoning") {
					rRaw = val
				} else {
					rAlias = val
				}
			case f.KeyEqualFold(deltaRaw, "reasoning_text"):
				if f.KeyEquals(deltaRaw, "reasoning_text") {
					rtRaw = val
				} else {
					rtAlias = val
				}
			case f.KeyEqualFold(deltaRaw, "tool_calls"):
				if f.KeyEquals(deltaRaw, "tool_calls") {
					tcRaw = val
				} else {
					tcAlias = val
				}
			}
			return true
		})
		if contentRaw == nil {
			contentRaw = contentAlias
		}
		if rcRaw == nil {
			rcRaw = rcAlias
		}
		if rRaw == nil {
			rRaw = rAlias
		}
		if rtRaw == nil {
			rtRaw = rtAlias
		}
		if tcRaw == nil {
			tcRaw = tcAlias
		}

		if len(tcRaw) >= 2 && tcRaw[0] == '[' {
			wire.VisitArraySpans(tcRaw, func(ts, te int) bool {
				tc := tcRaw[ts:te]
				if len(tc) < 2 || tc[0] != '{' {
					return true
				}
				var fnRaw, idxRaw []byte
				wire.VisitObjectFields(tc, func(f wire.TopLevelField) bool {
					switch {
					case f.KeyEqualFold(tc, "function"):
						fnRaw = f.ValRaw(tc)
					case f.KeyEqualFold(tc, "index"):
						idxRaw = f.ValRaw(tc)
					}
					return true
				})
				if len(fnRaw) < 2 || fnRaw[0] != '{' {
					return true
				}
				var argsRaw []byte
				wire.VisitObjectFields(fnRaw, func(f wire.TopLevelField) bool {
					if !f.KeyEqualFold(fnRaw, "arguments") {
						return true
					}
					argsRaw = f.ValRaw(fnRaw)
					return !f.KeyEquals(fnRaw, "arguments")
				})
				tcIdx := parseNonNegJSONInt(idxRaw)
				if g.feedJSONString(argsRaw, feedKindToolArgs, tcIdx) {
					tripped = true
					return false
				}
				return true
			})
			if tripped {
				return false
			}
		}
		thinkRaw := firstNonEmptyJSONString(rcRaw, rRaw, rtRaw)
		if len(thinkRaw) > 2 {
			if g.feedJSONString(thinkRaw, feedKindThink, 0) {
				tripped = true
				return false
			}
		}

		if len(contentRaw) > 2 {
			if g.feedJSONString(contentRaw, feedKindText, 0) {
				tripped = true
				return false
			}
		}
		return true
	})
	return tripped
}

func firstNonEmptyJSONString(a, b, c []byte) []byte {
	if len(a) > 2 && a[0] == '"' && a[len(a)-1] == '"' {
		return a
	}
	if len(b) > 2 && b[0] == '"' && b[len(b)-1] == '"' {
		return b
	}
	if len(c) > 2 && c[0] == '"' && c[len(c)-1] == '"' {
		return c
	}
	return nil
}

type curBuf struct {
	buf []byte
}

func (b *curBuf) Len() int { return len(b.buf) }

func (b *curBuf) grow(extra int) {
	if extra <= 0 || extra <= cap(b.buf)-len(b.buf) {
		return
	}
	old := b.buf
	if len(old) > curBufMax || extra > curBufMax || extra > curBufMax-len(old) {
		panic("loopguard: curBuf capacity limit exceeded")
	}
	need := len(old) + extra
	if need < len(old) || need > curBufMax {
		panic("loopguard: curBuf capacity limit exceeded")
	}
	newCap := 64
	for newCap < need {
		if newCap >= curBufMax/2 {
			newCap = curBufMax
			break
		}
		newCap *= 2
	}
	if newCap < len(old) || newCap > curBufMax {
		panic("loopguard: curBuf capacity limit exceeded")
	}
	next := make([]byte, len(old), newCap)
	copy(next, old)
	clear(old[:cap(old)])
	b.buf = next
}

func (b *curBuf) appendByte(c byte) {
	if len(b.buf) >= cap(b.buf) {
		b.grow(1)
	}
	b.buf = append(b.buf, c)
}

func (b *curBuf) appendBytes(p []byte) {
	if len(p) == 0 {
		return
	}
	if len(p) > cap(b.buf)-len(b.buf) {
		b.grow(len(p))
	}
	b.buf = append(b.buf, p...)
}

func (b *curBuf) appendString(s string) {
	if len(s) == 0 {
		return
	}
	if len(s) > cap(b.buf)-len(b.buf) {
		b.grow(len(s))
	}
	b.buf = append(b.buf, s...)
}

func (b *curBuf) appendRune(r rune) {
	if r >= 0 && r < utf8.RuneSelf {
		b.appendByte(byte(r))
		return
	}
	if cap(b.buf)-len(b.buf) < utf8.UTFMax {
		b.grow(utf8.UTFMax)
	}
	b.buf = utf8.AppendRune(b.buf, r)
}

func (b *curBuf) Bytes() []byte { return b.buf }

func (b *curBuf) Reset() {
	if cap(b.buf) > curBufMax {
		b.Clear()
		return
	}
	clear(b.buf)
	b.buf = b.buf[:0]
}

func (b *curBuf) Clear() {
	clear(b.buf[:cap(b.buf)])
	b.buf = nil
}

type unitRun struct {
	cur      curBuf
	stop     bool
	lettered bool
	ring     [loopWindow]uint64
	n        int
	counts   map[uint64]int
	cycle    unitCycle
	runOn    int
}

func (r *unitRun) add(s string) bool {
	for i := 0; i < len(s); {
		if !r.stop {
			if avail := unitMost - r.cur.Len(); avail > 0 {
				end := min(len(s), i+avail)
				j := i
				for j < end {
					c := s[j]
					if c >= utf8.RuneSelf || c == '\n' || c == '.' || c == '!' || c == '?' {
						break
					}
					if !r.lettered && isASCIILetter(c) {
						r.lettered = true
					}
					j++
				}
				if j > i {
					r.cur.appendString(s[i:j])
					i = j
					if r.cur.Len() >= unitMost {
						if isRunOnLoopBytes(r.cur.Bytes()) {
							if r.runOn++; r.runOn >= runOnUnits {
								r.cur.Clear()
								return true
							}
						} else {
							r.runOn = 0
						}
						if r.end() {
							return true
						}
					}
					continue
				}
			}
		}
		c := s[i]
		if c < utf8.RuneSelf {
			i++
			switch {
			case c == '\n':
				if r.end() {
					return true
				}
				continue
			case r.stop && isASCIISpace(c):
				if r.end() {
					return true
				}
				continue
			}
			r.cur.appendByte(c)
			switch c {
			case '.', '!', '?':
				r.stop = r.lettered
			default:
				r.stop = false
				r.lettered = r.lettered || isASCIILetter(c)
			}
		} else {
			ch, sz := utf8.DecodeRuneInString(s[i:])
			i += sz
			if r.stop && unicode.IsSpace(ch) {
				if r.end() {
					return true
				}
				continue
			}
			r.cur.appendRune(ch)
			switch ch {
			case '。', '！', '？':
				if r.end() {
					return true
				}
				continue
			default:
				r.stop = false
				r.lettered = r.lettered || unicode.IsLetter(ch)
			}
		}
		if r.cur.Len() >= unitMost {
			if isRunOnLoopBytes(r.cur.Bytes()) {
				if r.runOn++; r.runOn >= runOnUnits {
					r.cur.Clear()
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

func (r *unitRun) addBytes(b []byte) bool {
	for i := 0; i < len(b); {
		if !r.stop {
			if avail := unitMost - r.cur.Len(); avail > 0 {
				end := min(len(b), i+avail)
				j := i
				for j < end {
					c := b[j]
					if c >= utf8.RuneSelf || c == '\n' || c == '.' || c == '!' || c == '?' {
						break
					}
					if !r.lettered && isASCIILetter(c) {
						r.lettered = true
					}
					j++
				}
				if j > i {
					r.cur.appendBytes(b[i:j])
					i = j
					if r.cur.Len() >= unitMost {
						if isRunOnLoopBytes(r.cur.Bytes()) {
							if r.runOn++; r.runOn >= runOnUnits {
								r.cur.Clear()
								return true
							}
						} else {
							r.runOn = 0
						}
						if r.end() {
							return true
						}
					}
					continue
				}
			}
		}
		c := b[i]
		if c < utf8.RuneSelf {
			i++
			switch {
			case c == '\n':
				if r.end() {
					return true
				}
				continue
			case r.stop && isASCIISpace(c):
				if r.end() {
					return true
				}
				continue
			}
			r.cur.appendByte(c)
			switch c {
			case '.', '!', '?':
				r.stop = r.lettered
			default:
				r.stop = false
				r.lettered = r.lettered || isASCIILetter(c)
			}
		} else {
			ch, sz := utf8.DecodeRune(b[i:])
			i += sz
			if r.stop && unicode.IsSpace(ch) {
				if r.end() {
					return true
				}
				continue
			}
			r.cur.appendRune(ch)
			switch ch {
			case '。', '！', '？':
				if r.end() {
					return true
				}
				continue
			default:
				r.stop = false
				r.lettered = r.lettered || unicode.IsLetter(ch)
			}
		}
		if r.cur.Len() >= unitMost {
			if isRunOnLoopBytes(r.cur.Bytes()) {
				if r.runOn++; r.runOn >= runOnUnits {
					r.cur.Clear()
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

func isASCIISpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func fnv64aBytes(b []byte) uint64 {
	h := fnvOffset64
	for _, c := range b {
		h ^= uint64(c)
		h *= fnvPrime64
	}
	return h
}

func fnv64aString(s string) uint64 {
	h := fnvOffset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

func (r *unitRun) end() bool {
	raw := r.cur.Bytes()
	if r.runOn > 0 && len(raw) < unitMost {
		if len(raw) < unitMost/8 || !isRunOnLoopBytes(raw) {
			r.runOn = 0
		}
	}

	sum, ok := unitKeyHashBytes(raw)
	r.cycle.addBytes(raw, ok, !ok && hasDigitBytes(raw))
	r.cur.Reset()
	r.stop, r.lettered = false, false

	if !ok {
		return false
	}
	if r.counts == nil {
		r.counts = make(map[uint64]int, 32)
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
	if r.n < loopWindow {
		return false
	}
	if r.cycle.dataDistinct(loopDistinct - len(r.counts)) {
		return false
	}
	return true
}

type unitCycle struct {
	ring  [loopWindow]uint64
	words [loopWindow]bool
	data  [loopWindow]bool
	n     int
}

func (c *unitCycle) add(raw string, word bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	slot := c.n % loopWindow
	c.ring[slot], c.words[slot], c.data[slot] = fnv64aString(s), word, !word && hasDigitBytes([]byte(s))
	c.n++
}

func (c *unitCycle) addBytes(raw []byte, word, data bool) {
	s := bytes.TrimSpace(raw)
	if len(s) == 0 {
		return
	}
	slot := c.n % loopWindow
	c.ring[slot], c.words[slot], c.data[slot] = fnv64aBytes(s), word, data
	c.n++
}

func (c *unitCycle) dataDistinct(room int) bool {
	if room < 0 {
		return true
	}
	var seen [loopDistinct + 1]uint64
	k := 0
	for j := range min(c.n, loopWindow) {
		slot := (c.n - 1 - j) % loopWindow
		if !c.data[slot] {
			continue
		}
		h := c.ring[slot]
		i := 0
		for i < k && seen[i] != h {
			i++
		}
		if i < k {
			continue
		}
		if k >= room {
			return true
		}
		seen[k] = h
		k++
	}
	return false
}

func hasDigitBytes(b []byte) bool {
	for i := 0; i < len(b); {
		if c := b[i]; c < utf8.RuneSelf {
			if c >= '0' && c <= '9' {
				return true
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(b[i:])
		if unicode.IsDigit(r) {
			return true
		}
		i += sz
	}
	return false
}

func parseNonNegJSONInt(v []byte) int {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return 0
	}
	n := 0
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0
		}
		if n > 1_000_000 {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

type argRepeatRun struct {
	cur   curBuf
	esc   bool
	u     int
	hex   rune
	ring  [argCycleWindow]uint64
	lens  [argCycleWindow]int
	words [argCycleWindow]bool
	n     int
	runOn int
}

func (r *argRepeatRun) reset() {
	r.cur.Reset()
	r.esc = false
	r.u = 0
	r.hex = 0
	r.n = 0
	r.runOn = 0
}

func (r *argRepeatRun) addString(s string, js bool) bool {
	for i := 0; i < len(s); {
		if !r.esc && r.u == 0 {
			if avail := unitMost - r.cur.Len(); avail > 0 {
				end := min(len(s), i+avail)
				j := i
				for j < end {
					c := s[j]
					if c == '\n' || c == '\r' || (js && c == '\\') {
						break
					}
					j++
				}
				if j > i {
					r.cur.appendString(s[i:j])
					i = j
					if r.cur.Len() >= unitMost && r.cutRunOn() {
						return true
					}
					continue
				}
			}
		}
		if r.step(s[i], js) {
			return true
		}
		i++
	}
	return false
}

func (r *argRepeatRun) addBytes(b []byte, js bool) bool {
	for i := 0; i < len(b); {
		if !r.esc && r.u == 0 {
			if avail := unitMost - r.cur.Len(); avail > 0 {
				end := min(len(b), i+avail)
				j := i
				for j < end {
					c := b[j]
					if c == '\n' || c == '\r' || (js && c == '\\') {
						break
					}
					j++
				}
				if j > i {
					r.cur.appendBytes(b[i:j])
					i = j
					if r.cur.Len() >= unitMost && r.cutRunOn() {
						return true
					}
					continue
				}
			}
		}
		if r.step(b[i], js) {
			return true
		}
		i++
	}
	return false
}

func (r *argRepeatRun) step(c byte, js bool) bool {
	switch {
	case r.u > 0:
		v := hexDigit(c)
		if v < 0 {
			r.u = 0
			return r.pushByte(c)
		}
		r.hex = r.hex<<4 | rune(v) //nolint:gosec // v is 0..15
		if r.u++; r.u <= 4 {
			return false
		}
		r.u = 0
		return r.pushRune(r.hex)
	case r.esc:
		r.esc = false
		switch c {
		case 'n':
			return r.endLine(false)
		case 'r':
			return false
		case 't':
			return r.pushByte('\t')
		case 'u':
			r.u, r.hex = 1, 0
			return false
		default:
			return r.pushByte(c)
		}
	case js && c == '\\':
		r.esc = true
		return false
	case c == '\n':
		return r.endLine(false)
	case c == '\r':
		return false
	default:
		return r.pushByte(c)
	}
}

func (r *argRepeatRun) pushByte(b byte) bool {
	r.cur.appendByte(b)
	if r.cur.Len() >= unitMost {
		return r.cutRunOn()
	}
	return false
}

func (r *argRepeatRun) pushRune(c rune) bool {
	if c == '\n' {
		return r.endLine(false)
	}
	if c == '\r' {
		return false
	}
	r.cur.appendRune(c)
	if r.cur.Len() >= unitMost {
		return r.cutRunOn()
	}
	return false
}

func (r *argRepeatRun) cutRunOn() bool {
	raw := r.cur.Bytes()
	if argHasWordBytes(raw) && isExactBytePeriodic(raw) {
		if r.runOn++; r.runOn >= argRunOnUnits {
			r.cur.Clear()
			return true
		}
		return r.endLine(true)
	}
	r.runOn = 0
	return r.endLine(true)
}

func (r *argRepeatRun) endLine(fromCap bool) bool {
	raw := r.cur.Bytes()
	if !fromCap && r.runOn > 0 {
		if len(raw) < unitMost/8 || !argHasWordBytes(raw) || !isExactBytePeriodic(raw) {
			r.runOn = 0
		}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		r.cur.Reset()
		return false
	}
	slot := r.n & argCycleMask
	r.ring[slot] = fnv64aBytes(trimmed)
	r.lens[slot] = len(trimmed)
	r.words[slot] = argHasWordBytes(trimmed)
	r.n++
	r.cur.Reset()
	if r.n < argCycleMinLines {
		return false
	}
	last := (r.n - 1) & argCycleMask
	head, headLen := r.ring[last], r.lens[last]
	avail := min(r.n, argCycleWindow)
	maxP := min(argCycleMaxP, avail/8)
	for p := 1; p <= maxP; p++ {
		if r.ring[(last-p)&argCycleMask] != head || r.lens[(last-p)&argCycleMask] != headLen {
			continue
		}
		limit := avail - p
		match := 1
		for match < limit &&
			r.ring[(last-match)&argCycleMask] == r.ring[(last-match-p)&argCycleMask] &&
			r.lens[(last-match)&argCycleMask] == r.lens[(last-match-p)&argCycleMask] {
			match++
		}
		total := p + match
		if total < argCycleMinLines || total < 8*p {
			continue
		}
		bytesSum, wordCount := 0, 0
		for j := range total {
			idx := (last - j) & argCycleMask
			bytesSum += r.lens[idx]
			if r.words[idx] {
				wordCount++
			}
		}
		if wordCount >= total/2 && (bytesSum >= argRepeatBytes || total >= argCycleWindow) {
			r.cur.Clear()
			return true
		}
	}
	return false
}

func isExactBytePeriodic(b []byte) bool {
	n := len(b)
	if n < 4 {
		return false
	}
	var p int
	if n <= unitMost+utf8.UTFMax {
		var pi [unitMost + utf8.UTFMax]uint16
		for i := 1; i < n; i++ {
			j := int(pi[i-1])
			for j > 0 && b[i] != b[j] {
				j = int(pi[j-1])
			}
			if b[i] == b[j] {
				j++
			}
			pi[i] = uint16(j) //nolint:gosec // j < n <= unitMost+utf8.UTFMax
		}
		p = n - int(pi[n-1])
	} else {
		pi := make([]int, n)
		for i := 1; i < n; i++ {
			j := pi[i-1]
			for j > 0 && b[i] != b[j] {
				j = pi[j-1]
			}
			if b[i] == b[j] {
				j++
			}
			pi[i] = j
		}
		p = n - pi[n-1]
	}
	return p > 0 && 4*p <= n
}

func argHasWordBytes(s []byte) bool {
	letters, digits := 0, false
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			i++
			if isASCIILetter(b) {
				letters++
				continue
			}
			if isASCIIDigit(b) {
				digits = true
				continue
			}
			if b == '_' {
				continue
			}
			if letters >= 2 && !digits {
				return true
			}
			letters, digits = 0, false
			continue
		}
		c, size := utf8.DecodeRune(s[i:])
		i += size
		if unicode.IsLetter(c) {
			letters += 2
			continue
		}
		if unicode.IsDigit(c) {
			digits = true
			continue
		}
		if letters >= 2 && !digits {
			return true
		}
		letters, digits = 0, false
	}
	return letters >= 2 && !digits
}

func (c *unitCycle) hasPeriod() bool {
	if c.n < loopWindow/2 {
		return false
	}
	const mask = loopWindow - 1
	last := (c.n - 1) & mask
	head := c.ring[last]
	maxP := min(loopWindow/4, c.n/4)
	for p := 1; p <= maxP; p++ {
		if c.ring[(last-p)&mask] != head {
			continue
		}
		window := max(loopWindow/2, 4*p)
		if c.n < window {
			continue
		}
		matched := true
		for i := 1; i < window-p; i++ {
			if c.ring[(last-i)&mask] != c.ring[(last-i-p)&mask] {
				matched = false
				break
			}
		}
		if matched {
			words := 0
			for j := 0; j < window; j++ {
				if c.words[(last-j)&mask] {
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

func isRunOnLoopBytes(b []byte) bool {
	if !hasWordBytes(b) {
		return false
	}
	if n := len(b); n >= 4 {
		var p int
		if n <= unitMost+utf8.UTFMax {
			var pi [unitMost + utf8.UTFMax]uint16
			for i := 1; i < n; i++ {
				j := int(pi[i-1])
				for j > 0 && b[i] != b[j] {
					j = int(pi[j-1])
				}
				if b[i] == b[j] {
					j++
				}
				pi[i] = uint16(j) //nolint:gosec // j < n <= unitMost+utf8.UTFMax
			}
			p = n - int(pi[n-1])
		} else {
			pi := make([]int, n)
			for i := 1; i < n; i++ {
				j := pi[i-1]
				for j > 0 && b[i] != b[j] {
					j = pi[j-1]
				}
				if b[i] == b[j] {
					j++
				}
				pi[i] = j
			}
			p = n - pi[n-1]
		}
		if p > 0 && 4*p <= n {
			return true
		}
	}
	var seen [runOnDistinct]uint64
	seenN := 0
	words := 0
	for i := 0; i < len(b); {
		for i < len(b) {
			c := b[i]
			if c < utf8.RuneSelf {
				if isASCIILetter(c) || isASCIIDigit(c) || c == '_' {
					break
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRune(b[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				break
			}
			i += sz
		}
		if i >= len(b) {
			break
		}
		h := fnvOffset64
		for i < len(b) {
			c := b[i]
			if c < utf8.RuneSelf {
				if !isASCIILetter(c) && !isASCIIDigit(c) && c != '_' {
					break
				}
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				h ^= uint64(c)
				h *= fnvPrime64
				i++
				continue
			}
			r, sz := utf8.DecodeRune(b[i:])
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
				break
			}
			lr := unicode.ToLower(r)
			var rb [utf8.UTFMax]byte
			rn := utf8.EncodeRune(rb[:], lr)
			for k := range rn {
				h ^= uint64(rb[k])
				h *= fnvPrime64
			}
			i += sz
		}
		words++
		found := false
		for k := range seenN {
			if seen[k] == h {
				found = true
				break
			}
		}
		if !found {
			if seenN >= runOnDistinct {
				return false
			}
			seen[seenN] = h
			seenN++
		}
	}
	return words*32 >= len(b)
}

func isRunOnLoop(s string) bool {
	return isRunOnLoopBytes([]byte(s))
}

func isUnitTrimPunct(c rune) bool {
	switch c {
	case '.', '!', '?', '。', '！', '？', ',', '，', ';', '；', ':', '：', '…':
		return true
	}
	return unicode.IsSpace(c)
}

func unitKeyHashBytes(raw []byte) (uint64, bool) {
	s := bytes.TrimSpace(raw)
	for len(s) > 0 {
		last := s[len(s)-1]
		if last < utf8.RuneSelf {
			if isUnitTrimPunct(rune(last)) {
				s = s[:len(s)-1]
				continue
			}
			break
		}
		r, sz := utf8.DecodeLastRune(s)
		if isUnitTrimPunct(r) {
			s = s[:len(s)-sz]
			continue
		}
		break
	}
	if !hasWordBytes(s) {
		return 0, false
	}
	var buf [unitKept + utf8.UTFMax]byte
	outLen := 0
	for i := 0; i < len(s) && outLen < unitKept; {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			buf[outLen] = c
			outLen++
			i++
			continue
		}
		r, sz := utf8.DecodeRune(s[i:])
		i += sz
		lr := unicode.ToLower(r)
		rn := utf8.EncodeRune(buf[outLen:], lr)
		outLen += rn
	}
	if outLen > unitKept {
		outLen = unitKept
	}
	return fnv64aBytes(buf[:outLen]), true
}

func hasWordBytes(s []byte) bool {
	letters, digits := false, false
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			i++
			if isASCIILetter(c) || isASCIIDigit(c) || c == '_' {
				letters = letters || isASCIILetter(c)
				digits = digits || isASCIIDigit(c)
				continue
			}
			if letters && !digits {
				return true
			}
			letters, digits = false, false
			continue
		}
		r, sz := utf8.DecodeRune(s[i:])
		i += sz
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			letters = letters || unicode.IsLetter(r)
			digits = digits || unicode.IsDigit(r)
			continue
		}
		if letters && !digits {
			return true
		}
		letters, digits = false, false
	}
	return letters && !digits
}
