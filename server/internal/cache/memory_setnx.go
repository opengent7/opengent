package cache

import (
	"context"
	"time"
)

func (m *Memory) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	s := m.shard(key)
	s.mu.Lock()
	now := m.currentTime()
	if _, ok := m.liveLocked(s, key, now); ok {
		s.mu.Unlock()
		return false, nil
	}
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
	return true, nil
}
