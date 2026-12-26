package oginit

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"
)

func TestLogRingKeepsRecentLines(t *testing.T) {
	t.Parallel()
	r := NewLogRing(3, 16)
	if lines, truncated := r.Tail(0); len(lines) != 0 || truncated {
		t.Fatalf("empty ring: %v %v", lines, truncated)
	}
	_, _ = r.Write([]byte("one\ntwo\r\nthr"))
	if lines, truncated := r.Tail(10); strings.Join(lines, ",") != "one,two" || truncated {
		t.Fatalf("partial line must wait for its newline: %v %v", lines, truncated)
	}
	_, _ = r.Write([]byte("ee\nfour\n"))
	lines, truncated := r.Tail(0)
	if strings.Join(lines, ",") != "two,three,four" || !truncated {
		t.Fatalf("ring must keep the newest lines in order: %v %v", lines, truncated)
	}
	if lines, truncated := r.Tail(2); strings.Join(lines, ",") != "three,four" || !truncated {
		t.Fatalf("tail 2: %v %v", lines, truncated)
	}
}

func TestLogRingCutsLongLines(t *testing.T) {
	t.Parallel()
	r := NewLogRing(4, 8)
	_, _ = r.Write([]byte("0123456789abc\n"))
	_, _ = r.Write([]byte("日本語テキスト\n"))
	_, _ = r.Write(bytes.Repeat([]byte("x"), 20))
	lines, _ := r.Tail(0)
	if len(lines) != 3 || lines[0] != "01234567"+LogLineCut || lines[2] != "xxxxxxxx"+LogLineCut {
		t.Fatalf("long lines: %q", lines)
	}
	if !strings.HasSuffix(lines[1], LogLineCut) || !strings.HasPrefix(lines[1], "日本") {
		t.Fatalf("multi-byte lines must be cut on a rune boundary: %q", lines[1])
	}
}

func TestLogRingTailByteLimit(t *testing.T) {
	t.Parallel()
	r := NewLogRing(LogRingLines, LogLineMax)
	line := strings.Repeat("y", LogLineMax-8)
	for i := range LogTailMax {
		_, _ = r.Write([]byte(strconv.Itoa(i%10) + line + "\n"))
	}
	lines, truncated := r.Tail(0)
	size := 0
	for _, l := range lines {
		size += len(l)
	}
	if !truncated || size > LogTailBytes || len(lines) == 0 || lines[len(lines)-1][0] != '9' {
		t.Fatalf("byte limit: %d lines, %d bytes, truncated %v", len(lines), size, truncated)
	}
}

func TestTeeAndLogsOperation(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	ring := NewLogRing(10, 100)
	w := Tee(&out, ring)
	_, _ = w.Write([]byte("{\"msg\":\"started\"}\n"))
	if out.String() != "{\"msg\":\"started\"}\n" {
		t.Fatalf("tee must pass output through: %q", out.String())
	}
	s := &Server{Logs: ring, Logger: quiet}
	r := s.Handle(context.Background(), Request{Op: OpLogs, Tail: 5})
	if !r.OK || r.Logs == nil || len(r.Logs.Lines) != 1 || r.Logs.Lines[0] != "{\"msg\":\"started\"}" || r.Logs.Truncated {
		t.Fatalf("logs op: %+v", r)
	}
	if r := (&Server{Logger: quiet}).Handle(context.Background(), Request{Op: OpLogs}); r.OK {
		t.Fatal("logs must fail without a buffer")
	}
}
