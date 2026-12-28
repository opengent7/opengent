// 来源：yetone/magpie internal/gateway/weighted.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"strconv"
	"sync"
)

type rounds struct {
	mu sync.Mutex
	m  map[string]*wrrRound
}

type wrrRound struct {
	cur        map[string]int
	acctCursor map[string]int
	total      int
}

func weightOf(c Candidate) int { return max(int(c.Weight), 1) }

func memberKey(c Candidate) string {
	return strconv.Itoa(c.stableMemberIndex()) + "|" + c.ProviderID + "|" + c.BackendModel
}

func (s *State) weightedFirst(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	type memberBucket struct {
		key      string
		weight   int
		awakeIdx []int
	}
	var buckets []*memberBucket
	byKey := make(map[string]*memberBucket, len(cs))
	for i, c := range cs {
		mk := memberKey(c)
		b := byKey[mk]
		if b == nil {
			b = &memberBucket{key: mk, weight: weightOf(c)}
			byKey[mk] = b
			buckets = append(buckets, b)
		}
		if _, resting := s.RestOf(c); !resting {
			b.awakeIdx = append(b.awakeIdx, i)
		}
	}

	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	if s.rounds.m == nil {
		s.rounds.m = map[string]*wrrRound{}
	}
	if _, ok := s.rounds.m[group]; !ok && len(s.rounds.m) >= maxPoolEntries {
		evictOne(s.rounds.m)
	}
	r := s.rounds.m[group]
	if r == nil {
		r = &wrrRound{cur: map[string]int{}, acctCursor: map[string]int{}}
		s.rounds.m[group] = r
	}
	for k := range r.cur {
		if _, ok := byKey[k]; !ok {
			delete(r.cur, k)
			delete(r.acctCursor, k)
		}
	}

	var bestBucket *memberBucket
	total := 0
	for _, b := range buckets {
		if len(b.awakeIdx) == 0 {
			continue
		}
		r.cur[b.key] += b.weight
		total += b.weight
		if bestBucket == nil || r.cur[b.key] > r.cur[bestBucket.key] {
			bestBucket = b
		}
	}
	if bestBucket == nil {
		return cs
	}
	r.cur[bestBucket.key] -= total
	r.total = total

	acctIdx := r.acctCursor[bestBucket.key] % len(bestBucket.awakeIdx)
	r.acctCursor[bestBucket.key] = acctIdx + 1
	best := bestBucket.awakeIdx[acctIdx]
	if best == 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[best])
	out = append(out, cs[:best]...)
	return append(out, cs[best+1:]...)
}

const weightSlack = 20

func (s *State) weightedAhead(group string, picked, kept Candidate) bool {
	pk, kk := memberKey(picked), memberKey(kept)
	if pk == kk {
		return false
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	r := s.rounds.m[group]
	if r == nil || r.total <= 0 {
		return false
	}
	curP, okP := r.cur[pk]
	curK, okK := r.cur[kk]
	if !okP || !okK {
		return false
	}
	return (curP-curK)/r.total > weightSlack
}

func (s *State) weightedKept(group string, picked, kept Candidate) {
	pk, kk := memberKey(picked), memberKey(kept)
	if pk == kk {
		return
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	r := s.rounds.m[group]
	if r == nil {
		return
	}
	if _, ok := r.cur[kk]; !ok {
		return
	}
	if _, ok := r.cur[pk]; !ok {
		return
	}
	r.cur[pk] += r.total
	r.cur[kk] -= r.total
}
