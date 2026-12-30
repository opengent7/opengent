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
	at3 := mustReserve(t0.Add(2 * time.Second))
	at4 := mustReserve(t0.Add(3 * time.Second))
	at5 := mustReserve(t0.Add(4 * time.Second))

	l.giveBack(who, at3)
	l.giveBack(who, at4)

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

func linearCountRPMWindow(ts []time.Time, cutoff, now time.Time) int {
	cnt := 0
	for _, at := range ts {
		if at.After(cutoff) && !at.After(now) {
			cnt++
		}
	}
	return cnt
}

func TestCountRPMWindowBoundaryMatrixAndDifferentialParity(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-rpmWindow)
	plus8 := time.FixedZone("UTC+8", 8*3600)

	cases := []struct {
		name   string
		ts     []time.Time
		cutoff time.Time
		now    time.Time
	}{
		{"nil_slice", nil, cutoff, now},
		{"empty_slice", []time.Time{}, cutoff, now},
		{"single_before_cutoff", []time.Time{cutoff.Add(-time.Nanosecond)}, cutoff, now},
		{"single_exact_cutoff_excluded", []time.Time{cutoff}, cutoff, now},
		{"single_just_after_cutoff_included", []time.Time{cutoff.Add(time.Nanosecond)}, cutoff, now},
		{"single_mid_window", []time.Time{now.Add(-30 * time.Second)}, cutoff, now},
		{"single_just_before_now", []time.Time{now.Add(-time.Nanosecond)}, cutoff, now},
		{"single_exact_now_included", []time.Time{now}, cutoff, now},
		{"single_just_after_now_excluded", []time.Time{now.Add(time.Nanosecond)}, cutoff, now},
		{"all_equal_cutoff", []time.Time{cutoff, cutoff, cutoff}, cutoff, now},
		{"all_equal_now", []time.Time{now, now, now}, cutoff, now},
		{"all_future", []time.Time{now.Add(time.Nanosecond), now.Add(time.Second), now.Add(time.Minute)}, cutoff, now},
		{"gap_straddling_window_zero_inside", []time.Time{cutoff.Add(-time.Second), cutoff, cutoff, now.Add(time.Nanosecond), now.Add(time.Second)}, cutoff, now},
		{
			"dense_duplicates_at_all_boundaries",
			[]time.Time{
				cutoff.Add(-time.Second),
				cutoff.Add(-time.Nanosecond),
				cutoff, cutoff, cutoff,
				cutoff.Add(time.Nanosecond), cutoff.Add(time.Nanosecond),
				now.Add(-10 * time.Second),
				now, now, now,
				now.Add(time.Nanosecond), now.Add(time.Nanosecond),
				now.Add(5 * time.Second),
			},
			cutoff, now,
		},
		{"inverted_window_equal", []time.Time{now.Add(-time.Second), now, now.Add(time.Second)}, now, now},
		{"inverted_window_reversed", []time.Time{cutoff, now}, now, cutoff},
		{
			"cross_timezone_equal_instants",
			[]time.Time{
				cutoff.In(plus8),
				cutoff.Add(time.Nanosecond).In(plus8),
				now.In(plus8),
				now.Add(time.Nanosecond).In(plus8),
			},
			cutoff, now,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := countRPMWindow(tc.ts, tc.cutoff, tc.now)
			want := linearCountRPMWindow(tc.ts, tc.cutoff, tc.now)
			if got != want {
				t.Fatalf("countRPMWindow=%d want %d (ts=%v)", got, want, tc.ts)
			}
		})
	}

	realNow := time.Now()
	realCutoff := realNow.Add(-rpmWindow)
	realTS := []time.Time{
		realCutoff.Add(-time.Millisecond),
		realCutoff,
		realCutoff.Add(time.Nanosecond),
		realNow.Add(-5 * time.Second),
		realNow,
		realNow.Add(time.Nanosecond),
	}
	if got, want := countRPMWindow(realTS, realCutoff, realNow), linearCountRPMWindow(realTS, realCutoff, realNow); got != want {
		t.Fatalf("monotonic real clock countRPMWindow=%d want %d", got, want)
	}

	rng := rand.New(rand.NewPCG(20261228, 77)) //nolint:gosec // deterministic PRNG for differential test
	boundaryPool := []time.Time{
		cutoff.Add(-5 * time.Second),
		cutoff.Add(-time.Nanosecond),
		cutoff,
		cutoff.Add(time.Nanosecond),
		now.Add(-30 * time.Second),
		now.Add(-time.Nanosecond),
		now,
		now.Add(time.Nanosecond),
		now.Add(15 * time.Second),
	}
	for trial := range 500 {
		n := rng.IntN(128)
		ts := make([]time.Time, n)
		for i := range n {
			if rng.IntN(2) == 0 {
				ts[i] = boundaryPool[rng.IntN(len(boundaryPool))]
			} else {
				offset := time.Duration(rng.IntN(120)-75) * time.Second
				ts[i] = now.Add(offset)
			}
		}
		slices.SortFunc(ts, time.Time.Compare)
		got := countRPMWindow(ts, cutoff, now)
		want := linearCountRPMWindow(ts, cutoff, now)
		if got != want {
			t.Fatalf("trial %d (n=%d): countRPMWindow=%d want %d", trial, n, got, want)
		}
	}
}

func TestRPMGiveBackInPlaceZeroTailOrderAndBackwardClock(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	who := "prv/acc"

	t.Run("giveBack_head_mid_tail_dup_missing_and_zeros_tail", func(t *testing.T) {
		var l rpms
		backing := make([]time.Time, 6, 8)
		t1 := now.Add(1 * time.Second)
		t2 := now.Add(2 * time.Second)
		t3 := now.Add(3 * time.Second)
		t4 := now.Add(4 * time.Second)
		backing[0], backing[1], backing[2], backing[3], backing[4], backing[5] = t1, t2, t2, t2, t3, t4
		l.m = map[string][]time.Time{who: backing}

		l.giveBack(who, now.Add(99*time.Second))
		if len(l.m[who]) != 6 {
			t.Fatalf("missing giveBack changed len to %d", len(l.m[who]))
		}

		l.giveBack(who, t2)
		if got := l.m[who]; len(got) != 5 || !got[0].Equal(t1) || !got[1].Equal(t2) || !got[2].Equal(t2) || !got[3].Equal(t3) || !got[4].Equal(t4) {
			t.Fatalf("unexpected slice after mid giveBack: %v", got)
		}
		if !backing[5].IsZero() {
			t.Fatalf("vacated tail slot was not zeroed: %v", backing[5])
		}

		l.giveBack(who, t1)
		if got := l.m[who]; len(got) != 4 || !got[0].Equal(t2) || !got[3].Equal(t4) {
			t.Fatalf("unexpected slice after head giveBack: %v", got)
		}
		if !backing[4].IsZero() {
			t.Fatalf("vacated tail slot [4] was not zeroed: %v", backing[4])
		}

		l.giveBack(who, t4)
		if got := l.m[who]; len(got) != 3 || !got[2].Equal(t3) {
			t.Fatalf("unexpected slice after tail giveBack: %v", got)
		}
		if !backing[3].IsZero() {
			t.Fatalf("vacated tail slot [3] was not zeroed: %v", backing[3])
		}

		l.giveBack(who, t3)
		l.giveBack(who, t2)
		l.giveBack(who, t2)
		if _, exists := l.m[who]; exists {
			t.Fatalf("expected empty map key to be deleted")
		}

		l.giveBack(who, t2)
		l.m[who] = []time.Time{}
		l.giveBack(who, t2)
		if _, exists := l.m[who]; exists {
			t.Fatalf("expected empty slice key to be deleted")
		}
	})

	t.Run("giveBack_zero_allocs", func(t *testing.T) {
		var l rpms
		l.m = map[string][]time.Time{who: make([]time.Time, 500, 512)}
		for i := range 500 {
			l.m[who][i] = now.Add(-40*time.Second + time.Duration(i)*10*time.Millisecond)
		}
		allocs := testing.AllocsPerRun(50, func() {
			at, err := l.reserve(who, 500, 5*time.Minute, now)
			if err != nil {
				t.Fatalf("reserve: %v", err)
			}
			l.giveBack(who, at)
		})
		if allocs != 0 {
			t.Fatalf("reserve+giveBack allocated %.1f allocs/run, want 0", allocs)
		}
	})

	t.Run("prune_exact_boundary_and_backward_clock_preserves_sorted_invariant", func(t *testing.T) {
		var l rpms
		times := []time.Time{
			now,
			now.Add(5 * time.Second),
			now.Add(2 * time.Second),
			now.Add(-3 * time.Second),
			now.Add(5 * time.Second),
			now.Add(1 * time.Second),
		}
		for _, tsNow := range times {
			if _, err := l.reserve(who, 10, 5*time.Minute, tsNow); err != nil {
				t.Fatalf("reserve(%v): %v", tsNow, err)
			}
			l.mu.Lock()
			if !slices.IsSortedFunc(l.m[who], time.Time.Compare) {
				t.Fatalf("unsorted after backward clock reserve(%v): %v", tsNow, l.m[who])
			}
			l.mu.Unlock()
		}

		l.mu.Lock()
		pruneNow := now.Add(2 * time.Minute)
		cutoff := pruneNow.Add(-rpmSpan)
		l.m[who] = []time.Time{
			cutoff.Add(-time.Nanosecond),
			cutoff,
			cutoff,
			cutoff.Add(time.Nanosecond),
			pruneNow,
		}
		kept := l.prune(who, pruneNow)
		l.mu.Unlock()
		if len(kept) != 2 || !kept[0].Equal(cutoff.Add(time.Nanosecond)) || !kept[1].Equal(pruneNow) {
			t.Fatalf("prune boundary mismatch: got %v", kept)
		}

		l.mu.Lock()
		l.m[who] = []time.Time{cutoff.Add(-time.Second), cutoff}
		if res := l.prune(who, pruneNow); res != nil {
			t.Fatalf("expected nil after pruning all, got %v", res)
		}
		if _, exists := l.m[who]; exists {
			t.Fatalf("expected key deleted when all pruned")
		}
		l.mu.Unlock()
	})
}
