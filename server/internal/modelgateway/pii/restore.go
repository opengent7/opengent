package pii

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const maxRestoreJSON = 8 << 20

// RestoreText replaces every known placeholder in s with its original value from sess.
func RestoreText(s string, sess *Session) string {
	if !sess.HasReplacements() || !strings.Contains(s, placeholderPrefix) {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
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
			i = end
			continue
		}
		out.WriteString(placeholderPrefix)
		i = start + len(placeholderPrefix)
	}
	return out.String()
}

// streamReplacer incrementally restores placeholders that may be split across arbitrary
// SSE text deltas, holding back only a possible incomplete placeholder prefix (at most
// maxPlaceholderLen bytes).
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
		// Check if buf ends with a partial prefix of "__OG_PII_".
		keep := trailingPrefixOverlap(buf, placeholderPrefix)
		if keep > 0 {
			r.hold = buf[len(buf)-keep:]
			return buf[:len(buf)-keep]
		}
		return buf
	}
	// Resolve all complete placeholders first.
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
			// Incomplete placeholder starting at start: hold if within maxPlaceholderLen.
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

// ResponseWriter wraps an http.ResponseWriter to losslessly restore PII placeholders in
// both JSON and SSE model responses before bytes reach the client (D-122).
// Callers must call Finish() after the plugin call completes to flush buffered bytes.
type ResponseWriter struct {
	w          http.ResponseWriter
	proto      wire.Protocol
	sess       *Session
	wroteHdr   bool
	status     int
	sse        bool
	jsonBuf    bytes.Buffer
	jsonOver   bool
	ssePending []byte
	textRep    streamReplacer
	argRep     streamReplacer
	lastTextEv []byte // template SSE line used only if a dangling partial prefix must be flushed
}

// NewResponseWriter returns a PII-restoring http.ResponseWriter for proto.
func NewResponseWriter(w http.ResponseWriter, proto wire.Protocol, sess *Session) *ResponseWriter {
	return &ResponseWriter{
		w:       w,
		proto:   proto,
		sess:    sess,
		status:  http.StatusOK,
		textRep: streamReplacer{sess: sess},
		argRep:  streamReplacer{sess: sess},
	}
}

// Header implements http.ResponseWriter.
func (rw *ResponseWriter) Header() http.Header { return rw.w.Header() }

// WriteHeader implements http.ResponseWriter and detects SSE streams before writing headers.
func (rw *ResponseWriter) WriteHeader(code int) {
	if rw.wroteHdr {
		return
	}
	rw.wroteHdr = true
	rw.status = code
	ct := rw.w.Header().Get("Content-Type")
	rw.sse = strings.HasPrefix(ct, "text/event-stream")
	if rw.sse {
		rw.w.WriteHeader(code)
	}
}

func (rw *ResponseWriter) Write(b []byte) (int, error) {
	if !rw.wroteHdr {
		rw.WriteHeader(http.StatusOK)
	}
	if !rw.sess.HasReplacements() {
		if !rw.sse {
			// Pass through directly if session has no replacements.
			rw.w.WriteHeader(rw.status)
		}
		return rw.w.Write(b)
	}
	if !rw.sse {
		if rw.jsonOver || rw.jsonBuf.Len()+len(b) > maxRestoreJSON {
			if !rw.jsonOver {
				rw.jsonOver = true
				rw.w.WriteHeader(rw.status)
				if rw.jsonBuf.Len() > 0 {
					_, _ = rw.w.Write(rw.jsonBuf.Bytes())
					rw.jsonBuf.Reset()
				}
			}
			return rw.w.Write(b)
		}
		rw.jsonBuf.Write(b)
		return len(b), nil
	}
	rw.ssePending = append(rw.ssePending, b...)
	for {
		idx := bytes.IndexByte(rw.ssePending, '\n')
		if idx < 0 {
			break
		}
		line := rw.ssePending[:idx+1]
		rw.ssePending = rw.ssePending[idx+1:]
		if err := rw.processSSELine(line); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

// Flush forwards flushes to the underlying ResponseWriter on SSE streams.
func (rw *ResponseWriter) Flush() {
	if rw.sse {
		if fl, ok := rw.w.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

// FlushError implements http.ResponseController's flush interface.
func (rw *ResponseWriter) FlushError() error {
	if !rw.sse {
		return nil
	}
	return http.NewResponseController(rw.w).Flush()
}

// Finish flushes any buffered JSON body or trailing SSE bytes to the underlying writer.
func (rw *ResponseWriter) Finish() error {
	if !rw.wroteHdr {
		return nil
	}
	if !rw.sse {
		if rw.jsonOver {
			return nil
		}
		restored := restoreJSONBody(rw.jsonBuf.Bytes(), rw.sess)
		rw.jsonBuf.Reset()
		rw.w.Header().Del("Content-Length")
		rw.w.WriteHeader(rw.status)
		_, err := rw.w.Write(restored)
		return err
	}
	if len(rw.ssePending) > 0 {
		rem := rw.ssePending
		rw.ssePending = nil
		if err := rw.processSSELine(rem); err != nil {
			return err
		}
	}
	if err := rw.flushHeldDeltas(); err != nil {
		return err
	}
	rw.Flush()
	return nil
}

func (rw *ResponseWriter) processSSELine(line []byte) error {
	raw := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
	rest, ok := bytes.CutPrefix(raw, []byte("data:"))
	if !ok {
		_, err := rw.w.Write(line)
		return err
	}
	payload := bytes.TrimSpace(rest)
	if len(payload) == 0 || payload[0] != '{' {
		if err := rw.flushHeldDeltas(); err != nil {
			return err
		}
		_, err := rw.w.Write(line)
		return err
	}
	rewritten, handled, isTerminal := rw.rewriteSSEData(payload)
	if isTerminal {
		if err := rw.flushHeldDeltas(); err != nil {
			return err
		}
	}
	if !handled {
		_, err := rw.w.Write(line)
		return err
	}
	if rewritten == nil {
		// Delta was fully buffered while waiting for the rest of a split placeholder.
		return nil
	}
	out := append([]byte("data: "), rewritten...)
	out = append(out, '\n')
	_, err := rw.w.Write(out)
	return err
}

func (rw *ResponseWriter) flushHeldDeltas() error {
	if s := rw.textRep.flush(); s != "" && len(rw.lastTextEv) > 0 {
		if b := rw.emitSyntheticText(s); b != nil {
			out := append([]byte("data: "), b...)
			out = append(out, '\n', '\n')
			if _, err := rw.w.Write(out); err != nil {
				return err
			}
		}
	}
	_ = rw.argRep.flush()
	return nil
}

func (rw *ResponseWriter) emitSyntheticText(text string) []byte {
	var m map[string]any
	if json.Unmarshal(rw.lastTextEv, &m) != nil {
		return nil
	}
	switch rw.proto {
	case wire.Anthropic:
		if d, ok := m["delta"].(map[string]any); ok {
			d["text"] = text
		}
	case wire.Chat:
		if chs, ok := m["choices"].([]any); ok && len(chs) > 0 {
			if c, ok := chs[0].(map[string]any); ok {
				if d, ok := c["delta"].(map[string]any); ok {
					d["content"] = text
				}
			}
		}
	case wire.Responses:
		m["delta"] = text
	}
	return encodeJSON(m)
}

// rewriteSSEData applies streaming placeholder restoration to text/tool-argument delta events.
// Returns (rewrittenJSON, handled, isTerminal). If handled && rewrittenJSON == nil, the delta
// was held back pending completion of a split placeholder.
func (rw *ResponseWriter) rewriteSSEData(payload []byte) ([]byte, bool, bool) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false, false
	}
	typ, _ := m["type"].(string)
	switch rw.proto {
	case wire.Anthropic:
		switch typ {
		case "content_block_delta":
			d, ok := m["delta"].(map[string]any)
			if !ok {
				return nil, false, false
			}
			dt, _ := d["type"].(string)
			switch dt {
			case "text_delta":
				txt, ok := d["text"].(string)
				if !ok {
					return nil, false, false
				}
				rw.lastTextEv = append(rw.lastTextEv[:0], payload...)
				out := rw.textRep.push(txt)
				if out == txt {
					return nil, false, false
				}
				if out == "" {
					return nil, true, false
				}
				d["text"] = out
				return encodeJSON(m), true, false
			case "input_json_delta":
				pj, ok := d["partial_json"].(string)
				if !ok {
					return nil, false, false
				}
				out := rw.argRep.push(pj)
				if out == pj {
					return nil, false, false
				}
				if out == "" {
					return nil, true, false
				}
				d["partial_json"] = out
				return encodeJSON(m), true, false
			}
		case "content_block_stop", "message_delta", "message_stop", "error":
			return nil, false, true
		}
	case wire.Chat:
		chs, ok := m["choices"].([]any)
		if !ok || len(chs) == 0 {
			return nil, false, false
		}
		changed := false
		allSuppressed := true
		terminal := false
		for _, raw := range chs {
			c, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if fr, ok := c["finish_reason"].(string); ok && fr != "" {
				terminal = true
			}
			d, ok := c["delta"].(map[string]any)
			if !ok {
				allSuppressed = false
				continue
			}
			if txt, ok := d["content"].(string); ok && txt != "" {
				rw.lastTextEv = append(rw.lastTextEv[:0], payload...)
				out := rw.textRep.push(txt)
				if out != txt {
					changed = true
					d["content"] = out
				}
				if out != "" {
					allSuppressed = false
				}
			} else {
				allSuppressed = false
			}
			if tcs, ok := d["tool_calls"].([]any); ok {
				for _, tcRaw := range tcs {
					tc, ok := tcRaw.(map[string]any)
					if !ok {
						continue
					}
					if fn, ok := tc["function"].(map[string]any); ok {
						if args, ok := fn["arguments"].(string); ok && args != "" {
							out := rw.argRep.push(args)
							if out != args {
								changed = true
								fn["arguments"] = out
							}
							if out != "" {
								allSuppressed = false
							}
						}
					}
				}
			}
		}
		if terminal {
			// If a chunk carries both the final text and finish_reason, flush held text onto it.
			if rem := rw.textRep.flush(); rem != "" {
				if c, ok := chs[0].(map[string]any); ok {
					if d, ok := c["delta"].(map[string]any); ok {
						prev, _ := d["content"].(string)
						d["content"] = prev + rem
						changed = true
					}
				}
			}
			if changed {
				return encodeJSON(m), true, false
			}
			return nil, false, true
		}
		if !changed {
			return nil, false, false
		}
		if allSuppressed {
			return nil, true, false
		}
		return encodeJSON(m), true, false
	case wire.Responses:
		switch typ {
		case "response.output_text.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, false
			}
			rw.lastTextEv = append(rw.lastTextEv[:0], payload...)
			out := rw.textRep.push(txt)
			if out == txt {
				return nil, false, false
			}
			if out == "" {
				return nil, true, false
			}
			m["delta"] = out
			return encodeJSON(m), true, false
		case "response.function_call_arguments.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, false
			}
			out := rw.argRep.push(txt)
			if out == txt {
				return nil, false, false
			}
			if out == "" {
				return nil, true, false
			}
			m["delta"] = out
			return encodeJSON(m), true, false
		case "response.output_text.done", "response.completed", "response.incomplete", "response.failed":
			if bytes.Contains(payload, []byte(placeholderPrefix)) {
				restored := restoreJSONValues(m, rw.sess)
				return encodeJSON(restored), true, true
			}
			return nil, false, true
		}
	}
	return nil, false, false
}

func restoreJSONBody(body []byte, sess *Session) []byte {
	if !sess.HasReplacements() || !bytes.Contains(body, []byte(placeholderPrefix)) {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return body
	}
	restored := restoreJSONValues(root, sess)
	if out := encodeJSON(restored); out != nil {
		return out
	}
	return body
}

func restoreJSONValues(v any, sess *Session) any {
	switch x := v.(type) {
	case string:
		return RestoreText(x, sess)
	case []any:
		for i, elem := range x {
			x[i] = restoreJSONValues(elem, sess)
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = restoreJSONValues(val, sess)
		}
		return x
	}
	return v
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
