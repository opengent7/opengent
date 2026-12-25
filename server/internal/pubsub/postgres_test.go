package pubsub

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresSubscribeWaitsForListen(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://localhost:1/test?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	bus := NewPostgres(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(bus.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if ch, err := bus.Subscribe(ctx, "events"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Subscribe = %v, %v; want context deadline while the database is unreachable", ch, err)
	}
}

func TestPostgresCloseConcurrentWithFirstSubscription(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://localhost:1/test?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 100 {
		bus := NewPostgres(pool, logger)
		var workers sync.WaitGroup
		start := make(chan struct{})
		var events <-chan []byte
		workers.Go(func() {
			<-start
			var subscribeErr error
			events, subscribeErr = bus.Subscribe(t.Context(), "events")
			if subscribeErr != nil && bus.ctx.Err() == nil {
				t.Errorf("subscribe: %v", subscribeErr)
			}
		})
		workers.Go(func() {
			<-start
			bus.Close()
		})
		close(start)
		workers.Wait()
		if events != nil {
			select {
			case _, ok := <-events:
				if ok {
					t.Fatal("received event after bus closed")
				}
			default:
				t.Fatal("Close returned before closing the subscription")
			}
		}
	}
}

func newReadyBus(channel string) *Postgres {
	p := NewPostgres(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ready := make(chan struct{})
	close(ready)
	p.listening[channel] = true
	p.ready[channel] = ready
	return p
}

func assertClosed(t *testing.T, ch <-chan []byte) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected channel to be closed")
		}
	case <-time.After(time.Second):
		t.Fatal("channel was not closed")
	}
}

func TestSubscribeDoesNotLeakOnEarlyDrop(t *testing.T) {
	p := newReadyBus("events")
	defer p.Close()

	longCtx := t.Context()
	runtime.GC()
	before := runtime.NumGoroutine()

	for range 200 {
		ch, err := p.Subscribe(longCtx, "events")
		if err != nil {
			t.Fatal(err)
		}
		p.listenerDown("events")
		assertClosed(t, ch)
		p.mu.Lock()
		close(p.ready["events"])
		p.mu.Unlock()

		_, err = p.Subscribe(longCtx, "events")
		if err != nil {
			t.Fatal(err)
		}
		for range subscriberBuffer + 1 {
			p.dispatch("events", []byte("x"))
		}
		p.mu.Lock()
		remaining := len(p.subs["events"])
		p.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("slow consumer left %d subscriber entries", remaining)
		}

		ch, err = p.Subscribe(longCtx, "events")
		if err != nil {
			t.Fatal(err)
		}
		p.dropAll("events")
		assertClosed(t, ch)
	}

	p.mu.Lock()
	remaining := len(p.subs["events"])
	p.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 remaining subscribers, got %d", remaining)
	}

	runtime.GC()
	after := runtime.NumGoroutine()
	if after > before+16 {
		t.Fatalf("goroutines grew from %d to %d after early subscriber drops", before, after)
	}
}

func TestSubscribeCancelAndBusCloseDropChannel(t *testing.T) {
	p := newReadyBus("events")
	ctx, cancel := context.WithCancel(t.Context())
	ch, err := p.Subscribe(ctx, "events")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	assertClosed(t, ch)

	ch2, err := p.Subscribe(t.Context(), "events")
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	assertClosed(t, ch2)
}
