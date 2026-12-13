package proptest

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

type proptestTB interface {
	Helper()
	Name() string
	Failed() bool
	Logf(format string, args ...any)
	FailNow()
	Fatalf(format string, args ...any)
}

type lookupEnvFunc func(string) (string, bool)

func defaultLookupEnv(key string) (string, bool) {
	return os.LookupEnv(key) //nolint:forbidigo // test-only property reproduction hook (PROPTEST_SEED / PROPTEST_ITER)
}

type iterSpec struct {
	index int
	seed1 uint64
	seed2 uint64
}

func resolveIterations(tb proptestTB, runs int, lookup lookupEnvFunc) []iterSpec {
	tb.Helper()
	seedRaw, hasSeed := lookup("PROPTEST_SEED")
	iterRaw, hasIter := lookup("PROPTEST_ITER")

	if hasSeed && strings.TrimSpace(seedRaw) != "" {
		parts := strings.Split(strings.TrimSpace(seedRaw), ",")
		if len(parts) != 2 {
			tb.Fatalf("proptest: invalid PROPTEST_SEED=%q (want '<uint64>,<uint64>', e.g. '0x1234,0x5678')", seedRaw)
		}
		s1, err1 := strconv.ParseUint(strings.TrimSpace(parts[0]), 0, 64)
		s2, err2 := strconv.ParseUint(strings.TrimSpace(parts[1]), 0, 64)
		if err1 != nil || err2 != nil {
			tb.Fatalf("proptest: invalid PROPTEST_SEED=%q (parse errors: %v, %v)", seedRaw, err1, err2)
		}
		idx := 0
		if hasIter && strings.TrimSpace(iterRaw) != "" {
			parsed, err := strconv.Atoi(strings.TrimSpace(iterRaw))
			if err != nil || parsed < 0 {
				tb.Fatalf("proptest: invalid PROPTEST_ITER=%q (want non-negative integer)", iterRaw)
			}
			idx = parsed
		}
		return []iterSpec{{index: idx, seed1: s1, seed2: s2}}
	}

	s1, s2 := seedFor(tb.Name())
	if hasIter && strings.TrimSpace(iterRaw) != "" {
		idx, err := strconv.Atoi(strings.TrimSpace(iterRaw))
		if err != nil || idx < 0 {
			tb.Fatalf("proptest: invalid PROPTEST_ITER=%q (want non-negative integer)", iterRaw)
		}
		return []iterSpec{{
			index: idx,
			seed1: iterSeed1(s1, idx),
			seed2: iterSeed2(s2, idx),
		}}
	}

	specs := make([]iterSpec, runs)
	for i := range runs {
		specs[i] = iterSpec{
			index: i,
			seed1: iterSeed1(s1, i),
			seed2: iterSeed2(s2, i),
		}
	}
	return specs
}

func iterSeed1(s1 uint64, i int) uint64 {
	return s1 ^ uint64(i+1)*0x9e3779b97f4a7c15 //nolint:gosec // i >= 0
}

func iterSeed2(s2 uint64, i int) uint64 {
	return (s2 + uint64(i)*0xbf58476d1ce4e5b9) | 1 //nolint:gosec // i >= 0
}

type Gen struct {
	rng *rand.Rand
}

func NewGen(seed1, seed2 uint64) *Gen {
	return &Gen{rng: rand.New(rand.NewPCG(seed1, seed2))} //nolint:gosec // deterministic PRNG for property testing
}

func seedFor(name string) (uint64, uint64) {
	h1 := fnv.New64a()
	_, _ = h1.Write([]byte("opengent-proptest-v1:"))
	_, _ = h1.Write([]byte(name))
	h2 := fnv.New64a()
	_, _ = h2.Write([]byte(name))
	_, _ = h2.Write([]byte(":salt2"))
	return h1.Sum64(), h2.Sum64() | 1
}

func Check(t *testing.T, runs int, prop func(t *testing.T, g *Gen)) {
	t.Helper()
	runCheck(t, runs, testing.Short(), defaultLookupEnv, func(g *Gen) {
		prop(t, g)
	})
}

func runCheck(tb proptestTB, runs int, short bool, lookup lookupEnvFunc, prop func(g *Gen)) {
	tb.Helper()
	if runs <= 0 {
		runs = 200
	}
	if short && runs > 60 {
		runs = 60
	}
	specs := resolveIterations(tb, runs, lookup)
	for _, spec := range specs {
		g := NewGen(spec.seed1, spec.seed2)
		func() {
			defer func() {
				if r := recover(); r != nil {
					tb.Logf("proptest %s panicked at iteration %d (seed=%#x,%#x; reproduce: PROPTEST_SEED=%#x,%#x PROPTEST_ITER=%d): %v",
						tb.Name(), spec.index, spec.seed1, spec.seed2, spec.seed1, spec.seed2, spec.index, r)
					panic(r)
				}
				if tb.Failed() {
					tb.Logf("proptest %s failed at iteration %d (seed=%#x,%#x; reproduce: PROPTEST_SEED=%#x,%#x PROPTEST_ITER=%d)",
						tb.Name(), spec.index, spec.seed1, spec.seed2, spec.seed1, spec.seed2, spec.index)
				}
			}()
			prop(g)
		}()
		if tb.Failed() {
			tb.FailNow()
			return
		}
	}
}

func (g *Gen) Bool() bool {
	return g.rng.IntN(2) == 1
}

func (g *Gen) Int(lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + g.rng.IntN(hi-lo+1)
}

func (g *Gen) Int64(lo, hi int64) int64 {
	if hi <= lo {
		return lo
	}
	span := uint64(hi - lo) //nolint:gosec // hi > lo
	if span == ^uint64(0) {
		return int64(g.rng.Uint64()) //nolint:gosec // full range int64
	}
	return lo + int64(g.rng.Uint64N(span+1)) //nolint:gosec // bounded by hi-lo
}

func (g *Gen) Uint64() uint64 {
	return g.rng.Uint64()
}

func (g *Gen) Uint32() uint32 {
	return g.rng.Uint32()
}

func (g *Gen) Byte() byte {
	return byte(g.rng.IntN(256)) //nolint:gosec // [0,255]
}

func (g *Gen) Bytes(minLen, maxLen int) []byte {
	n := g.Int(minLen, maxLen)
	b := make([]byte, n)
	for i := range b {
		b[i] = g.Byte()
	}
	return b
}

const asciiAlphaNum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func (g *Gen) AlphaNum(minLen, maxLen int) string {
	n := g.Int(minLen, maxLen)
	var sb strings.Builder
	sb.Grow(n)
	for range n {
		sb.WriteByte(asciiAlphaNum[g.rng.IntN(len(asciiAlphaNum))])
	}
	return sb.String()
}

var utf8Pool = []rune{
	'a', 'Z', '0', '-', '_', '.', '/', ':', ' ',
	'é', 'ü', 'ñ', 'β', 'Д',
	'中', '文', '测', '试', '境', '网', '关',
	'🚀', '🔒', '🧪',
	'\u017f', // Latin small letter long s (folds to s)
	'\u212a', // Kelvin sign (folds to k)
}

func (g *Gen) UTF8(minRunes, maxRunes int) string {
	n := g.Int(minRunes, maxRunes)
	var sb strings.Builder
	sb.Grow(n * 2)
	for range n {
		sb.WriteRune(utf8Pool[g.rng.IntN(len(utf8Pool))])
	}
	return sb.String()
}

func (g *Gen) ChunkSplit(data []byte, minChunk, maxChunk int) [][]byte {
	if len(data) == 0 {
		return nil
	}
	if minChunk < 1 {
		minChunk = 1
	}
	if maxChunk < minChunk {
		maxChunk = minChunk
	}
	var chunks [][]byte
	for off := 0; off < len(data); {
		sz := g.Int(minChunk, maxChunk)
		if off+sz > len(data) {
			sz = len(data) - off
		}
		chunks = append(chunks, data[off:off+sz])
		off += sz
	}
	return chunks
}

func (g *Gen) IPv4() netip.Addr {
	var b [4]byte
	for i := range b {
		b[i] = g.Byte()
	}
	return netip.AddrFrom4(b)
}

func OneOf[T any](g *Gen, items ...T) T {
	return items[g.rng.IntN(len(items))]
}

func Shuffle[T any](g *Gen, s []T) []T {
	out := append([]T(nil), s...)
	g.rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

type Action struct {
	Name string
	Run  func(t *testing.T)
}

type Machine interface {
	Step(g *Gen) Action
	Check(t *testing.T)
}

func RunStateMachine(t *testing.T, runs, maxSteps int, factory func(g *Gen) Machine) {
	t.Helper()
	runStateMachine(t, runs, maxSteps, testing.Short(), defaultLookupEnv,
		factory,
		func(act Action) { act.Run(t) },
		func(m Machine) { m.Check(t) },
	)
}

func runStateMachine(
	tb proptestTB,
	runs, maxSteps int,
	short bool,
	lookup lookupEnvFunc,
	factory func(g *Gen) Machine,
	runAct func(act Action),
	checkFn func(m Machine),
) {
	tb.Helper()
	if runs <= 0 {
		runs = 100
	}
	if maxSteps <= 0 {
		maxSteps = 40
	}
	if short && runs > 30 {
		runs = 30
	}
	specs := resolveIterations(tb, runs, lookup)
	for _, spec := range specs {
		g := NewGen(spec.seed1, spec.seed2)
		func() {
			stage := "factory"
			var trace []string
			defer func() {
				traceStr := "<empty>"
				if len(trace) > 0 {
					traceStr = strings.Join(trace, " -> ")
				}
				if r := recover(); r != nil {
					tb.Logf("state machine %s panicked during %s on iter %d (seed=%#x,%#x; reproduce: PROPTEST_SEED=%#x,%#x PROPTEST_ITER=%d) trace:\n%s\npanic: %v",
						tb.Name(), stage, spec.index, spec.seed1, spec.seed2, spec.seed1, spec.seed2, spec.index, traceStr, r)
					panic(r)
				}
				if tb.Failed() {
					tb.Logf("state machine %s failed during %s on iter %d (seed=%#x,%#x; reproduce: PROPTEST_SEED=%#x,%#x PROPTEST_ITER=%d) trace:\n%s",
						tb.Name(), stage, spec.index, spec.seed1, spec.seed2, spec.seed1, spec.seed2, spec.index, traceStr)
				}
			}()
			m := factory(g)
			steps := g.Int(1, maxSteps)
			for step := range steps {
				stage = "step"
				act := m.Step(g)
				trace = append(trace, fmt.Sprintf("%d:%s", step, act.Name))
				stage = "action"
				runAct(act)
				if tb.Failed() {
					return
				}
				stage = "check"
				checkFn(m)
				if tb.Failed() {
					return
				}
			}
		}()
		if tb.Failed() {
			tb.FailNow()
			return
		}
	}
}
