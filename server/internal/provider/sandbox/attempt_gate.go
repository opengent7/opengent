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

type AttemptGate struct {
	mu             sync.Mutex
	inFlight       map[string]*attemptEntry
	completed      map[string]error
	completedOrder []string
}

func (g *AttemptGate) Do(ctx context.Context, key string, fn func() error) error {
	return g.do(ctx, key, true, fn)
}

func (g *AttemptGate) DoRetryOnError(ctx context.Context, key string, fn func() error) error {
	return g.do(ctx, key, false, fn)
}

func (g *AttemptGate) do(ctx context.Context, key string, cacheErrors bool, fn func() error) error {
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
		if !panicked && (cacheErrors || e.err == nil) {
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
