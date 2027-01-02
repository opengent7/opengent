package gateway

import (
	"context"
	"hash/maphash"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	defaultBudgetCacheTTL    = 15 * time.Second
	maxBudgetCacheEntries    = 20_000
	budgetFetchTimeout       = 10 * time.Second
	budgetGuardShards        = 64
	maxExpiredEvictProbe     = 8
	maxDormantCommittedPrune = 8
)

func noopRelease() {}

func noopFinishPending(bool) {}

type BudgetLimit struct {
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

func (l BudgetLimit) hasSpendLimit() bool {
	return (l.BudgetUSDDaily != nil && *l.BudgetUSDDaily > 0) ||
		(l.BudgetUSDMonthly != nil && *l.BudgetUSDMonthly > 0) ||
		(l.BudgetTokensDaily != nil && *l.BudgetTokensDaily > 0)
}

type BudgetWindowUsage struct {
	USDDaily    float64
	USDMonthly  float64
	TokensDaily int64
}

type BudgetStore interface {
	GetProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, dayStart, monthStart, asOf time.Time) (BudgetLimit, BudgetWindowUsage, error)
	GetVirtualKeyUsageWindow(ctx context.Context, tenantID, virtualKeyID string, dayStart, monthStart, asOf time.Time) (BudgetWindowUsage, error)
}

type BudgetDecision struct {
	Allowed          bool
	Reason           string
	HTTPStatus       int
	ErrCode          errs.Code
	Message          string
	ThresholdWarning bool
	ThresholdScope   string
	Release          func()
}

type BudgetChecker interface {
	CheckAndAcquire(ctx context.Context, mc ModelCaller) (BudgetDecision, error)
	RecordSpend(tenantID, projectID, virtualKeyID string, usd float64, tokens int64)
}

type budgetScopeKey struct {
	tenantID string
	scopeID  string
}

type budgetCacheEntry struct {
	prev             *budgetCacheEntry
	next             *budgetCacheEntry
	key              budgetScopeKey
	fetchedAt        time.Time
	dayKey           int64
	monthKey         int64
	hasMonthly       bool
	limit            BudgetLimit
	base             BudgetWindowUsage
	deltaUSDDaily    float64
	deltaUSDMonthly  float64
	deltaTokensDaily int64
}

func (e *budgetCacheEntry) addDelta(dayKey, monthKey int64, usd float64, tokens int64) {
	if e.dayKey == dayKey {
		e.deltaUSDDaily += usd
		e.deltaTokensDaily += tokens
	}
	if e.monthKey == monthKey {
		e.deltaUSDMonthly += usd
	}
}

func (e *budgetCacheEntry) effectiveUsage() BudgetWindowUsage {
	return BudgetWindowUsage{
		USDDaily:    e.base.USDDaily + e.deltaUSDDaily,
		USDMonthly:  e.base.USDMonthly + e.deltaUSDMonthly,
		TokensDaily: e.base.TokensDaily + e.deltaTokensDaily,
	}
}

func (e *budgetCacheEntry) applyRefresh(fetchedAt time.Time, dayKey, monthKey int64, hasMonthly bool, lim BudgetLimit, usage BudgetWindowUsage, tracker *budgetRefreshDelta) {
	e.fetchedAt = fetchedAt
	e.dayKey = dayKey
	e.monthKey = monthKey
	e.hasMonthly = hasMonthly
	e.limit = lim
	e.base = usage
	e.deltaUSDDaily = tracker.usdDaily
	e.deltaUSDMonthly = tracker.usdMonthly
	e.deltaTokensDaily = tracker.tokensDaily
}

type budgetLRUCache struct {
	entries map[budgetScopeKey]*budgetCacheEntry
	head    *budgetCacheEntry
	tail    *budgetCacheEntry
}

func (c *budgetLRUCache) moveToFront(e *budgetCacheEntry) {
	if c.head == e {
		return
	}
	c.unlink(e)
	c.pushFront(e)
}

func (c *budgetLRUCache) insertFront(e *budgetCacheEntry) {
	if c.entries == nil {
		c.entries = map[budgetScopeKey]*budgetCacheEntry{}
	}
	c.entries[e.key] = e
	c.pushFront(e)
}

func (c *budgetLRUCache) pushFront(e *budgetCacheEntry) {
	e.prev = nil
	e.next = c.head
	if c.head != nil {
		c.head.prev = e
	} else {
		c.tail = e
	}
	c.head = e
}

func (c *budgetLRUCache) unlink(e *budgetCacheEntry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		c.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		c.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (c *budgetLRUCache) evictForSpace(now time.Time, dayKey, monthKey int64, ttl time.Duration, maxProbe int) int {
	if c.tail == nil {
		return 0
	}
	evicted := 0
	cur := c.tail
	for probed := 0; cur != nil && probed < maxProbe; probed++ {
		prev := cur.prev
		if cur.dayKey != dayKey || cur.monthKey != monthKey || now.Sub(cur.fetchedAt) >= ttl {
			c.unlink(cur)
			delete(c.entries, cur.key)
			evicted++
		}
		cur = prev
	}
	if evicted > 0 {
		return evicted
	}
	victim := c.tail
	c.unlink(victim)
	delete(c.entries, victim.key)
	return 1
}

type pendingEntry struct {
	occurredAtMicros int64
	usd              float64
	tokens           int64
	dayKey           int64
	monthKey         int64
}

type pendingScope struct {
	key              budgetScopeKey
	committedHeapIdx int
	hasSingle        bool
	singleID         uint64
	singleEntry      pendingEntry
	uncommitted      map[uint64]pendingEntry
	committed        []pendingEntry
}

func (s *pendingScope) empty() bool {
	return !s.hasSingle && len(s.uncommitted) == 0 && len(s.committed) == 0
}

func (s *pendingScope) addUncommitted(id uint64, entry pendingEntry) {
	if !s.hasSingle && len(s.uncommitted) == 0 {
		s.hasSingle = true
		s.singleID = id
		s.singleEntry = entry
		return
	}
	if s.uncommitted == nil {
		s.uncommitted = make(map[uint64]pendingEntry, 4)
	}
	s.uncommitted[id] = entry
}

func (s *pendingScope) takeUncommitted(id uint64) (pendingEntry, bool) {
	if s.hasSingle && s.singleID == id {
		s.hasSingle = false
		return s.singleEntry, true
	}
	if len(s.uncommitted) == 0 {
		return pendingEntry{}, false
	}
	entry, ok := s.uncommitted[id]
	if ok {
		delete(s.uncommitted, id)
	}
	return entry, ok
}

func (s *pendingScope) pushCommitted(entry pendingEntry) {
	s.committed = append(s.committed, entry)
	i := len(s.committed) - 1
	for i > 0 {
		parent := (i - 1) / 2
		if s.committed[parent].occurredAtMicros <= s.committed[i].occurredAtMicros {
			break
		}
		s.committed[parent], s.committed[i] = s.committed[i], s.committed[parent]
		i = parent
	}
}

func (s *pendingScope) popCommittedMin() {
	n := len(s.committed) - 1
	if n <= 0 {
		s.committed = s.committed[:0]
		return
	}
	s.committed[0] = s.committed[n]
	s.committed = s.committed[:n]
	i := 0
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && s.committed[right].occurredAtMicros < s.committed[left].occurredAtMicros {
			smallest = right
		}
		if s.committed[i].occurredAtMicros <= s.committed[smallest].occurredAtMicros {
			break
		}
		s.committed[i], s.committed[smallest] = s.committed[smallest], s.committed[i]
		i = smallest
	}
}

func (s *pendingScope) pruneCommitted(cutoffMicros int64) {
	for len(s.committed) > 0 && sqlSnapshotCoversMicros(s.committed[0].occurredAtMicros, cutoffMicros) {
		s.popCommittedMin()
	}
	if len(s.committed) == 0 && cap(s.committed) > 64 {
		s.committed = nil
	}
}

type budgetRefreshDelta struct {
	dayKey       int64
	monthKey     int64
	cutoffMicros int64
	usdDaily     float64
	usdMonthly   float64
	tokensDaily  int64
}

func (d *budgetRefreshDelta) addAmount(dayKey, monthKey int64, usd float64, tokens int64) {
	if d.dayKey == dayKey {
		d.usdDaily += usd
		d.tokensDaily += tokens
	}
	if d.monthKey == monthKey {
		d.usdMonthly += usd
	}
}

func (d *budgetRefreshDelta) add(occurredAtMicros, dayKey, monthKey int64, usd float64, tokens int64) {
	if sqlSnapshotCoversMicros(occurredAtMicros, d.cutoffMicros) {
		return
	}
	d.addAmount(dayKey, monthKey, usd, tokens)
}

func sqlSnapshotCoversMicros(occurredAtMicros, cutoffMicros int64) bool {
	return occurredAtMicros < cutoffMicros
}

func sqlSnapshotCovers(occurredAt, cutoff time.Time) bool {
	return sqlSnapshotCoversMicros(occurredAt.UnixMicro(), cutoff.UnixMicro())
}

func removeRefreshDelta(m map[budgetScopeKey][]*budgetRefreshDelta, key budgetScopeKey, target *budgetRefreshDelta) {
	list := m[key]
	for i, item := range list {
		if item == target {
			list[i] = list[len(list)-1]
			list[len(list)-1] = nil
			list = list[:len(list)-1]
			break
		}
	}
	if len(list) == 0 {
		delete(m, key)
	} else {
		m[key] = list
	}
}

type budgetScopeShard struct {
	mu            sync.Mutex
	nextSpendID   uint64
	cache         budgetLRUCache
	pending       map[budgetScopeKey]*pendingScope
	freeScope     *pendingScope
	committedHeap []*pendingScope
	refreshing    map[budgetScopeKey][]*budgetRefreshDelta
	flight        singleflight.Group
	_             [24]byte
}

func (sh *budgetScopeShard) acquirePendingScopeLocked(key budgetScopeKey) *pendingScope {
	var sc *pendingScope
	if sh.freeScope != nil {
		sc = sh.freeScope
		sh.freeScope = nil
	} else {
		sc = &pendingScope{}
	}
	sc.key = key
	sc.committedHeapIdx = -1
	return sc
}

func (sh *budgetScopeShard) releasePendingScopeLocked(key budgetScopeKey, sc *pendingScope) {
	if sc.committedHeapIdx >= 0 {
		sh.removeCommittedHeapAtLocked(sc.committedHeapIdx)
	}
	delete(sh.pending, key)
	if sh.freeScope == nil {
		sc.key = budgetScopeKey{}
		sc.committedHeapIdx = -1
		sc.hasSingle = false
		sc.singleID = 0
		sc.singleEntry = pendingEntry{}
		sc.uncommitted = nil
		if cap(sc.committed) > 64 {
			sc.committed = nil
		} else {
			sc.committed = sc.committed[:0]
		}
		sh.freeScope = sc
	}
}

func (sh *budgetScopeShard) syncCommittedHeapLocked(sc *pendingScope) {
	if len(sc.committed) == 0 {
		if sc.committedHeapIdx >= 0 {
			sh.removeCommittedHeapAtLocked(sc.committedHeapIdx)
		}
		return
	}
	if sc.committedHeapIdx < 0 {
		sc.committedHeapIdx = len(sh.committedHeap)
		sh.committedHeap = append(sh.committedHeap, sc)
		sh.siftUpCommittedHeapLocked(sc.committedHeapIdx)
		return
	}
	sh.fixCommittedHeapLocked(sc.committedHeapIdx)
}

func (sh *budgetScopeShard) removeCommittedHeapAtLocked(idx int) {
	n := len(sh.committedHeap) - 1
	removed := sh.committedHeap[idx]
	removed.committedHeapIdx = -1
	if idx == n {
		sh.committedHeap[n] = nil
		sh.committedHeap = sh.committedHeap[:n]
		if len(sh.committedHeap) == 0 && cap(sh.committedHeap) > 64 {
			sh.committedHeap = nil
		}
		return
	}
	last := sh.committedHeap[n]
	sh.committedHeap[idx] = last
	last.committedHeapIdx = idx
	sh.committedHeap[n] = nil
	sh.committedHeap = sh.committedHeap[:n]
	sh.fixCommittedHeapLocked(idx)
}

func (sh *budgetScopeShard) fixCommittedHeapLocked(idx int) {
	if !sh.siftDownCommittedHeapLocked(idx) {
		sh.siftUpCommittedHeapLocked(idx)
	}
}

func (sh *budgetScopeShard) siftUpCommittedHeapLocked(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if sh.committedHeap[parent].committed[0].occurredAtMicros <= sh.committedHeap[i].committed[0].occurredAtMicros {
			break
		}
		sh.committedHeap[parent], sh.committedHeap[i] = sh.committedHeap[i], sh.committedHeap[parent]
		sh.committedHeap[parent].committedHeapIdx = parent
		sh.committedHeap[i].committedHeapIdx = i
		i = parent
	}
}

func (sh *budgetScopeShard) siftDownCommittedHeapLocked(i int) bool {
	start := i
	n := len(sh.committedHeap)
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && sh.committedHeap[right].committed[0].occurredAtMicros < sh.committedHeap[left].committed[0].occurredAtMicros {
			smallest = right
		}
		if sh.committedHeap[i].committed[0].occurredAtMicros <= sh.committedHeap[smallest].committed[0].occurredAtMicros {
			break
		}
		sh.committedHeap[i], sh.committedHeap[smallest] = sh.committedHeap[smallest], sh.committedHeap[i]
		sh.committedHeap[i].committedHeapIdx = i
		sh.committedHeap[smallest].committedHeapIdx = smallest
		i = smallest
	}
	return i > start
}

func (sh *budgetScopeShard) pruneDormantCommittedLocked(nowMicros int64, budget int) {
	pruned := 0
	for pruned < budget && len(sh.committedHeap) > 0 {
		sc := sh.committedHeap[0]
		if !sqlSnapshotCoversMicros(sc.committed[0].occurredAtMicros, nowMicros) {
			break
		}
		for pruned < budget && len(sc.committed) > 0 && sqlSnapshotCoversMicros(sc.committed[0].occurredAtMicros, nowMicros) {
			sc.popCommittedMin()
			pruned++
		}
		if len(sc.committed) == 0 {
			if cap(sc.committed) > 64 {
				sc.committed = nil
			}
			sh.removeCommittedHeapAtLocked(0)
			if sc.empty() {
				sh.releasePendingScopeLocked(sc.key, sc)
			}
			continue
		}
		sh.fixCommittedHeapLocked(0)
	}
}

func (sh *budgetScopeShard) recordPending(key budgetScopeKey, entry pendingEntry, nowMicros int64) uint64 {
	sh.mu.Lock()
	sh.nextSpendID++
	id := sh.nextSpendID
	if sh.pending == nil {
		sh.pending = map[budgetScopeKey]*pendingScope{}
	}
	sc := sh.pending[key]
	if sc == nil {
		sc = sh.acquirePendingScopeLocked(key)
		sh.pending[key] = sc
	} else {
		sc.pruneCommitted(nowMicros)
		sh.syncCommittedHeapLocked(sc)
	}
	sc.addUncommitted(id, entry)
	if len(sh.committedHeap) > 0 {
		sh.pruneDormantCommittedLocked(nowMicros, maxDormantCommittedPrune)
	}
	if e := sh.cache.entries[key]; e != nil {
		e.addDelta(entry.dayKey, entry.monthKey, entry.usd, entry.tokens)
	}
	for _, r := range sh.refreshing[key] {
		r.addAmount(entry.dayKey, entry.monthKey, entry.usd, entry.tokens)
	}
	sh.mu.Unlock()
	return id
}

func (sh *budgetScopeShard) finishPending(key budgetScopeKey, id uint64, committed bool, doneAtMicros int64) {
	sh.mu.Lock()
	sc := sh.pending[key]
	if sc == nil {
		if len(sh.committedHeap) > 0 {
			sh.pruneDormantCommittedLocked(doneAtMicros, maxDormantCommittedPrune)
		}
		sh.mu.Unlock()
		return
	}
	entry, ok := sc.takeUncommitted(id)
	if !ok {
		if len(sh.committedHeap) > 0 {
			sh.pruneDormantCommittedLocked(doneAtMicros, maxDormantCommittedPrune)
		}
		sh.mu.Unlock()
		return
	}
	if committed && !sqlSnapshotCoversMicros(entry.occurredAtMicros, doneAtMicros) {
		sc.pushCommitted(entry)
		sh.syncCommittedHeapLocked(sc)
	}
	if sc.empty() {
		sh.releasePendingScopeLocked(key, sc)
	}
	if len(sh.committedHeap) > 0 {
		sh.pruneDormantCommittedLocked(doneAtMicros, maxDormantCommittedPrune)
	}
	sh.mu.Unlock()
}

func (sh *budgetScopeShard) recordSpend(key budgetScopeKey, occurredAtMicros, dayKey, monthKey int64, usd float64, tokens int64) {
	sh.mu.Lock()
	if e := sh.cache.entries[key]; e != nil {
		e.addDelta(dayKey, monthKey, usd, tokens)
	}
	for _, r := range sh.refreshing[key] {
		r.add(occurredAtMicros, dayKey, monthKey, usd, tokens)
	}
	sh.mu.Unlock()
}

func (sh *budgetScopeShard) snapshotPendingForRefreshLocked(key budgetScopeKey, tracker *budgetRefreshDelta) {
	if sc := sh.pending[key]; sc != nil {
		sc.pruneCommitted(tracker.cutoffMicros)
		sh.syncCommittedHeapLocked(sc)
		for i := range sc.committed {
			ps := sc.committed[i]
			tracker.addAmount(ps.dayKey, ps.monthKey, ps.usd, ps.tokens)
		}
		if sc.hasSingle {
			tracker.addAmount(sc.singleEntry.dayKey, sc.singleEntry.monthKey, sc.singleEntry.usd, sc.singleEntry.tokens)
		}
		for _, ps := range sc.uncommitted {
			tracker.addAmount(ps.dayKey, ps.monthKey, ps.usd, ps.tokens)
		}
		if sc.empty() {
			sh.releasePendingScopeLocked(key, sc)
		}
	}
	if len(sh.committedHeap) > 0 {
		sh.pruneDormantCommittedLocked(tracker.cutoffMicros, maxDormantCommittedPrune)
	}
}

type budgetScopeTable struct {
	seedTenant  maphash.Seed
	seedScope   maphash.Seed
	maxEntries  int
	total       atomic.Int64
	evictCursor atomic.Uint64
	_           [88]byte
	shards      [budgetGuardShards]budgetScopeShard
}

func (t *budgetScopeTable) capacity() int {
	if t.maxEntries > 0 {
		return t.maxEntries
	}
	return maxBudgetCacheEntries
}

func fnv1aString(h uint64, s string) uint64 {
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func (t *budgetScopeTable) shardIndex(key budgetScopeKey) uint64 {
	if t.seedTenant != (maphash.Seed{}) {
		h := maphash.String(t.seedTenant, key.tenantID) ^ maphash.String(t.seedScope, key.scopeID)
		return h & (budgetGuardShards - 1)
	}
	h := fnv1aString(14695981039346656037, key.tenantID)
	h = fnv1aString(h^0xff, key.scopeID)
	return h & (budgetGuardShards - 1)
}

func (t *budgetScopeTable) lookup(sh *budgetScopeShard, key budgetScopeKey, now time.Time, dayKey, monthKey int64, needMonthly bool, ttl time.Duration) (BudgetLimit, BudgetWindowUsage, bool) {
	sh.mu.Lock()
	if len(sh.committedHeap) > 0 {
		sh.pruneDormantCommittedLocked(now.UnixMicro(), maxDormantCommittedPrune)
	}
	if e := sh.cache.entries[key]; e != nil && e.dayKey == dayKey && e.monthKey == monthKey && (!needMonthly || e.hasMonthly) && now.Sub(e.fetchedAt) < ttl {
		sh.cache.moveToFront(e)
		lim, usage := e.limit, e.effectiveUsage()
		sh.mu.Unlock()
		return lim, usage, true
	}
	sh.mu.Unlock()
	return BudgetLimit{}, BudgetWindowUsage{}, false
}

func (t *budgetScopeTable) tryReserveSlot() bool {
	limit := int64(t.capacity())
	for {
		cur := t.total.Load()
		if cur >= limit {
			return false
		}
		if t.total.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (t *budgetScopeTable) evictOneFromOtherShard(skipIdx uint64, now time.Time, dayKey, monthKey int64, ttl time.Duration) bool {
	start := t.evictCursor.Add(1)
	for offset := range uint64(budgetGuardShards) {
		idx := (start + offset) & (budgetGuardShards - 1)
		if idx == skipIdx {
			continue
		}
		other := &t.shards[idx]
		other.mu.Lock()
		evicted := other.cache.evictForSpace(now, dayKey, monthKey, ttl, maxExpiredEvictProbe)
		if evicted > 1 {
			t.total.Add(-int64(evicted - 1))
		}
		other.mu.Unlock()
		if evicted > 0 {
			return true
		}
	}
	return false
}

func (t *budgetScopeTable) storeEntry(
	shardIdx uint64,
	key budgetScopeKey,
	fetchedAt time.Time,
	dayKey, monthKey int64,
	hasMonthly bool,
	lim BudgetLimit,
	usage BudgetWindowUsage,
	tracker *budgetRefreshDelta,
	ttl time.Duration,
) BudgetWindowUsage {
	sh := &t.shards[shardIdx]
	sh.mu.Lock()
	for {
		if existing := sh.cache.entries[key]; existing != nil {
			if !hasMonthly && existing.hasMonthly && existing.dayKey == dayKey && existing.monthKey == monthKey && fetchedAt.Sub(existing.fetchedAt) < ttl {
				sh.cache.moveToFront(existing)
				effective := existing.effectiveUsage()
				removeRefreshDelta(sh.refreshing, key, tracker)
				sh.mu.Unlock()
				return effective
			}
			existing.applyRefresh(fetchedAt, dayKey, monthKey, hasMonthly, lim, usage, tracker)
			sh.cache.moveToFront(existing)
			effective := existing.effectiveUsage()
			removeRefreshDelta(sh.refreshing, key, tracker)
			sh.mu.Unlock()
			return effective
		}

		reserved := t.tryReserveSlot()
		if !reserved {
			if evicted := sh.cache.evictForSpace(fetchedAt, dayKey, monthKey, ttl, maxExpiredEvictProbe); evicted > 0 {
				if evicted > 1 {
					t.total.Add(-int64(evicted - 1))
				}
				reserved = true
			}
		}

		if reserved {
			entry := &budgetCacheEntry{key: key}
			entry.applyRefresh(fetchedAt, dayKey, monthKey, hasMonthly, lim, usage, tracker)
			sh.cache.insertFront(entry)
			effective := entry.effectiveUsage()
			removeRefreshDelta(sh.refreshing, key, tracker)
			sh.mu.Unlock()
			return effective
		}

		sh.mu.Unlock()
		claimedFromOther := t.evictOneFromOtherShard(shardIdx, fetchedAt, dayKey, monthKey, ttl)
		sh.mu.Lock()
		if claimedFromOther {
			if existing := sh.cache.entries[key]; existing != nil {
				t.total.Add(-1)
				if !hasMonthly && existing.hasMonthly && existing.dayKey == dayKey && existing.monthKey == monthKey && fetchedAt.Sub(existing.fetchedAt) < ttl {
					sh.cache.moveToFront(existing)
					effective := existing.effectiveUsage()
					removeRefreshDelta(sh.refreshing, key, tracker)
					sh.mu.Unlock()
					return effective
				}
				existing.applyRefresh(fetchedAt, dayKey, monthKey, hasMonthly, lim, usage, tracker)
				sh.cache.moveToFront(existing)
				effective := existing.effectiveUsage()
				removeRefreshDelta(sh.refreshing, key, tracker)
				sh.mu.Unlock()
				return effective
			}
			entry := &budgetCacheEntry{key: key}
			entry.applyRefresh(fetchedAt, dayKey, monthKey, hasMonthly, lim, usage, tracker)
			sh.cache.insertFront(entry)
			effective := entry.effectiveUsage()
			removeRefreshDelta(sh.refreshing, key, tracker)
			sh.mu.Unlock()
			return effective
		}
		sh.mu.Unlock()
		runtime.Gosched()
		sh.mu.Lock()
	}
}

type inflightShard struct {
	mu     sync.Mutex
	counts map[string]int32
	_      [112]byte
}

type BudgetGuard struct {
	store        BudgetStore
	clock        clock.Clock
	cacheTTL     time.Duration
	inflightSeed maphash.Seed
	_            [88]byte
	inflight     [budgetGuardShards]inflightShard
	proj         budgetScopeTable
	vk           budgetScopeTable
}

func NewBudgetGuard(store BudgetStore, clk clock.Clock) *BudgetGuard {
	return &BudgetGuard{
		store:        store,
		clock:        clk,
		cacheTTL:     defaultBudgetCacheTTL,
		inflightSeed: maphash.MakeSeed(),
		proj: budgetScopeTable{
			seedTenant: maphash.MakeSeed(),
			seedScope:  maphash.MakeSeed(),
			maxEntries: maxBudgetCacheEntries,
		},
		vk: budgetScopeTable{
			seedTenant: maphash.MakeSeed(),
			seedScope:  maphash.MakeSeed(),
			maxEntries: maxBudgetCacheEntries,
		},
	}
}

func (g *BudgetGuard) now() time.Time {
	if g.clock != nil {
		return g.clock.Now().UTC()
	}
	return time.Now().UTC()
}

func (g *BudgetGuard) ttl() time.Duration {
	if g.cacheTTL > 0 {
		return g.cacheTTL
	}
	return defaultBudgetCacheTTL
}

func (g *BudgetGuard) inflightShardFor(vkID string) *inflightShard {
	var h uint64
	if g.inflightSeed != (maphash.Seed{}) {
		h = maphash.String(g.inflightSeed, vkID)
	} else {
		h = fnv1aString(14695981039346656037, vkID)
	}
	return &g.inflight[h&(budgetGuardShards-1)]
}

func utcBudgetWindowKeys(now time.Time) (dayKey, monthKey int64) {
	y, m, d := now.UTC().Date()
	monthKey = int64(y)*100 + int64(m)
	dayKey = monthKey*100 + int64(d)
	return dayKey, monthKey
}

func utcBudgetWindowStarts(now time.Time) (dayStart, monthStart time.Time) {
	y, m, d := now.UTC().Date()
	dayStart = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	monthStart = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	return dayStart, monthStart
}

func budgetFlightKey(key budgetScopeKey, dayKey, monthKey int64, needMonthly bool) string {
	var buf [96]byte
	b := buf[:0]
	if needMonthly {
		b = append(b, 'M', '|')
	} else {
		b = append(b, 'D', '|')
	}
	b = strconv.AppendInt(b, dayKey, 10)
	b = append(b, '|')
	b = strconv.AppendInt(b, monthKey, 10)
	b = append(b, '|')
	b = strconv.AppendInt(b, int64(len(key.tenantID)), 10)
	b = append(b, ':')
	b = append(b, key.tenantID...)
	b = append(b, ':')
	b = append(b, key.scopeID...)
	return string(b)
}

const budgetWarnThresholdRatio = 0.80

func budgetNearThreshold(limit BudgetLimit, usage BudgetWindowUsage) bool {
	if limit.BudgetUSDDaily != nil && *limit.BudgetUSDDaily > 0 && usage.USDDaily >= *limit.BudgetUSDDaily*budgetWarnThresholdRatio {
		return true
	}
	if limit.BudgetUSDMonthly != nil && *limit.BudgetUSDMonthly > 0 && usage.USDMonthly >= *limit.BudgetUSDMonthly*budgetWarnThresholdRatio {
		return true
	}
	if limit.BudgetTokensDaily != nil && *limit.BudgetTokensDaily > 0 && float64(usage.TokensDaily) >= float64(*limit.BudgetTokensDaily)*budgetWarnThresholdRatio {
		return true
	}
	return false
}

func budgetExceeded(limit BudgetLimit, usage BudgetWindowUsage) bool {
	if limit.BudgetUSDDaily != nil && *limit.BudgetUSDDaily > 0 && usage.USDDaily >= *limit.BudgetUSDDaily {
		return true
	}
	if limit.BudgetUSDMonthly != nil && *limit.BudgetUSDMonthly > 0 && usage.USDMonthly >= *limit.BudgetUSDMonthly {
		return true
	}
	if limit.BudgetTokensDaily != nil && *limit.BudgetTokensDaily > 0 && usage.TokensDaily >= *limit.BudgetTokensDaily {
		return true
	}
	return false
}

func (g *BudgetGuard) CheckAndAcquire(ctx context.Context, mc ModelCaller) (BudgetDecision, error) {
	if g == nil {
		return BudgetDecision{Allowed: true, Release: noopRelease}, nil
	}
	if err := ctx.Err(); err != nil {
		return BudgetDecision{Release: noopRelease}, err
	}
	now := g.now()
	dayKey, monthKey := utcBudgetWindowKeys(now)

	var thresholdWarning bool
	var thresholdScope string
	vkLimit := BudgetLimit{
		BudgetUSDDaily:    mc.BudgetUSDDaily,
		BudgetUSDMonthly:  mc.BudgetUSDMonthly,
		BudgetTokensDaily: mc.BudgetTokensDaily,
	}
	if mc.VirtualKeyID != "" && vkLimit.hasSpendLimit() && g.store != nil {
		needMonthly := vkLimit.BudgetUSDMonthly != nil && *vkLimit.BudgetUSDMonthly > 0
		usage, err := g.getVirtualKeyUsage(ctx, mc.TenantID, mc.VirtualKeyID, now, dayKey, monthKey, needMonthly)
		if err != nil {
			return BudgetDecision{Release: noopRelease}, err
		}
		if budgetExceeded(vkLimit, usage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "virtual_key_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "model API key budget exceeded",
				Release:    noopRelease,
			}, nil
		}
		if budgetNearThreshold(vkLimit, usage) {
			thresholdWarning = true
			thresholdScope = "virtual_key"
		}
	}

	if mc.TenantID != "" && mc.ProjectID != "" && g.store != nil {
		projLimit, projUsage, err := g.getProjectBudgetAndUsage(ctx, mc.TenantID, mc.ProjectID, now, dayKey, monthKey)
		if err != nil {
			return BudgetDecision{Release: noopRelease}, err
		}
		if projLimit.hasSpendLimit() && budgetExceeded(projLimit, projUsage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "project_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "project LLM budget exceeded",
				Release:    noopRelease,
			}, nil
		}
		if !thresholdWarning && projLimit.hasSpendLimit() && budgetNearThreshold(projLimit, projUsage) {
			thresholdWarning = true
			thresholdScope = "project"
		}
	}

	release := noopRelease
	if mc.VirtualKeyID != "" && mc.MaxConcurrency != nil && *mc.MaxConcurrency > 0 {
		if err := ctx.Err(); err != nil {
			return BudgetDecision{Release: noopRelease}, err
		}
		limit := *mc.MaxConcurrency
		sh := g.inflightShardFor(mc.VirtualKeyID)
		sh.mu.Lock()
		if err := ctx.Err(); err != nil {
			sh.mu.Unlock()
			return BudgetDecision{Release: noopRelease}, err
		}
		cur := sh.counts[mc.VirtualKeyID]
		if cur >= limit {
			sh.mu.Unlock()
			return BudgetDecision{
				Allowed:    false,
				Reason:     "concurrency_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeRateLimited,
				Message:    "model API key max concurrency exceeded",
				Release:    noopRelease,
			}, nil
		}
		if sh.counts == nil {
			sh.counts = map[string]int32{}
		}
		sh.counts[mc.VirtualKeyID] = cur + 1
		sh.mu.Unlock()
		released := false
		vkID := mc.VirtualKeyID
		release = func() {
			sh.mu.Lock()
			if released {
				sh.mu.Unlock()
				return
			}
			released = true
			if n := sh.counts[vkID]; n <= 1 {
				delete(sh.counts, vkID)
			} else {
				sh.counts[vkID] = n - 1
			}
			sh.mu.Unlock()
		}
	}

	return BudgetDecision{
		Allowed:          true,
		ThresholdWarning: thresholdWarning,
		ThresholdScope:   thresholdScope,
		Release:          release,
	}, nil
}

// external: PostgreSQL BudgetStore queries snapshot by occurred_at without row/event IDs, and upstream LLM tokens are already spent before DB persistence runs.
// Fail-closed contracts: (1) a concurrent DB commit and budget refresh may temporarily over-count a spend until the next cacheTTL (<=15s) refresh self-heals, and
// (2) finish(false) releases the pending tracker while intentionally retaining the cached/refresh delta for the current TTL because upstream spend already occurred.
func (g *BudgetGuard) BeginPendingSpend(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64) func(committed bool) {
	if g == nil || (usd <= 0 && tokens <= 0) || tenantID == "" {
		return noopFinishPending
	}
	hasProj := projectID != ""
	hasVK := virtualKeyID != ""
	if !hasProj && !hasVK {
		return noopFinishPending
	}

	now := g.now()
	if occurredAt.IsZero() {
		occurredAt = now
	} else {
		occurredAt = occurredAt.UTC()
	}
	dayKey, monthKey := utcBudgetWindowKeys(occurredAt)
	nowMicros := now.UnixMicro()
	entry := pendingEntry{
		occurredAtMicros: occurredAt.UnixMicro(),
		usd:              usd,
		tokens:           tokens,
		dayKey:           dayKey,
		monthKey:         monthKey,
	}

	var pKey, vkKey budgetScopeKey
	var pShard, vkShard *budgetScopeShard
	var pID, vkID uint64
	if hasProj {
		pKey = budgetScopeKey{tenantID: tenantID, scopeID: projectID}
		pShard = &g.proj.shards[g.proj.shardIndex(pKey)]
		pID = pShard.recordPending(pKey, entry, nowMicros)
	}
	if hasVK {
		vkKey = budgetScopeKey{tenantID: tenantID, scopeID: virtualKeyID}
		vkShard = &g.vk.shards[g.vk.shardIndex(vkKey)]
		vkID = vkShard.recordPending(vkKey, entry, nowMicros)
	}

	var finishMu sync.Mutex
	finished := false
	return func(committed bool) {
		finishMu.Lock()
		if finished {
			finishMu.Unlock()
			return
		}
		finished = true
		doneAtMicros := g.now().UnixMicro()
		if pShard != nil {
			pShard.finishPending(pKey, pID, committed, doneAtMicros)
		}
		if vkShard != nil {
			vkShard.finishPending(vkKey, vkID, committed, doneAtMicros)
		}
		finishMu.Unlock()
	}
}

func (g *BudgetGuard) RecordSpend(tenantID, projectID, virtualKeyID string, usd float64, tokens int64) {
	if g == nil || (usd <= 0 && tokens <= 0) {
		return
	}
	g.RecordSpendAt(tenantID, projectID, virtualKeyID, g.now(), usd, tokens)
}

func (g *BudgetGuard) RecordSpendAt(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64) {
	if g == nil || (usd <= 0 && tokens <= 0) || tenantID == "" {
		return
	}
	if occurredAt.IsZero() {
		occurredAt = g.now()
	} else {
		occurredAt = occurredAt.UTC()
	}
	dayKey, monthKey := utcBudgetWindowKeys(occurredAt)
	occurredAtMicros := occurredAt.UnixMicro()
	if projectID != "" {
		pKey := budgetScopeKey{tenantID: tenantID, scopeID: projectID}
		g.proj.shards[g.proj.shardIndex(pKey)].recordSpend(pKey, occurredAtMicros, dayKey, monthKey, usd, tokens)
	}
	if virtualKeyID != "" {
		vkKey := budgetScopeKey{tenantID: tenantID, scopeID: virtualKeyID}
		g.vk.shards[g.vk.shardIndex(vkKey)].recordSpend(vkKey, occurredAtMicros, dayKey, monthKey, usd, tokens)
	}
}

type projectBudgetResult struct {
	limit BudgetLimit
	usage BudgetWindowUsage
}

func (g *BudgetGuard) loadBudgetEntry(
	ctx context.Context,
	table *budgetScopeTable,
	shardIdx uint64,
	key budgetScopeKey,
	dayKey, monthKey int64,
	needMonthly bool,
	hasMonthly bool,
	fetch func(ctx context.Context, cutoff time.Time) (BudgetLimit, BudgetWindowUsage, error),
) (BudgetLimit, BudgetWindowUsage, error) {
	sh := &table.shards[shardIdx]
	ttl := g.ttl()
	flightKey := budgetFlightKey(key, dayKey, monthKey, needMonthly)
	ch := sh.flight.DoChan(flightKey, func() (any, error) {
		sh.mu.Lock()
		cutoff := g.now()
		if e := sh.cache.entries[key]; e != nil && e.dayKey == dayKey && e.monthKey == monthKey && (!needMonthly || e.hasMonthly) && cutoff.Sub(e.fetchedAt) < ttl {
			sh.cache.moveToFront(e)
			res := projectBudgetResult{limit: e.limit, usage: e.effectiveUsage()}
			sh.mu.Unlock()
			return res, nil
		}
		tracker := &budgetRefreshDelta{
			dayKey:       dayKey,
			monthKey:     monthKey,
			cutoffMicros: cutoff.UnixMicro(),
		}
		sh.snapshotPendingForRefreshLocked(key, tracker)
		if sh.refreshing == nil {
			sh.refreshing = map[budgetScopeKey][]*budgetRefreshDelta{}
		}
		sh.refreshing[key] = append(sh.refreshing[key], tracker)
		sh.mu.Unlock()
		removed := false
		defer func() {
			if !removed {
				sh.mu.Lock()
				removeRefreshDelta(sh.refreshing, key, tracker)
				sh.mu.Unlock()
			}
		}()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budgetFetchTimeout)
		defer cancel()
		lim, usage, err := fetch(fetchCtx, cutoff)
		if err != nil {
			return nil, err
		}
		fetchedAt := g.now()
		effective := table.storeEntry(shardIdx, key, fetchedAt, dayKey, monthKey, hasMonthly, lim, usage, tracker, ttl)
		removed = true
		return projectBudgetResult{limit: lim, usage: effective}, nil
	})
	select {
	case <-ctx.Done():
		return BudgetLimit{}, BudgetWindowUsage{}, ctx.Err()
	case r := <-ch:
		if err := ctx.Err(); err != nil {
			return BudgetLimit{}, BudgetWindowUsage{}, err
		}
		if r.Err != nil {
			return BudgetLimit{}, BudgetWindowUsage{}, r.Err
		}
		res := r.Val.(projectBudgetResult)
		return res.limit, res.usage, nil
	}
}

func (g *BudgetGuard) getProjectBudgetAndUsage(ctx context.Context, tenantID, projectID string, now time.Time, dayKey, monthKey int64) (BudgetLimit, BudgetWindowUsage, error) {
	key := budgetScopeKey{tenantID: tenantID, scopeID: projectID}
	shardIdx := g.proj.shardIndex(key)
	if lim, usage, hit := g.proj.lookup(&g.proj.shards[shardIdx], key, now, dayKey, monthKey, false, g.ttl()); hit {
		return lim, usage, nil
	}
	dayStart, monthStart := utcBudgetWindowStarts(now)
	return g.loadBudgetEntry(ctx, &g.proj, shardIdx, key, dayKey, monthKey, false, true,
		func(fetchCtx context.Context, cutoff time.Time) (BudgetLimit, BudgetWindowUsage, error) {
			return g.store.GetProjectBudgetAndUsage(fetchCtx, tenantID, projectID, dayStart, monthStart, cutoff)
		})
}

func (g *BudgetGuard) getVirtualKeyUsage(ctx context.Context, tenantID, virtualKeyID string, now time.Time, dayKey, monthKey int64, needMonthly bool) (BudgetWindowUsage, error) {
	key := budgetScopeKey{tenantID: tenantID, scopeID: virtualKeyID}
	shardIdx := g.vk.shardIndex(key)
	if _, usage, hit := g.vk.lookup(&g.vk.shards[shardIdx], key, now, dayKey, monthKey, needMonthly, g.ttl()); hit {
		return usage, nil
	}
	dayStart, monthStart := utcBudgetWindowStarts(now)
	queryMonthStart := monthStart
	hasMonthly := true
	if !needMonthly && dayStart.After(monthStart) {
		queryMonthStart = dayStart
		hasMonthly = false
	}
	_, usage, err := g.loadBudgetEntry(ctx, &g.vk, shardIdx, key, dayKey, monthKey, needMonthly, hasMonthly,
		func(fetchCtx context.Context, cutoff time.Time) (BudgetLimit, BudgetWindowUsage, error) {
			u, err := g.store.GetVirtualKeyUsageWindow(fetchCtx, tenantID, virtualKeyID, dayStart, queryMonthStart, cutoff)
			return BudgetLimit{}, u, err
		})
	return usage, err
}
