package pii

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	maxRestoreJSON   = 8 << 20
	maxRestorePasses = 8
)

func RestoreText(s string, sess *Session) string {
	if !sess.HasReplacements() || !strings.Contains(s, placeholderPrefix) {
		return s
	}
	for range maxRestorePasses {
		next, replaced := restoreTextOnce(s, sess)
		s = next
		if !replaced || !strings.Contains(s, placeholderPrefix) {
			break
		}
	}
	return s
}

func restoreTextOnce(s string, sess *Session) (string, bool) {
	var out strings.Builder
	out.Grow(len(s))
	replaced := false
	i := 0
	for i < len(s) {
		idx := strings.Index(s[i:], placeholderPrefix)
		if idx < 0 {
			out.WriteString(s[i:])
			break
		}
		out.WriteString(s[i : i+idx])
		start := i + idx
		rest := s[start+len(placeholderPrefix):]
		endRel := strings.Index(rest, placeholderSuffix)
		if endRel < 0 || len(placeholderPrefix)+endRel+len(placeholderSuffix) > maxPlaceholderLen {
			out.WriteString(placeholderPrefix)
			i = start + len(placeholderPrefix)
			continue
		}
		end := start + len(placeholderPrefix) + endRel + len(placeholderSuffix)
		tok := s[start:end]
		if orig, ok := sess.lookup(tok); ok {
			out.WriteString(orig)
			if orig != tok {
				replaced = true
			}
			i = end
			continue
		}
		out.WriteString(placeholderPrefix)
		i = start + len(placeholderPrefix)
	}
	return out.String(), replaced
}

type streamReplacer struct {
	sess *Session
	hold string
}

func (r *streamReplacer) push(delta string) string {
	if delta == "" {
		return ""
	}
	buf := r.hold + delta
	r.hold = ""
	if !strings.Contains(buf, placeholderPrefix) {
		keep := trailingPrefixOverlap(buf, placeholderPrefix)
		if keep > 0 {
			r.hold = buf[len(buf)-keep:]
			return buf[:len(buf)-keep]
		}
		return buf
	}
	var out strings.Builder
	i := 0
	for i < len(buf) {
		idx := strings.Index(buf[i:], placeholderPrefix)
		if idx < 0 {
			tail := buf[i:]
			keep := trailingPrefixOverlap(tail, placeholderPrefix)
			if keep > 0 {
				r.hold = tail[len(tail)-keep:]
				out.WriteString(tail[:len(tail)-keep])
			} else {
				out.WriteString(tail)
			}
			return out.String()
		}
		out.WriteString(buf[i : i+idx])
		start := i + idx
		rest := buf[start+len(placeholderPrefix):]
		endRel := strings.Index(rest, placeholderSuffix)
		if endRel < 0 {
			if len(buf)-start < maxPlaceholderLen {
				r.hold = buf[start:]
				return out.String()
			}
			out.WriteString(placeholderPrefix)
			i = start + len(placeholderPrefix)
			continue
		}
		tokLen := len(placeholderPrefix) + endRel + len(placeholderSuffix)
		if tokLen > maxPlaceholderLen {
			out.WriteString(placeholderPrefix)
			i = start + len(placeholderPrefix)
			continue
		}
		tok := buf[start : start+tokLen]
		if orig, ok := r.sess.lookup(tok); ok {
			if orig != tok {
				orig = RestoreText(orig, r.sess)
			}
			out.WriteString(orig)
			i = start + tokLen
			continue
		}
		out.WriteString(placeholderPrefix)
		i = start + len(placeholderPrefix)
	}
	return out.String()
}

func (r *streamReplacer) flush() string {
	out := RestoreText(r.hold, r.sess)
	r.hold = ""
	return out
}

func trailingPrefixOverlap(s, prefix string) int {
	limit := min(len(s), len(prefix)-1)
	for k := limit; k >= 1; k-- {
		if s[len(s)-k:] == prefix[:k] {
			return k
		}
	}
	return 0
}

type streamKind uint8

const (
	streamText streamKind = iota
	streamArgs
	streamCustomArgs
)

type streamKey struct {
	kind   streamKind
	idx    int
	subIdx int
}

type heldStream struct {
	rep      streamReplacer
	template []byte
	eventHdr []byte
}

type flushScope struct {
	all  bool
	idxs []int
	keys []streamKey
}

func (f flushScope) active() bool {
	return f.all || len(f.idxs) > 0 || len(f.keys) > 0
}

func (f flushScope) matches(k streamKey) bool {
	if f.all {
		return true
	}
	if slices.Contains(f.idxs, k.idx) {
		return true
	}
	return slices.Contains(f.keys, k)
}

const (
	maxRestoreSSELine = 4 << 20
	maxHeldStreams    = 256
)

type ResponseWriter struct {
	w             http.ResponseWriter
	proto         wire.Protocol
	sess          *Session
	wroteHdr      bool
	wroteDownHdr  bool
	status        int
	sse           bool
	jsonBuf       bytes.Buffer
	jsonOver      bool
	ssePending    []byte
	sseLineOver   bool
	pendingEvent  []byte
	suppressBlank bool
	streams       map[streamKey]*heldStream
	streamOrder   []streamKey
}

func NewResponseWriter(w http.ResponseWriter, proto wire.Protocol, sess *Session) *ResponseWriter {
	return &ResponseWriter{
		w:      w,
		proto:  proto,
		sess:   sess,
		status: http.StatusOK,
	}
}

func (rw *ResponseWriter) Header() http.Header { return rw.w.Header() }

func (rw *ResponseWriter) writeDownstream(body []byte) (int, error) {
	w := rw.w
	if !rw.wroteDownHdr {
		rw.wroteDownHdr = true
		if rw.sse {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(rw.status)
	}
	if body == nil {
		return 0, nil
	}
	return w.Write(body)
}

func (rw *ResponseWriter) WriteHeader(code int) {
	if rw.wroteHdr {
		return
	}
	rw.wroteHdr = true
	rw.status = code
	ct := rw.w.Header().Get("Content-Type")
	rw.sse = wire.IsEventStreamContentType(ct)
	if rw.sse {
		_, _ = rw.writeDownstream(nil)
	}
}

func (rw *ResponseWriter) Write(b []byte) (int, error) {
	if !rw.wroteHdr {
		rw.WriteHeader(http.StatusOK)
	}
	if !rw.sess.HasReplacements() {
		return rw.writeDownstream(b)
	}
	if !rw.sse {
		if rw.jsonOver || len(b) > maxRestoreJSON-rw.jsonBuf.Len() {
			if !rw.jsonOver {
				rw.jsonOver = true
				if rw.jsonBuf.Len() > 0 {
					if _, err := rw.writeDownstream(rw.jsonBuf.Bytes()); err != nil {
						return 0, err
					}
					rw.jsonBuf.Reset()
				}
			}
			return rw.writeDownstream(b)
		}
		rw.jsonBuf.Write(b)
		return len(b), nil
	}
	rw.ssePending = append(rw.ssePending, b...)
	for {
		if rw.sseLineOver {
			nl := bytes.IndexAny(rw.ssePending, "\r\n")
			if nl < 0 {
				if len(rw.ssePending) > 0 {
					if _, err := rw.writeDownstream(rw.ssePending); err != nil {
						return 0, err
					}
					rw.ssePending = rw.ssePending[:0]
				}
				break
			}
			end := nl + 1
			if rw.ssePending[nl] == '\r' && end < len(rw.ssePending) && rw.ssePending[end] == '\n' {
				end++
			}
			if _, err := rw.writeDownstream(rw.ssePending[:end]); err != nil {
				return 0, err
			}
			rw.ssePending = rw.ssePending[end:]
			rw.sseLineOver = false
			continue
		}
		nl := bytes.IndexAny(rw.ssePending, "\r\n")
		if nl < 0 {
			if len(rw.ssePending) > maxRestoreSSELine {
				if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
					return 0, err
				}
				if err := rw.writePendingEvent(); err != nil {
					return 0, err
				}
				rw.suppressBlank = false
				if _, err := rw.writeDownstream(rw.ssePending); err != nil {
					return 0, err
				}
				rw.ssePending = rw.ssePending[:0]
				rw.sseLineOver = true
			}
			break
		}
		if rw.ssePending[nl] == '\r' && nl+1 == len(rw.ssePending) {
			break
		}
		end := nl + 1
		if rw.ssePending[nl] == '\r' && rw.ssePending[end] == '\n' {
			end++
		}
		line := rw.ssePending[:end]
		rw.ssePending = rw.ssePending[end:]
		if err := rw.processSSELine(line); err != nil {
			return 0, err
		}
	}
	if len(rw.ssePending) == 0 {
		rw.ssePending = rw.ssePending[:0]
	}
	return len(b), nil
}

func (rw *ResponseWriter) Flush() {
	if rw.sse {
		if fl, ok := rw.w.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

func (rw *ResponseWriter) FlushError() error {
	if !rw.sse {
		return nil
	}
	return http.NewResponseController(rw.w).Flush()
}

func (rw *ResponseWriter) Finish() error {
	if !rw.wroteHdr {
		return nil
	}
	if !rw.sess.HasReplacements() {
		if !rw.sse {
			_, _ = rw.writeDownstream(nil)
		}
		return nil
	}
	if !rw.sse {
		if rw.jsonOver {
			return nil
		}
		restored := restoreJSONBody(rw.jsonBuf.Bytes(), rw.sess)
		rw.jsonBuf.Reset()
		rw.w.Header().Del("Content-Length")
		_, err := rw.writeDownstream(restored)
		return err
	}
	if len(rw.ssePending) > 0 {
		rem := rw.ssePending
		rw.ssePending = nil
		if rw.sseLineOver {
			rw.sseLineOver = false
			if _, err := rw.writeDownstream(rem); err != nil {
				return err
			}
		} else if err := rw.processSSELine(rem); err != nil {
			return err
		}
	}
	if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
		return err
	}
	if err := rw.writePendingEvent(); err != nil {
		return err
	}
	rw.Flush()
	return nil
}

func (rw *ResponseWriter) getStream(key streamKey) *heldStream {
	if rw.streams == nil {
		rw.streams = make(map[streamKey]*heldStream, 4)
	}
	if hs, ok := rw.streams[key]; ok {
		return hs
	}
	if len(rw.streams) >= maxHeldStreams && len(rw.streamOrder) > 0 {
		oldest := rw.streamOrder[0]
		_ = rw.flushHeldDeltas(flushScope{keys: []streamKey{oldest}})
	}
	hs := &heldStream{rep: streamReplacer{sess: rw.sess}}
	rw.streams[key] = hs
	rw.streamOrder = append(rw.streamOrder, key)
	return hs
}

func (rw *ResponseWriter) writePendingEvent() error {
	if len(rw.pendingEvent) == 0 {
		return nil
	}
	ev := rw.pendingEvent
	rw.pendingEvent = nil
	_, err := rw.writeDownstream(ev)
	return err
}

func (rw *ResponseWriter) processSSELine(line []byte) error {
	raw := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
	if len(raw) == 0 {
		if rw.suppressBlank {
			rw.suppressBlank = false
			return nil
		}
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		_, err := rw.writeDownstream(line)
		return err
	}
	if bytes.HasPrefix(raw, []byte("event:")) {
		rw.pendingEvent = append(rw.pendingEvent[:0], line...)
		if rw.pendingEvent[len(rw.pendingEvent)-1] != '\n' {
			rw.pendingEvent = append(rw.pendingEvent, '\n')
		}
		return nil
	}
	rest, ok := bytes.CutPrefix(raw, []byte("data:"))
	if !ok {
		_, err := rw.writeDownstream(line)
		return err
	}
	payload := bytes.TrimSpace(rest)
	if len(payload) == 0 || payload[0] != '{' {
		if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
			return err
		}
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		rw.suppressBlank = false
		_, err := rw.writeDownstream(line)
		return err
	}
	rewritten, handled, scope := rw.rewriteSSEData(payload)
	if scope.active() {
		if err := rw.flushHeldDeltas(scope); err != nil {
			return err
		}
	}
	if !handled {
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		rw.suppressBlank = false
		_, err := rw.writeDownstream(line)
		return err
	}
	if rewritten == nil {
		rw.pendingEvent = nil
		rw.suppressBlank = true
		return nil
	}
	if err := rw.writePendingEvent(); err != nil {
		return err
	}
	rw.suppressBlank = false
	out := slices.Concat([]byte("data: "), rewritten, []byte("\n"))
	_, err := rw.writeDownstream(out)
	return err
}

func (rw *ResponseWriter) flushHeldDeltas(scope flushScope) error {
	kept := rw.streamOrder[:0]
	for _, key := range rw.streamOrder {
		if !scope.matches(key) {
			kept = append(kept, key)
			continue
		}
		hs := rw.streams[key]
		delete(rw.streams, key)
		if hs == nil {
			continue
		}
		s := hs.rep.flush()
		if s == "" || len(hs.template) == 0 {
			continue
		}
		b := rw.emitSyntheticDelta(key, hs.template, s)
		if b == nil {
			continue
		}
		header := hs.eventHdr
		if len(header) > 0 && header[len(header)-1] != '\n' {
			header = append(header, '\n')
		}
		out := slices.Concat(header, []byte("data: "), b, []byte("\n\n"))
		if _, err := rw.writeDownstream(out); err != nil {
			rw.streamOrder = kept
			return err
		}
	}
	rw.streamOrder = kept
	return nil
}

func (rw *ResponseWriter) emitSyntheticDelta(key streamKey, tmpl []byte, text string) []byte {
	dec := json.NewDecoder(bytes.NewReader(tmpl))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return nil
	}
	switch rw.proto {
	case wire.Anthropic:
		if d, ok := m["delta"].(map[string]any); ok {
			if key.kind == streamArgs {
				d["partial_json"] = text
			} else {
				d["text"] = text
			}
		}
	case wire.Chat:
		if chs, ok := m["choices"].([]any); ok && len(chs) > 0 {
			if c, ok := chs[0].(map[string]any); ok {
				if d, ok := c["delta"].(map[string]any); ok {
					if key.kind == streamArgs {
						if tcs, ok := d["tool_calls"].([]any); ok && len(tcs) > 0 {
							if tc, ok := tcs[0].(map[string]any); ok {
								if fn, ok := tc["function"].(map[string]any); ok {
									fn["arguments"] = text
								}
							}
						}
					} else {
						d["content"] = text
					}
				}
			}
		}
	case wire.Responses:
		m["delta"] = text
	case wire.Gemini:
		m["candidates"] = []any{map[string]any{
			"content": map[string]any{
				"role":  "model",
				"parts": []any{map[string]any{"text": text}},
			},
			"index": key.idx,
		}}
	}
	return encodeJSON(m)
}

func (rw *ResponseWriter) pushStreamDelta(key streamKey, payload []byte, delta string) (string, bool) {
	hs, exists := rw.streams[key]
	if !exists && !strings.Contains(delta, placeholderPrefix) && trailingPrefixOverlap(delta, placeholderPrefix) == 0 {
		return delta, false
	}
	if hs == nil {
		hs = rw.getStream(key)
	}
	out := hs.rep.push(delta)
	if hs.rep.hold != "" {
		rw.recordTemplate(hs, payload)
	}
	return out, out != delta
}

func (rw *ResponseWriter) recordTemplate(hs *heldStream, tmpl []byte) {
	hs.template = append(hs.template[:0], tmpl...)
	if len(rw.pendingEvent) > 0 {
		hs.eventHdr = append(hs.eventHdr[:0], rw.pendingEvent...)
	}
}

func (rw *ResponseWriter) rewriteSSEData(payload []byte) ([]byte, bool, flushScope) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false, flushScope{}
	}
	typ, _ := m["type"].(string)
	switch rw.proto {
	case wire.Anthropic:
		switch typ {
		case "content_block_start":
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, flushScope{}
			}
		case "content_block_delta":
			d, ok := m["delta"].(map[string]any)
			if !ok {
				return nil, false, flushScope{}
			}
			idx := jsonInt(m["index"], 0)
			dt, _ := d["type"].(string)
			switch dt {
			case "text_delta":
				txt, ok := d["text"].(string)
				if !ok {
					return nil, false, flushScope{}
				}
				out, changed := rw.pushStreamDelta(streamKey{kind: streamText, idx: idx}, payload, txt)
				if !changed {
					return nil, false, flushScope{}
				}
				if out == "" {
					return nil, true, flushScope{}
				}
				d["text"] = out
				return encodeJSON(m), true, flushScope{}
			case "input_json_delta":
				pj, ok := d["partial_json"].(string)
				if !ok {
					return nil, false, flushScope{}
				}
				out, changed := rw.pushStreamDelta(streamKey{kind: streamArgs, idx: idx}, payload, pj)
				if !changed {
					return nil, false, flushScope{}
				}
				if out == "" {
					return nil, true, flushScope{}
				}
				d["partial_json"] = out
				return encodeJSON(m), true, flushScope{}
			}
		case "content_block_stop":
			idx := jsonInt(m["index"], 0)
			return nil, false, flushScope{idxs: []int{idx}}
		case "message_delta", "message_stop", "error":
			return nil, false, flushScope{all: true}
		}
	case wire.Chat:
		return rw.rewriteChatSSEData(m)
	case wire.Responses:
		switch typ {
		case "response.output_text.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}
			}
			key := streamKey{
				kind:   streamText,
				idx:    jsonInt(m["output_index"], 0),
				subIdx: jsonInt(m["content_index"], 0),
			}
			out, changed := rw.pushStreamDelta(key, payload, txt)
			if !changed {
				return nil, false, flushScope{}
			}
			if out == "" {
				return nil, true, flushScope{}
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}
		case "response.function_call_arguments.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}
			}
			key := streamKey{
				kind: streamArgs,
				idx:  jsonInt(m["output_index"], 0),
			}
			out, changed := rw.pushStreamDelta(key, payload, txt)
			if !changed {
				return nil, false, flushScope{}
			}
			if out == "" {
				return nil, true, flushScope{}
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}
		case "response.custom_tool_call_input.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}
			}
			key := streamKey{
				kind: streamCustomArgs,
				idx:  jsonInt(m["output_index"], 0),
			}
			out, changed := rw.pushStreamDelta(key, payload, txt)
			if !changed {
				return nil, false, flushScope{}
			}
			if out == "" {
				return nil, true, flushScope{}
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}
		case "response.output_text.done", "response.content_part.done":
			scope := flushScope{keys: []streamKey{{
				kind:   streamText,
				idx:    jsonInt(m["output_index"], 0),
				subIdx: jsonInt(m["content_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope
			}
			return nil, false, scope
		case "response.function_call_arguments.done":
			scope := flushScope{keys: []streamKey{{
				kind: streamArgs,
				idx:  jsonInt(m["output_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope
			}
			return nil, false, scope
		case "response.custom_tool_call_input.done":
			scope := flushScope{keys: []streamKey{{
				kind: streamCustomArgs,
				idx:  jsonInt(m["output_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope
			}
			return nil, false, scope
		case "response.output_item.done":
			scope := flushScope{idxs: []int{jsonInt(m["output_index"], 0)}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope
			}
			return nil, false, scope
		case "response.completed", "response.incomplete", "response.failed":
			scope := flushScope{all: true}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope
			}
			return nil, false, scope
		}
	case wire.Gemini:
		cands, ok := m["candidates"].([]any)
		if !ok || len(cands) == 0 {
			return nil, false, flushScope{}
		}
		changed := false
		var scope flushScope
		for i, rawCand := range cands {
			cand, ok := rawCand.(map[string]any)
			if !ok {
				continue
			}
			candTerminal := false
			if fr, _ := cand["finishReason"].(string); fr != "" {
				candTerminal = true
				scope.all = true
			}
			content, ok := cand["content"].(map[string]any)
			if !ok {
				continue
			}
			parts, ok := content["parts"].([]any)
			if !ok {
				continue
			}
			candIdx := jsonInt(cand["index"], i)
			kept := parts[:0]
			var lastHS *heldStream
			var lastTextPart map[string]any
			var lastTextKept bool
			for _, rawPart := range parts {
				part, ok := rawPart.(map[string]any)
				if !ok {
					kept = append(kept, rawPart)
					continue
				}
				if th, _ := part["thought"].(bool); th {
					kept = append(kept, part)
					continue
				}
				partKept := true
				if txt, ok := part["text"].(string); ok && txt != "" {
					hs := rw.getStream(streamKey{kind: streamText, idx: candIdx})
					rw.recordTemplate(hs, payload)
					out := hs.rep.push(txt)
					if out != txt {
						changed = true
					}
					lastHS = hs
					lastTextPart = part
					if out == "" {
						if _, hasSig := part["thoughtSignature"]; !hasSig {
							partKept = false
						}
					}
					if partKept {
						part["text"] = out
					}
					lastTextKept = partKept
				}
				if !partKept {
					continue
				}
				if fc, ok := part["functionCall"].(map[string]any); ok {
					if args, hasArgs := fc["args"]; hasArgs {
						if restored, c := restoreJSONValues(args, rw.sess); c {
							fc["args"] = restored
							changed = true
						}
					}
				}
				kept = append(kept, part)
			}
			if candTerminal && lastHS != nil {
				if tail := lastHS.rep.flush(); tail != "" {
					changed = true
					if lastTextKept {
						prev, _ := lastTextPart["text"].(string)
						lastTextPart["text"] = prev + tail
					} else {
						lastTextPart["text"] = tail
						kept = append(kept, lastTextPart)
					}
				}
			}
			content["parts"] = kept
		}
		if changed {
			return encodeJSON(m), true, scope
		}
		return nil, false, scope
	}
	return nil, false, flushScope{}
}

func (rw *ResponseWriter) rewriteChatSSEData(m map[string]any) ([]byte, bool, flushScope) {
	chs, ok := m["choices"].([]any)
	if !ok || len(chs) == 0 {
		return nil, false, flushScope{}
	}
	changed := false
	allSuppressed := true
	if u, hasUsage := m["usage"]; hasUsage && u != nil {
		allSuppressed = false
	}
	var flushIdxs []int
	for i, raw := range chs {
		c, ok := raw.(map[string]any)
		if !ok {
			allSuppressed = false
			continue
		}
		choiceIdx := jsonInt(c["index"], i)
		choiceTerminal := false
		if fr, ok := c["finish_reason"].(string); ok && fr != "" {
			choiceTerminal = true
			flushIdxs = append(flushIdxs, choiceIdx)
			allSuppressed = false
		}
		d, ok := c["delta"].(map[string]any)
		if !ok {
			allSuppressed = false
			continue
		}
		hasNonSuppressedField := false
		for dk, dv := range d {
			switch dk {
			case "content":
				if txt, ok := dv.(string); ok && txt != "" {
					hs := rw.getStream(streamKey{kind: streamText, idx: choiceIdx})
					rw.recordTemplate(hs, chatSyntheticTemplate(m, streamText, choiceIdx, 0))
					out := hs.rep.push(txt)
					if choiceTerminal {
						out += hs.rep.flush()
					}
					if out != txt {
						changed = true
						d["content"] = out
					}
					if out != "" {
						hasNonSuppressedField = true
					}
				} else if dv != nil && dv != "" {
					hasNonSuppressedField = true
				}
			case "tool_calls":
				tcs, ok := dv.([]any)
				if !ok {
					if dv != nil {
						hasNonSuppressedField = true
					}
					continue
				}
				for j, tcRaw := range tcs {
					tc, ok := tcRaw.(map[string]any)
					if !ok {
						hasNonSuppressedField = true
						continue
					}
					tcIdx := jsonInt(tc["index"], j)
					for tk, tv := range tc {
						if tk == "index" || tk == "function" {
							continue
						}
						if tv != nil && tv != "" {
							hasNonSuppressedField = true
						}
					}
					fn, ok := tc["function"].(map[string]any)
					if !ok {
						continue
					}
					for fk, fv := range fn {
						if fk == "arguments" {
							if args, ok := fv.(string); ok && args != "" {
								hs := rw.getStream(streamKey{kind: streamArgs, idx: choiceIdx, subIdx: tcIdx})
								rw.recordTemplate(hs, chatSyntheticTemplate(m, streamArgs, choiceIdx, tcIdx))
								out := hs.rep.push(args)
								if choiceTerminal {
									out += hs.rep.flush()
								}
								if out != args {
									changed = true
									fn["arguments"] = out
								}
								if out != "" {
									hasNonSuppressedField = true
								}
							}
						} else if fv != nil && fv != "" {
							hasNonSuppressedField = true
						}
					}
				}
			default:
				if dv != nil && dv != "" {
					hasNonSuppressedField = true
				}
			}
		}
		if hasNonSuppressedField {
			allSuppressed = false
		}
	}
	scope := flushScope{idxs: flushIdxs}
	if !changed {
		return nil, false, scope
	}
	if allSuppressed && !scope.active() {
		return nil, true, scope
	}
	return encodeJSON(m), true, scope
}

func chatSyntheticTemplate(m map[string]any, kind streamKind, choiceIdx, subIdx int) []byte {
	env := make(map[string]any, 6)
	for _, k := range []string{"id", "object", "created", "model", "system_fingerprint"} {
		if v, ok := m[k]; ok {
			env[k] = v
		}
	}
	var delta map[string]any
	if kind == streamArgs {
		delta = map[string]any{
			"tool_calls": []any{
				map[string]any{
					"index":    subIdx,
					"function": map[string]any{"arguments": ""},
				},
			},
		}
	} else {
		delta = map[string]any{"content": ""}
	}
	env["choices"] = []any{
		map[string]any{
			"index":         choiceIdx,
			"delta":         delta,
			"finish_reason": nil,
		},
	}
	return encodeJSON(env)
}

func jsonInt(v any, def int) int {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	case float64:
		return int(x)
	case int:
		return x
	}
	return def
}

func restoreJSONBody(body []byte, sess *Session) []byte {
	if !sess.HasReplacements() || len(body) == 0 {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return body
	}
	restored, changed := restoreJSONValues(root, sess)
	if !changed {
		return body
	}
	if out := encodeJSON(restored); out != nil {
		return out
	}
	return body
}

func restoreJSONValues(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		out := RestoreText(x, sess)
		return out, out != x
	case []any:
		changed := false
		for i, elem := range x {
			ne, c := restoreJSONValues(elem, sess)
			if c {
				x[i] = ne
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		changed := false
		for k, val := range x {
			nv, c := restoreJSONValues(val, sess)
			if c {
				x[k] = nv
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}

func encodeJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
