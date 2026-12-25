package oginit

import (
	"bytes"
	"fmt"
	"io"
	"testing"
)

func buildBenchProcessOutput(lines int) []byte {
	var buf bytes.Buffer
	buf.Grow(lines * 96)
	for i := range lines {
		if i%20 == 0 {
			fmt.Fprintf(&buf, "2026-12-26T05:00:00Z INFO auth pairing token=og-secret-%06d skipped\n", i)
			continue
		}
		fmt.Fprintf(&buf, "2026-12-26T05:00:00Z INFO runtime request completed method=POST path=/api/v1/runs/%06d status=200\n", i)
	}
	return buf.Bytes()
}

func BenchmarkProcCopyOutput10kLines(b *testing.B) {
	payload := buildBenchProcessOutput(10_000)
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for range b.N {
		ring := NewLogRing(LogRingLines, LogLineMax)
		p := NewProc("t3", Tee(io.Discard, ring), quiet)
		abort := make(chan struct{})
		pw := &procAbortWriter{proc: p, abort: abort}
		err := copyProcessOutput(bytes.NewReader(payload), pw, dropSecretLine)
		if c, ok := any(pw).(io.Closer); ok {
			_ = c.Close()
		}
		close(abort)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDropSecretLine(b *testing.B) {
	lines := []string{
		"2026-12-26T05:00:00Z INFO runtime request completed method=POST path=/api/v1/runs/000042 status=200",
		"2026-12-26T05:00:00Z INFO listening on 127.0.0.1:3773 ready=true",
		"2026-12-26T05:00:00Z WARN rejected invalid Authorization Token in header",
		"2026-12-26T05:00:00Z INFO workspace synced files=128 duration_ms=14",
		"2026-12-26T05:00:00Z DEBUG user Password rotation completed",
	}
	b.ReportAllocs()
	b.ResetTimer()
	var dropped int
	for range b.N {
		for _, line := range lines {
			if dropSecretLine(line) {
				dropped++
			}
		}
	}
	if dropped == 0 {
		b.Fatal("expected some secret lines dropped")
	}
}
