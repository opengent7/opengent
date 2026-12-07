// 来源：yetone/magpie internal/gateway/sse.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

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
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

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
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxSSELine)
	sc.Split(scanSSELines())
	var event string
	var data strings.Builder
	var hasData bool
	var bare strings.Builder
	var inBare bool
	flush := func() error {
		if !hasData {
			event = ""
			return nil
		}
		err := fn(event, data.String())
		event, hasData = "", false
		data.Reset()
		if err == nil && alive != nil {
			alive()
		}
		return err
	}
	flushBare := func() error {
		if !inBare {
			return nil
		}
		raw := strings.TrimSpace(bare.String())
		inBare = false
		bare.Reset()
		if strings.Contains(raw, `"error"`) && json.Valid([]byte(raw)) {
			err := fn("error", raw)
			if err == nil && alive != nil {
				alive()
			}
			return err
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if inBare {
			if line == "" || strings.HasPrefix(line, "data:") || strings.HasPrefix(line, "event:") || strings.HasPrefix(line, ":") {
				if err := flushBare(); err != nil {
					return err
				}
			} else {
				if bare.Len()+len(line)+1 > maxBareError {
					inBare = false
					bare.Reset()
				} else {
					bare.WriteByte('\n')
					bare.WriteString(line)
					if json.Valid([]byte(bare.String())) {
						if err := flushBare(); err != nil {
							return err
						}
					}
					continue
				}
			}
		}
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
			if alive != nil {
				alive()
			}
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			part := strings.TrimPrefix(line[5:], " ")
			size := len(part)
			if hasData {
				size++
			}
			if size > maxSSEEvent-data.Len() {
				return ErrSSEEventTooLarge
			}
			if hasData {
				data.WriteByte('\n')
			}
			data.WriteString(part)
			hasData = true
		default:
			if !hasData {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "{") && len(trimmed) <= maxBareError {
					bare.WriteString(trimmed)
					inBare = true
					if json.Valid([]byte(trimmed)) {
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
