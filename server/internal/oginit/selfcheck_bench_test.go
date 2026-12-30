package oginit

import (
	"context"
	"testing"
	"time"
)

func BenchmarkSelfCheck6CLIs(b *testing.B) {
	home := b.TempDir()
	run := func(ctx context.Context, bin string) ([]byte, error) {
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return []byte(bin + " 1.2.3\n"), nil
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		checks := selfCheckWithOptions(context.Background(), home, "t3", "", "", run)
		if len(checks) != 8 {
			b.Fatalf("expected 8 checks, got %d", len(checks))
		}
	}
}
