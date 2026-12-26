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

func TestPostgresDispatchBurstAndSlowSubscriberEviction(t *testing.T) {
	bus := NewPostgres(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer bus.Close()

	healthy := make(chan []byte, subscriberBuffer)
	slow := make(chan []byte, 4)
	healthySub := &postgresSub{ch: healthy}
	healthySub.alive.Store(true)
	slowSub := &postgresSub{ch: slow}
	slowSub.alive.Store(true)
	bus.mu.Lock()
	bus.subs["og_events"] = map[chan []byte]*postgresSub{
		healthy: healthySub,
		slow:    slowSub,
	}
	bus.mu.Unlock()

	const burst = 1000
	payload := []byte(`{"seq":1}`)
	for range burst {
		bus.dispatch("og_events", payload)
	}

	if got := len(healthy); got != burst {
		t.Fatalf("healthy subscriber buffered %d events, want %d (subscriberBuffer=%d)", got, burst, subscriberBuffer)
	}
	for range 4 {
		if _, ok := <-slow; !ok {
			t.Fatal("slow subscriber closed before delivering buffered items")
		}
	}
	if _, ok := <-slow; ok {
		t.Fatal("expected slow subscriber channel to be closed after overflow")
	}

	bus.dispatch("og_events", payload)
	if got := len(healthy); got != burst+1 {
		t.Fatalf("healthy subscriber buffered %d events after eviction, want %d", got, burst+1)
	}
}

func TestPostgresDispatchConcurrentDropRace(_ *testing.T) {
	bus := NewPostgres(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer bus.Close()

	const subsCount = 64
	channels := make([]chan []byte, subsCount)
	bus.mu.Lock()
	bus.subs["og_events"] = make(map[chan []byte]*postgresSub, subsCount)
	for i := range subsCount {
		ch := make(chan []byte, 8)
		channels[i] = ch
		sub := &postgresSub{ch: ch}
		sub.alive.Store(true)
		bus.subs["og_events"][ch] = sub
	}
	bus.mu.Unlock()

	var wg sync.WaitGroup
	wg.Go(func() {
		payload := []byte(`{"seq":1}`)
		for range 500 {
			bus.dispatch("og_events", payload)
		}
	})
	for i := range subsCount {
		ch := channels[i]
		wg.Go(func() {
			bus.drop("og_events", ch)
		})
	}
	wg.Wait()
}

func TestSubscribeLiveImmediateAliveFalseOnBacklogOverflowAndDisconnect(t *testing.T) {
	p := newReadyBus("events")
	defer p.Close()

	sub, err := p.SubscribeLive(t.Context(), "events")
	if err != nil {
		t.Fatal(err)
	}
	if !sub.Alive() {
		t.Fatal("expected Alive() == true right after SubscribeLive")
	}
	for range subscriberBuffer {
		p.dispatch("events", []byte("x"))
	}
	if !sub.Alive() {
		t.Fatal("expected Alive() == true while buffer not overflowed")
	}
	p.dispatch("events", []byte("overflow"))
	if sub.Alive() {
		t.Fatal("expected Alive() == false immediately upon overflow, before draining 4096 buffered messages")
	}
	if got := len(sub.Events()); got != subscriberBuffer {
		t.Fatalf("expected %d unread messages still buffered, got %d", subscriberBuffer, got)
	}

	sub2, err := p.SubscribeLive(t.Context(), "events")
	if err != nil {
		t.Fatal(err)
	}
	for range 128 {
		p.dispatch("events", []byte("y"))
	}
	p.listenerDown("events")
	if sub2.Alive() {
		t.Fatal("expected Alive() == false immediately upon listenerDown, before draining buffered messages")
	}
	if got := len(sub2.Events()); got != 128 {
		t.Fatalf("expected 128 unread messages still buffered, got %d", got)
	}
}
