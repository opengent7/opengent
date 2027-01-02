package cache

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	memoryShardCount                  = 64
	memorySweepInterval               = time.Second
	memoryShardSweepBudget            = 128
	memoryShardSweepContinueMinRemove = 16
	memoryShardEmergencySweepCap      = 2048
	memoryEmptySweepNano              = math.MinInt64
)

type cachePaddedInt32 struct {
	v atomic.Int32
	_ [124]byte
}

type cachePaddedUint32 struct {
	v atomic.Uint32
	_ [124]byte
}

type cachePaddedInt64 struct {
	v atomic.Int64
	_ [120]byte
}

type Memory struct {
	now    func() time.Time
	_      [120]byte
	shards [memoryShardCount]memoryShard

	nonEmptyShards        cachePaddedInt32
	sweepCursor           cachePaddedUint32
	coldSweepBlockedUntil cachePaddedInt64
	coldSweepDryStreak    cachePaddedInt32
	coldSweepActive       cachePaddedInt32
}

type memoryShard struct {
	mu             sync.RWMutex
	items          map[string]item
	lastSweep      time.Time
	emergencySweep int
	nextSweepNano  atomic.Int64
	hasSwept       bool
	_              [55]byte
}

type item struct {
	value   string
	expires time.Time
}

func NewMemory() *Memory {
	m := &Memory{now: time.Now}
	m.coldSweepBlockedUntil.v.Store(memoryEmptySweepNano)
	for i := range m.shards {
		m.shards[i].nextSweepNano.Store(memoryEmptySweepNano)
	}
	return m
}

func (m *Memory) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Memory) shard(key string) *memoryShard {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := range len(key) {
		h ^= uint64(key[i])
		h *= prime64
	}
	return &m.shards[h&(memoryShardCount-1)]
}

func encodeCacheSweepNano(ns int64) int64 {
	if ns == memoryEmptySweepNano {
		return memoryEmptySweepNano + 1
	}
	return ns
}

func cacheNextSweepDueNano(now time.Time) int64 {
	return encodeCacheSweepNano(now.Add(memorySweepInterval).UnixNano())
}

func cacheDueNowSweepNano(now time.Time) int64 {
	return encodeCacheSweepNano(now.UnixNano())
}

func cacheIsWithinCooldown(nowNano, untilNano int64) bool {
	const intervalNano = int64(memorySweepInterval)
	if untilNano == memoryEmptySweepNano || nowNano >= untilNano {
		return false
	}
	if untilNano < math.MinInt64+intervalNano {
		return true
	}
	return nowNano >= untilNano-intervalNano
}

func cacheIsShardSweepDue(nowNano, nextNano int64) bool {
	if nextNano == memoryEmptySweepNano {
		return false
	}
	if nowNano >= nextNano {
		return true
	}
	return !cacheIsWithinCooldown(nowNano, nextNano)
}

func (m *Memory) liveLocked(s *memoryShard, key string, now time.Time) (item, bool) {
	it, ok := s.items[key]
	if ok && !now.Before(it.expires) {
		delete(s.items, key)
		if len(s.items) == 0 {
			s.nextSweepNano.Store(memoryEmptySweepNano)
			m.nonEmptyShards.v.Add(-1)
		}
		return item{}, false
	}
	return it, ok
}

func (s *memoryShard) shouldSweepLocked(now time.Time) bool {
	if len(s.items) == 0 {
		return false
	}
	emergencyAt := max(s.emergencySweep, memoryShardEmergencySweepCap)
	if s.hasSwept && now.Before(s.lastSweep) {
		s.lastSweep = now
		s.nextSweepNano.Store(cacheNextSweepDueNano(now))
		return len(s.items) >= emergencyAt
	}
	return !s.hasSwept || now.Sub(s.lastSweep) >= memorySweepInterval || len(s.items) >= emergencyAt
}

func (s *memoryShard) maybeSweepLocked(now time.Time) int {
	if !s.shouldSweepLocked(now) {
		return 0
	}
	return s.sweepStepLocked(now)
}

func (s *memoryShard) sweepStepLocked(now time.Time) int {
	inspected, removed := s.sweepBoundedLocked(now, memoryShardSweepBudget)
	if len(s.items) == 0 {
		s.lastSweep = now
		s.hasSwept = true
		s.emergencySweep = memoryShardEmergencySweepCap
		s.nextSweepNano.Store(memoryEmptySweepNano)
		return removed
	}
	if inspected < memoryShardSweepBudget || removed < memoryShardSweepContinueMinRemove {
		s.lastSweep = now
		s.hasSwept = true
		if len(s.items) >= memoryShardEmergencySweepCap {
			s.emergencySweep = len(s.items) + memoryShardEmergencySweepCap
		} else {
			s.emergencySweep = memoryShardEmergencySweepCap
		}
		s.nextSweepNano.Store(cacheNextSweepDueNano(now))
	} else {
		s.nextSweepNano.Store(cacheDueNowSweepNano(now))
	}
	return removed
}

func (s *memoryShard) sweepBoundedLocked(now time.Time, budget int) (inspected, removed int) {
	for k, it := range s.items {
		inspected++
		if !now.Before(it.expires) {
			delete(s.items, k)
			removed++
		}
		if inspected >= budget {
			break
		}
	}
	return inspected, removed
}

func (m *Memory) maybeSweepColdShard(now time.Time) {
	if m.nonEmptyShards.v.Load() < 2 {
		return
	}
	nowNano := now.UnixNano()
	if cacheIsWithinCooldown(nowNano, m.coldSweepBlockedUntil.v.Load()) {
		return
	}
	if m.coldSweepActive.v.Load() != 0 || !m.coldSweepActive.v.CompareAndSwap(0, 1) {
		return
	}
	defer m.coldSweepActive.v.Store(0)

	if cacheIsWithinCooldown(nowNano, m.coldSweepBlockedUntil.v.Load()) {
		return
	}

	start := m.sweepCursor.v.Load()
	var (
		checked       uint32
		skippedLocked bool
	)
	for checked < memoryShardCount {
		idx := (start + checked) & (memoryShardCount - 1)
		checked++
		c := &m.shards[idx]
		next := c.nextSweepNano.Load()
		if !cacheIsShardSweepDue(nowNano, next) {
			continue
		}
		if !c.mu.TryLock() {
			skippedLocked = true
			continue
		}
		if len(c.items) == 0 {
			c.nextSweepNano.Store(memoryEmptySweepNano)
			c.mu.Unlock()
			continue
		}
		if !c.shouldSweepLocked(now) {
			if c.nextSweepNano.Load() == next {
				c.nextSweepNano.Store(cacheNextSweepDueNano(now))
			}
			c.mu.Unlock()
			continue
		}
		removed := c.sweepStepLocked(now)
		if len(c.items) == 0 {
			m.nonEmptyShards.v.Add(-1)
		}
		c.mu.Unlock()

		m.sweepCursor.v.Store(idx + 1)
		if removed > 0 {
			m.coldSweepDryStreak.v.Store(0)
			return
		}
		if m.coldSweepDryStreak.v.Add(1) >= memoryShardCount {
			m.coldSweepBlockedUntil.v.Store(cacheNextSweepDueNano(now))
			m.coldSweepDryStreak.v.Store(0)
		}
		return
	}

	m.sweepCursor.v.Store(start + checked)
	if !skippedLocked {
		m.coldSweepBlockedUntil.v.Store(cacheNextSweepDueNano(now))
		m.coldSweepDryStreak.v.Store(0)
	}
}

func (m *Memory) Get(_ context.Context, key string) (string, bool, error) {
	s := m.shard(key)
	s.mu.RLock()
	it, ok := s.items[key]
	if !ok {
		s.mu.RUnlock()
		return "", false, nil
	}
	now := m.currentTime()
	if !now.Before(it.expires) {
		s.mu.RUnlock()
		s.mu.Lock()
		if cur, exists := s.items[key]; exists && !m.currentTime().Before(cur.expires) {
			delete(s.items, key)
			if len(s.items) == 0 {
				s.nextSweepNano.Store(memoryEmptySweepNano)
				m.nonEmptyShards.v.Add(-1)
			}
		}
		s.mu.Unlock()
		return "", false, nil
	}
	val := it.value
	s.mu.RUnlock()
	return val, true, nil
}

func (m *Memory) Set(_ context.Context, key, value string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	s := m.shard(key)
	s.mu.Lock()
	now := m.currentTime()
	wasEmpty := len(s.items) == 0
	if s.items == nil {
		s.items = make(map[string]item)
		s.lastSweep = now
		s.hasSwept = true
		s.emergencySweep = memoryShardEmergencySweepCap
	} else if wasEmpty {
		s.lastSweep = now
		s.hasSwept = true
		s.emergencySweep = memoryShardEmergencySweepCap
	} else {
		s.maybeSweepLocked(now)
	}
	s.items[key] = item{value: value, expires: now.Add(ttl)}
	if wasEmpty {
		s.nextSweepNano.Store(cacheNextSweepDueNano(now))
		m.nonEmptyShards.v.Add(1)
	} else if s.nextSweepNano.Load() == memoryEmptySweepNano {
		s.nextSweepNano.Store(cacheNextSweepDueNano(now))
	}
	s.mu.Unlock()
	m.maybeSweepColdShard(now)
	return nil
}

func (m *Memory) CompareAndExpire(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := m.currentTime()
	it, ok := m.liveLocked(s, key, now)
	if !ok || it.value != value {
		return false, nil
	}
	s.items[key] = item{value: value, expires: now.Add(ttl)}
	return true, nil
}

func (m *Memory) CompareAndDelete(_ context.Context, key, value string) (bool, error) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := m.currentTime()
	it, ok := m.liveLocked(s, key, now)
	if !ok || it.value != value {
		return false, nil
	}
	delete(s.items, key)
	if len(s.items) == 0 {
		s.nextSweepNano.Store(memoryEmptySweepNano)
		m.nonEmptyShards.v.Add(-1)
	}
	return true, nil
}

func (m *Memory) Close() error { return nil }
