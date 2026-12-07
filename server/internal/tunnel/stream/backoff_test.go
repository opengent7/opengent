package stream

import (
	"testing"
	"time"
)

func TestBackoffGrowsAndCaps(t *testing.T) {
	b := DefaultBackoff()
	var total time.Duration
	prevMax := time.Duration(0)
	for i := range 20 {
		d := b.Next()
		want := min(time.Second<<i, 30*time.Second)
		if d < want/2 || d > want {
			t.Fatalf("attempt %d: %v not in [%v, %v]", i, d, want/2, want)
		}
		if want < prevMax {
			t.Fatalf("upper bound must not shrink")
		}
		prevMax = want
		total += d
	}
	if b.Next() > 30*time.Second {
		t.Fatal("backoff must be capped at 30s")
	}
	b.Reset()
	if d := b.Next(); d > time.Second {
		t.Fatalf("after reset: %v", d)
	}
}
