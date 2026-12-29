// 来源：yetone/magpie internal/gateway/sse.go@36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../LICENSE.magpie）。

package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

var (
	sseEventPrefix = []byte("event:")
	sseDataPrefix  = []byte("data:")
	sseSpacePrefix = []byte(" ")
	sseErrorQuoted = []byte(`"error"`)
	readSSELines   = sync.Pool{New: func() any { b := make([]byte, 64<<10); return &b }}
)

func internEventName(named *[]string, v []byte) string {
	for _, n := range *named {
		if n == string(v) {
			return n
		}
	}
	n := string(v)
	if len(*named) < 16 {
		*named = append(*named, n)
	}
	return n
}

const (
	maxSSELine   = 32 << 20
	maxSSEEvent  = 32 << 20
	maxBareError = 1 << 20
)

var ErrSSEEventTooLarge = errors.New("SSE event exceeds gateway limit")

func IsEventStreamContentType(ct string) bool {
	if mt, _, err := mime.ParseMediaType(ct); err == nil {
		return mt == "text/event-stream"
	}
	if idx := strings.IndexByte(ct, ';'); idx >= 0 {
		ct = ct[:idx]
	}
	return strings.EqualFold(strings.TrimSpace(ct), "text/event-stream")
}

var (
	utf8BOM             = []byte{0xef, 0xbb, 0xbf}
	sseLineFieldOffsets = [][]byte{
		[]byte("data:"),
		[]byte("event:"),
		[]byte("id:"),
		[]byte("retry:"),
	}
)

const maxSSESniffBytes = 256

func HasEventStreamPrefix(b []byte) (matched, needMore bool) {
	if len(b) == 0 {
		return false, true
	}
	if len(b) < len(utf8BOM) && bytes.HasPrefix(utf8BOM, b) {
		return false, true
	}
	b = bytes.TrimPrefix(b, utf8BOM)
	b = bytes.TrimLeft(b, " \t\r\n")
	if len(b) == 0 {
		return false, true
	}
	if b[0] == ':' {
		return true, false
	}
	for _, pfx := range sseLineFieldOffsets {
		if bytes.HasPrefix(b, pfx) {
			return true, false
		}
		if bytes.HasPrefix(pfx, b) {
			return false, true
		}
	}
	return false, false
}

type errTrailReader struct{ err error }

func (e errTrailReader) Read([]byte) (int, error) { return 0, e.err }

func SniffEventStream(ct string, body io.Reader) (io.Reader, bool, error) {
	if IsEventStreamContentType(ct) {
		return body, true, nil
	}
	var buf []byte
	tmp := make([]byte, 64)
	for len(buf) < maxSSESniffBytes {
		capLeft := maxSSESniffBytes - len(buf)
		n, err := body.Read(tmp[:min(len(tmp), capLeft)])
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		matched, needMore := HasEventStreamPrefix(buf)
		if matched {
			if err != nil && !errors.Is(err, io.EOF) {
				return io.MultiReader(bytes.NewReader(buf), errTrailReader{err: err}), true, nil
			}
			return io.MultiReader(bytes.NewReader(buf), body), true, nil
		}
		if !needMore {
			if err != nil && !errors.Is(err, io.EOF) {
				if len(buf) == 0 {
					return nil, false, err
				}
				return io.MultiReader(bytes.NewReader(buf), errTrailReader{err: err}), false, nil
			}
			return io.MultiReader(bytes.NewReader(buf), body), false, nil
		}
		if errors.Is(err, io.EOF) {
			return io.MultiReader(bytes.NewReader(buf), body), false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
	return io.MultiReader(bytes.NewReader(buf), body), false, nil
}

func ReadSSE(r io.Reader, fn func(event, data string) error) error {
	return ReadSSEAlive(r, fn, nil)
}

func ReadSSEBytes(r io.Reader, fn func(event string, data []byte) error) error {
	return ReadSSEAliveBytes(r, fn, nil)
}

type bareJSONTracker struct {
	braceDepth   int
	bracketDepth int
	inStr        bool
	esc          bool
	closed       bool
	invalid      bool
}

func (t *bareJSONTracker) reset() {
	*t = bareJSONTracker{}
}

func (t *bareJSONTracker) feedByte(c byte) {
	if t.invalid {
		return
	}
	if t.inStr {
		if c < 0x20 {
			t.invalid = true
			return
		}
		if t.esc {
			t.esc = false
			return
		}
		switch c {
		case '\\':
			t.esc = true
		case '"':
			t.inStr = false
		}
		return
	}
	if t.closed {
		switch c {
		case ' ', '\t', '\r', '\n', '\v', '\f':
			return
		default:
			t.invalid = true
			return
		}
	}
	switch c {
	case '"':
		t.inStr = true
	case '{':
		t.braceDepth++
	case '}':
		t.braceDepth--
		if t.braceDepth < 0 || (t.braceDepth == 0 && t.bracketDepth > 0) {
			t.invalid = true
		} else if t.braceDepth == 0 && t.bracketDepth == 0 {
			t.closed = true
		}
	case '[':
		t.bracketDepth++
	case ']':
		t.bracketDepth--
		if t.bracketDepth < 0 {
			t.invalid = true
		}
	}
}

func (t *bareJSONTracker) feed(b []byte) {
	if t.invalid {
		return
	}
	for _, c := range b {
		t.feedByte(c)
		if t.invalid {
			return
		}
	}
}

func (t *bareJSONTracker) readyForValidCheck() bool {
	return t.closed && !t.invalid && !t.inStr && t.braceDepth == 0 && t.bracketDepth == 0
}

func (t *bareJSONTracker) balanced() bool {
	return !t.inStr && t.braceDepth == 0 && t.bracketDepth == 0
}

func scanSSELines() bufio.SplitFunc {
	skipLF := false
	scanned := 0
	return func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		start := 0
		if skipLF {
			if len(data) == 0 {
				if atEOF {
					skipLF = false
				}
				return 0, nil, nil
			}
			skipLF = false
			if data[0] == '\n' {
				start = 1
			}
		}
		if scanned < start || scanned > len(data) {
			scanned = start
		}
		rem := data[scanned:]
		if lf := bytes.IndexByte(rem, '\n'); lf >= 0 {
			if cr := bytes.IndexByte(rem[:lf], '\r'); cr >= 0 {
				end := scanned + cr
				scanned = 0
				if cr == lf-1 {
					return end + 2, data[start:end], nil
				}
				return end + 1, data[start:end], nil
			}
			end := scanned + lf
			scanned = 0
			return end + 1, data[start:end], nil
		}
		if cr := bytes.IndexByte(rem, '\r'); cr >= 0 {
			end := scanned + cr
			scanned = 0
			if end+1 < len(data) {
				return end + 1, data[start:end], nil
			}
			skipLF = true
			return end + 1, data[start:end], nil
		}
		if atEOF && len(data) > start {
			scanned = 0
			return len(data), data[start:], nil
		}
		if start > 0 {
			scanned = 0
			return start, nil, nil
		}
		scanned = len(data)
		return 0, nil, nil
	}
}

func ReadSSEAlive(r io.Reader, fn func(event, data string) error, alive func()) error {
	return ReadSSEAliveBytes(r, func(event string, data []byte) error {
		return fn(event, string(data))
	}, alive)
}

func ReadSSEAliveBytes(r io.Reader, fn func(event string, data []byte) error, alive func()) error {
	held := readSSELines.Get().(*[]byte)
	defer func() {
		if cap(*held) <= 256<<10 {
			readSSELines.Put(held)
		}
	}()
	sc := bufio.NewScanner(r)
	sc.Buffer((*held)[:0], maxSSELine)
	sc.Split(scanSSELines())
	var event string
	var named []string
	var data []byte
	var hasData bool
	var bare []byte
	var inBare bool
	var bareTrack bareJSONTracker
	resetBare := func() {
		inBare = false
		bareTrack.reset()
		if cap(bare) > 256<<10 {
			bare = nil
		} else {
			bare = bare[:0]
		}
	}
	flush := func() error {
		if !hasData {
			event = ""
			return nil
		}
		err := fn(event, data)
		event, hasData = "", false
		if cap(data) > 256<<10 {
			data = nil
		} else {
			data = data[:0]
		}
		if err == nil && alive != nil {
			alive()
		}
		return err
	}
	flushBare := func() error {
		if !inBare {
			return nil
		}
		raw := bytes.TrimSpace(bare)
		balanced := bareTrack.balanced()
		inBare = false
		bareTrack.reset()
		var err error
		if balanced && bytes.Contains(raw, sseErrorQuoted) && json.Valid(raw) {
			err = fn("error", raw)
			if err == nil && alive != nil {
				alive()
			}
		}
		if cap(bare) > 256<<10 {
			bare = nil
		} else {
			bare = bare[:0]
		}
		return err
	}
	for sc.Scan() {
		line := sc.Bytes()
		if inBare {
			if len(line) == 0 || bytes.HasPrefix(line, sseDataPrefix) || bytes.HasPrefix(line, sseEventPrefix) || line[0] == ':' {
				if err := flushBare(); err != nil {
					return err
				}
			} else {
				if len(bare)+len(line)+1 > maxBareError {
					resetBare()
				} else {
					bare = append(bare, '\n')
					bare = append(bare, line...)
					bareTrack.feedByte('\n')
					bareTrack.feed(line)
					if bareTrack.readyForValidCheck() {
						if json.Valid(bare) {
							if err := flushBare(); err != nil {
								return err
							}
						} else {
							bareTrack.invalid = true
						}
					}
					continue
				}
			}
		}
		switch {
		case len(line) == 0:
			if err := flush(); err != nil {
				return err
			}
		case line[0] == ':':
			if alive != nil {
				alive()
			}
		case bytes.HasPrefix(line, sseEventPrefix):
			event = internEventName(&named, bytes.TrimSpace(line[6:]))
		case bytes.HasPrefix(line, sseDataPrefix):
			part := bytes.TrimPrefix(line[5:], sseSpacePrefix)
			size := len(part)
			if hasData {
				size++
			}
			if size > maxSSEEvent-len(data) {
				return ErrSSEEventTooLarge
			}
			if hasData {
				data = append(data, '\n')
			}
			data = append(data, part...)
			hasData = true
		default:
			if !hasData {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) > 0 && trimmed[0] == '{' && len(trimmed) <= maxBareError {
					bare = append(bare[:0], trimmed...)
					inBare = true
					bareTrack.reset()
					bareTrack.feed(trimmed)
					if bareTrack.readyForValidCheck() {
						if json.Valid(trimmed) {
							if err := flushBare(); err != nil {
								return err
							}
						} else {
							bareTrack.invalid = true
						}
					}
				}
			}
		}
	}
	if err := flushBare(); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	return sc.Err()
}

type SSEWriter struct {
	w     http.ResponseWriter
	f     http.Flusher
	clock clock.Clock
	begun bool
	wrote time.Time
	err   error
	buf   []byte
}

func NewSSEWriter(w http.ResponseWriter, clk clock.Clock) *SSEWriter {
	if clk == nil {
		clk = clock.Real{}
	}
	f, _ := w.(http.Flusher)
	return &SSEWriter{w: w, f: f, clock: clk}
}

func (s *SSEWriter) Err() error {
	return s.err
}

func (s *SSEWriter) Begin() {
	if s.begun || s.err != nil {
		return
	}
	s.begun = true
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	s.flush()
	s.wrote = s.clock.Now()
}

func (s *SSEWriter) flush() {
	if s.f != nil {
		s.f.Flush()
	}
}

func (s *SSEWriter) Quiet() time.Duration {
	if !s.begun {
		return 1<<63 - 1
	}
	return s.clock.Now().Sub(s.wrote)
}

func (s *SSEWriter) writeFrame(frame []byte) error {
	n, err := s.w.Write(frame)
	if cap(frame) > 512<<10 {
		s.buf = nil
	} else {
		s.buf = frame[:0]
	}
	if err != nil {
		s.err = err
		return err
	}
	if n < len(frame) {
		s.err = io.ErrShortWrite
		return s.err
	}
	s.flush()
	s.wrote = s.clock.Now()
	return nil
}

// external: openai-go v2 (Crush) parses a blank line after an SSE comment as an empty event and fails JSON decode.
func (s *SSEWriter) Comment(text string) {
	if s.err != nil {
		return
	}
	s.Begin()
	b := append(s.buf[:0], ':', ' ')
	b = append(b, text...)
	b = append(b, '\n')
	_ = s.writeFrame(b)
}

func (s *SSEWriter) Event(name string, v any) {
	_ = s.EventErr(name, v)
}

func (s *SSEWriter) EventBytes(name string, data []byte) error {
	if s.err != nil {
		return s.err
	}
	s.Begin()
	b := s.buf[:0]
	if name != "" {
		b = append(b, "event: "...)
		b = append(b, name...)
		b = append(b, '\n')
	}
	b = append(b, "data: "...)
	b = append(b, data...)
	b = append(b, '\n', '\n')
	return s.writeFrame(b)
}

func (s *SSEWriter) EventErr(name string, v any) error {
	if s.err != nil {
		return s.err
	}
	switch x := v.(type) {
	case []byte:
		return s.EventBytes(name, x)
	case json.RawMessage:
		return s.EventBytes(name, x)
	case string:
		s.Begin()
		b := s.buf[:0]
		if name != "" {
			b = append(b, "event: "...)
			b = append(b, name...)
			b = append(b, '\n')
		}
		b = append(b, "data: "...)
		b = append(b, x...)
		b = append(b, '\n', '\n')
		return s.writeFrame(b)
	}
	s.Begin()
	b := s.buf[:0]
	if name != "" {
		b = append(b, "event: "...)
		b = append(b, name...)
		b = append(b, '\n')
	}
	b = append(b, "data: "...)
	var jb bytes.Buffer
	enc := json.NewEncoder(&jb)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) == nil {
		b = append(b, bytes.TrimSuffix(jb.Bytes(), []byte("\n"))...)
	}
	b = append(b, '\n', '\n')
	return s.writeFrame(b)
}
