package loopguard

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestInvariantUnitRunRingAccounting(t *testing.T) {
	checkRing := func(step int, r *unitRun) {
		t.Helper()
		wantTotal := min(r.n, loopWindow)
		if len(r.counts) > loopWindow || len(r.counts) > wantTotal {
			t.Fatalf("step %d: len(counts)=%d exceeds cap=%d (n=%d)", step, len(r.counts), wantTotal, r.n)
		}
		sum := 0
		for k, v := range r.counts {
			if v <= 0 {
				t.Fatalf("step %d: non-positive count %d for hash %x", step, v, k)
			}
			sum += v
		}
		if sum != wantTotal {
			t.Fatalf("step %d: sum(counts)=%d != min(n=%d, cap=%d)=%d", step, sum, r.n, loopWindow, wantTotal)
		}
		want := make(map[uint64]int, len(r.counts))
		for i := range wantTotal {
			slot := (r.n - 1 - i) % loopWindow
			want[r.ring[slot]]++
		}
		if len(want) != len(r.counts) {
			t.Fatalf("step %d: distinct count mismatch: map=%d ring=%d", step, len(r.counts), len(want))
		}
		for k, v := range want {
			if r.counts[k] != v {
				t.Fatalf("step %d: hash %x count=%d want %d", step, k, r.counts[k], v)
			}
		}
	}

	rng := rand.New(rand.NewPCG(20261207, 404)) //nolint:gosec // deterministic PRNG for invariant test
	var r unitRun
	checkRing(0, &r)

	const phraseLetters = "ABCDE"
	for step := 1; step <= 1200; step++ {
		switch rng.IntN(5) {
		case 0:
			_ = r.add(fmt.Sprintf("Unique sentence alpha_%d explains topic_%d.\n", step, rng.IntN(100000)))
		case 1:
			_ = r.add(fmt.Sprintf("Repeated phrase %c.\n", phraseLetters[rng.IntN(len(phraseLetters))]))
		case 2:
			_ = r.add(fmt.Sprintf("0x%04x %d ---\n", step, step))
		case 3:
			_ = r.add("   \n")
		case 4:
			_ = r.add(fmt.Sprintf("这是第%d条不重复句子。", step))
		}
		checkRing(step, &r)
	}
}

func TestInvariantBoundedMemory(t *testing.T) {
	t.Run("pending-buffer-bounded-on-unterminated-sse", func(t *testing.T) {
		g := New()
		chunk := []byte(strings.Repeat("x", 64<<10))
		for i := range 40 {
			g.FeedSSE(chunk)
			if len(g.pending) > pendingMost {
				t.Fatalf("iter %d: len(pending)=%d > pendingMost=%d", i, len(g.pending), pendingMost)
			}
		}
	})

	t.Run("cur-and-counts-bounded-on-high-entropy-streams", func(t *testing.T) {
		g := New()
		var unbroken strings.Builder
		for i := range 2000 {
			fmt.Fprintf(&unbroken, "tok%c%c%c%c_",
				rune('a'+(i%26)), rune('a'+((i/26)%26)), rune('a'+((i/676)%26)), rune('a'+((i*7)%26)))
		}
		text := unbroken.String()
		for off := 0; off < len(text); off += 137 {
			chunk := text[off:min(off+137, len(text))]
			g.FeedText(chunk)
			g.FeedThink(chunk)
			if g.text.cur.Len() >= unitMost {
				t.Fatalf("text.cur.Len()=%d >= unitMost=%d", g.text.cur.Len(), unitMost)
			}
			if g.think.cur.Len() >= unitMost {
				t.Fatalf("think.cur.Len()=%d >= unitMost=%d", g.think.cur.Len(), unitMost)
			}
			if len(g.text.counts) > loopWindow || len(g.think.counts) > loopWindow {
				t.Fatalf("counts exceeded loopWindow: text=%d think=%d", len(g.text.counts), len(g.think.counts))
			}
		}

		for i := range 1500 {
			line := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":\"Distinct line %c%c%c%c.\\n\"}}]}\n\n",
				rune('a'+(i%26)), rune('a'+((i/26)%26)), rune('a'+((i/676)%26)), rune('a'+((i*13)%26)))
			g.FeedSSE([]byte(line))
			if len(g.pending) > pendingMost {
				t.Fatalf("iter %d: pending=%d > %d", i, len(g.pending), pendingMost)
			}
			if len(g.text.counts) > loopWindow {
				t.Fatalf("iter %d: len(counts)=%d > %d", i, len(g.text.counts), loopWindow)
			}
		}
	})
}

func TestInvariantKMPPeriodicityCompleteness(t *testing.T) {
	makeDistinctWordUnit := func(wordCount int) string {
		var sb strings.Builder
		for i := range wordCount {
			if i > 0 {
				sb.WriteByte(' ')
			}
			fmt.Fprintf(&sb, "w%c%c", rune('a'+(i%26)), rune('a'+((i/26)%26)))
		}
		sb.WriteByte(' ')
		return sb.String()
	}

	units := []string{
		"a",
		"ab",
		"abc ",
		"正在思考中",
		makeDistinctWordUnit(runOnDistinct + 2),
		makeDistinctWordUnit(runOnDistinct + 20),
		makeDistinctWordUnit(runOnDistinct + 80),
	}

	for _, unit := range units {
		p := len(unit)
		for _, reps := range []int{4, 5, 6} {
			s := strings.Repeat(unit, reps)
			if !isRunOnLoopBytes([]byte(s)) {
				t.Fatalf("KMP missed exact periodic string: period=%d reps=%d len=%d", p, reps, len(s))
			}
		}
		if p > 1 {
			full := strings.Repeat(unit, 5)
			for _, rem := range []int{1, p / 2, p - 1} {
				s := full[:4*p+rem]
				if !isRunOnLoopBytes([]byte(s)) {
					t.Fatalf("KMP missed periodic prefix: period=%d len=%d (4p+%d)", p, len(s), rem)
				}
			}
		}
	}

	for p := 1; p <= loopWindow/4; p++ {
		var c unitCycle
		window := max(loopWindow/2, 4*p)
		for i := range window {
			line := fmt.Sprintf("Cycle entry %d word", i%p)
			c.addBytes([]byte(line), true, false)
		}
		if !c.hasPeriod() {
			t.Fatalf("unitCycle.hasPeriod missed exact cycle of period p=%d (window=%d)", p, window)
		}

		var nonWord unitCycle
		for i := range window {
			raw := fmt.Appendf(nil, "0x%02x", i%p)
			nonWord.addBytes(raw, false, hasDigitBytes(raw))
		}
		if nonWord.hasPeriod() {
			t.Fatalf("unitCycle.hasPeriod false positive on non-word cycle p=%d", p)
		}
	}
}
