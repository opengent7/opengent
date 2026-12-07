package proptest

import (
	"bytes"
	"testing"
	"unicode/utf8"
)

func TestGeneratorsAndStateMachine(t *testing.T) {
	Check(t, 100, func(t *testing.T, g *Gen) {
		v := g.Int(-5, 10)
		if v < -5 || v > 10 {
			t.Fatalf("Int out of bounds: %d", v)
		}
		s := g.UTF8(0, 32)
		if !utf8.ValidString(s) {
			t.Fatalf("UTF8 produced invalid string: %q", s)
		}
		raw := g.Bytes(0, 64)
		chunks := g.ChunkSplit(raw, 1, 7)
		if !bytes.Equal(bytes.Join(chunks, nil), raw) {
			t.Fatal("ChunkSplit did not reconstruct original bytes")
		}
	})

	RunStateMachine(t, 40, 20, func(_ *Gen) Machine {
		return &counterMachine{}
	})
}

type counterMachine struct {
	n int
}

func (m *counterMachine) Step(g *Gen) Action {
	if g.Bool() || m.n == 0 {
		return Action{Name: "inc", Run: func(*testing.T) { m.n++ }}
	}
	return Action{Name: "dec", Run: func(*testing.T) { m.n-- }}
}

func (m *counterMachine) Check(t *testing.T) {
	if m.n < 0 {
		t.Fatalf("negative counter: %d", m.n)
	}
}
