package ratelimit

import (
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
	_              [64]byte
}

type Memory struct {
	limit  int
	period time.Duration
	clock  clock.Clock
	shards [memoryShardCount]memoryShard

	totalCount            atomic.Int64
	sweepCursor           atomic.Uint32
	coldSweepBlockedUntil atomic.Int64
	coldSweepDryStreak    atomic.Int32
}

func NewMemory(limit int, period time.Duration, c clock.Clock) *Memory {
	if c == nil {
		c = clock.Real{}
	}
	return &Memory{
		limit:  limit,
		period: period,
		clock:  c,
	}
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
	if s.windows == nil {
		s.windows = make(map[string]window)
		s.emergencySweep = shardEmergencySweepThreshold
	} else if len(s.windows) >= shardSweepThreshold {
		if removed := s.maybeSweepLocked(now, m.period); removed > 0 {
			m.totalCount.Add(-int64(removed))
		}
	}
	w, ok := s.windows[key]
	if !ok || now.Sub(w.start) >= m.period {
		if cost > m.limit {
			s.mu.Unlock()
			m.maybeSweepColdShard(now)
			return false, m.period
		}
		s.windows[key] = window{start: now, count: cost}
		if !ok {
			m.totalCount.Add(1)
		}
		s.mu.Unlock()
		m.maybeSweepColdShard(now)
		return true, 0
	}
	if w.count+cost > m.limit {
		retry := w.start.Add(m.period).Sub(now)
		s.mu.Unlock()
		m.maybeSweepColdShard(now)
		return false, retry
	}
	w.count += cost
	s.windows[key] = w
	s.mu.Unlock()
	m.maybeSweepColdShard(now)
	return true, 0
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
	if _, ok := s.windows[key]; ok {
		delete(s.windows, key)
		m.totalCount.Add(-1)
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

func (m *Memory) maybeSweepColdShard(now time.Time) {
	if m.totalCount.Load() < 2 {
		return
	}
	nowNano := now.UnixNano()
	if nowNano < m.coldSweepBlockedUntil.Load() {
		return
	}
	idx := m.sweepCursor.Add(1) & (memoryShardCount - 1)
	c := &m.shards[idx]

	c.mu.Lock()
	if len(c.windows) == 0 || !c.shouldSweepLocked(now, m.period) {
		c.mu.Unlock()
		m.recordColdSweepDry(now)
		return
	}
	removed := c.sweepStepLocked(now, m.period)
	c.mu.Unlock()

	if removed > 0 {
		m.totalCount.Add(-int64(removed))
		m.coldSweepDryStreak.Store(0)
		return
	}
	m.recordColdSweepDry(now)
}

func (m *Memory) recordColdSweepDry(now time.Time) {
	if m.coldSweepDryStreak.Add(1) >= memoryShardCount {
		m.coldSweepBlockedUntil.Store(now.Add(effectiveSweepInterval(m.period)).UnixNano())
		m.coldSweepDryStreak.Store(0)
	}
}

func (s *memoryShard) shouldSweepLocked(now time.Time, period time.Duration) bool {
	interval := effectiveSweepInterval(period)
	emergencyAt := max(s.emergencySweep, shardEmergencySweepThreshold)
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
	if inspected < shardSweepBudget || removed < shardSweepContinueMinRemoved {
		s.lastSweep = now
		if len(s.windows) >= shardEmergencySweepThreshold {
			s.emergencySweep = len(s.windows) + shardSweepThreshold
		} else {
			s.emergencySweep = shardEmergencySweepThreshold
		}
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
