// 来源：yetone/magpie internal/gateway/weighted.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：包级 wrr 改为租户 State 中按路由组版本的轮转；权重取路由组成员的 weight（上游是 Key 的权重），成员下的
// 每个账户都按成员权重计；冷却判断改为 State.RestOf。

package route

import "sync"

// Weighted routing: a group's requests spread over its candidates by weight, as NGINX's smooth weighted
// round robin does — weights 3 and 1 go a, a, b, a, a, a, b, a…, the ratio held over a handful of requests
// rather than only on average. A candidate resting after a failure is left out of the round while it rests,
// so the others share its requests by their own weights. A conversation kept with the account that answered
// it (affinity) counts against the one that took it, not the one the round picked (weightedKept).

type rounds struct {
	mu sync.Mutex
	m  map[string]*wrrRound // group → its round
}

type wrrRound struct {
	cur   map[string]int // candidate key → current weight
	total int
}

func weightOf(c Candidate) int { return max(int(c.Weight), 1) }

// weightedFirst puts first the candidate the group's round picks now, the others after it in their order,
// for failover.
func (s *State) weightedFirst(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	if s.rounds.m == nil {
		s.rounds.m = map[string]*wrrRound{}
	}
	r := s.rounds.m[group]
	if r == nil {
		r = &wrrRound{cur: map[string]int{}}
		s.rounds.m[group] = r
	}
	// candidates no longer on are dropped from the round
	on := make(map[string]bool, len(cs))
	for _, c := range cs {
		on[c.key()] = true
	}
	for k := range r.cur {
		if !on[k] {
			delete(r.cur, k)
		}
	}
	best, total := -1, 0
	for i, c := range cs {
		if _, resting := s.RestOf(c); resting {
			continue
		}
		w := weightOf(c)
		r.cur[c.key()] += w
		total += w
		if best < 0 || r.cur[c.key()] > r.cur[cs[best].key()] {
			best = i
		}
	}
	if best < 0 {
		return cs // all resting: restLast orders them
	}
	r.cur[cs[best].key()] -= total
	r.total = total
	if best == 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[best])
	out = append(out, cs[:best]...)
	return append(out, cs[best+1:]...)
}

// weightedKept moves the pick of the group's round from picked to kept, when affinity keeps a conversation
// with kept: the round counts the requests each candidate really took.
func (s *State) weightedKept(group string, picked, kept Candidate) {
	if picked.key() == kept.key() {
		return
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	r := s.rounds.m[group]
	if r == nil {
		return
	}
	if _, ok := r.cur[kept.key()]; !ok {
		return
	}
	if _, ok := r.cur[picked.key()]; !ok {
		return
	}
	r.cur[picked.key()] += r.total
	r.cur[kept.key()] -= r.total
}
