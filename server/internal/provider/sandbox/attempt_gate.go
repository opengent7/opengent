package sandbox

import (
	"context"
	"errors"
	"sync"
)

const maxTrackedAttempts = 4096

type attemptResult struct {
	handle string
	err    error
}

type attemptEntry struct {
	done   chan struct{}
	result attemptResult
}

type AttemptGate struct {
	mu             sync.Mutex
	inFlight       map[string]*attemptEntry
	completed      map[string]attemptResult
	completedOrder []string
}

func (g *AttemptGate) Do(ctx context.Context, key string, fn func() error) error {
	_, err := g.doWithHandle(ctx, key, true, func() (string, error) {
		return "", fn()
	})
	return err
}

func (g *AttemptGate) DoRetryOnError(ctx context.Context, key string, fn func() error) error {
	_, err := g.doWithHandle(ctx, key, false, func() (string, error) {
		return "", fn()
	})
	return err
}

func (g *AttemptGate) DoWithHandleRetryOnError(ctx context.Context, key string, fn func() (string, error)) (string, error) {
	return g.doWithHandle(ctx, key, false, fn)
}

func (g *AttemptGate) doWithHandle(ctx context.Context, key string, cacheErrors bool, fn func() (string, error)) (string, error) {
	if g == nil || key == "" {
		return fn()
	}
	g.mu.Lock()
	if res, ok := g.completed[key]; ok {
		g.mu.Unlock()
		return res.handle, res.err
	}
	if e, ok := g.inFlight[key]; ok {
		g.mu.Unlock()
		select {
		case <-e.done:
			return e.result.handle, e.result.err
		case <-ctx.Done():
			return "", ctx.Err()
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
			e.result = attemptResult{err: errors.New("sandbox attempt panicked")}
		}
		g.mu.Lock()
		delete(g.inFlight, key)
		if !panicked && (cacheErrors || e.result.err == nil) {
			if g.completed == nil {
				g.completed = make(map[string]attemptResult)
			}
			if _, exists := g.completed[key]; !exists {
				for len(g.completedOrder) >= maxTrackedAttempts {
					evict := g.completedOrder[0]
					g.completedOrder = g.completedOrder[1:]
					delete(g.completed, evict)
				}
				g.completedOrder = append(g.completedOrder, key)
			}
			g.completed[key] = e.result
		}
		g.mu.Unlock()
		close(e.done)
	}()
	h, err := fn()
	e.result = attemptResult{handle: h, err: err}
	panicked = false
	return h, err
}
