package pii

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	maxRestoreJSON    = 8 << 20
	maxRestorePasses  = 8
	maxRetainedSSEBuf = 64 << 10
)

var (
	placeholderPrefixBytes = []byte(placeholderPrefix)
	placeholderSuffixBytes = []byte(placeholderSuffix)
	jsonUnicodeEscPrefix   = []byte(`\u`)
	sseEventPrefix         = []byte("event:")
	sseDataPrefix          = []byte("data:")
	sseDataOutPrefix       = []byte("data: ")
	sseLF                  = []byte("\n")
	sseCR                  = []byte("\r")
)

var jsonFastHexDigit = func() [256]bool {
	var t [256]bool
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	for c := 'a'; c <= 'f'; c++ {
		t[c] = true
	}
	for c := 'A'; c <= 'F'; c++ {
		t[c] = true
	}
	return t
}()

func hasJSONUnicodeEscape(b []byte) bool {
	for i := 0; i < len(b); {
		rel := bytes.Index(b[i:], jsonUnicodeEscPrefix)
		if rel < 0 {
			return false
		}
		pos := i + rel
		bs := 0
		for p := pos - 1; p >= 0 && b[p] == '\\'; p-- {
			bs++
		}
		if bs%2 == 0 {
			return true
		}
		i = pos + 2
	}
	return false
}

func isPlaceholderUnicodeEscapeHex(b0, b1, b2, b3 byte) bool {
	if b0 != '0' || b1 != '0' {
		return false
	}
	return (b2 == '5' && (b3 == 'f' || b3 == 'F' || b3 == '0')) ||
		(b2 == '4' && (b3 == 'f' || b3 == 'F' || b3 == '7' || b3 == '9'))
}

func hasPlaceholderUnicodeEscape(b []byte) bool {
	if len(b) <= 512 {
		for i := 0; i < len(b); {
			rel := bytes.IndexByte(b[i:], '\\')
			if rel < 0 {
				return false
			}
			pos := i + rel
			if pos+5 < len(b) && b[pos+1] == 'u' && isPlaceholderUnicodeEscapeHex(b[pos+2], b[pos+3], b[pos+4], b[pos+5]) {
				return true
			}
			i = pos + 2
		}
		return false
	}
	for i := 0; i < len(b); {
		rel := bytes.Index(b[i:], jsonUnicodeEscPrefix)
		if rel < 0 {
			return false
		}
		pos := i + rel
		if pos+5 < len(b) && isPlaceholderUnicodeEscapeHex(b[pos+2], b[pos+3], b[pos+4], b[pos+5]) {
			bs := 0
			for p := pos - 1; p >= 0 && b[p] == '\\'; p-- {
				bs++
			}
			if bs%2 == 0 {
				return true
			}
		}
		i = pos + 2
	}
	return false
}

func ssePayloadMayNeedRestore(payload []byte) bool {
	for i := 0; i < len(payload); {
		rel := bytes.IndexByte(payload[i:], '_')
		if rel < 0 {
			break
		}
		pos := i + rel
		rem := payload[pos:]
		if len(rem) < 2 {
			break
		}
		next := rem[1]
		if next == '"' {
			return true
		}
		if next != '_' {
			i = pos + 2
			continue
		}
		if len(rem) < 3 {
			break
		}
		third := rem[2]
		if third == '"' {
			return true
		}
		if third == 'O' {
			k := 3
			for k < len(placeholderPrefix) && k < len(rem) && rem[k] == placeholderPrefix[k] {
				k++
			}
			if k == len(placeholderPrefix) || (k < len(rem) && rem[k] == '"') {
				return true
			}
			i = pos + 1
			continue
		}
		if third != '_' {
			i = pos + 3
			continue
		}
		i = pos + 1
	}
	return hasPlaceholderUnicodeEscape(payload)
}

func indexCRLF(b []byte) int {
	for i, c := range b {
		if c == '\n' || c == '\r' {
			return i
		}
	}
	return -1
}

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
	const prefixStep = len(placeholderPrefix) - 1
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
			out.WriteString(placeholderPrefix[:prefixStep])
			i = start + prefixStep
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
		out.WriteString(placeholderPrefix[:prefixStep])
		i = start + prefixStep
	}
	return out.String(), replaced
}

type streamReplacer struct {
	sess *Session
	hold []byte
}

func (r *streamReplacer) hasHold() bool {
	return len(r.hold) > 0
}

func (r *streamReplacer) push(delta string) string {
	if delta == "" {
		return ""
	}
	var workBuf, outBuf []byte
	out, _ := r.pushBytes([]byte(delta), &workBuf, &outBuf)
	return string(out)
}

func (r *streamReplacer) pushBytes(delta []byte, workBuf, outBuf *[]byte) ([]byte, bool) {
	if len(delta) == 0 {
		return nil, false
	}
	if len(r.hold) == 0 && !bytes.Contains(delta, placeholderPrefixBytes) {
		keep := trailingPrefixOverlapBytes(delta, placeholderPrefix)
		if keep > 0 {
			r.hold = append(r.hold[:0], delta[len(delta)-keep:]...)
			return delta[:len(delta)-keep], true
		}
		return delta, false
	}
	var buf []byte
	if len(r.hold) == 0 {
		buf = delta
	} else {
		buf = append((*workBuf)[:0], r.hold...)
		buf = append(buf, delta...)
		*workBuf = buf
		r.hold = r.hold[:0]
	}
	if !bytes.Contains(buf, placeholderPrefixBytes) {
		keep := trailingPrefixOverlapBytes(buf, placeholderPrefix)
		if keep > 0 {
			r.hold = append(r.hold[:0], buf[len(buf)-keep:]...)
			res := buf[:len(buf)-keep]
			return res, !bytes.Equal(res, delta)
		}
		return buf, !bytes.Equal(buf, delta)
	}
	const prefixStep = len(placeholderPrefix) - 1
	out := (*outBuf)[:0]
	i := 0
	for i < len(buf) {
		idx := bytes.Index(buf[i:], placeholderPrefixBytes)
		if idx < 0 {
			tail := buf[i:]
			keep := trailingPrefixOverlapBytes(tail, placeholderPrefix)
			if keep > 0 {
				r.hold = append(r.hold[:0], tail[len(tail)-keep:]...)
				out = append(out, tail[:len(tail)-keep]...)
			} else {
				out = append(out, tail...)
			}
			*outBuf = out
			return out, !bytes.Equal(out, delta)
		}
		out = append(out, buf[i:i+idx]...)
		start := i + idx
		rest := buf[start+len(placeholderPrefix):]
		endRel := bytes.Index(rest, placeholderSuffixBytes)
		if endRel < 0 {
			if len(buf)-start < maxPlaceholderLen {
				r.hold = append(r.hold[:0], buf[start:]...)
				*outBuf = out
				return out, !bytes.Equal(out, delta)
			}
			out = append(out, placeholderPrefix[:prefixStep]...)
			i = start + prefixStep
			continue
		}
		tokLen := len(placeholderPrefix) + endRel + len(placeholderSuffix)
		if tokLen > maxPlaceholderLen {
			out = append(out, placeholderPrefix[:prefixStep]...)
			i = start + prefixStep
			continue
		}
		tok := buf[start : start+tokLen]
		if orig, ok := r.sess.lookupBytes(tok); ok {
			if orig != string(tok) {
				orig = RestoreText(orig, r.sess)
			}
			out = append(out, orig...)
			i = start + tokLen
			continue
		}
		out = append(out, placeholderPrefix[:prefixStep]...)
		i = start + prefixStep
	}
	*outBuf = out
	return out, !bytes.Equal(out, delta)
}

func (r *streamReplacer) flush() string {
	if len(r.hold) == 0 {
		return ""
	}
	if !bytes.Contains(r.hold, placeholderPrefixBytes) {
		out := string(r.hold)
		r.hold = r.hold[:0]
		return out
	}
	out := RestoreText(string(r.hold), r.sess)
	r.hold = r.hold[:0]
	return out
}

func (r *streamReplacer) flushBytes(dst []byte) []byte {
	if len(r.hold) == 0 {
		return dst
	}
	if !bytes.Contains(r.hold, placeholderPrefixBytes) {
		dst = append(dst, r.hold...)
		r.hold = r.hold[:0]
		return dst
	}
	out := RestoreText(string(r.hold), r.sess)
	r.hold = r.hold[:0]
	return append(dst, out...)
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
	rep       streamReplacer
	template  []byte
	rawPrefix []byte
	rawSuffix []byte
	useRaw    bool
	eventHdr  []byte
}

type flushScope struct {
	all       bool
	hasIdx    bool
	singleIdx int
	idxs      []int
	hasKey    bool
	singleKey streamKey
	keys      []streamKey
}

func (f flushScope) active() bool {
	return f.all || f.hasIdx || f.hasKey || len(f.idxs) > 0 || len(f.keys) > 0
}

func (f flushScope) matches(k streamKey) bool {
	if f.all {
		return true
	}
	if f.hasIdx && k.idx == f.singleIdx {
		return true
	}
	if f.hasKey && k == f.singleKey {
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
	w              http.ResponseWriter
	proto          wire.Protocol
	sess           *Session
	wroteHdr       bool
	wroteDownHdr   bool
	status         int
	sse            bool
	jsonBuf        bytes.Buffer
	jsonOver       bool
	ssePending     []byte
	sseLineOver    bool
	pendingEvent   []byte
	suppressBlank  bool
	streams        map[streamKey]*heldStream
	streamOrder    []streamKey
	spareStream    *heldStream
	sseDeltaBuf    []byte
	sseWorkBuf     []byte
	ssePushOutBuf  []byte
	sseRewriteBuf  []byte
	sseFlushBuf    []byte
	sseFlushOutBuf []byte
	sseOutBuf      []byte
}

func releaseSSEBuf(b []byte) []byte {
	if len(b) > 0 {
		clear(b)
	}
	if cap(b) > maxRetainedSSEBuf {
		if cap(b) > len(b) {
			clear(b[len(b):cap(b)])
		}
		return nil
	}
	return b[:0]
}

func (rw *ResponseWriter) releaseRewriteBufs() {
	rw.sseOutBuf = releaseSSEBuf(rw.sseOutBuf)
	rw.sseRewriteBuf = releaseSSEBuf(rw.sseRewriteBuf)
	rw.sseDeltaBuf = releaseSSEBuf(rw.sseDeltaBuf)
	rw.sseWorkBuf = releaseSSEBuf(rw.sseWorkBuf)
	rw.ssePushOutBuf = releaseSSEBuf(rw.ssePushOutBuf)
}

func (rw *ResponseWriter) releaseFlushBufs() {
	rw.sseOutBuf = releaseSSEBuf(rw.sseOutBuf)
	rw.sseFlushBuf = releaseSSEBuf(rw.sseFlushBuf)
	rw.sseFlushOutBuf = releaseSSEBuf(rw.sseFlushOutBuf)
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
	if len(rw.ssePending) == 0 {
		off := 0
		for off < len(b) {
			if rw.sseLineOver {
				nl := indexCRLF(b[off:])
				if nl < 0 {
					if _, err := rw.writeDownstream(b[off:]); err != nil {
						return 0, err
					}
					return len(b), nil
				}
				end := off + nl + 1
				if b[off+nl] == '\r' && end < len(b) && b[end] == '\n' {
					end++
				}
				if _, err := rw.writeDownstream(b[off:end]); err != nil {
					return 0, err
				}
				off = end
				rw.sseLineOver = false
				continue
			}
			nl := indexCRLF(b[off:])
			if nl < 0 {
				if len(b)-off > maxRestoreSSELine {
					if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
						return 0, err
					}
					if err := rw.writePendingEvent(); err != nil {
						return 0, err
					}
					rw.suppressBlank = false
					if _, err := rw.writeDownstream(b[off:]); err != nil {
						return 0, err
					}
					rw.sseLineOver = true
					return len(b), nil
				}
				rw.ssePending = append(rw.ssePending[:0], b[off:]...)
				return len(b), nil
			}
			if b[off+nl] == '\r' && off+nl+1 == len(b) {
				rw.ssePending = append(rw.ssePending[:0], b[off:]...)
				return len(b), nil
			}
			end := off + nl + 1
			if b[off+nl] == '\r' && b[end] == '\n' {
				end++
			}
			line := b[off:end]
			off = end
			if err := rw.processSSELine(line); err != nil {
				return 0, err
			}
		}
		return len(b), nil
	}

	prevLen := len(rw.ssePending)
	rw.ssePending = append(rw.ssePending, b...)
	buf := rw.ssePending
	off := 0
	searchFrom := max(0, prevLen-1)
	compact := func() {
		if off == len(buf) {
			if cap(buf) > maxRetainedSSEBuf {
				rw.ssePending = nil
			} else {
				rw.ssePending = buf[:0]
			}
			return
		}
		if off > 0 {
			n := copy(buf, buf[off:])
			rw.ssePending = buf[:n]
			if cap(buf) > maxRetainedSSEBuf && n <= maxRetainedSSEBuf/4 {
				shrunk := make([]byte, n)
				copy(shrunk, rw.ssePending)
				rw.ssePending = shrunk
			}
		}
	}
	for off < len(buf) {
		if searchFrom < off {
			searchFrom = off
		}
		if rw.sseLineOver {
			nlRel := indexCRLF(buf[searchFrom:])
			if nlRel < 0 {
				if _, err := rw.writeDownstream(buf[off:]); err != nil {
					compact()
					return 0, err
				}
				off = len(buf)
				break
			}
			nl := searchFrom + nlRel
			end := nl + 1
			if buf[nl] == '\r' && end < len(buf) && buf[end] == '\n' {
				end++
			}
			if _, err := rw.writeDownstream(buf[off:end]); err != nil {
				compact()
				return 0, err
			}
			off = end
			rw.sseLineOver = false
			continue
		}
		nlRel := indexCRLF(buf[searchFrom:])
		if nlRel < 0 {
			if len(buf)-off > maxRestoreSSELine {
				if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
					compact()
					return 0, err
				}
				if err := rw.writePendingEvent(); err != nil {
					compact()
					return 0, err
				}
				rw.suppressBlank = false
				if _, err := rw.writeDownstream(buf[off:]); err != nil {
					compact()
					return 0, err
				}
				off = len(buf)
				rw.sseLineOver = true
			}
			break
		}
		nl := searchFrom + nlRel
		if buf[nl] == '\r' && nl+1 == len(buf) {
			break
		}
		end := nl + 1
		if buf[nl] == '\r' && buf[end] == '\n' {
			end++
		}
		line := buf[off:end]
		off = end
		if err := rw.processSSELine(line); err != nil {
			compact()
			return 0, err
		}
	}
	compact()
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

func (rw *ResponseWriter) getStream(key streamKey) (*heldStream, error) {
	if rw.streams == nil {
		rw.streams = make(map[streamKey]*heldStream, 4)
	}
	if hs, ok := rw.streams[key]; ok {
		return hs, nil
	}
	if len(rw.streams) >= maxHeldStreams && len(rw.streamOrder) > 0 {
		oldest := rw.streamOrder[0]
		if err := rw.flushHeldDeltas(flushScope{hasKey: true, singleKey: oldest}); err != nil {
			return nil, err
		}
	}
	var hs *heldStream
	if rw.spareStream != nil {
		hs = rw.spareStream
		rw.spareStream = nil
		hs.rep.sess = rw.sess
		hs.rep.hold = hs.rep.hold[:0]
		hs.template = hs.template[:0]
		hs.rawPrefix = hs.rawPrefix[:0]
		hs.rawSuffix = hs.rawSuffix[:0]
		hs.useRaw = false
		hs.eventHdr = hs.eventHdr[:0]
	} else {
		hs = &heldStream{rep: streamReplacer{sess: rw.sess}}
	}
	rw.streams[key] = hs
	rw.streamOrder = append(rw.streamOrder, key)
	return hs, nil
}

func clearByteCap(b []byte) {
	if cap(b) > 0 {
		clear(b[:cap(b)])
	}
}

func (rw *ResponseWriter) recycleStream(hs *heldStream) {
	if hs == nil {
		return
	}
	clearByteCap(hs.rep.hold)
	clearByteCap(hs.template)
	clearByteCap(hs.rawPrefix)
	clearByteCap(hs.rawSuffix)
	clearByteCap(hs.eventHdr)
	if rw.spareStream != nil ||
		cap(hs.template) > maxRetainedSSEBuf ||
		cap(hs.rawPrefix) > maxRetainedSSEBuf ||
		cap(hs.rawSuffix) > maxRetainedSSEBuf ||
		cap(hs.eventHdr) > maxRetainedSSEBuf {
		return
	}
	hs.rep.hold = hs.rep.hold[:0]
	hs.template = hs.template[:0]
	hs.rawPrefix = hs.rawPrefix[:0]
	hs.rawSuffix = hs.rawSuffix[:0]
	hs.useRaw = false
	hs.eventHdr = hs.eventHdr[:0]
	rw.spareStream = hs
}

func (rw *ResponseWriter) deleteStream(key streamKey) {
	hs, ok := rw.streams[key]
	if !ok {
		return
	}
	delete(rw.streams, key)
	for i, k := range rw.streamOrder {
		if k == key {
			rw.streamOrder = append(rw.streamOrder[:i], rw.streamOrder[i+1:]...)
			break
		}
	}
	rw.recycleStream(hs)
}

func (rw *ResponseWriter) writePendingEvent() error {
	if len(rw.pendingEvent) == 0 {
		return nil
	}
	ev := rw.pendingEvent
	rw.pendingEvent = rw.pendingEvent[:0]
	_, err := rw.writeDownstream(ev)
	return err
}

func (rw *ResponseWriter) processSSELine(line []byte) error {
	raw := bytes.TrimSuffix(bytes.TrimSuffix(line, sseLF), sseCR)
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
	if bytes.HasPrefix(raw, sseEventPrefix) {
		rw.pendingEvent = append(rw.pendingEvent[:0], line...)
		if rw.pendingEvent[len(rw.pendingEvent)-1] != '\n' {
			rw.pendingEvent = append(rw.pendingEvent, '\n')
		}
		return nil
	}
	rest, ok := bytes.CutPrefix(raw, sseDataPrefix)
	if !ok {
		_, err := rw.writeDownstream(line)
		return err
	}
	payload := bytes.TrimSpace(rest)
	if len(payload) == 0 || payload[0] != '{' {
		if len(rw.streams) > 0 {
			if err := rw.flushHeldDeltas(flushScope{all: true}); err != nil {
				return err
			}
		}
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		rw.suppressBlank = false
		_, err := rw.writeDownstream(line)
		return err
	}
	if len(rw.streams) == 0 && !ssePayloadMayNeedRestore(payload) {
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		rw.suppressBlank = false
		_, err := rw.writeDownstream(line)
		return err
	}
	rewritten, handled, scope, err := rw.rewriteSSEData(payload)
	if err != nil {
		rw.releaseRewriteBufs()
		return err
	}
	if scope.active() && len(rw.streams) > 0 {
		if err := rw.flushHeldDeltas(scope); err != nil {
			rw.releaseRewriteBufs()
			return err
		}
	}
	if !handled {
		rw.releaseRewriteBufs()
		if err := rw.writePendingEvent(); err != nil {
			return err
		}
		rw.suppressBlank = false
		_, err := rw.writeDownstream(line)
		return err
	}
	if rewritten == nil {
		rw.pendingEvent = rw.pendingEvent[:0]
		rw.suppressBlank = true
		rw.releaseRewriteBufs()
		return nil
	}
	if err := rw.writePendingEvent(); err != nil {
		rw.releaseRewriteBufs()
		return err
	}
	rw.suppressBlank = false
	rw.sseOutBuf = append(rw.sseOutBuf[:0], sseDataOutPrefix...)
	rw.sseOutBuf = append(rw.sseOutBuf, rewritten...)
	rw.sseOutBuf = append(rw.sseOutBuf, '\n')
	_, err = rw.writeDownstream(rw.sseOutBuf)
	rw.releaseRewriteBufs()
	return err
}

func (rw *ResponseWriter) flushHeldDeltas(scope flushScope) error {
	kept := rw.streamOrder[:0]
	for i, key := range rw.streamOrder {
		if !scope.matches(key) {
			kept = append(kept, key)
			continue
		}
		hs := rw.streams[key]
		delete(rw.streams, key)
		if hs == nil {
			continue
		}
		if hs.useRaw {
			flushed := hs.rep.flushBytes(rw.sseFlushOutBuf[:0])
			rw.sseFlushOutBuf = flushed
			if len(flushed) == 0 {
				rw.releaseFlushBufs()
				rw.recycleStream(hs)
				continue
			}
			rw.sseFlushBuf = append(rw.sseFlushBuf[:0], hs.rawPrefix...)
			rw.sseFlushBuf = appendJSONBytesFast(rw.sseFlushBuf, flushed)
			rw.sseFlushBuf = append(rw.sseFlushBuf, hs.rawSuffix...)
			rw.sseOutBuf = append(rw.sseOutBuf[:0], hs.eventHdr...)
			if len(hs.eventHdr) > 0 && hs.eventHdr[len(hs.eventHdr)-1] != '\n' {
				rw.sseOutBuf = append(rw.sseOutBuf, '\n')
			}
			rw.sseOutBuf = append(rw.sseOutBuf, sseDataOutPrefix...)
			rw.sseOutBuf = append(rw.sseOutBuf, rw.sseFlushBuf...)
			rw.sseOutBuf = append(rw.sseOutBuf, '\n', '\n')
			_, err := rw.writeDownstream(rw.sseOutBuf)
			rw.releaseFlushBufs()
			rw.recycleStream(hs)
			if err != nil {
				kept = append(kept, rw.streamOrder[i+1:]...)
				rw.streamOrder = kept
				return err
			}
			continue
		}
		s := hs.rep.flush()
		if s == "" || len(hs.template) == 0 {
			rw.recycleStream(hs)
			continue
		}
		b := rw.emitSyntheticDelta(key, hs.template, s)
		if b == nil {
			rw.recycleStream(hs)
			continue
		}
		rw.sseOutBuf = append(rw.sseOutBuf[:0], hs.eventHdr...)
		if len(hs.eventHdr) > 0 && hs.eventHdr[len(hs.eventHdr)-1] != '\n' {
			rw.sseOutBuf = append(rw.sseOutBuf, '\n')
		}
		rw.sseOutBuf = append(rw.sseOutBuf, sseDataOutPrefix...)
		rw.sseOutBuf = append(rw.sseOutBuf, b...)
		rw.sseOutBuf = append(rw.sseOutBuf, '\n', '\n')
		_, err := rw.writeDownstream(rw.sseOutBuf)
		rw.releaseFlushBufs()
		rw.recycleStream(hs)
		if err != nil {
			kept = append(kept, rw.streamOrder[i+1:]...)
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

func (rw *ResponseWriter) pushStreamDelta(key streamKey, payload []byte, delta string) (string, bool, error) {
	hs, exists := rw.streams[key]
	if !exists && !strings.Contains(delta, placeholderPrefix) && trailingPrefixOverlap(delta, placeholderPrefix) == 0 {
		return delta, false, nil
	}
	if hs == nil {
		var err error
		hs, err = rw.getStream(key)
		if err != nil {
			return "", false, err
		}
	}
	out := hs.rep.push(delta)
	if hs.rep.hasHold() {
		rw.recordTemplate(hs, payload)
	} else {
		rw.deleteStream(key)
	}
	return out, out != delta, nil
}

func (rw *ResponseWriter) recordTemplate(hs *heldStream, tmpl []byte) {
	hs.useRaw = false
	hs.template = append(hs.template[:0], tmpl...)
	if len(rw.pendingEvent) > 0 {
		hs.eventHdr = append(hs.eventHdr[:0], rw.pendingEvent...)
	}
}

func (rw *ResponseWriter) recordRawTemplate(hs *heldStream, prefix, suffix []byte) {
	hs.useRaw = true
	hs.rawPrefix = append(hs.rawPrefix[:0], prefix...)
	hs.rawSuffix = append(hs.rawSuffix[:0], suffix...)
	if len(rw.pendingEvent) > 0 {
		hs.eventHdr = append(hs.eventHdr[:0], rw.pendingEvent...)
	}
}

func parseRawJSONInt(raw []byte) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if raw[0] == '-' {
		neg = true
		i = 1
		if i >= len(raw) {
			return 0, false
		}
	}
	if raw[i] == '0' && len(raw) > i+1 {
		return 0, false
	}
	var v int64
	for ; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if v > (1<<52)/10 {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	return int(v), true
}

func scanSimpleObjFields(raw []byte, dst []wire.TopLevelField) ([]wire.TopLevelField, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(raw, dst)
	if !ok || overflow {
		return nil, false
	}
	for i := range n {
		if dst[i].HasEscape {
			return nil, false
		}
		ki := raw[dst[i].KeyStart+1 : dst[i].KeyEnd-1]
		for j := range i {
			if bytes.Equal(ki, raw[dst[j].KeyStart+1:dst[j].KeyEnd-1]) {
				return nil, false
			}
		}
	}
	return dst[:n], true
}

func decodeRawJSONStringToBuf(raw []byte, buf *[]byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if !utf8.Valid(inner) {
			return nil, false
		}
		return inner, true
	}
	unesc, ok := appendUnescapedJSONStringFast((*buf)[:0], raw)
	if !ok {
		return nil, false
	}
	*buf = unesc
	return unesc, true
}

func (rw *ResponseWriter) pushStreamDeltaFast(
	key streamKey,
	payload []byte,
	valStart, valEnd int,
	useRawTemplate bool,
	flushAfter bool,
	delta []byte,
) ([]byte, bool, error) {
	hs, exists := rw.streams[key]
	if !exists && !bytes.Contains(delta, placeholderPrefixBytes) && trailingPrefixOverlapBytes(delta, placeholderPrefix) == 0 {
		return delta, false, nil
	}
	if hs == nil {
		var err error
		hs, err = rw.getStream(key)
		if err != nil {
			return nil, false, err
		}
	}
	out, changed := hs.rep.pushBytes(delta, &rw.sseWorkBuf, &rw.ssePushOutBuf)
	if flushAfter && hs.rep.hasHold() {
		if len(out) > 0 {
			if len(rw.ssePushOutBuf) == 0 || &out[0] != &rw.ssePushOutBuf[0] {
				rw.ssePushOutBuf = append(rw.ssePushOutBuf[:0], out...)
				out = rw.ssePushOutBuf
			}
		} else {
			out = rw.ssePushOutBuf[:0]
		}
		out = hs.rep.flushBytes(out)
		rw.ssePushOutBuf = out
		changed = !bytes.Equal(out, delta)
	}
	if hs.rep.hasHold() {
		if useRawTemplate {
			rw.recordRawTemplate(hs, payload[:valStart], payload[valEnd:])
		} else {
			rw.recordTemplate(hs, payload)
		}
	} else {
		rw.deleteStream(key)
	}
	return out, changed, nil
}

func (rw *ResponseWriter) spliceSSEDelta(payload []byte, valStart, valEnd int, out []byte) []byte {
	buf := rw.sseRewriteBuf[:0]
	buf = append(buf, payload[:valStart]...)
	buf = appendJSONBytesFast(buf, out)
	buf = append(buf, payload[valEnd:]...)
	rw.sseRewriteBuf = buf
	return buf
}

func (rw *ResponseWriter) rewriteAnthropicSSEFast(payload []byte) ([]byte, bool, flushScope, bool, error) {
	var topBuf [10]wire.TopLevelField
	topFields, ok := scanSimpleObjFields(payload, topBuf[:])
	if !ok {
		return nil, false, flushScope{}, false, nil
	}
	var typRaw, deltaRaw, idxRaw []byte
	var deltaBase int
	for i := range topFields {
		f := &topFields[i]
		switch string(payload[f.KeyStart+1 : f.KeyEnd-1]) {
		case "type":
			typRaw = payload[f.ValStart:f.ValEnd]
		case "delta":
			deltaRaw = payload[f.ValStart:f.ValEnd]
			deltaBase = f.ValStart
		case "index":
			idxRaw = payload[f.ValStart:f.ValEnd]
		}
	}
	if len(typRaw) < 2 || typRaw[0] != '"' || bytes.IndexByte(typRaw, '\\') >= 0 {
		return nil, false, flushScope{}, false, nil
	}
	typ := string(typRaw[1 : len(typRaw)-1])
	switch typ {
	case "content_block_delta":
		if len(deltaRaw) == 0 || deltaRaw[0] != '{' {
			return nil, false, flushScope{}, false, nil
		}
		idx := 0
		if len(idxRaw) > 0 {
			var idxOK bool
			idx, idxOK = parseRawJSONInt(idxRaw)
			if !idxOK {
				return nil, false, flushScope{}, false, nil
			}
		}
		var dBuf [6]wire.TopLevelField
		dFields, dOK := scanSimpleObjFields(deltaRaw, dBuf[:])
		if !dOK {
			return nil, false, flushScope{}, false, nil
		}
		var dtRaw []byte
		valStart, valEnd := -1, -1
		pjStart, pjEnd := -1, -1
		for i := range dFields {
			f := &dFields[i]
			switch string(deltaRaw[f.KeyStart+1 : f.KeyEnd-1]) {
			case "type":
				dtRaw = deltaRaw[f.ValStart:f.ValEnd]
			case "text":
				valStart = deltaBase + f.ValStart
				valEnd = deltaBase + f.ValEnd
			case "partial_json":
				pjStart = deltaBase + f.ValStart
				pjEnd = deltaBase + f.ValEnd
			}
		}
		if len(dtRaw) < 2 || dtRaw[0] != '"' || bytes.IndexByte(dtRaw, '\\') >= 0 {
			return nil, false, flushScope{}, false, nil
		}
		var kind streamKind
		var sStart, sEnd int
		switch string(dtRaw[1 : len(dtRaw)-1]) {
		case "text_delta":
			if valStart < 0 || payload[valStart] != '"' {
				return nil, false, flushScope{}, false, nil
			}
			kind = streamText
			sStart, sEnd = valStart, valEnd
		case "input_json_delta":
			if pjStart < 0 || payload[pjStart] != '"' {
				return nil, false, flushScope{}, false, nil
			}
			kind = streamArgs
			sStart, sEnd = pjStart, pjEnd
		default:
			return nil, false, flushScope{}, true, nil
		}
		deltaBytes, decOK := decodeRawJSONStringToBuf(payload[sStart:sEnd], &rw.sseDeltaBuf)
		if !decOK {
			return nil, false, flushScope{}, false, nil
		}
		out, changed, err := rw.pushStreamDeltaFast(streamKey{kind: kind, idx: idx}, payload, sStart, sEnd, true, false, deltaBytes)
		if err != nil {
			return nil, false, flushScope{}, true, err
		}
		if !changed {
			return nil, false, flushScope{}, true, nil
		}
		if len(out) == 0 {
			return nil, true, flushScope{}, true, nil
		}
		return rw.spliceSSEDelta(payload, sStart, sEnd, out), true, flushScope{}, true, nil
	case "content_block_stop":
		idx := 0
		if len(idxRaw) > 0 {
			var idxOK bool
			idx, idxOK = parseRawJSONInt(idxRaw)
			if !idxOK {
				return nil, false, flushScope{}, false, nil
			}
		}
		return nil, false, flushScope{hasIdx: true, singleIdx: idx}, true, nil
	case "message_delta", "message_stop", "error":
		return nil, false, flushScope{all: true}, true, nil
	case "content_block_start":
		if !bytes.Contains(payload, placeholderPrefixBytes) && !hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, true, nil
		}
		return nil, false, flushScope{}, false, nil
	default:
		return nil, false, flushScope{}, true, nil
	}
}

func (rw *ResponseWriter) rewriteResponsesSSEFast(payload []byte) ([]byte, bool, flushScope, bool, error) {
	var topBuf [12]wire.TopLevelField
	topFields, ok := scanSimpleObjFields(payload, topBuf[:])
	if !ok {
		return nil, false, flushScope{}, false, nil
	}
	var typRaw, outIdxRaw, contentIdxRaw []byte
	deltaStart, deltaEnd := -1, -1
	for i := range topFields {
		f := &topFields[i]
		switch string(payload[f.KeyStart+1 : f.KeyEnd-1]) {
		case "type":
			typRaw = payload[f.ValStart:f.ValEnd]
		case "delta":
			deltaStart, deltaEnd = f.ValStart, f.ValEnd
		case "output_index":
			outIdxRaw = payload[f.ValStart:f.ValEnd]
		case "content_index":
			contentIdxRaw = payload[f.ValStart:f.ValEnd]
		}
	}
	if len(typRaw) < 2 || typRaw[0] != '"' || bytes.IndexByte(typRaw, '\\') >= 0 {
		return nil, false, flushScope{}, false, nil
	}
	parseOptInt := func(raw []byte) (int, bool) {
		if len(raw) == 0 {
			return 0, true
		}
		return parseRawJSONInt(raw)
	}
	typ := string(typRaw[1 : len(typRaw)-1])
	switch typ {
	case "response.output_text.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		if deltaStart < 0 || payload[deltaStart] != '"' {
			return nil, false, flushScope{}, false, nil
		}
		outIdx, ok1 := parseOptInt(outIdxRaw)
		if !ok1 {
			return nil, false, flushScope{}, false, nil
		}
		var key streamKey
		switch typ {
		case "response.output_text.delta":
			cIdx, ok2 := parseOptInt(contentIdxRaw)
			if !ok2 {
				return nil, false, flushScope{}, false, nil
			}
			key = streamKey{kind: streamText, idx: outIdx, subIdx: cIdx}
		case "response.function_call_arguments.delta":
			key = streamKey{kind: streamArgs, idx: outIdx}
		default:
			key = streamKey{kind: streamCustomArgs, idx: outIdx}
		}
		deltaBytes, decOK := decodeRawJSONStringToBuf(payload[deltaStart:deltaEnd], &rw.sseDeltaBuf)
		if !decOK {
			return nil, false, flushScope{}, false, nil
		}
		out, changed, err := rw.pushStreamDeltaFast(key, payload, deltaStart, deltaEnd, true, false, deltaBytes)
		if err != nil {
			return nil, false, flushScope{}, true, err
		}
		if !changed {
			return nil, false, flushScope{}, true, nil
		}
		if len(out) == 0 {
			return nil, true, flushScope{}, true, nil
		}
		return rw.spliceSSEDelta(payload, deltaStart, deltaEnd, out), true, flushScope{}, true, nil
	case "response.output_text.done", "response.content_part.done":
		if bytes.Contains(payload, placeholderPrefixBytes) || hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, false, nil
		}
		outIdx, ok1 := parseOptInt(outIdxRaw)
		cIdx, ok2 := parseOptInt(contentIdxRaw)
		if !ok1 || !ok2 {
			return nil, false, flushScope{}, false, nil
		}
		return nil, false, flushScope{hasKey: true, singleKey: streamKey{kind: streamText, idx: outIdx, subIdx: cIdx}}, true, nil
	case "response.function_call_arguments.done":
		if bytes.Contains(payload, placeholderPrefixBytes) || hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, false, nil
		}
		outIdx, ok1 := parseOptInt(outIdxRaw)
		if !ok1 {
			return nil, false, flushScope{}, false, nil
		}
		return nil, false, flushScope{hasKey: true, singleKey: streamKey{kind: streamArgs, idx: outIdx}}, true, nil
	case "response.custom_tool_call_input.done":
		if bytes.Contains(payload, placeholderPrefixBytes) || hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, false, nil
		}
		outIdx, ok1 := parseOptInt(outIdxRaw)
		if !ok1 {
			return nil, false, flushScope{}, false, nil
		}
		return nil, false, flushScope{hasKey: true, singleKey: streamKey{kind: streamCustomArgs, idx: outIdx}}, true, nil
	case "response.output_item.done":
		if bytes.Contains(payload, placeholderPrefixBytes) || hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, false, nil
		}
		outIdx, ok1 := parseOptInt(outIdxRaw)
		if !ok1 {
			return nil, false, flushScope{}, false, nil
		}
		return nil, false, flushScope{hasIdx: true, singleIdx: outIdx}, true, nil
	case "response.completed", "response.incomplete", "response.failed":
		if bytes.Contains(payload, placeholderPrefixBytes) || hasPlaceholderUnicodeEscape(payload) {
			return nil, false, flushScope{}, false, nil
		}
		return nil, false, flushScope{all: true}, true, nil
	default:
		return nil, false, flushScope{}, true, nil
	}
}

func isNullOrEmptyJSON(raw []byte) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null")) || bytes.Equal(raw, []byte(`""`))
}

func (rw *ResponseWriter) rewriteChatSSEFast(payload []byte) ([]byte, bool, flushScope, bool, error) {
	var topBuf [10]wire.TopLevelField
	topFields, ok := scanSimpleObjFields(payload, topBuf[:])
	if !ok {
		return nil, false, flushScope{}, false, nil
	}
	var choicesRaw []byte
	choicesBase := 0
	for i := range topFields {
		f := &topFields[i]
		k := string(payload[f.KeyStart+1 : f.KeyEnd-1])
		switch k {
		case "choices":
			choicesRaw = payload[f.ValStart:f.ValEnd]
			choicesBase = f.ValStart
		case "usage":
			if !bytes.Equal(payload[f.ValStart:f.ValEnd], []byte("null")) {
				return nil, false, flushScope{}, false, nil
			}
		}
	}
	if len(choicesRaw) == 0 || choicesRaw[0] != '[' {
		return nil, false, flushScope{}, false, nil
	}
	var chSpans [2]wire.Span
	chCount, chOverflow, chOK := wire.ScanArraySpans(choicesRaw, chSpans[:])
	if !chOK || chOverflow || chCount > 1 {
		return nil, false, flushScope{}, false, nil
	}
	if chCount == 0 {
		return nil, false, flushScope{}, true, nil
	}
	cBase := choicesBase + chSpans[0].Start
	cRaw := choicesRaw[chSpans[0].Start:chSpans[0].End]
	if len(cRaw) == 0 || cRaw[0] != '{' {
		return nil, false, flushScope{}, false, nil
	}
	var cBuf [8]wire.TopLevelField
	cFields, cOK := scanSimpleObjFields(cRaw, cBuf[:])
	if !cOK {
		return nil, false, flushScope{}, false, nil
	}
	choiceIdx := 0
	choiceTerminal := false
	var deltaRaw []byte
	deltaBase := 0
	for i := range cFields {
		f := &cFields[i]
		switch string(cRaw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "index":
			var idxOK bool
			choiceIdx, idxOK = parseRawJSONInt(cRaw[f.ValStart:f.ValEnd])
			if !idxOK {
				return nil, false, flushScope{}, false, nil
			}
		case "finish_reason":
			fr := cRaw[f.ValStart:f.ValEnd]
			if bytes.Equal(fr, []byte("null")) || bytes.Equal(fr, []byte(`""`)) {
				continue
			}
			if len(fr) >= 2 && fr[0] == '"' {
				choiceTerminal = true
			} else {
				return nil, false, flushScope{}, false, nil
			}
		case "delta":
			deltaRaw = cRaw[f.ValStart:f.ValEnd]
			deltaBase = cBase + f.ValStart
		case "logprobs":
			if !bytes.Equal(cRaw[f.ValStart:f.ValEnd], []byte("null")) {
				return nil, false, flushScope{}, false, nil
			}
		default:
			return nil, false, flushScope{}, false, nil
		}
	}
	if len(deltaRaw) == 0 || deltaRaw[0] != '{' {
		return nil, false, flushScope{}, false, nil
	}
	var dBuf [8]wire.TopLevelField
	dFields, dOK := scanSimpleObjFields(deltaRaw, dBuf[:])
	if !dOK {
		return nil, false, flushScope{}, false, nil
	}
	var scope flushScope
	if choiceTerminal {
		scope = flushScope{hasIdx: true, singleIdx: choiceIdx}
	}
	if len(dFields) == 0 {
		return nil, false, scope, true, nil
	}
	contentStart, contentEnd := -1, -1
	var tcsRaw []byte
	tcsBase := 0
	for i := range dFields {
		f := &dFields[i]
		v := deltaRaw[f.ValStart:f.ValEnd]
		switch string(deltaRaw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "content":
			if isNullOrEmptyJSON(v) {
				continue
			}
			if v[0] != '"' {
				return nil, false, flushScope{}, false, nil
			}
			contentStart = deltaBase + f.ValStart
			contentEnd = deltaBase + f.ValEnd
		case "tool_calls":
			if bytes.Equal(v, []byte("null")) {
				continue
			}
			if v[0] != '[' {
				return nil, false, flushScope{}, false, nil
			}
			tcsRaw = v
			tcsBase = deltaBase + f.ValStart
		default:
			if !isNullOrEmptyJSON(v) {
				return nil, false, flushScope{}, false, nil
			}
		}
	}
	if contentStart >= 0 && len(tcsRaw) > 0 {
		return nil, false, flushScope{}, false, nil
	}
	if contentStart >= 0 {
		deltaBytes, decOK := decodeRawJSONStringToBuf(payload[contentStart:contentEnd], &rw.sseDeltaBuf)
		if !decOK {
			return nil, false, flushScope{}, false, nil
		}
		key := streamKey{kind: streamText, idx: choiceIdx}
		out, changed, err := rw.pushStreamDeltaFast(key, payload, contentStart, contentEnd, !choiceTerminal, choiceTerminal, deltaBytes)
		if err != nil {
			return nil, false, flushScope{}, true, err
		}
		if !changed {
			return nil, false, scope, true, nil
		}
		if len(out) == 0 && !choiceTerminal {
			return nil, true, scope, true, nil
		}
		return rw.spliceSSEDelta(payload, contentStart, contentEnd, out), true, scope, true, nil
	}
	if len(tcsRaw) > 0 {
		var tcSpans [2]wire.Span
		tcCount, tcOverflow, tcOK := wire.ScanArraySpans(tcsRaw, tcSpans[:])
		if !tcOK || tcOverflow || tcCount != 1 {
			return nil, false, flushScope{}, false, nil
		}
		tcBase := tcsBase + tcSpans[0].Start
		tcRaw := tcsRaw[tcSpans[0].Start:tcSpans[0].End]
		if len(tcRaw) == 0 || tcRaw[0] != '{' {
			return nil, false, flushScope{}, false, nil
		}
		var tcBuf [6]wire.TopLevelField
		tcFields, tcfOK := scanSimpleObjFields(tcRaw, tcBuf[:])
		if !tcfOK {
			return nil, false, flushScope{}, false, nil
		}
		tcIdx := 0
		var fnRaw []byte
		fnBase := 0
		for i := range tcFields {
			f := &tcFields[i]
			v := tcRaw[f.ValStart:f.ValEnd]
			switch string(tcRaw[f.KeyStart+1 : f.KeyEnd-1]) {
			case "index":
				var idxOK bool
				tcIdx, idxOK = parseRawJSONInt(v)
				if !idxOK {
					return nil, false, flushScope{}, false, nil
				}
			case "function":
				if len(v) == 0 || v[0] != '{' {
					return nil, false, flushScope{}, false, nil
				}
				fnRaw = v
				fnBase = tcBase + f.ValStart
			default:
				if !isNullOrEmptyJSON(v) {
					return nil, false, flushScope{}, false, nil
				}
			}
		}
		if len(fnRaw) == 0 {
			return nil, false, flushScope{}, false, nil
		}
		var fnBuf [6]wire.TopLevelField
		fnFields, fnOK := scanSimpleObjFields(fnRaw, fnBuf[:])
		if !fnOK {
			return nil, false, flushScope{}, false, nil
		}
		argStart, argEnd := -1, -1
		for i := range fnFields {
			f := &fnFields[i]
			v := fnRaw[f.ValStart:f.ValEnd]
			switch string(fnRaw[f.KeyStart+1 : f.KeyEnd-1]) {
			case "arguments":
				if isNullOrEmptyJSON(v) {
					continue
				}
				if v[0] != '"' {
					return nil, false, flushScope{}, false, nil
				}
				argStart = fnBase + f.ValStart
				argEnd = fnBase + f.ValEnd
			default:
				if !isNullOrEmptyJSON(v) {
					return nil, false, flushScope{}, false, nil
				}
			}
		}
		if argStart < 0 {
			return nil, false, flushScope{}, false, nil
		}
		deltaBytes, decOK := decodeRawJSONStringToBuf(payload[argStart:argEnd], &rw.sseDeltaBuf)
		if !decOK {
			return nil, false, flushScope{}, false, nil
		}
		key := streamKey{kind: streamArgs, idx: choiceIdx, subIdx: tcIdx}
		out, changed, err := rw.pushStreamDeltaFast(key, payload, argStart, argEnd, !choiceTerminal, choiceTerminal, deltaBytes)
		if err != nil {
			return nil, false, flushScope{}, true, err
		}
		if !changed {
			return nil, false, scope, true, nil
		}
		if len(out) == 0 && !choiceTerminal {
			return nil, true, scope, true, nil
		}
		return rw.spliceSSEDelta(payload, argStart, argEnd, out), true, scope, true, nil
	}
	return nil, false, scope, true, nil
}

func (rw *ResponseWriter) rewriteGeminiSSEFast(payload []byte) ([]byte, bool, flushScope, bool, error) {
	var topBuf [8]wire.TopLevelField
	topFields, ok := scanSimpleObjFields(payload, topBuf[:])
	if !ok {
		return nil, false, flushScope{}, false, nil
	}
	var candsRaw []byte
	candsBase := 0
	for i := range topFields {
		f := &topFields[i]
		if string(payload[f.KeyStart+1:f.KeyEnd-1]) == "candidates" {
			candsRaw = payload[f.ValStart:f.ValEnd]
			candsBase = f.ValStart
		}
	}
	if len(candsRaw) == 0 || candsRaw[0] != '[' {
		return nil, false, flushScope{}, false, nil
	}
	var candSpans [2]wire.Span
	candCount, candOverflow, candOK := wire.ScanArraySpans(candsRaw, candSpans[:])
	if !candOK || candOverflow || candCount > 1 {
		return nil, false, flushScope{}, false, nil
	}
	if candCount == 0 {
		return nil, false, flushScope{}, true, nil
	}
	candBase := candsBase + candSpans[0].Start
	candRaw := candsRaw[candSpans[0].Start:candSpans[0].End]
	if len(candRaw) == 0 || candRaw[0] != '{' {
		return nil, false, flushScope{}, false, nil
	}
	var candBuf [8]wire.TopLevelField
	candFields, cfOK := scanSimpleObjFields(candRaw, candBuf[:])
	if !cfOK {
		return nil, false, flushScope{}, false, nil
	}
	candIdx := 0
	hasIndex := false
	candTerminal := false
	var contentRaw []byte
	contentBase := 0
	for i := range candFields {
		f := &candFields[i]
		v := candRaw[f.ValStart:f.ValEnd]
		switch string(candRaw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "index":
			var idxOK bool
			candIdx, idxOK = parseRawJSONInt(v)
			if !idxOK {
				return nil, false, flushScope{}, false, nil
			}
			hasIndex = true
		case "finishReason":
			if isNullOrEmptyJSON(v) {
				continue
			}
			if v[0] == '"' {
				candTerminal = true
			} else {
				return nil, false, flushScope{}, false, nil
			}
		case "content":
			if len(v) == 0 || v[0] != '{' {
				return nil, false, flushScope{}, false, nil
			}
			contentRaw = v
			contentBase = candBase + f.ValStart
		}
	}
	if len(contentRaw) == 0 {
		return nil, false, flushScope{}, false, nil
	}
	var contentBuf [6]wire.TopLevelField
	contentFields, ctfOK := scanSimpleObjFields(contentRaw, contentBuf[:])
	if !ctfOK {
		return nil, false, flushScope{}, false, nil
	}
	hasRoleModel := false
	var partsRaw []byte
	partsAbsStart, partsAbsEnd := -1, -1
	for i := range contentFields {
		f := &contentFields[i]
		v := contentRaw[f.ValStart:f.ValEnd]
		switch string(contentRaw[f.KeyStart+1 : f.KeyEnd-1]) {
		case "role":
			if bytes.Equal(v, []byte(`"model"`)) {
				hasRoleModel = true
			}
		case "parts":
			if len(v) == 0 || v[0] != '[' {
				return nil, false, flushScope{}, false, nil
			}
			partsRaw = v
			partsAbsStart = contentBase + f.ValStart
			partsAbsEnd = contentBase + f.ValEnd
		}
	}
	if len(partsRaw) == 0 {
		return nil, false, flushScope{}, false, nil
	}
	var partSpans [2]wire.Span
	partCount, partOverflow, partOK := wire.ScanArraySpans(partsRaw, partSpans[:])
	if !partOK || partOverflow || partCount != 1 {
		return nil, false, flushScope{}, false, nil
	}
	partBase := partsAbsStart + partSpans[0].Start
	partRaw := partsRaw[partSpans[0].Start:partSpans[0].End]
	if len(partRaw) == 0 || partRaw[0] != '{' {
		return nil, false, flushScope{}, false, nil
	}
	var partBuf [4]wire.TopLevelField
	partFields, pfOK := scanSimpleObjFields(partRaw, partBuf[:])
	if !pfOK || len(partFields) != 1 {
		return nil, false, flushScope{}, false, nil
	}
	pf := &partFields[0]
	if string(partRaw[pf.KeyStart+1:pf.KeyEnd-1]) != "text" {
		return nil, false, flushScope{}, false, nil
	}
	txtAbsStart := partBase + pf.ValStart
	txtAbsEnd := partBase + pf.ValEnd
	txtRaw := payload[txtAbsStart:txtAbsEnd]
	if len(txtRaw) <= 2 || txtRaw[0] != '"' {
		return nil, false, flushScope{}, false, nil
	}
	deltaBytes, decOK := decodeRawJSONStringToBuf(txtRaw, &rw.sseDeltaBuf)
	if !decOK {
		return nil, false, flushScope{}, false, nil
	}
	canUseRawTemplate := !candTerminal && hasIndex && hasRoleModel && len(candFields) == 2 && len(contentFields) == 2
	key := streamKey{kind: streamText, idx: candIdx}
	out, changed, err := rw.pushStreamDeltaFast(key, payload, txtAbsStart, txtAbsEnd, canUseRawTemplate, candTerminal, deltaBytes)
	if err != nil {
		return nil, false, flushScope{}, true, err
	}
	var scope flushScope
	if candTerminal {
		scope.all = true
	}
	if !changed {
		return nil, false, scope, true, nil
	}
	if len(out) == 0 && !candTerminal {
		buf := rw.sseRewriteBuf[:0]
		buf = append(buf, payload[:partsAbsStart]...)
		buf = append(buf, '[', ']')
		buf = append(buf, payload[partsAbsEnd:]...)
		rw.sseRewriteBuf = buf
		return buf, true, scope, true, nil
	}
	return rw.spliceSSEDelta(payload, txtAbsStart, txtAbsEnd, out), true, scope, true, nil
}

func (rw *ResponseWriter) rewriteSSEData(payload []byte) ([]byte, bool, flushScope, error) {
	switch rw.proto {
	case wire.Anthropic:
		if out, handled, scope, ok, err := rw.rewriteAnthropicSSEFast(payload); ok {
			return out, handled, scope, err
		}
	case wire.Chat:
		if out, handled, scope, ok, err := rw.rewriteChatSSEFast(payload); ok {
			return out, handled, scope, err
		}
	case wire.Responses:
		if out, handled, scope, ok, err := rw.rewriteResponsesSSEFast(payload); ok {
			return out, handled, scope, err
		}
	case wire.Gemini:
		if out, handled, scope, ok, err := rw.rewriteGeminiSSEFast(payload); ok {
			return out, handled, scope, err
		}
	}
	return rw.rewriteSSEDataSlow(payload)
}

func (rw *ResponseWriter) rewriteSSEDataSlow(payload []byte) ([]byte, bool, flushScope, error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false, flushScope{}, nil
	}
	typ, _ := m["type"].(string)
	switch rw.proto {
	case wire.Anthropic:
		switch typ {
		case "content_block_start":
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, flushScope{}, nil
			}
		case "content_block_delta":
			d, ok := m["delta"].(map[string]any)
			if !ok {
				return nil, false, flushScope{}, nil
			}
			idx := jsonInt(m["index"], 0)
			dt, _ := d["type"].(string)
			switch dt {
			case "text_delta":
				txt, ok := d["text"].(string)
				if !ok {
					return nil, false, flushScope{}, nil
				}
				out, changed, err := rw.pushStreamDelta(streamKey{kind: streamText, idx: idx}, payload, txt)
				if err != nil {
					return nil, false, flushScope{}, err
				}
				if !changed {
					return nil, false, flushScope{}, nil
				}
				if out == "" {
					return nil, true, flushScope{}, nil
				}
				d["text"] = out
				return encodeJSON(m), true, flushScope{}, nil
			case "input_json_delta":
				pj, ok := d["partial_json"].(string)
				if !ok {
					return nil, false, flushScope{}, nil
				}
				out, changed, err := rw.pushStreamDelta(streamKey{kind: streamArgs, idx: idx}, payload, pj)
				if err != nil {
					return nil, false, flushScope{}, err
				}
				if !changed {
					return nil, false, flushScope{}, nil
				}
				if out == "" {
					return nil, true, flushScope{}, nil
				}
				d["partial_json"] = out
				return encodeJSON(m), true, flushScope{}, nil
			}
		case "content_block_stop":
			idx := jsonInt(m["index"], 0)
			return nil, false, flushScope{idxs: []int{idx}}, nil
		case "message_delta", "message_stop", "error":
			return nil, false, flushScope{all: true}, nil
		}
	case wire.Chat:
		return rw.rewriteChatSSEData(m)
	case wire.Responses:
		switch typ {
		case "response.output_text.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}, nil
			}
			key := streamKey{
				kind:   streamText,
				idx:    jsonInt(m["output_index"], 0),
				subIdx: jsonInt(m["content_index"], 0),
			}
			out, changed, err := rw.pushStreamDelta(key, payload, txt)
			if err != nil {
				return nil, false, flushScope{}, err
			}
			if !changed {
				return nil, false, flushScope{}, nil
			}
			if out == "" {
				return nil, true, flushScope{}, nil
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}, nil
		case "response.function_call_arguments.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}, nil
			}
			key := streamKey{
				kind: streamArgs,
				idx:  jsonInt(m["output_index"], 0),
			}
			out, changed, err := rw.pushStreamDelta(key, payload, txt)
			if err != nil {
				return nil, false, flushScope{}, err
			}
			if !changed {
				return nil, false, flushScope{}, nil
			}
			if out == "" {
				return nil, true, flushScope{}, nil
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}, nil
		case "response.custom_tool_call_input.delta":
			txt, ok := m["delta"].(string)
			if !ok {
				return nil, false, flushScope{}, nil
			}
			key := streamKey{
				kind: streamCustomArgs,
				idx:  jsonInt(m["output_index"], 0),
			}
			out, changed, err := rw.pushStreamDelta(key, payload, txt)
			if err != nil {
				return nil, false, flushScope{}, err
			}
			if !changed {
				return nil, false, flushScope{}, nil
			}
			if out == "" {
				return nil, true, flushScope{}, nil
			}
			m["delta"] = out
			return encodeJSON(m), true, flushScope{}, nil
		case "response.output_text.done", "response.content_part.done":
			scope := flushScope{keys: []streamKey{{
				kind:   streamText,
				idx:    jsonInt(m["output_index"], 0),
				subIdx: jsonInt(m["content_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope, nil
			}
			return nil, false, scope, nil
		case "response.function_call_arguments.done":
			scope := flushScope{keys: []streamKey{{
				kind: streamArgs,
				idx:  jsonInt(m["output_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope, nil
			}
			return nil, false, scope, nil
		case "response.custom_tool_call_input.done":
			scope := flushScope{keys: []streamKey{{
				kind: streamCustomArgs,
				idx:  jsonInt(m["output_index"], 0),
			}}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope, nil
			}
			return nil, false, scope, nil
		case "response.output_item.done":
			scope := flushScope{idxs: []int{jsonInt(m["output_index"], 0)}}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope, nil
			}
			return nil, false, scope, nil
		case "response.completed", "response.incomplete", "response.failed":
			scope := flushScope{all: true}
			if restored, changed := restoreJSONValues(m, rw.sess); changed {
				return encodeJSON(restored), true, scope, nil
			}
			return nil, false, scope, nil
		}
	case wire.Gemini:
		cands, ok := m["candidates"].([]any)
		if !ok || len(cands) == 0 {
			return nil, false, flushScope{}, nil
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
					key := streamKey{kind: streamText, idx: candIdx}
					out, chg, err := rw.pushStreamDelta(key, payload, txt)
					if err != nil {
						return nil, false, flushScope{}, err
					}
					if chg {
						changed = true
					}
					if hs := rw.streams[key]; hs != nil {
						lastHS = hs
						lastTextPart = part
					}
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
			return encodeJSON(m), true, scope, nil
		}
		return nil, false, scope, nil
	}
	return nil, false, flushScope{}, nil
}

func (rw *ResponseWriter) rewriteChatSSEData(m map[string]any) ([]byte, bool, flushScope, error) {
	chs, ok := m["choices"].([]any)
	if !ok || len(chs) == 0 {
		return nil, false, flushScope{}, nil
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
					key := streamKey{kind: streamText, idx: choiceIdx}
					hs, exists := rw.streams[key]
					out := txt
					if exists || strings.Contains(txt, placeholderPrefix) || trailingPrefixOverlap(txt, placeholderPrefix) > 0 {
						if hs == nil {
							var err error
							hs, err = rw.getStream(key)
							if err != nil {
								return nil, false, flushScope{}, err
							}
						}
						out = hs.rep.push(txt)
						if choiceTerminal {
							out += hs.rep.flush()
						}
						if hs.rep.hasHold() {
							rw.recordTemplate(hs, chatSyntheticTemplate(m, streamText, choiceIdx, 0))
						} else {
							rw.deleteStream(key)
						}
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
								key := streamKey{kind: streamArgs, idx: choiceIdx, subIdx: tcIdx}
								hs, exists := rw.streams[key]
								out := args
								if exists || strings.Contains(args, placeholderPrefix) || trailingPrefixOverlap(args, placeholderPrefix) > 0 {
									if hs == nil {
										var err error
										hs, err = rw.getStream(key)
										if err != nil {
											return nil, false, flushScope{}, err
										}
									}
									out = hs.rep.push(args)
									if choiceTerminal {
										out += hs.rep.flush()
									}
									if hs.rep.hasHold() {
										rw.recordTemplate(hs, chatSyntheticTemplate(m, streamArgs, choiceIdx, tcIdx))
									} else {
										rw.deleteStream(key)
									}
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
		return nil, false, scope, nil
	}
	if allSuppressed && !scope.active() {
		return nil, true, scope, nil
	}
	return encodeJSON(m), true, scope, nil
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

const maxFastJSONDepth = 10000

const (
	jsonContainerObj uint8 = 1
	jsonContainerArr uint8 = 2
)

type jsonRestoreEdit struct {
	start   int
	end     int
	replStr string
	replEsc []byte
}

func isSimpleJSONASCII(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func trailingPrefixOverlapBytes(b []byte, prefix string) int {
	limit := min(len(b), len(prefix)-1)
	for k := limit; k >= 1; k-- {
		if string(b[len(b)-k:]) == prefix[:k] {
			return k
		}
	}
	return 0
}

func skipFastJSONSpace(b []byte, pos int) int {
	for pos < len(b) {
		c := b[pos]
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			break
		}
		pos++
	}
	return pos
}

func scanFastJSONString(b []byte, pos int) (int, bool, bool) {
	n := len(b)
	if pos >= n || b[pos] != '"' {
		return 0, false, false
	}
	i := pos + 1
	var high uint64
	hasHighByte := false
	for {
		for i+8 <= n {
			w := binary.LittleEndian.Uint64(b[i:])
			high |= w
			ctrl := (w - 0x2020202020202020) & ^w
			xq := w ^ 0x2222222222222222
			quote := (xq - 0x0101010101010101) & ^xq
			xb := w ^ 0x5c5c5c5c5c5c5c5c
			bs := (xb - 0x0101010101010101) & ^xb
			mask := (ctrl | quote | bs) & 0x8080808080808080
			if mask != 0 {
				i += bits.TrailingZeros64(mask) >> 3
				break
			}
			i += 8
		}
		if i >= n {
			return 0, false, false
		}
		c := b[i]
		if c == '"' {
			if high&0x8080808080808080 != 0 {
				hasHighByte = true
			}
			return i + 1, hasHighByte, true
		}
		if c == '\\' {
			if i+1 >= n {
				return 0, false, false
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > n || !jsonFastHexDigit[b[i+2]] || !jsonFastHexDigit[b[i+3]] || !jsonFastHexDigit[b[i+4]] || !jsonFastHexDigit[b[i+5]] {
					return 0, false, false
				}
				if isPlaceholderUnicodeEscapeHex(b[i+2], b[i+3], b[i+4], b[i+5]) {
					return 0, false, false
				}
				i += 6
			default:
				return 0, false, false
			}
			continue
		}
		if c < 0x20 {
			return 0, false, false
		}
		if c >= utf8.RuneSelf {
			hasHighByte = true
		}
		i++
	}
}

func scanFastJSONNumber(b []byte, pos int) (int, bool) {
	n := len(b)
	i := pos
	if i < n && b[i] == '-' {
		i++
	}
	if i >= n {
		return 0, false
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, true
}

func findNextPlaceholderFrom(b []byte, from int) int {
	if from >= len(b) {
		return -1
	}
	rel := bytes.Index(b[from:], placeholderPrefixBytes)
	if rel < 0 {
		return -1
	}
	return from + rel
}

func collectJSONStringRestoreEdits(
	body []byte,
	strStart, strEnd, firstPH int,
	sess *Session,
	fixed *[8]jsonRestoreEdit,
	fixedLen *int,
	extra *[]jsonRestoreEdit,
) bool {
	contentStart := strStart + 1
	contentEnd := strEnd - 1
	sawUnmatchedPrefix := false
	for i := firstPH; i < contentEnd; {
		rel := bytes.Index(body[i:contentEnd], placeholderPrefixBytes)
		if rel < 0 {
			break
		}
		start := i + rel
		restStart := start + len(placeholderPrefix)
		winEnd := min(contentEnd, start+maxPlaceholderLen)
		endRel := -1
		if restStart < winEnd {
			endRel = bytes.Index(body[restStart:winEnd], placeholderSuffixBytes)
		}
		if endRel < 0 {
			if restStart < winEnd && bytes.IndexByte(body[restStart:winEnd], '\\') >= 0 {
				return true
			}
			sawUnmatchedPrefix = true
			i = restStart - 1
			continue
		}
		end := restStart + endRel + len(placeholderSuffix)
		if bytes.IndexByte(body[restStart:end], '\\') >= 0 {
			return true
		}
		orig, ok := sess.lookupBytes(body[start:end])
		if !ok {
			sawUnmatchedPrefix = true
			i = restStart - 1
			continue
		}
		if orig == string(body[start:end]) {
			i = end
			continue
		}
		if sawUnmatchedPrefix ||
			strings.Contains(orig, placeholderPrefix) ||
			trailingPrefixOverlap(orig, placeholderPrefix) > 0 ||
			trailingPrefixOverlapBytes(body[contentStart:start], placeholderPrefix) > 0 {
			return true
		}
		var edit jsonRestoreEdit
		if isSimpleJSONASCII(orig) {
			edit = jsonRestoreEdit{
				start:   start,
				end:     end,
				replStr: orig,
			}
		} else {
			quoted := wire.AppendJSONString(nil, orig)
			if len(quoted) < 2 {
				return true
			}
			edit = jsonRestoreEdit{
				start:   start,
				end:     end,
				replEsc: quoted[1 : len(quoted)-1],
			}
		}
		if *fixedLen < len(fixed) {
			fixed[*fixedLen] = edit
			*fixedLen++
		} else {
			*extra = append(*extra, edit)
		}
		i = end
	}
	return false
}

func applyJSONRestoreEdits(body []byte, fixed []jsonRestoreEdit, extra []jsonRestoreEdit) []byte {
	newLen := len(body)
	if newLen > maxMaskPreallocBytes {
		newLen = maxMaskPreallocBytes
	}
	for i := range fixed {
		e := &fixed[i]
		replLen := len(e.replStr)
		if e.replEsc != nil {
			replLen = len(e.replEsc)
		}
		span := e.end - e.start
		if replLen >= span {
			delta := replLen - span
			if delta >= maxMaskPreallocBytes-newLen {
				newLen = maxMaskPreallocBytes
			} else {
				newLen += delta
			}
		} else {
			shrink := span - replLen
			if shrink >= newLen {
				newLen = 0
			} else {
				newLen -= shrink
			}
		}
	}
	for i := range extra {
		e := &extra[i]
		replLen := len(e.replStr)
		if e.replEsc != nil {
			replLen = len(e.replEsc)
		}
		span := e.end - e.start
		if replLen >= span {
			delta := replLen - span
			if delta >= maxMaskPreallocBytes-newLen {
				newLen = maxMaskPreallocBytes
			} else {
				newLen += delta
			}
		} else {
			shrink := span - replLen
			if shrink >= newLen {
				newLen = 0
			} else {
				newLen -= shrink
			}
		}
	}
	out := make([]byte, 0, newLen)
	pos := 0
	for i := range fixed {
		e := &fixed[i]
		out = append(out, body[pos:e.start]...)
		if e.replEsc != nil {
			out = append(out, e.replEsc...)
		} else {
			out = append(out, e.replStr...)
		}
		pos = e.end
	}
	for i := range extra {
		e := &extra[i]
		out = append(out, body[pos:e.start]...)
		if e.replEsc != nil {
			out = append(out, e.replEsc...)
		} else {
			out = append(out, e.replStr...)
		}
		pos = e.end
	}
	out = append(out, body[pos:]...)
	return out
}

func restoreJSONBodyFast(body []byte, firstPH int, sess *Session) ([]byte, bool) {
	n := len(body)
	var stackBuf [64]uint8
	stack := stackBuf[:0]
	var editBuf [8]jsonRestoreEdit
	fixedEditLen := 0
	var extraEdits []jsonRestoreEdit

	const (
		stateValue uint8 = iota
		stateObjKey
		stateAfterValue
	)

	state := stateValue
	pos := skipFastJSONSpace(body, 0)
	nextPH := firstPH
	anyHighByte := false

	for {
		switch state {
		case stateValue:
			if pos >= n {
				return nil, false
			}
			switch body[pos] {
			case '{':
				if len(stack) >= maxFastJSONDepth {
					return nil, false
				}
				pos = skipFastJSONSpace(body, pos+1)
				if pos >= n {
					return nil, false
				}
				if body[pos] == '}' {
					pos++
					state = stateAfterValue
				} else {
					stack = append(stack, jsonContainerObj)
					state = stateObjKey
				}
			case '[':
				if len(stack) >= maxFastJSONDepth {
					return nil, false
				}
				pos = skipFastJSONSpace(body, pos+1)
				if pos >= n {
					return nil, false
				}
				if body[pos] == ']' {
					pos++
					state = stateAfterValue
				} else {
					stack = append(stack, jsonContainerArr)
					state = stateValue
				}
			case '"':
				strStart := pos
				strEnd, hasHigh, ok := scanFastJSONString(body, strStart)
				if !ok {
					return nil, false
				}
				if hasHigh {
					anyHighByte = true
				}
				if nextPH >= 0 && nextPH < strEnd {
					if nextPH < strStart {
						nextPH = findNextPlaceholderFrom(body, strStart)
					}
					if nextPH >= 0 && nextPH < strEnd {
						if collectJSONStringRestoreEdits(body, strStart, strEnd, nextPH, sess, &editBuf, &fixedEditLen, &extraEdits) {
							return nil, false
						}
						nextPH = findNextPlaceholderFrom(body, strEnd)
					}
				}
				pos = strEnd
				state = stateAfterValue
			case 't':
				if pos+4 > n || string(body[pos:pos+4]) != "true" {
					return nil, false
				}
				pos += 4
				state = stateAfterValue
			case 'f':
				if pos+5 > n || string(body[pos:pos+5]) != "false" {
					return nil, false
				}
				pos += 5
				state = stateAfterValue
			case 'n':
				if pos+4 > n || string(body[pos:pos+4]) != "null" {
					return nil, false
				}
				pos += 4
				state = stateAfterValue
			default:
				c := body[pos]
				if c != '-' && (c < '0' || c > '9') {
					return nil, false
				}
				end, ok := scanFastJSONNumber(body, pos)
				if !ok {
					return nil, false
				}
				pos = end
				state = stateAfterValue
			}

		case stateObjKey:
			if pos >= n || body[pos] != '"' {
				return nil, false
			}
			keyEnd, hasHigh, ok := scanFastJSONString(body, pos)
			if !ok {
				return nil, false
			}
			if hasHigh {
				anyHighByte = true
			}
			if nextPH >= 0 && nextPH < keyEnd {
				nextPH = findNextPlaceholderFrom(body, keyEnd)
			}
			pos = skipFastJSONSpace(body, keyEnd)
			if pos >= n || body[pos] != ':' {
				return nil, false
			}
			pos = skipFastJSONSpace(body, pos+1)
			state = stateValue

		case stateAfterValue:
			pos = skipFastJSONSpace(body, pos)
			if len(stack) == 0 {
				if pos != n {
					return nil, false
				}
				if fixedEditLen == 0 {
					return body, true
				}
				if anyHighByte && !utf8.Valid(body) {
					return nil, false
				}
				return applyJSONRestoreEdits(body, editBuf[:fixedEditLen], extraEdits), true
			}
			if pos >= n {
				return nil, false
			}
			top := stack[len(stack)-1]
			if top == jsonContainerObj {
				switch body[pos] {
				case ',':
					pos = skipFastJSONSpace(body, pos+1)
					state = stateObjKey
				case '}':
					stack = stack[:len(stack)-1]
					pos++
				default:
					return nil, false
				}
			} else {
				switch body[pos] {
				case ',':
					pos = skipFastJSONSpace(body, pos+1)
					state = stateValue
				case ']':
					stack = stack[:len(stack)-1]
					pos++
				default:
					return nil, false
				}
			}
		}
	}
}

func restoreJSONBodySlow(body []byte, sess *Session) []byte {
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

func restoreJSONBody(body []byte, sess *Session) []byte {
	if !sess.HasReplacements() || len(body) == 0 {
		return body
	}
	firstPH := bytes.Index(body, placeholderPrefixBytes)
	if firstPH < 0 {
		if !hasPlaceholderUnicodeEscape(body) {
			return body
		}
		return restoreJSONBodySlow(body, sess)
	}
	if out, ok := restoreJSONBodyFast(body, firstPH, sess); ok {
		return out
	}
	return restoreJSONBodySlow(body, sess)
}

func restoreJSONValues(v any, sess *Session) (any, bool) {
	if s, ok := v.(string); ok {
		out := RestoreText(s, sess)
		return out, out != s
	}
	type frame struct {
		slice []any
		obj   map[string]any
	}
	var stack []frame
	switch x := v.(type) {
	case []any:
		stack = append(stack, frame{slice: x})
	case map[string]any:
		stack = append(stack, frame{obj: x})
	default:
		return v, false
	}
	changed := false
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.slice != nil {
			for i, elem := range cur.slice {
				switch e := elem.(type) {
				case string:
					if out := RestoreText(e, sess); out != e {
						cur.slice[i] = out
						changed = true
					}
				case []any:
					stack = append(stack, frame{slice: e})
				case map[string]any:
					stack = append(stack, frame{obj: e})
				}
			}
			continue
		}
		for k, val := range cur.obj {
			switch e := val.(type) {
			case string:
				if out := RestoreText(e, sess); out != e {
					cur.obj[k] = out
					changed = true
				}
			case []any:
				stack = append(stack, frame{slice: e})
			case map[string]any:
				stack = append(stack, frame{obj: e})
			}
		}
	}
	return v, changed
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
