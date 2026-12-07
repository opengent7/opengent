package oginit

import (
	"bytes"
	"io"
	"sync"
	"unicode/utf8"
)

const (
	LogRingLines = 2000
	LogLineMax   = 2048
	LogTailMax   = 1000
	LogTailBytes = 768 << 10
	LogLineCut   = " …[truncated]"
)

type LogRing struct {
	mu      sync.Mutex
	lines   []string
	next    int
	full    bool
	partial []byte
	max     int
	lineMax int
}

func NewLogRing(lines, lineMax int) *LogRing {
	return &LogRing{lines: make([]string, lines), max: lines, lineMax: lineMax}
}

func (r *LogRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := p
	if len(r.partial) > 0 {
		data = append(r.partial, p...)
		r.partial = nil
	}
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		r.add(data[:i])
		data = data[i+1:]
	}
	if len(data) > 0 {
		if len(data) > r.lineMax {
			r.add(data)
		} else {
			r.partial = append([]byte(nil), data...)
		}
	}
	return len(p), nil
}

func (r *LogRing) add(line []byte) {
	line = bytes.TrimRight(line, "\r")
	s := string(line)
	if len(line) > r.lineMax {
		cut := r.lineMax
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		s = string(line[:cut]) + LogLineCut
	}
	r.lines[r.next] = s
	r.next++
	if r.next == r.max {
		r.next, r.full = 0, true
	}
}

func (r *LogRing) Tail(n int) (lines []string, truncated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := r.next
	if r.full {
		count = r.max
	}
	if n <= 0 || n > LogTailMax {
		n = LogTailMax
	}
	truncated = r.full
	if n < count {
		truncated = true
	} else {
		n = count
	}
	out := make([]string, 0, n)
	size := 0
	for i := 1; i <= n; i++ {
		s := r.lines[(r.next-i+r.max)%r.max]
		if size+len(s) > LogTailBytes {
			truncated = true
			break
		}
		size += len(s)
		out = append(out, s)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, truncated
}

func Tee(w io.Writer, ring *LogRing) io.Writer { return teeWriter{w: w, ring: ring} }

type teeWriter struct {
	w    io.Writer
	ring *LogRing
}

func (t teeWriter) Write(p []byte) (int, error) {
	_, _ = t.ring.Write(p)
	return t.w.Write(p)
}
