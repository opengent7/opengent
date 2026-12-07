package proptest

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/netip"
	"strings"
	"testing"
)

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
	if runs <= 0 {
		runs = 200
	}
	if testing.Short() && runs > 60 {
		runs = 60
	}
	s1, s2 := seedFor(t.Name())
	for i := range runs {
		iterSeed1 := s1 ^ uint64(i+1)*0x9e3779b97f4a7c15     //nolint:gosec // i >= 0
		iterSeed2 := (s2 + uint64(i)*0xbf58476d1ce4e5b9) | 1 //nolint:gosec // i >= 0
		g := NewGen(iterSeed1, iterSeed2)
		prop(t, g)
		if t.Failed() {
			t.Fatalf("proptest %s failed at iteration %d (seed=%#x,%#x)", t.Name(), i, iterSeed1, iterSeed2)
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
	if runs <= 0 {
		runs = 100
	}
	if maxSteps <= 0 {
		maxSteps = 40
	}
	if testing.Short() && runs > 30 {
		runs = 30
	}
	s1, s2 := seedFor(t.Name())
	for i := range runs {
		iterSeed1 := s1 ^ uint64(i+1)*0x9e3779b97f4a7c15     //nolint:gosec // i >= 0
		iterSeed2 := (s2 + uint64(i)*0xbf58476d1ce4e5b9) | 1 //nolint:gosec // i >= 0
		g := NewGen(iterSeed1, iterSeed2)
		m := factory(g)
		steps := g.Int(1, maxSteps)
		var trace []string
		for step := range steps {
			act := m.Step(g)
			trace = append(trace, fmt.Sprintf("%d:%s", step, act.Name))
			act.Run(t)
			if t.Failed() {
				t.Fatalf("state machine %s failed on iter %d (seed=%#x,%#x) during action trace:\n%s",
					t.Name(), i, iterSeed1, iterSeed2, strings.Join(trace, " -> "))
			}
			m.Check(t)
			if t.Failed() {
				t.Fatalf("state machine %s invariant violated on iter %d (seed=%#x,%#x) after trace:\n%s",
					t.Name(), i, iterSeed1, iterSeed2, strings.Join(trace, " -> "))
			}
		}
	}
}
