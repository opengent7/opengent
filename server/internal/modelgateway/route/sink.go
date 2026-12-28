// 来源：yetone/magpie internal/gateway/sink.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

type sinking struct {
	at time.Time
	n  uint64
}

const maxSunkEntries = 4096

type sinks struct {
	mu sync.RWMutex
	m  map[string]sinking
	n  uint64
}

func (k *sinks) sink(who string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]sinking{}
	}
	if _, exists := k.m[who]; !exists {
		for len(k.m) >= maxSunkEntries {
			var oldestKey string
			var oldestSeq uint64
			first := true
			for key, entry := range k.m {
				if first || entry.n < oldestSeq {
					oldestKey, oldestSeq, first = key, entry.n, false
				}
			}
			if first {
				break
			}
			delete(k.m, oldestKey)
		}
	}
	k.n++
	k.m[who] = sinking{now, k.n}
}

type sunkCand struct {
	cand Candidate
	seq  uint64
}

func (s *State) sinkLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	s.sunk.mu.RLock()
	if len(s.sunk.m) == 0 {
		s.sunk.mu.RUnlock()
		return cs
	}
	var seqBuf [64]uint64
	var seqs []uint64
	if len(cs) <= len(seqBuf) {
		seqs = seqBuf[:len(cs)]
	} else {
		seqs = make([]uint64, len(cs))
	}
	var keyBuf [128]byte
	sunkCount := 0
	for i := range cs {
		k := append(keyBuf[:0], cs[i].ProviderID...)
		k = append(k, '/')
		k = append(k, cs[i].AccountID...)
		if n := s.sunk.m[string(k)].n; n > 0 {
			seqs[i] = n
			sunkCount++
		}
	}
	s.sunk.mu.RUnlock()
	if sunkCount == 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	sunk := make([]sunkCand, 0, sunkCount)
	for i := range cs {
		if seqs[i] == 0 {
			out = append(out, cs[i])
		} else {
			sunk = append(sunk, sunkCand{cand: cs[i], seq: seqs[i]})
		}
	}
	if len(sunk) > 1 {
		slices.SortStableFunc(sunk, func(a, b sunkCand) int {
			return cmp.Compare(a.seq, b.seq)
		})
	}
	for i := range sunk {
		out = append(out, sunk[i].cand)
	}
	return out
}
