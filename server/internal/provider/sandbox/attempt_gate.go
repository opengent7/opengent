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
// 防止迟到的重复 Stop 把随后 Ensure 已恢复的沙箱再次暂停。
// 在途集合（inFlight）与已完成缓存（completed）分离维护，已完成缓存严格按 maxTrackedAttempts 上限做 FIFO 淘汰，
// 并发高峰结束后不会永久抬高缓存条目数。
type AttemptGate struct {
	mu             sync.Mutex
	inFlight       map[string]*attemptEntry
	completed      map[string]error
	completedOrder []string
}

// Do 保证同一非空 key 最多执行一次 fn；若已有相同 key 在途则等待其完成并复用结果，已完成则直接返回缓存结果。
// key 为空时直接执行 fn 不做去重。
func (g *AttemptGate) Do(ctx context.Context, key string, fn func() error) error {
	if g == nil || key == "" {
		return fn()
	}
	g.mu.Lock()
	if err, ok := g.completed[key]; ok {
		g.mu.Unlock()
		return err
	}
	if e, ok := g.inFlight[key]; ok {
		g.mu.Unlock()
		select {
		case <-e.done:
			return e.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if g.inFlight == nil {
		g.inFlight = make(map[string]*attemptEntry)
	}
	e := &attemptEntry{done: make(chan struct{})}
	g.inFlight[key] = e
	g.mu.Unlock()

	panicked := true
	defer func() {
		if panicked {
			e.err = errors.New("sandbox attempt panicked")
		}
		g.mu.Lock()
		delete(g.inFlight, key)
		if !panicked {
			if g.completed == nil {
				g.completed = make(map[string]error)
			}
			if _, exists := g.completed[key]; !exists {
				for len(g.completedOrder) >= maxTrackedAttempts {
					evict := g.completedOrder[0]
					g.completedOrder = g.completedOrder[1:]
					delete(g.completed, evict)
				}
				g.completedOrder = append(g.completedOrder, key)
			}
			g.completed[key] = e.err
		}
		g.mu.Unlock()
		close(e.done)
	}()
	e.err = fn()
	panicked = false
	return e.err
}
