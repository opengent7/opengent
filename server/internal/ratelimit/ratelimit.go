// Package ratelimit 提供按键计数的固定窗口限流。
//
// 当前只有进程内实现，多副本部署时各副本独立计数；需要全局限流时再提供 Redis 实现
// （AGENTS.md §3.4），调用方依赖自己定义的小接口，不依赖具体实现。
package ratelimit

import (
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// sweepThreshold 是触发清理过期窗口的键数量，限制内存占用。
const sweepThreshold = 10000

type window struct {
	start time.Time
	count int
}

// Memory 是进程内固定窗口限流器，并发安全。
type Memory struct {
	limit  int
	period time.Duration
	clock  clock.Clock

	mu      sync.Mutex
	windows map[string]*window
}

// NewMemory 创建限流器：每个键在 period 内最多允许 limit 次。
func NewMemory(limit int, period time.Duration, c clock.Clock) *Memory {
	return &Memory{limit: limit, period: period, clock: c, windows: make(map[string]*window)}
}

// Allow 记录一次请求并判断是否放行；拒绝时返回距离窗口重置的时长。
func (m *Memory) Allow(key string) (bool, time.Duration) {
	now := m.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.windows) >= sweepThreshold {
		m.sweep(now)
	}
	w, ok := m.windows[key]
	if !ok || now.Sub(w.start) >= m.period {
		m.windows[key] = &window{start: now, count: 1}
		return true, 0
	}
	if w.count >= m.limit {
		return false, w.start.Add(m.period).Sub(now)
	}
	w.count++
	return true, 0
}

func (m *Memory) sweep(now time.Time) {
	for k, w := range m.windows {
		if now.Sub(w.start) >= m.period {
			delete(m.windows, k)
		}
	}
}
