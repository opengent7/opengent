package loopguard

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

type naiveArgRepeatRun struct {
	ring  [argCycleWindow]uint64
	lens  [argCycleWindow]int
	words [argCycleWindow]bool
	n     int
}

func (r *naiveArgRepeatRun) reset() {
	r.n = 0
}

func (r *naiveArgRepeatRun) endLine(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	slot := r.n & argCycleMask
	r.ring[slot] = fnv64aBytes(trimmed)
	r.lens[slot] = len(trimmed)
	r.words[slot] = argHasWordBytes(trimmed)
	r.n++
	if r.n < argCycleMinLines {
		return false
	}
	last := (r.n - 1) & argCycleMask
	head, headLen := r.ring[last], r.lens[last]
	avail := min(r.n, argCycleWindow)
	maxP := min(argCycleMaxP, avail/8)
	for p := 1; p <= maxP; p++ {
		if r.ring[(last-p)&argCycleMask] != head || r.lens[(last-p)&argCycleMask] != headLen {
			continue
		}
		limit := avail - p
		match := 1
		for match < limit &&
			r.ring[(last-match)&argCycleMask] == r.ring[(last-match-p)&argCycleMask] &&
			r.lens[(last-match)&argCycleMask] == r.lens[(last-match-p)&argCycleMask] {
			match++
		}
		total := p + match
		if total < argCycleMinLines || total < 8*p {
			continue
		}
		bytesSum, wordCount := 0, 0
		for j := range total {
			idx := (last - j) & argCycleMask
			bytesSum += r.lens[idx]
			if r.words[idx] {
				wordCount++
			}
		}
		if wordCount >= total/2 && (bytesSum >= argRepeatBytes || total >= argCycleWindow) {
			return true
		}
	}
	return false
}

type naiveUnitCycle struct {
	ring  [loopWindow]uint64
	words [loopWindow]bool
	n     int
}

func (c *naiveUnitCycle) addBytes(raw []byte, word bool) {
	s := bytes.TrimSpace(raw)
	if len(s) == 0 {
		return
	}
	slot := c.n % loopWindow
	c.ring[slot], c.words[slot] = fnv64aBytes(s), word
	c.n++
}

func (c *naiveUnitCycle) hasPeriod() bool {
	if c.n < loopWindow/2 {
		return false
	}
	const mask = loopWindow - 1
	last := (c.n - 1) & mask
	head := c.ring[last]
	maxP := min(loopWindow/4, c.n/4)
	for p := 1; p <= maxP; p++ {
		if c.ring[(last-p)&mask] != head {
			continue
		}
		window := max(loopWindow/2, 4*p)
		if c.n < window {
			continue
		}
		matched := true
		for i := 1; i < window-p; i++ {
			if c.ring[(last-i)&mask] != c.ring[(last-i-p)&mask] {
				matched = false
				break
			}
		}
		if matched {
			words := 0
			for j := 0; j < window; j++ {
				if c.words[(last-j)&mask] {
					words++
				}
			}
			if words >= window/2 {
				return true
			}
		}
	}
	return false
}

func feedArgLine(r *argRepeatRun, line []byte) bool {
	r.cur.Reset()
	r.cur.appendBytes(line)
	return r.endLine(false)
}

func TestR21ArgRepeatRunDifferentialParity(t *testing.T) {
	t.Run("full-window wrap and short-word boundary", func(t *testing.T) {
		var fast argRepeatRun
		var oracle naiveArgRepeatRun

		for i := range 300 {
			line := fmt.Appendf(nil, "prefix_unique_word_%d %s", i, strings.Repeat("x", 40))
			got := feedArgLine(&fast, line)
			want := oracle.endLine(line)
			if got != want {
				t.Fatalf("prefix step %d: got=%v want=%v", i, got, want)
			}
		}
		trippedAt := -1
		for i := range 1200 {
			line := []byte("ab")
			got := feedArgLine(&fast, line)
			want := oracle.endLine(line)
			if got != want {
				t.Fatalf("short-word step %d (n=%d): got=%v want=%v", i, fast.n, got, want)
			}
			if got && trippedAt < 0 {
				trippedAt = i
			}
		}
		if trippedAt != argCycleWindow-1 {
			t.Fatalf("expected short-word full-window trip at %d, got %d", argCycleWindow-1, trippedAt)
		}

		fast.reset()
		oracle.reset()
		for i := range 2500 {
			var line []byte
			if i%2 == 0 {
				line = []byte("}")
			} else {
				line = []byte("0x00")
			}
			got := feedArgLine(&fast, line)
			want := oracle.endLine(line)
			if got != want || got {
				t.Fatalf("non-word step %d: got=%v want=%v", i, got, want)
			}
		}
	})

	t.Run("multi-period collision and word-ratio boundary", func(t *testing.T) {
		for _, p := range []int{1, 2, 3, 7, 16, 32, 63, 64} {
			var fast argRepeatRun
			var oracle naiveArgRepeatRun
			for i := range 200 {
				line := fmt.Appendf(nil, "warmup_%d", i)
				if feedArgLine(&fast, line) != oracle.endLine(line) {
					t.Fatalf("p=%d warmup %d mismatch", p, i)
				}
			}
			for i := range 1400 {
				slot := i % p
				var line []byte
				if slot < p/2 {
					line = fmt.Appendf(nil, "word_entry_%d_%s", slot, strings.Repeat("a", 34))
				} else {
					line = fmt.Appendf(nil, "0x%04x_%s", slot, strings.Repeat("1", 34))
				}
				got := feedArgLine(&fast, line)
				want := oracle.endLine(line)
				if got != want {
					t.Fatalf("p=%d step=%d n=%d: got=%v want=%v", p, i, fast.n, got, want)
				}
			}
		}
	})

	t.Run("reset across wrapped state", func(t *testing.T) {
		var fast argRepeatRun
		var oracle naiveArgRepeatRun
		for round := range 5 {
			for i := range 1300 {
				line := fmt.Appendf(nil, "0x%02x", i%5)
				if feedArgLine(&fast, line) != oracle.endLine(line) {
					t.Fatalf("round %d step %d mismatch", round, i)
				}
			}
			fast.reset()
			oracle.reset()
			for i := range 1100 {
				line := fmt.Appendf(nil, "repeat_clause_%d_%s", i%4, strings.Repeat("w", 28))
				got := feedArgLine(&fast, line)
				want := oracle.endLine(line)
				if got != want {
					t.Fatalf("post-reset round %d step %d: got=%v want=%v", round, i, got, want)
				}
			}
			fast.reset()
			oracle.reset()
		}
	})

	t.Run("randomized differential parity", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20270102, 2101)) //nolint:gosec // deterministic PRNG for differential parity test
		for seq := range 60 {
			var fast argRepeatRun
			var oracle naiveArgRepeatRun
			period := 1 + rng.IntN(argCycleMaxP)
			pat := make([][]byte, period)
			wordThreshold := rng.IntN(period + 1)
			linePad := rng.IntN(48)
			for j := range period {
				if j < wordThreshold {
					pat[j] = fmt.Appendf(nil, "alpha_%d_%s", j, strings.Repeat("z", linePad))
				} else {
					pat[j] = fmt.Appendf(nil, "0x%03x_%s", j, strings.Repeat("9", linePad))
				}
			}
			prefixLen := rng.IntN(1200)
			for step := range 1600 {
				var line []byte
				switch {
				case step == prefixLen/2 && rng.IntN(8) == 0:
					fast.reset()
					oracle.reset()
					continue
				case step < prefixLen:
					switch rng.IntN(5) {
					case 0:
						line = []byte("   \t ")
					case 1:
						line = fmt.Appendf(nil, "unique_word_%d_%d", seq, step)
					case 2:
						line = []byte("}")
					case 3:
						line = pat[step%period]
					default:
						line = fmt.Appendf(nil, "12345_%d", step)
					}
				default:
					if rng.IntN(200) == 0 {
						line = fmt.Appendf(nil, "glitch_%d", step)
					} else {
						line = pat[(step-prefixLen)%period]
					}
				}
				got := feedArgLine(&fast, line)
				want := oracle.endLine(line)
				if got != want {
					t.Fatalf("seq=%d period=%d step=%d n=%d: got=%v want=%v", seq, period, step, fast.n, got, want)
				}
			}
		}
	})
}

func TestR21UnitCycleDifferentialParity(t *testing.T) {
	t.Run("all periods including full-window p=64 wrap", func(t *testing.T) {
		for p := 1; p <= loopWindow/4; p++ {
			for _, prefix := range []int{0, 17, 128, 256, 311} {
				for _, wordRatio := range []int{0, 1, 2} {
					var fast unitCycle
					var oracle naiveUnitCycle
					for i := range prefix {
						raw := fmt.Appendf(nil, "warmup_%d_%d", p, i)
						word := i%2 == 0
						fast.addBytes(raw, word, !word)
						oracle.addBytes(raw, word)
						if fast.hasPeriod() != oracle.hasPeriod() {
							t.Fatalf("p=%d prefix=%d ratio=%d warmup=%d mismatch", p, prefix, wordRatio, i)
						}
					}
					window := max(loopWindow/2, 4*p)
					for i := range window + 2*p {
						slot := i % p
						var word bool
						switch wordRatio {
						case 0:
							word = slot < (p+1)/2
						case 1:
							word = slot < p/2
						default:
							word = true
						}
						raw := fmt.Appendf(nil, "unit_%d_%d", p, slot)
						fast.addBytes(raw, word, !word)
						oracle.addBytes(raw, word)
						got := fast.hasPeriod()
						want := oracle.hasPeriod()
						if got != want {
							t.Fatalf("p=%d prefix=%d ratio=%d step=%d n=%d: got=%v want=%v", p, prefix, wordRatio, i, fast.n, got, want)
						}
						if fast.hasPeriod() != got {
							t.Fatalf("p=%d step=%d: hasPeriod not idempotent", p, i)
						}
					}
				}
			}
		}
	})

	t.Run("randomized differential parity", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20270102, 2102)) //nolint:gosec // deterministic PRNG for differential parity test
		for seq := range 200 {
			var fast unitCycle
			var oracle naiveUnitCycle
			period := 1 + rng.IntN(loopWindow/4)
			pat := make([][]byte, period)
			patWords := make([]bool, period)
			for j := range period {
				pat[j] = fmt.Appendf(nil, "pat_%d_%d", seq, j)
				patWords[j] = rng.IntN(2) == 0
			}
			prefixLen := rng.IntN(300)
			for step := range 600 {
				var raw []byte
				var word bool
				switch {
				case step < prefixLen:
					switch rng.IntN(4) {
					case 0:
						raw = []byte("   ")
					case 1:
						raw = fmt.Appendf(nil, "uniq_%d_%d", seq, step)
						word = true
					case 2:
						raw = pat[step%period]
						word = patWords[step%period]
					default:
						raw = []byte("0x00")
						word = false
					}
				default:
					if rng.IntN(100) == 0 {
						raw = fmt.Appendf(nil, "break_%d", step)
						word = rng.IntN(2) == 0
					} else {
						idx := (step - prefixLen) % period
						raw = pat[idx]
						word = patWords[idx]
					}
				}
				fast.addBytes(raw, word, !word)
				oracle.addBytes(raw, word)
				got := fast.hasPeriod()
				want := oracle.hasPeriod()
				if got != want {
					t.Fatalf("seq=%d period=%d step=%d n=%d: got=%v want=%v", seq, period, step, fast.n, got, want)
				}
			}
		}
	})
}
