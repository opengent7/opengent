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

// IsEventStreamContentType 按 RFC 9110 解析 MIME 媒体类型（忽略大小写与参数），判断响应是否为 text/event-stream。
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

// HasEventStreamPrefix reports whether b begins with a valid Server-Sent Events line
// (`:`, `data:`, `event:`, `id:`, or `retry:`) after an optional UTF-8 BOM and leading ASCII
// whitespace. When needMore is true, b could still become a valid SSE prefix with more bytes.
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

// SniffEventStream determines whether an HTTP response body is Server-Sent Events.
// When Content-Type already declares text/event-stream, body is returned untouched without reading.
// Otherwise (for backends such as ChatGPT Codex that omit Content-Type or send a generic type),
// it peeks up to 256 bytes incrementally and replays every read byte via the returned io.Reader.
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

// O(N) LF/CRLF/CR SSE splitter; emits trailing CR immediately and sets skipLF to absorb split CRLF.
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
		for i := scanned; i < len(data); i++ {
			switch data[i] {
			case '\n':
				scanned = 0
				return i + 1, data[start:i], nil
			case '\r':
				scanned = 0
				if i+1 < len(data) {
					if data[i+1] == '\n' {
						return i + 2, data[start:i], nil
					}
					return i + 1, data[start:i], nil
				}
				skipLF = true
				return i + 1, data[start:i], nil
			}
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
	flush := func() error {
		if !hasData {
			event = ""
			return nil
		}
		err := fn(event, string(data))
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
		inBare = false
		if bytes.Contains(raw, sseErrorQuoted) && json.Valid(raw) {
			s := string(raw)
			bare = bare[:0]
			err := fn("error", s)
			if err == nil && alive != nil {
				alive()
			}
			return err
		}
		bare = bare[:0]
		return nil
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
					inBare = false
					bare = bare[:0]
				} else {
					bare = append(bare, '\n')
					bare = append(bare, line...)
					if json.Valid(bare) {
						if err := flushBare(); err != nil {
							return err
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
					if json.Valid(trimmed) {
						if err := flushBare(); err != nil {
							return err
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
}

func NewSSEWriter(w http.ResponseWriter, clk clock.Clock) *SSEWriter {
	if clk == nil {
		clk = clock.Real{}
	}
	f, _ := w.(http.Flusher)
	return &SSEWriter{w: w, f: f, clock: clk}
}

func (s *SSEWriter) Begin() {
	if s.begun {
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

// No blank line after SSE comment: openai-go v2 (Crush) parses empty-data blank lines as events and fails JSON decode.
func (s *SSEWriter) Comment(text string) {
	s.Begin()
	_, _ = io.WriteString(s.w, ": "+text+"\n")
	s.flush()
	s.wrote = s.clock.Now()
}

func (s *SSEWriter) Event(name string, v any) {
	s.Begin()
	var b bytes.Buffer
	if name != "" {
		b.WriteString("event: ")
		b.WriteString(name)
		b.WriteByte('\n')
	}
	b.WriteString("data: ")
	switch x := v.(type) {
	case string:
		b.WriteString(x)
	case []byte:
		b.Write(x)
	case json.RawMessage:
		b.Write(x)
	default:
		j, _ := json.Marshal(x)
		b.Write(j)
	}
	b.WriteString("\n\n")
	_, _ = s.w.Write(b.Bytes())
	s.flush()
	s.wrote = s.clock.Now()
}
