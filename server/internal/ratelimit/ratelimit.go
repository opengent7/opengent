package ratelimit

import (
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	sweepThreshold          = 10000
	sweepInterval           = time.Second
	emergencySweepThreshold = 100000
)

// Limiter 是固定时间窗口限流器，同时支持进程内内存与跨副本 Redis 实现。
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

type Memory struct {
	limit  int
	period time.Duration
	clock  clock.Clock

	mu             sync.Mutex
	windows        map[string]*window
	lastSweep      time.Time
	emergencySweep int
}

func NewMemory(limit int, period time.Duration, c clock.Clock) *Memory {
	if c == nil {
		c = clock.Real{}
	}
	return &Memory{
		limit:          limit,
		period:         period,
		clock:          c,
		windows:        make(map[string]*window),
		emergencySweep: emergencySweepThreshold,
	}
}

func (m *Memory) Allow(key string) (bool, time.Duration) {
	return m.AllowN(key, 1)
}

// 拒绝时不扣减配额并返回距窗口重置时长。
func (m *Memory) AllowN(key string, cost int) (bool, time.Duration) {
	if cost <= 0 {
		cost = 1
	}
	now := m.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.windows) >= sweepThreshold {
		m.maybeSweep(now)
	}
	w, ok := m.windows[key]
	if !ok || now.Sub(w.start) >= m.period {
		if cost > m.limit {
			return false, m.period
		}
		m.windows[key] = &window{start: now, count: cost}
		return true, 0
	}
	if w.count+cost > m.limit {
		return false, w.start.Add(m.period).Sub(now)
	}
	w.count += cost
	return true, 0
}

// 只读检查当前窗口是否耗尽（不计数），供失败计数类场景在请求前预检。
func (m *Memory) Blocked(key string) (bool, time.Duration) {
	now := m.clock.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.windows[key]
	if !ok || now.Sub(w.start) >= m.period || w.count < m.limit {
		return false, 0
	}
	return true, w.start.Add(m.period).Sub(now)
}

// Reset 清除指定键的当前窗口计数（例如同一来源密码校验成功后清零失败计数）。
func (m *Memory) Reset(key string) {
	m.mu.Lock()
	delete(m.windows, key)
	m.mu.Unlock()
}

func (m *Memory) maybeSweep(now time.Time) {
	interval := sweepInterval
	if m.period > 0 && m.period < interval {
		interval = m.period
	}
	emergencyAt := max(m.emergencySweep, emergencySweepThreshold)
	if !m.lastSweep.IsZero() && now.Sub(m.lastSweep) < interval && len(m.windows) < emergencyAt {
		return
	}
	m.sweep(now)
	m.lastSweep = now
	if len(m.windows) >= emergencySweepThreshold {
		m.emergencySweep = len(m.windows) + sweepThreshold
	} else {
		m.emergencySweep = emergencySweepThreshold
	}
}

func (m *Memory) sweep(now time.Time) {
	for k, w := range m.windows {
		if now.Sub(w.start) >= m.period {
			delete(m.windows, k)
		}
	}
}
