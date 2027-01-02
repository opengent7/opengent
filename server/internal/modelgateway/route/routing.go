// 来源：yetone/magpie internal/gateway/routing.go（restAfter / rateRest / served / clearRest、Ordered 与 Weighted 分支）
// 与 fallback.go（restLast、restingUntil、restOf、fallbackCooldown）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"net/http"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	cooldown        = time.Minute
	longestRetry    = 10 * time.Minute
	longestRateRest = 30 * time.Minute
	rateForget      = 30 * time.Minute
	authRest        = 30 * time.Minute
	restrictedRest  = 2 * time.Hour
	longestWait     = time.Hour
	longestQuotaCap = 7 * 24 * time.Hour
)

type Rest struct {
	Why      modelgateway.ErrorClass
	Until    time.Time
	By       string
	Failures int
	Protocol wire.Protocol
	Model    string
}

type restHeapEntry struct {
	key   string
	until time.Time
	seq   uint64
}

type rests struct {
	mu       sync.RWMutex
	m        map[string]Rest
	failures map[string]int
	heap     []restHeapEntry
	idx      map[string]int
	seq      uint64
}

func (r *rests) initLocked() {
	if r.m == nil {
		r.m = map[string]Rest{}
	}
	if r.failures == nil {
		r.failures = map[string]int{}
	}
	if r.idx == nil {
		r.idx = map[string]int{}
	}
}

func restHeapLess(a, b restHeapEntry) bool {
	if c := a.until.Compare(b.until); c != 0 {
		return c < 0
	}
	return a.seq < b.seq
}

func (r *rests) siftUpLocked(i int) {
	start := i
	item := r.heap[i]
	for i > 0 {
		parent := (i - 1) / 2
		if !restHeapLess(item, r.heap[parent]) {
			break
		}
		r.heap[i] = r.heap[parent]
		r.idx[r.heap[i].key] = i
		i = parent
	}
	if i != start {
		r.heap[i] = item
		r.idx[item.key] = i
	}
}

func (r *rests) siftDownLocked(i int) bool {
	n := len(r.heap)
	start := i
	item := r.heap[i]
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && restHeapLess(r.heap[right], r.heap[left]) {
			smallest = right
		}
		if !restHeapLess(r.heap[smallest], item) {
			break
		}
		r.heap[i] = r.heap[smallest]
		r.idx[r.heap[i].key] = i
		i = smallest
	}
	if i != start {
		r.heap[i] = item
		r.idx[item.key] = i
		return true
	}
	return false
}

func (r *rests) upsertHeapLocked(key string, until time.Time) {
	r.seq++
	if pos, ok := r.idx[key]; ok {
		old := r.heap[pos]
		r.heap[pos].until = until
		r.heap[pos].seq = r.seq
		if restHeapLess(r.heap[pos], old) {
			r.siftUpLocked(pos)
		} else if restHeapLess(old, r.heap[pos]) {
			r.siftDownLocked(pos)
		}
		return
	}
	pos := len(r.heap)
	r.heap = append(r.heap, restHeapEntry{key: key, until: until, seq: r.seq})
	r.idx[key] = pos
	r.siftUpLocked(pos)
}

func (r *rests) popHeapLocked() restHeapEntry {
	top := r.heap[0]
	delete(r.idx, top.key)
	last := len(r.heap) - 1
	if last > 0 {
		moved := r.heap[last]
		r.heap[0] = moved
		r.idx[moved.key] = 0
	}
	r.heap[last] = restHeapEntry{}
	r.heap = r.heap[:last]
	if last > 0 {
		r.siftDownLocked(0)
	}
	return top
}

func (r *rests) removeHeapAtLocked(pos int) {
	removed := r.heap[pos]
	delete(r.idx, removed.key)
	last := len(r.heap) - 1
	if pos != last {
		moved := r.heap[last]
		r.heap[pos] = moved
		r.idx[moved.key] = pos
	}
	r.heap[last] = restHeapEntry{}
	r.heap = r.heap[:last]
	if pos < last {
		if !r.siftDownLocked(pos) {
			r.siftUpLocked(pos)
		}
	}
}

func (r *rests) deleteKeyLocked(key string) {
	delete(r.m, key)
	delete(r.failures, key)
	if pos, ok := r.idx[key]; ok {
		r.removeHeapAtLocked(pos)
	}
}

func (r *rests) maybeCompactHeapLocked() {
	if len(r.m) == 0 {
		if len(r.heap) > 0 {
			clear(r.heap)
			r.heap = r.heap[:0]
			clear(r.idx)
		}
		return
	}
	zombies := len(r.heap) - len(r.m)
	if zombies > 0 && zombies >= max(len(r.m), 64) {
		r.rebuildHeapLocked()
	}
}

func (r *rests) rebuildHeapLocked() {
	live := r.heap[:0]
	for _, entry := range r.heap {
		if cur, ok := r.m[entry.key]; ok {
			entry.until = cur.Until
			live = append(live, entry)
		}
	}
	clear(r.heap[len(live):])
	r.heap = live
	clear(r.idx)
	for i := range r.heap {
		r.idx[r.heap[i].key] = i
	}
	if len(r.heap) < len(r.m) {
		for k, cur := range r.m {
			if _, ok := r.idx[k]; !ok {
				r.seq++
				pos := len(r.heap)
				r.heap = append(r.heap, restHeapEntry{key: k, until: cur.Until, seq: r.seq})
				r.idx[k] = pos
			}
		}
	}
	for i := len(r.heap)/2 - 1; i >= 0; i-- {
		r.siftDownLocked(i)
	}
}

func scopedKey(who string, p wire.Protocol) string { return who + "\x00" + string(p) }

func modelKey(who, model string) string { return who + "\x00m\x00" + model }

func (s *State) Failed(c Candidate, class modelgateway.ErrorClass, retryAfter time.Duration) Rest {
	return s.failedWithScope(c, class, 0, retryAfter, false)
}

func (s *State) RestUntil(c Candidate, why modelgateway.ErrorClass, until time.Time, by string) Rest {
	now := s.now()
	if !until.After(now) {
		return Rest{}
	}
	if maxUntil := now.Add(longestQuotaCap); until.After(maxUntil) {
		until = maxUntil
	}
	if by == "" {
		by = "quota_window"
	}
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	s.rests.initLocked()
	key := c.Who()
	r := Rest{Why: why, Until: until, By: by, Failures: 1}
	return s.storeRestLocked(now, key, r)
}

func (s *State) storeRestLocked(now time.Time, key string, r Rest) Rest {
	s.rests.initLocked()
	s.rests.maybeCompactHeapLocked()
	prev, exists := s.rests.m[key]
	if exists && prev.Until.After(r.Until) {
		r.Until = prev.Until
		r.By = prev.By
		r.Failures = max(r.Failures, prev.Failures)
	}
	if !exists && s.opt.MaxRests > 0 && len(s.rests.m) >= s.opt.MaxRests {
		s.evictRestsLocked(now)
	}
	s.rests.m[key] = r
	if !exists || !prev.Until.Equal(r.Until) {
		s.rests.upsertHeapLocked(key, r.Until)
	} else if _, inHeap := s.rests.idx[key]; !inHeap {
		s.rests.upsertHeapLocked(key, r.Until)
	}
	return r
}

func (s *State) failedWithRestricted(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped, restricted bool) Rest {
	if restricted {
		return s.RestUntil(c, class, s.now().Add(restrictedRest), "restricted")
	}
	return s.failedWithScope(c, class, status, retryAfter, modelScoped)
}

func (s *State) failedWithScope(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped bool) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	s.clearSlowStart(c)
	return s.failedWithScopeLocked(c, class, status, retryAfter, modelScoped)
}

func (s *State) failedWithScopeLocked(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped bool) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	now := s.now()
	who := c.Who()
	key := who
	s.rests.initLocked()
	r := Rest{Why: class, By: "cooldown"}
	if modelScoped && class != modelgateway.ErrorAuth && c.BackendModel != "" {
		key, r.Model = modelKey(who, c.BackendModel), c.BackendModel
	}
	var d time.Duration
	switch class {
	case modelgateway.ErrorAuth:
		d, r.By = authRest, "auth"
		if status == http.StatusForbidden && c.ProtocolScope != "" {
			key, r.Protocol = scopedKey(who, c.ProtocolScope), c.ProtocolScope
		}
	case modelgateway.ErrorRateLimited:
		n := 1
		if prev, ok := s.rests.m[key]; ok && prev.Why == modelgateway.ErrorRateLimited {
			switch {
			case now.Before(prev.Until):
				n = max(prev.Failures, 1)
			case now.Sub(prev.Until) < rateForget:
				n = max(prev.Failures, 1) + 1
			}
		}
		d, r.Failures = min(cooldown<<min(n-1, 10), longestRateRest), n
		if n > 1 {
			r.By = "backoff"
		}
		if ra := min(retryAfter, longestWait); ra > 0 && ra >= d {
			d, r.By = ra, "retry-after"
		}
		if r.Model == "" {
			s.sunk.sink(who, now)
		}
	default:
		s.rests.failures[key]++
		n := s.rests.failures[key]
		d, r.By, r.Failures = min(cooldown<<min(n-1, 10), longestRetry), "backoff", n
		if ra := min(retryAfter, longestWait); ra > d {
			d, r.By = ra, "retry-after"
		}
	}
	r.Until = now.Add(d)
	return s.storeRestLocked(now, key, r)
}

func (s *State) evictRestsLocked(now time.Time) {
	if len(s.rests.heap) < len(s.rests.m) {
		s.rests.rebuildHeapLocked()
	}
	for len(s.rests.heap) > 0 {
		top := s.rests.heap[0]
		cur, ok := s.rests.m[top.key]
		if !ok {
			s.rests.popHeapLocked()
			continue
		}
		if !cur.Until.Equal(top.until) {
			s.rests.heap[0].until = cur.Until
			s.rests.siftDownLocked(0)
			continue
		}
		if !now.Before(cur.Until) {
			s.rests.popHeapLocked()
			delete(s.rests.m, top.key)
			delete(s.rests.failures, top.key)
			continue
		}
		break
	}
	for s.opt.MaxRests > 0 && len(s.rests.m) >= s.opt.MaxRests {
		if len(s.rests.heap) == 0 {
			s.rests.rebuildHeapLocked()
			if len(s.rests.heap) == 0 {
				break
			}
		}
		top := s.rests.heap[0]
		cur, ok := s.rests.m[top.key]
		if !ok {
			s.rests.popHeapLocked()
			continue
		}
		if !cur.Until.Equal(top.until) {
			s.rests.heap[0].until = cur.Until
			s.rests.siftDownLocked(0)
			continue
		}
		s.rests.popHeapLocked()
		delete(s.rests.m, top.key)
		delete(s.rests.failures, top.key)
	}
}

func (s *State) Served(c Candidate) {
	s.clearSlowStart(c)
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	if len(s.rests.m) == 0 && len(s.rests.failures) == 0 {
		if len(s.rests.heap) > 0 {
			clear(s.rests.heap)
			s.rests.heap = s.rests.heap[:0]
			clear(s.rests.idx)
		}
		return
	}
	who := c.Who()
	s.rests.deleteKeyLocked(who)
	if c.ProtocolScope != "" {
		s.rests.deleteKeyLocked(scopedKey(who, c.ProtocolScope))
	}
	if c.BackendModel != "" {
		s.rests.deleteKeyLocked(modelKey(who, c.BackendModel))
	}
}

func restOfLocked(m map[string]Rest, now time.Time, c Candidate, keyBuf *[192]byte) (Rest, bool) {
	who := append(keyBuf[:0], c.ProviderID...)
	who = append(who, '/')
	who = append(who, c.AccountID...)
	if r, ok := m[string(who)]; ok && now.Before(r.Until) {
		return r, true
	}
	whoLen := len(who)
	if c.ProtocolScope != "" {
		pk := append(who[:whoLen], '\x00')
		pk = append(pk, c.ProtocolScope...)
		if r, ok := m[string(pk)]; ok && now.Before(r.Until) {
			return r, true
		}
	}
	if c.BackendModel != "" {
		mk := append(who[:whoLen], '\x00', 'm', '\x00')
		mk = append(mk, c.BackendModel...)
		if r, ok := m[string(mk)]; ok && now.Before(r.Until) {
			return r, true
		}
	}
	return Rest{}, false
}

func (s *State) RestOf(c Candidate) (Rest, bool) {
	s.rests.mu.RLock()
	defer s.rests.mu.RUnlock()
	if len(s.rests.m) == 0 {
		return Rest{}, false
	}
	var keyBuf [192]byte
	return restOfLocked(s.rests.m, s.now(), c, &keyBuf)
}

func (s *State) Order(strategy, group string, cs []Candidate, sticky string) []Candidate {
	return s.OrderWithPolicy(group, cs, sticky, Policy{
		Strategy:     strategy,
		AffinityMode: AffinitySession,
		SinkMode:     SinkSink,
	})
}

func (s *State) restingMask(cs []Candidate, now time.Time, stackBuf []bool) ([]bool, int, int) {
	s.rests.mu.RLock()
	if len(s.rests.m) == 0 {
		s.rests.mu.RUnlock()
		return nil, 0, -1
	}
	var isRest []bool
	if len(cs) <= len(stackBuf) {
		isRest = stackBuf[:len(cs)]
		clear(isRest)
	} else {
		isRest = make([]bool, len(cs))
	}
	var keyBuf [192]byte
	restCount := 0
	firstRest := -1
	for i := range cs {
		if _, ok := restOfLocked(s.rests.m, now, cs[i], &keyBuf); ok {
			isRest[i] = true
			restCount++
			if firstRest < 0 {
				firstRest = i
			}
		}
	}
	s.rests.mu.RUnlock()
	if restCount == 0 {
		return nil, 0, -1
	}
	return isRest, restCount, firstRest
}

func (s *State) restLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var restBuf [64]bool
	isRest, restCount, firstRest := s.restingMask(cs, s.now(), restBuf[:])
	if restCount == 0 || restCount == len(cs) || firstRest == len(cs)-restCount {
		return cs
	}
	restTmp := make([]Candidate, 0, restCount)
	w := firstRest
	for i := firstRest; i < len(cs); i++ {
		if isRest[i] {
			restTmp = append(restTmp, cs[i])
		} else {
			cs[w] = cs[i]
			w++
		}
	}
	copy(cs[w:], restTmp)
	return cs
}
