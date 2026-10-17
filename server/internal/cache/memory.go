package cache

import (
	"context"
	"sync"
	"time"
)

// Memory 是进程内实现（单副本）。过期的键在读写时惰性删除，并由每次写入顺带清理。
type Memory struct {
	mu    sync.Mutex
	items map[string]item
	now   func() time.Time
}

type item struct {
	value   string
	expires time.Time
}

// NewMemory 创建进程内缓存。
func NewMemory() *Memory { return &Memory{items: map[string]item{}, now: time.Now} }

func (m *Memory) live(key string) (item, bool) {
	it, ok := m.items[key]
	if ok && !m.now().Before(it.expires) {
		delete(m.items, key)
		return item{}, false
	}
	return it, ok
}

// Get 实现 Cache。
func (m *Memory) Get(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.live(key)
	return it.value, ok, nil
}

// Set 实现 Cache。
func (m *Memory) Set(_ context.Context, key, value string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for k, it := range m.items {
		if !now.Before(it.expires) {
			delete(m.items, k)
		}
	}
	m.items[key] = item{value: value, expires: now.Add(ttl)}
	return nil
}

// CompareAndExpire 实现 Cache。
func (m *Memory) CompareAndExpire(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidTTL
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.live(key)
	if !ok || it.value != value {
		return false, nil
	}
	m.items[key] = item{value: value, expires: m.now().Add(ttl)}
	return true, nil
}

// CompareAndDelete 实现 Cache。
func (m *Memory) CompareAndDelete(_ context.Context, key, value string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it, ok := m.live(key)
	if !ok || it.value != value {
		return false, nil
	}
	delete(m.items, key)
	return true, nil
}

// Close 实现 Cache。
func (m *Memory) Close() error { return nil }
