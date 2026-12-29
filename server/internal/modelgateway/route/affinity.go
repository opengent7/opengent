// 来源：yetone/magpie internal/gateway/affinity.go（affine 的"会话留在上次回答它的账户"）与 gateway.go 的 sessionHeaders /
// conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

var sessionHeaders = []string{
	"x-claude-code-session-id", "x-session-affinity", "x-session-id", "session_id", "session-id", "x-opencode-session",
}

func SessionHeaderValue(h http.Header) string {
	for _, name := range sessionHeaders {
		if s := strings.TrimSpace(h.Get(name)); s != "" {
			return s[:min(len(s), 256)]
		}
	}
	return ""
}

func SessionKey(scope string, h http.Header, prefixHash string) string {
	v := ""
	if s := SessionHeaderValue(h); s != "" {
		v = "h:" + s
	}
	if v == "" && prefixHash != "" {
		v = "p:" + prefixHash
	}
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(scope + "\x00" + v))
	return hex.EncodeToString(sum[:])
}

type stick struct {
	who          string
	model        string
	effort       string
	until        time.Time
	cachedAt     time.Time
	cachedTokens int64
}

const autoCacheFreshWindow = 5 * time.Minute

const autoCacheMinTokens int64 = 1024

type stickEntry struct {
	key     string
	stick   stick
	seq     uint64
	heapIdx int
}

type stickies struct {
	mu   sync.RWMutex
	m    map[string]*stickEntry
	heap []*stickEntry
	seq  uint64
}

func stickEntryLess(a, b *stickEntry) bool {
	if c := a.stick.until.Compare(b.stick.until); c != 0 {
		return c < 0
	}
	return a.seq < b.seq
}

func (sk *stickies) siftUpLocked(i int) {
	item := sk.heap[i]
	for i > 0 {
		parent := (i - 1) / 2
		if !stickEntryLess(item, sk.heap[parent]) {
			break
		}
		sk.heap[i] = sk.heap[parent]
		sk.heap[i].heapIdx = i
		i = parent
	}
	sk.heap[i] = item
	item.heapIdx = i
}

func (sk *stickies) siftDownLocked(i int) bool {
	n := len(sk.heap)
	start := i
	item := sk.heap[i]
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && stickEntryLess(sk.heap[right], sk.heap[left]) {
			smallest = right
		}
		if !stickEntryLess(sk.heap[smallest], item) {
			break
		}
		sk.heap[i] = sk.heap[smallest]
		sk.heap[i].heapIdx = i
		i = smallest
	}
	if i != start {
		sk.heap[i] = item
		item.heapIdx = i
		return true
	}
	return false
}

func (sk *stickies) pushLocked(e *stickEntry) {
	pos := len(sk.heap)
	e.heapIdx = pos
	sk.heap = append(sk.heap, e)
	sk.siftUpLocked(pos)
}

func (sk *stickies) popLocked() *stickEntry {
	top := sk.heap[0]
	last := len(sk.heap) - 1
	if last > 0 {
		moved := sk.heap[last]
		sk.heap[0] = moved
		moved.heapIdx = 0
	}
	sk.heap[last] = nil
	sk.heap = sk.heap[:last]
	top.heapIdx = -1
	if last > 0 {
		sk.siftDownLocked(0)
	}
	return top
}

func (sk *stickies) removeLocked(e *stickEntry) {
	delete(sk.m, e.key)
	pos := e.heapIdx
	if pos < 0 || pos >= len(sk.heap) || sk.heap[pos] != e {
		return
	}
	last := len(sk.heap) - 1
	if pos != last {
		moved := sk.heap[last]
		sk.heap[pos] = moved
		moved.heapIdx = pos
	}
	sk.heap[last] = nil
	sk.heap = sk.heap[:last]
	e.heapIdx = -1
	if pos < last {
		if !sk.siftDownLocked(pos) {
			sk.siftUpLocked(pos)
		}
	}
}

func (s *State) StickWithUsage(key string, c Candidate, cacheTokens int64) {
	if key == "" {
		return
	}
	now := s.now()
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	if s.sticky.m == nil {
		s.sticky.m = map[string]*stickEntry{}
	}
	until := now.Add(s.opt.StickyTTL)
	if e, ok := s.sticky.m[key]; ok {
		who := e.stick.who
		if !whoMatches(c, who) {
			who = c.Who()
		}
		oldUntil := e.stick.until
		st := stick{
			who:    who,
			model:  c.BackendModel,
			effort: c.ReasoningEffort,
			until:  until,
		}
		if cacheTokens >= autoCacheMinTokens {
			st.cachedAt = now
			st.cachedTokens = cacheTokens
		}
		s.sticky.seq++
		e.stick = st
		e.seq = s.sticky.seq
		if until.Before(oldUntil) {
			s.sticky.siftUpLocked(e.heapIdx)
		} else {
			s.sticky.siftDownLocked(e.heapIdx)
		}
		return
	}
	var reused *stickEntry
	if len(s.sticky.m) >= s.opt.MaxSticky {
		reused = s.evict(now)
		if len(s.sticky.m) >= s.opt.MaxSticky && len(s.sticky.heap) > 0 {
			e := s.sticky.heap[0]
			delete(s.sticky.m, e.key)
			who := e.stick.who
			if !whoMatches(c, who) {
				who = c.Who()
			}
			st := stick{
				who:    who,
				model:  c.BackendModel,
				effort: c.ReasoningEffort,
				until:  until,
			}
			if cacheTokens >= autoCacheMinTokens {
				st.cachedAt = now
				st.cachedTokens = cacheTokens
			}
			s.sticky.seq++
			e.key = key
			e.stick = st
			e.seq = s.sticky.seq
			s.sticky.m[key] = e
			s.sticky.siftDownLocked(0)
			return
		}
	}
	e := reused
	var who string
	if e != nil && whoMatches(c, e.stick.who) {
		who = e.stick.who
	} else {
		who = c.Who()
	}
	if e == nil {
		e = &stickEntry{}
	}
	st := stick{
		who:    who,
		model:  c.BackendModel,
		effort: c.ReasoningEffort,
		until:  until,
	}
	if cacheTokens >= autoCacheMinTokens {
		st.cachedAt = now
		st.cachedTokens = cacheTokens
	}
	s.sticky.seq++
	e.key = key
	e.stick = st
	e.seq = s.sticky.seq
	s.sticky.m[key] = e
	s.sticky.pushLocked(e)
}

func (s *State) evict(now time.Time) *stickEntry {
	var reused *stickEntry
	for len(s.sticky.heap) > 0 && !now.Before(s.sticky.heap[0].stick.until) {
		top := s.sticky.popLocked()
		delete(s.sticky.m, top.key)
		reused = top
	}
	return reused
}

func (s *State) stuckEntry(key string) (stick, bool) {
	s.sticky.mu.RLock()
	e, ok := s.sticky.m[key]
	if !ok {
		s.sticky.mu.RUnlock()
		return stick{}, false
	}
	st := e.stick
	if s.now().Before(st.until) {
		s.sticky.mu.RUnlock()
		return st, true
	}
	s.sticky.mu.RUnlock()

	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	e, ok = s.sticky.m[key]
	if !ok {
		return stick{}, false
	}
	if !s.now().Before(e.stick.until) {
		s.sticky.removeLocked(e)
		return stick{}, false
	}
	return e.stick, true
}

func (s *State) stuck(key string) (string, bool) {
	st, ok := s.stuckEntry(key)
	return st.who, ok
}

func (s *State) resolveSticky(key string, cs []Candidate, policy Policy) (int, string, bool) {
	if key == "" {
		return -1, "", false
	}
	mode := policy.AffinityMode
	if mode == "" {
		mode = AffinitySession
	}
	if mode == AffinityOff {
		return -1, mode, false
	}
	st, ok := s.stuckEntry(key)
	if !ok {
		return -1, mode, false
	}
	switch mode {
	case AffinityTurn:
		if policy.IsNewUserTurn {
			return -1, mode, false
		}
	case AffinityAuto:
		if policy.IsNewUserTurn && (st.cachedTokens < autoCacheMinTokens || st.cachedAt.IsZero() || s.now().Sub(st.cachedAt) >= autoCacheFreshWindow) {
			return -1, mode, false
		}
	}
	at := matchStuckCandidate(cs, st, mode == AffinityStrict)
	if at < 0 {
		return -1, mode, false
	}
	return at, mode, true
}

func (s *State) willKeepSticky(key string, policy Policy, cs []Candidate) bool {
	at, mode, ok := s.resolveSticky(key, cs, policy)
	if !ok {
		return false
	}
	if mode == AffinityStrict {
		return true
	}
	_, resting := s.RestOf(cs[at])
	return !resting
}

func whoMatches(c Candidate, who string) bool {
	pLen := len(c.ProviderID)
	return len(who) == pLen+1+len(c.AccountID) &&
		who[pLen] == '/' &&
		who[:pLen] == c.ProviderID &&
		who[pLen+1:] == c.AccountID
}

func matchStuckCandidate(cs []Candidate, st stick, strict bool) int {
	for i := range cs {
		if cs[i].BackendModel == st.model && cs[i].ReasoningEffort == st.effort && whoMatches(cs[i], st.who) {
			return i
		}
	}
	if strict {
		return -1
	}
	if st.model != "" {
		for i := range cs {
			if cs[i].BackendModel == st.model && whoMatches(cs[i], st.who) {
				return i
			}
		}
		return -1
	}
	for i := range cs {
		if whoMatches(cs[i], st.who) {
			return i
		}
	}
	return -1
}

func (s *State) affineWithPolicy(strategy, group, key string, cs []Candidate, policy Policy) ([]Candidate, bool) {
	at, mode, ok := s.resolveSticky(key, cs, policy)
	if !ok {
		return cs, false
	}
	if mode == AffinityStrict {
		if strategy == StrategyWeighted && at > 0 {
			s.weightedKept(group, cs[0], cs[at])
		}
		return []Candidate{cs[at]}, true
	}
	if at == 0 {
		return cs, false
	}
	if _, resting := s.RestOf(cs[at]); resting {
		return cs, false
	}
	if isQuotaSpentHard(cs[at]) && !isQuotaSpentHard(cs[0]) {
		return cs, false
	}
	if strategy == StrategyWeighted && mode == AffinityAuto && policy.IsNewUserTurn {
		if _, firstResting := s.RestOf(cs[0]); !firstResting && s.weightedAhead(group, cs[0], cs[at]) {
			return cs, false
		}
	}
	if strategy == StrategyWeighted {
		s.weightedKept(group, cs[0], cs[at])
	}
	picked := cs[at]
	copy(cs[1:at+1], cs[:at])
	cs[0] = picked
	return cs, false
}
