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
	defer s.mu.Unlock()
	now := m.currentTime()
	if _, ok := s.liveLocked(key, now); ok {
		return false, nil
	}
	if s.items == nil {
		s.items = make(map[string]item)
		s.lastSweep = now
		s.nextSweepAt = memoryShardSweepMinItems
	} else {
		s.maybeSweepLocked(now)
	}
	s.items[key] = item{value: value, expires: now.Add(ttl)}
	return true, nil
}
