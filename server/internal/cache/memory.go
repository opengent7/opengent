package cache

import (
	"context"
	"sync"
	"time"
)

const (
	memoryShardCount         = 64
	memorySweepInterval      = time.Second
	memoryShardSweepMinItems = 64
)

type Memory struct {
	shards [memoryShardCount]memoryShard
	now    func() time.Time
}

type memoryShard struct {
	mu          sync.RWMutex
	items       map[string]item
	lastSweep   time.Time
	nextSweepAt int
}

type item struct {
	value   string
	expires time.Time
}

func NewMemory() *Memory { return &Memory{now: time.Now} }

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

func (s *memoryShard) liveLocked(key string, now time.Time) (item, bool) {
	it, ok := s.items[key]
	if ok && !now.Before(it.expires) {
		delete(s.items, key)
		return item{}, false
	}
	return it, ok
}

func (s *memoryShard) maybeSweepLocked(now time.Time) {
	if len(s.items) == 0 {
		return
	}
	if len(s.items) < s.nextSweepAt && (s.lastSweep.IsZero() || now.Sub(s.lastSweep) < memorySweepInterval) {
		return
	}
	for k, it := range s.items {
		if !now.Before(it.expires) {
			delete(s.items, k)
		}
	}
	s.lastSweep = now
	s.nextSweepAt = max(len(s.items)*2, memoryShardSweepMinItems)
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
	now := m.currentTime()
	s := m.shard(key)
	s.mu.Lock()
	if s.items == nil {
		s.items = make(map[string]item)
		s.lastSweep = now
		s.nextSweepAt = memoryShardSweepMinItems
	} else {
		s.maybeSweepLocked(now)
	}
	s.items[key] = item{value: value, expires: now.Add(ttl)}
	s.mu.Unlock()
	return nil
}

func (m *Memory) CompareAndExpire(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	now := m.currentTime()
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.liveLocked(key, now)
	if !ok || it.value != value {
		return false, nil
	}
	s.items[key] = item{value: value, expires: now.Add(ttl)}
	return true, nil
}

func (m *Memory) CompareAndDelete(_ context.Context, key, value string) (bool, error) {
	now := m.currentTime()
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.liveLocked(key, now)
	if !ok || it.value != value {
		return false, nil
	}
	delete(s.items, key)
	return true, nil
}

func (m *Memory) Close() error { return nil }
