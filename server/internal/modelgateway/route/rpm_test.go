package route

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestRPMGiveBackPreservesSortedOrderAndPrunesExpired(t *testing.T) {
	var l rpms
	who := "acc-1"
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	limit := 2
	longest := 5 * time.Minute

	mustReserve := func(now time.Time) time.Time {
		t.Helper()
		at, err := l.reserve(who, limit, longest, now)
		if err != nil {
			t.Fatalf("reserve(%v) unexpected err: %v", now, err)
		}
		return at
	}

	_ = mustReserve(t0)
	_ = mustReserve(t0.Add(1 * time.Second))
	at3 := mustReserve(t0.Add(2 * time.Second)) // t0 + 61s
	at4 := mustReserve(t0.Add(3 * time.Second)) // t0 + 62s
	at5 := mustReserve(t0.Add(4 * time.Second)) // t0 + 122s

	// Cancel both intermediate future slots so ts = [t0, t0+1s, t0+122s].
	l.giveBack(who, at3)
	l.giveBack(who, at4)

	// Next reservation computes at = t0+1s + 61s = t0+62s < t0+122s.
	at6 := mustReserve(t0.Add(7 * time.Second))
	if !at6.Before(at5) {
		t.Fatalf("expected at6 (%v) < at5 (%v) to exercise out-of-order insertion", at6, at5)
	}

	l.mu.Lock()
	ts := slices.Clone(l.m[who])
	l.mu.Unlock()
	if !slices.IsSortedFunc(ts, time.Time.Compare) {
		t.Fatalf("ts must remain sorted after out-of-order reserve: %v", ts)
	}

	// Advance past at6 + rpmSpan (t0 + 123s) while at5 (t0 + 122s) is still active.
	tLater := t0.Add(125 * time.Second)
	if !l.free(who, limit, tLater) {
		t.Fatalf("expected account to have free RPM capacity after expired slot pruned")
	}

	l.mu.Lock()
	after := slices.Clone(l.m[who])
	l.mu.Unlock()
	if len(after) != 1 || !after[0].Equal(at5) {
		t.Fatalf("expired timestamp trapped behind future reservation: got %v, want [%v]", after, at5)
	}
}

func TestRPMSortedAndPruneInvariant(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99)) //nolint:gosec // deterministic PRNG for invariant test
	var l rpms
	who := "acc-prop"
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	var reserved []time.Time

	for step := range 500 {
		now = now.Add(time.Duration(rng.IntN(5)) * time.Second)
		limit := 1 + rng.IntN(4)
		switch rng.IntN(4) {
		case 0, 1:
			at, err := l.reserve(who, limit, 10*time.Minute, now)
			if err == nil {
				reserved = append(reserved, at)
			}
		case 2:
			if len(reserved) > 0 {
				idx := rng.IntN(len(reserved))
				l.giveBack(who, reserved[idx])
				reserved = slices.Delete(reserved, idx, idx+1)
			}
		case 3:
			_ = l.free(who, limit, now)
		}

		l.mu.Lock()
		ts := slices.Clone(l.m[who])
		l.mu.Unlock()
		if !slices.IsSortedFunc(ts, time.Time.Compare) {
			t.Fatalf("step %d: ts unsorted: %v", step, ts)
		}

		// After prune(who, now), no element may remain at or before now - rpmSpan.
		l.mu.Lock()
		pruned := slices.Clone(l.prune(who, now))
		l.mu.Unlock()
		if !slices.IsSortedFunc(pruned, time.Time.Compare) {
			t.Fatalf("step %d: pruned ts unsorted: %v", step, pruned)
		}
		cutoff := now.Add(-rpmSpan)
		for _, elem := range pruned {
			if !elem.After(cutoff) {
				t.Fatalf("step %d: expired element %v remained after prune(now=%v, cutoff=%v)", step, elem, now, cutoff)
			}
		}
	}
}
