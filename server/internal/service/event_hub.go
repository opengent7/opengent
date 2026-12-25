package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/opengent7/opengent/server/internal/pubsub"
)

const eventSubscriberBuffer = 256

type routedEvent struct {
	wire     wireEvent
	parseErr error
}

func parseRoutedEvent(raw []byte) routedEvent {
	var w wireEvent
	if err := json.Unmarshal(raw, &w); err != nil {
		return routedEvent{parseErr: err}
	}
	return routedEvent{wire: w}
}

func shouldBroadcastRouted(ev routedEvent) bool {
	return ev.parseErr != nil || ev.wire.TenantID == "" || ev.wire.Type == EventEnvironmentResync
}

type eventHub struct {
	bus    pubsub.Bus
	logger *slog.Logger

	mu  sync.RWMutex
	gen *hubGeneration
}

type hubGeneration struct {
	cancel context.CancelFunc
	ready  chan struct{}
	err    error

	mu      sync.RWMutex
	closed  bool
	total   int
	tenants map[string]*tenantBucket
}

type tenantBucket struct {
	mu   sync.Mutex
	subs map[*hubSubscriber]struct{}
}

type hubSubscriber struct {
	tenantID string
	ch       chan routedEvent
	gen      *hubGeneration
	stopCtx  func() bool
}

type tenantBucketEntry struct {
	tenantID string
	bucket   *tenantBucket
}

func newEventHub(bus pubsub.Bus, logger *slog.Logger) *eventHub {
	return &eventHub{bus: bus, logger: logger}
}

func (h *eventHub) subscribe(ctx context.Context, tenantID string) (<-chan routedEvent, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sub := &hubSubscriber{
		tenantID: tenantID,
		ch:       make(chan routedEvent, eventSubscriberBuffer),
	}

	var gen *hubGeneration
	var startCtx context.Context

	h.mu.RLock()
	if h.gen != nil {
		gen = h.gen
		h.addSubscriber(ctx, gen, sub)
	}
	h.mu.RUnlock()

	if gen == nil {
		h.mu.Lock()
		if h.gen != nil {
			gen = h.gen
			h.addSubscriber(ctx, gen, sub)
		} else {
			var cancel context.CancelFunc
			startCtx, cancel = context.WithCancel(context.Background())
			gen = &hubGeneration{
				cancel:  cancel,
				ready:   make(chan struct{}),
				tenants: make(map[string]*tenantBucket),
			}
			h.gen = gen
			h.addSubscriber(ctx, gen, sub)
		}
		h.mu.Unlock()
	}

	if startCtx != nil {
		go h.startGeneration(startCtx, gen)
	}

	select {
	case <-gen.ready:
		if gen.err != nil {
			h.unsubscribe(sub)
			return nil, nil, gen.err
		}
		if err := ctx.Err(); err != nil {
			h.unsubscribe(sub)
			return nil, nil, err
		}
		return sub.ch, func() { h.unsubscribe(sub) }, nil
	case <-ctx.Done():
		h.unsubscribe(sub)
		return nil, nil, ctx.Err()
	}
}

func (h *eventHub) addSubscriber(ctx context.Context, gen *hubGeneration, sub *hubSubscriber) {
	sub.gen = gen
	gen.mu.Lock()
	bucket := gen.tenants[sub.tenantID]
	if bucket == nil {
		bucket = &tenantBucket{subs: make(map[*hubSubscriber]struct{})}
		gen.tenants[sub.tenantID] = bucket
	}
	bucket.mu.Lock()
	bucket.subs[sub] = struct{}{}
	sub.stopCtx = context.AfterFunc(ctx, func() {
		h.unsubscribe(sub)
	})
	bucket.mu.Unlock()
	gen.total++
	gen.mu.Unlock()
}

func (h *eventHub) startGeneration(ctx context.Context, gen *hubGeneration) {
	if err := ctx.Err(); err != nil {
		gen.err = err
		close(gen.ready)
		h.closeGeneration(gen)
		return
	}
	ch, err := h.bus.Subscribe(ctx, EventChannel)
	if err != nil {
		gen.err = err
		close(gen.ready)
		h.closeGeneration(gen)
		return
	}
	var broadcastScratch []tenantBucketEntry
	for range len(ch) {
		select {
		case raw, ok := <-ch:
			if !ok {
				close(gen.ready)
				h.closeGeneration(gen)
				return
			}
			h.dispatch(gen, raw, &broadcastScratch)
		default:
		}
	}
	close(gen.ready)
	h.pump(ctx, gen, ch, broadcastScratch)
}

func (h *eventHub) pump(ctx context.Context, gen *hubGeneration, ch <-chan []byte, broadcastScratch []tenantBucketEntry) {
	defer h.closeGeneration(gen)
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				return
			}
			h.dispatch(gen, raw, &broadcastScratch)
		case <-ctx.Done():
			return
		}
	}
}

func (h *eventHub) dispatch(gen *hubGeneration, raw []byte, broadcastScratch *[]tenantBucketEntry) {
	ev := parseRoutedEvent(raw)
	if !shouldBroadcastRouted(ev) {
		gen.mu.RLock()
		if gen.closed {
			gen.mu.RUnlock()
			return
		}
		bucket := gen.tenants[ev.wire.TenantID]
		if bucket == nil {
			gen.mu.RUnlock()
			return
		}
		bucket.mu.Lock()
		gen.mu.RUnlock()
		h.deliverLockedBucket(gen, ev.wire.TenantID, bucket, ev)
		return
	}

	entries := (*broadcastScratch)[:0]
	gen.mu.RLock()
	if gen.closed {
		gen.mu.RUnlock()
		return
	}
	for tenantID, bucket := range gen.tenants {
		entries = append(entries, tenantBucketEntry{tenantID: tenantID, bucket: bucket})
	}
	gen.mu.RUnlock()
	*broadcastScratch = entries

	for _, entry := range entries {
		entry.bucket.mu.Lock()
		h.deliverLockedBucket(gen, entry.tenantID, entry.bucket, ev)
	}
	clear(entries)
	*broadcastScratch = entries[:0]
}

func (h *eventHub) deliverLockedBucket(gen *hubGeneration, tenantID string, bucket *tenantBucket, ev routedEvent) {
	var evictedStops []func() bool
	evicted := 0
	for sub := range bucket.subs {
		select {
		case sub.ch <- ev:
		default:
			delete(bucket.subs, sub)
			close(sub.ch)
			if sub.stopCtx != nil {
				evictedStops = append(evictedStops, sub.stopCtx)
				sub.stopCtx = nil
			}
			evicted++
		}
	}
	bucketEmpty := len(bucket.subs) == 0
	bucket.mu.Unlock()

	if evicted == 0 {
		return
	}
	for _, stop := range evictedStops {
		stop()
	}
	if h.logger != nil {
		h.logger.Warn("evicted slow event stream subscribers", "tenant_id", tenantID, "count", evicted)
	}

	var becameEmpty bool
	gen.mu.Lock()
	if !gen.closed {
		gen.total -= evicted
		if bucketEmpty && gen.tenants[tenantID] == bucket {
			bucket.mu.Lock()
			if len(bucket.subs) == 0 {
				delete(gen.tenants, tenantID)
			}
			bucket.mu.Unlock()
		}
		becameEmpty = gen.total == 0
	}
	gen.mu.Unlock()

	if becameEmpty {
		h.maybeRetireEmptyGeneration(gen)
	}
}

func (h *eventHub) unsubscribe(sub *hubSubscriber) {
	gen := sub.gen
	if gen == nil {
		return
	}
	var stop func() bool
	var becameEmpty bool

	gen.mu.Lock()
	if !gen.closed {
		if bucket := gen.tenants[sub.tenantID]; bucket != nil {
			bucket.mu.Lock()
			if _, ok := bucket.subs[sub]; ok {
				delete(bucket.subs, sub)
				close(sub.ch)
				stop = sub.stopCtx
				sub.stopCtx = nil
				gen.total--
				if len(bucket.subs) == 0 {
					delete(gen.tenants, sub.tenantID)
				}
				becameEmpty = gen.total == 0
			}
			bucket.mu.Unlock()
		}
	}
	gen.mu.Unlock()

	if stop != nil {
		stop()
	}
	if becameEmpty {
		h.maybeRetireEmptyGeneration(gen)
	}
}

func (h *eventHub) maybeRetireEmptyGeneration(gen *hubGeneration) {
	var shouldCancel bool
	h.mu.Lock()
	gen.mu.Lock()
	if !gen.closed && gen.total == 0 {
		gen.closed = true
		if h.gen == gen {
			h.gen = nil
		}
		shouldCancel = true
	}
	gen.mu.Unlock()
	h.mu.Unlock()
	if shouldCancel {
		gen.cancel()
	}
}

func (h *eventHub) closeGeneration(gen *hubGeneration) {
	h.mu.Lock()
	gen.mu.Lock()
	if h.gen == gen {
		h.gen = nil
	}
	gen.closed = true
	tenants := gen.tenants
	gen.tenants = nil
	gen.total = 0
	gen.mu.Unlock()
	h.mu.Unlock()

	gen.cancel()

	for _, bucket := range tenants {
		var stops []func() bool
		bucket.mu.Lock()
		for sub := range bucket.subs {
			delete(bucket.subs, sub)
			close(sub.ch)
			if sub.stopCtx != nil {
				stops = append(stops, sub.stopCtx)
				sub.stopCtx = nil
			}
		}
		bucket.mu.Unlock()
		for _, stop := range stops {
			stop()
		}
	}
}
