// 来源：yetone/magpie internal/gateway/sink.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：包级 sunk 改为租户 State；时间来自注入的时钟；沉底只在同一成员的账户之间进行（上游在整个路由组的候选
// 之间），保持 order 策略中 priority 表达的成员优先级；只在 order 策略中生效（weighted 本身已经轮转）。

package route

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// Sinking: an account kept answering until it is rate limited, then given every request again as soon as its
// rest ends, is the one a vendor's risk control notices. An account that answers 429 goes to the back of its
// member's accounts, behind every one not rate limited since, the one that sank first ahead of those that
// sank after it. It comes back to the front only once those ahead of it have been rate limited in their turn:
// the load goes round the accounts. What sank is remembered in memory only.

type sinking struct {
	at time.Time // when it was rate limited
	n  uint64    // in what order it sank
}

type sinks struct {
	mu sync.Mutex
	m  map[string]sinking // 账户 → 沉底
	n  uint64
}

// sink sends the account who to the back of its member's accounts.
func (k *sinks) sink(who string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]sinking{}
	}
	k.n++
	k.m[who] = sinking{now, k.n}
}

// seq is in what order who sank; 0 when it never did.
func (k *sinks) seq(who string) uint64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.m[who].n
}

// sinkLast moves rate-limited candidates behind candidates that have not been rate limited since,
// preserving the routing strategy's relative order among non-sunk candidates and ordering sunk
// candidates earliest-sunk first — matching Magpie's internal/gateway/sink.go across the full group.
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
