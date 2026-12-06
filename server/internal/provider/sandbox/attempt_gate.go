package sandbox

import (
	"context"
	"errors"
	"sync"
)

const maxTrackedAttempts = 4096

type attemptEntry struct {
	done chan struct{}
	err  error
}

// AttemptGate 按调用方提供的非空 AttemptID 在执行边界抑制重复执行（D-126）：
// 同一 AttemptID 在途或已完成后再次进入时直接等待并复用首次结果，绝不向外部沙箱平台重复发出第二次 /pause 或 /stop，
// 防止迟到的重复 Stop 把随后 Ensure 已恢复的沙箱再次暂停。容量采用有界 FIFO 淘汰，避免内存无界增长。
type AttemptGate struct {
	mu      sync.Mutex
	entries map[string]*attemptEntry
	order   []string
}

// Do 保证同一非空 key 最多执行一次 fn；若已有相同 key 在途则等待其完成并复用结果，已完成则直接返回缓存结果。
// key 为空时直接执行 fn 不做去重。
func (g *AttemptGate) Do(ctx context.Context, key string, fn func() error) error {
	if g == nil || key == "" {
		return fn()
	}
	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[string]*attemptEntry)
	}
	if e, ok := g.entries[key]; ok {
		g.mu.Unlock()
		select {
		case <-e.done:
			return e.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	e := &attemptEntry{done: make(chan struct{})}
	if len(g.order) >= maxTrackedAttempts {
		evict := g.order[0]
		g.order = g.order[1:]
		if old, ok := g.entries[evict]; ok {
			select {
			case <-old.done:
				delete(g.entries, evict)
			default:
				g.order = append(g.order, evict)
			}
		}
	}
	g.entries[key] = e
	g.order = append(g.order, key)
	g.mu.Unlock()

	panicked := true
	defer func() {
		if panicked {
			e.err = errors.New("sandbox attempt panicked")
		}
		close(e.done)
	}()
	e.err = fn()
	panicked = false
	return e.err
}
