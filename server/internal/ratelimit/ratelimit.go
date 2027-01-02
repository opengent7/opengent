package ratelimit

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	memoryShardCount             = 64
	sweepThreshold               = 10000
	sweepInterval                = time.Second
	emergencySweepThreshold      = 100000
	shardSweepThreshold          = sweepThreshold/memoryShardCount + 1
	shardEmergencySweepThreshold = emergencySweepThreshold/memoryShardCount + 1
	shardSweepBudget             = 128
	shardSweepContinueMinRemoved = 16
	emptySweepNano               = math.MinInt64
)

type Limiter interface {
	Allow(key string) (bool, time.Duration)
	AllowN(key string, cost int) (bool, time.Duration)
	Blocked(key string) (bool, time.Duration)
	Reset(key string)
}

type window struct {
	start time.Time
	count int
}

type memoryShard struct {
	mu             sync.RWMutex
	windows        map[string]window
	lastSweep      time.Time
	emergencySweep int
	nextSweepNano  atomic.Int64
	_              [56]byte
}

type paddedInt32 struct {
	v atomic.Int32
	_ [124]byte
}

type paddedUint32 struct {
	v atomic.Uint32
	_ [124]byte
}

type paddedInt64 struct {
	v atomic.Int64
	_ [120]byte
}

type Memory struct {
	limit  int
	period time.Duration
	clock  clock.Clock
	_      [128]byte
	shards [memoryShardCount]memoryShard

	nonEmptyShards        paddedInt32
	sweepCursor           paddedUint32
	coldSweepBlockedUntil paddedInt64
	coldSweepDryStreak    paddedInt32
	coldSweepActive       paddedInt32
}

func NewMemory(limit int, period time.Duration, c clock.Clock) *Memory {
	if c == nil {
		c = clock.Real{}
	}
	m := &Memory{
		limit:  limit,
		period: period,
		clock:  c,
	}
	m.coldSweepBlockedUntil.v.Store(emptySweepNano)
	for i := range m.shards {
		m.shards[i].nextSweepNano.Store(emptySweepNano)
	}
	return m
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

func (m *Memory) Allow(key string) (bool, time.Duration) {
	return m.AllowN(key, 1)
}

func (m *Memory) AllowN(key string, cost int) (bool, time.Duration) {
	if cost <= 0 {
		cost = 1
	}
	now := m.clock.Now()
	s := m.shard(key)
	s.mu.Lock()
	wasEmpty := len(s.windows) == 0
	if s.windows == nil {
		s.windows = make(map[string]window)
		s.emergencySweep = shardEmergencySweepThreshold
	} else if len(s.windows) >= shardSweepThreshold ||
		(len(s.windows) > 0 && m.nonEmptyShards.v.Load() <= 1 && isShardSweepDue(now.UnixNano(), s.nextSweepNano.Load(), int64(effectiveSweepInterval(m.period)))) {
		s.maybeSweepLocked(now, m.period)
	}
	var (
		allowed bool
		retry   time.Duration
	)
	w, ok := s.windows[key]
	if !ok || now.Sub(w.start) >= m.period {
		if cost > m.limit {
			retry = m.period
		} else {
			s.windows[key] = window{start: now, count: cost}
			allowed = true
		}
	} else if w.count >= m.limit || cost > m.limit-w.count {
		retry = w.start.Add(m.period).Sub(now)
	} else {
		w.count += cost
		s.windows[key] = w
		allowed = true
	}
	m.syncShardPresenceLocked(s, wasEmpty, now)
	s.mu.Unlock()
	m.maybeSweepColdShard(now)
	return allowed, retry
}

func (m *Memory) syncShardPresenceLocked(s *memoryShard, wasEmpty bool, now time.Time) {
	nowEmpty := len(s.windows) == 0
	if wasEmpty && !nowEmpty {
		s.nextSweepNano.Store(nextSweepDueNano(now, m.period))
		m.nonEmptyShards.v.Add(1)
		return
	}
	if !wasEmpty && nowEmpty {
		s.nextSweepNano.Store(emptySweepNano)
		m.nonEmptyShards.v.Add(-1)
		return
	}
	if !nowEmpty && s.nextSweepNano.Load() == emptySweepNano {
		s.nextSweepNano.Store(nextSweepDueNano(now, m.period))
	}
}

func (m *Memory) Blocked(key string) (bool, time.Duration) {
	now := m.clock.Now()
	s := m.shard(key)
	s.mu.RLock()
	w, ok := s.windows[key]
	s.mu.RUnlock()
	if !ok || now.Sub(w.start) >= m.period || w.count < m.limit {
		return false, 0
	}
	return true, w.start.Add(m.period).Sub(now)
}

func (m *Memory) Reset(key string) {
	s := m.shard(key)
	s.mu.Lock()
	if len(s.windows) > 0 {
		if _, ok := s.windows[key]; ok {
			delete(s.windows, key)
			if len(s.windows) == 0 {
				s.nextSweepNano.Store(emptySweepNano)
				m.nonEmptyShards.v.Add(-1)
			}
		}
	}
	s.mu.Unlock()
}

func effectiveSweepInterval(period time.Duration) time.Duration {
	interval := sweepInterval
	if period > 0 && period < interval {
		interval = period
	}
	return interval
}

func encodeSweepNano(ns int64) int64 {
	if ns == emptySweepNano {
		return emptySweepNano + 1
	}
	return ns
}

func nextSweepDueNano(now time.Time, period time.Duration) int64 {
	return encodeSweepNano(now.Add(effectiveSweepInterval(period)).UnixNano())
}

func dueNowSweepNano(now time.Time) int64 {
	return encodeSweepNano(now.UnixNano())
}

func isWithinCooldown(nowNano, untilNano, intervalNano int64) bool {
	if untilNano == emptySweepNano || intervalNano <= 0 || nowNano >= untilNano {
		return false
	}
	if untilNano < math.MinInt64+intervalNano {
		return true
	}
	return nowNano >= untilNano-intervalNano
}

func isShardSweepDue(nowNano, nextNano, intervalNano int64) bool {
	if nextNano == emptySweepNano {
		return false
	}
	if nowNano >= nextNano {
		return true
	}
	return !isWithinCooldown(nowNano, nextNano, intervalNano)
}

func (m *Memory) maybeSweepColdShard(now time.Time) {
	if m.nonEmptyShards.v.Load() < 2 {
		return
	}
	nowNano := now.UnixNano()
	intervalNano := int64(effectiveSweepInterval(m.period))
	if isWithinCooldown(nowNano, m.coldSweepBlockedUntil.v.Load(), intervalNano) {
		return
	}
	if m.coldSweepActive.v.Load() != 0 || !m.coldSweepActive.v.CompareAndSwap(0, 1) {
		return
	}
	defer m.coldSweepActive.v.Store(0)

	if isWithinCooldown(nowNano, m.coldSweepBlockedUntil.v.Load(), intervalNano) {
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
		if !isShardSweepDue(nowNano, next, intervalNano) {
			continue
		}
		if !c.mu.TryLock() {
			skippedLocked = true
			continue
		}
		if len(c.windows) == 0 {
			c.nextSweepNano.Store(emptySweepNano)
			c.mu.Unlock()
			continue
		}
		if !c.shouldSweepLocked(now, m.period) {
			if c.nextSweepNano.Load() == next {
				c.nextSweepNano.Store(nextSweepDueNano(now, m.period))
			}
			c.mu.Unlock()
			continue
		}
		removed := c.sweepStepLocked(now, m.period)
		if len(c.windows) == 0 {
			m.nonEmptyShards.v.Add(-1)
		}
		c.mu.Unlock()

		m.sweepCursor.v.Store(idx + 1)
		if removed > 0 {
			m.coldSweepDryStreak.v.Store(0)
			return
		}
		if m.coldSweepDryStreak.v.Add(1) >= memoryShardCount {
			m.coldSweepBlockedUntil.v.Store(nextSweepDueNano(now, m.period))
			m.coldSweepDryStreak.v.Store(0)
		}
		return
	}

	m.sweepCursor.v.Store(start + checked)
	if !skippedLocked {
		m.coldSweepBlockedUntil.v.Store(nextSweepDueNano(now, m.period))
		m.coldSweepDryStreak.v.Store(0)
	}
}

func (s *memoryShard) shouldSweepLocked(now time.Time, period time.Duration) bool {
	interval := effectiveSweepInterval(period)
	emergencyAt := max(s.emergencySweep, shardEmergencySweepThreshold)
	if !s.lastSweep.IsZero() && now.Before(s.lastSweep) {
		s.lastSweep = now
		s.nextSweepNano.Store(nextSweepDueNano(now, period))
		return len(s.windows) >= emergencyAt
	}
	return s.lastSweep.IsZero() || now.Sub(s.lastSweep) >= interval || len(s.windows) >= emergencyAt
}

func (s *memoryShard) maybeSweepLocked(now time.Time, period time.Duration) int {
	if !s.shouldSweepLocked(now, period) {
		return 0
	}
	return s.sweepStepLocked(now, period)
}

func (s *memoryShard) sweepStepLocked(now time.Time, period time.Duration) int {
	inspected, removed := s.sweepBoundedLocked(now, period, shardSweepBudget)
	if len(s.windows) == 0 {
		s.lastSweep = now
		s.emergencySweep = shardEmergencySweepThreshold
		s.nextSweepNano.Store(emptySweepNano)
		return removed
	}
	if inspected < shardSweepBudget || removed < shardSweepContinueMinRemoved {
		s.lastSweep = now
		if len(s.windows) >= shardEmergencySweepThreshold {
			s.emergencySweep = len(s.windows) + shardSweepThreshold
		} else {
			s.emergencySweep = shardEmergencySweepThreshold
		}
		s.nextSweepNano.Store(nextSweepDueNano(now, period))
	} else {
		s.nextSweepNano.Store(dueNowSweepNano(now))
	}
	return removed
}

func (s *memoryShard) sweepBoundedLocked(now time.Time, period time.Duration, budget int) (inspected, removed int) {
	for k, w := range s.windows {
		inspected++
		if now.Sub(w.start) >= period {
			delete(s.windows, k)
			removed++
		}
		if inspected >= budget {
			break
		}
	}
	return inspected, removed
}

func (m *Memory) totalWindows() int {
	total := 0
	for i := range m.shards {
		m.shards[i].mu.RLock()
		total += len(m.shards[i].windows)
		m.shards[i].mu.RUnlock()
	}
	return total
}
