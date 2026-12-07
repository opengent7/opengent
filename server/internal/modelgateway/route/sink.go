// 来源：yetone/magpie internal/gateway/sink.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// 429 accounts sink behind non-sunk candidates (earliest-sunk first) so traffic rotates after cooldown instead of re-tripping vendor risk control.

type sinking struct {
	at time.Time
	n  uint64
}

type sinks struct {
	mu sync.Mutex
	m  map[string]sinking
	n  uint64
}

func (k *sinks) sink(who string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]sinking{}
	}
	k.n++
	k.m[who] = sinking{now, k.n}
}

func (k *sinks) seq(who string) uint64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.m[who].n
}

func (s *State) sinkLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	seq := make(map[string]uint64, len(cs))
	for _, c := range cs {
		seq[c.Who()] = s.sunk.seq(c.Who())
	}
	out := slices.Clone(cs)
	slices.SortStableFunc(out, func(a, b Candidate) int {
		switch sa, sb := seq[a.Who()], seq[b.Who()]; {
		case sa == sb:
			return 0
		case sa == 0:
			return -1
		case sb == 0:
			return 1
		}
		return cmp.Compare(seq[a.Who()], seq[b.Who()])
	})
	return out
}
