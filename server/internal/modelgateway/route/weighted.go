// 来源：yetone/magpie internal/gateway/weighted.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：包级 wrr 改为租户 State 中按路由组版本的轮转；权重取路由组成员的 weight（上游是 Key 的权重），成员下的
// 每个账户都按成员权重计；冷却判断改为 State.RestOf。

package route

import (
	"strconv"
	"sync"
)

// Weighted routing: a group's requests spread over its members by member weight, as NGINX's smooth
// weighted round robin does — weights 3 and 1 go A, A, B, A…, regardless of how many accounts each
// member owns. Within the picked member, non-resting accounts rotate round-robin so every account
// shares load evenly. A member whose accounts are all resting is left out while resting. A
// conversation kept with the member that answered it (affinity) counts against the member that took
// it, not the one the round picked (weightedKept).

type rounds struct {
	mu sync.Mutex
	m  map[string]*wrrRound // group → its round
}

type wrrRound struct {
	cur        map[string]int // member key → current weight
	acctCursor map[string]int // member key → next account rotation index
	total      int
}

func weightOf(c Candidate) int { return max(int(c.Weight), 1) }

func memberKey(c Candidate) string {
	return strconv.Itoa(c.stableMemberIndex()) + "|" + c.ProviderID + "|" + c.BackendModel
}

// weightedFirst runs NGINX smooth weighted round-robin over members first (so a member with 3
// accounts does NOT receive 3x the weight of a member with 1 account), then selects an active
// account within the winning member round-robin.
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
		return cs // all resting: restLast orders them
	}
	r.cur[bestBucket.key] -= total
	r.total = total

	// Pick an active account inside the winning member round-robin.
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

// weightedKept moves the pick of the group's round from picked's member to kept's member, when
// affinity keeps a conversation with kept: the round counts the requests each member really took.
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
