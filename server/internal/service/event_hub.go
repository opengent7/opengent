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
	bus                 pubsub.Bus
	logger              *slog.Logger
	testAfterDispatch   func(routedEvent)
	testOnFlushRegister func(chan struct{})

	mu  sync.RWMutex
	gen *hubGeneration
}

type hubSubscription struct {
	ch    <-chan routedEvent
	gen   *hubGeneration
	unsub func()
}

func (s *hubSubscription) flush(ctx context.Context) {
	if s == nil {
		return
	}
	s.gen.flush(ctx)
}

func (s *hubSubscription) close() {
	if s != nil && s.unsub != nil {
		s.unsub()
	}
}

type hubGeneration struct {
	cancel          context.CancelFunc
	ready           chan struct{}
	done            chan struct{}
	flushMu         sync.Mutex
	flushWait       chan struct{}
	flushSignal     chan struct{}
	onFlushRegister func(chan struct{})
	err             error

	mu      sync.RWMutex
	closed  bool
	total   int
	tenants map[string]*tenantBucket
}

func (gen *hubGeneration) flush(ctx context.Context) {
	if gen == nil || ctx.Err() != nil {
		return
	}
	select {
	case <-gen.done:
		return
	default:
	}

	gen.flushMu.Lock()
	wait := gen.flushWait
	if wait == nil {
		wait = make(chan struct{})
		gen.flushWait = wait
		select {
		case gen.flushSignal <- struct{}{}:
		default:
		}
	}
	onRegister := gen.onFlushRegister
	gen.flushMu.Unlock()
	if onRegister != nil {
		onRegister(wait)
	}

	select {
	case <-wait:
	case <-gen.done:
	case <-ctx.Done():
	}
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

func (h *eventHub) subscribe(ctx context.Context, tenantID string) (*hubSubscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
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
				cancel:          cancel,
				ready:           make(chan struct{}),
				done:            make(chan struct{}),
				flushSignal:     make(chan struct{}, 1),
				onFlushRegister: h.testOnFlushRegister,
				tenants:         make(map[string]*tenantBucket),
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
			return nil, gen.err
		}
		if err := ctx.Err(); err != nil {
			h.unsubscribe(sub)
			return nil, err
		}
		return &hubSubscription{
			ch:    sub.ch,
			gen:   gen,
			unsub: func() { h.unsubscribe(sub) },
		}, nil
	case <-ctx.Done():
		h.unsubscribe(sub)
		return nil, ctx.Err()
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
	defer close(gen.done)
	if err := ctx.Err(); err != nil {
		gen.err = err
		h.closeGeneration(gen)
		close(gen.ready)
		return
	}
	ch, err := h.bus.Subscribe(ctx, EventChannel)
	if err != nil {
		gen.err = err
		h.closeGeneration(gen)
		close(gen.ready)
		return
	}
	var broadcastScratch []tenantBucketEntry
	if !h.drainUpstream(ctx, gen, ch, &broadcastScratch) {
		h.closeGeneration(gen)
		close(gen.ready)
		return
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
		case <-gen.flushSignal:
			for {
				gen.flushMu.Lock()
				wait := gen.flushWait
				gen.flushWait = nil
				gen.flushMu.Unlock()
				if wait == nil {
					break
				}
				if !h.drainUpstream(ctx, gen, ch, &broadcastScratch) {
					return
				}
				close(wait)
			}
		case <-ctx.Done():
			return
		}
	}
}

func (h *eventHub) drainUpstream(ctx context.Context, gen *hubGeneration, ch <-chan []byte, broadcastScratch *[]tenantBucketEntry) bool {
	if ctx.Err() != nil {
		return false
	}
	limit := max(len(ch), cap(ch), 1)
	for range limit {
		if ctx.Err() != nil {
			return false
		}
		select {
		case raw, ok := <-ch:
			if !ok {
				return false
			}
			h.dispatch(gen, raw, broadcastScratch)
		default:
			return ctx.Err() == nil
		}
	}
	return ctx.Err() == nil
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
			if h.testAfterDispatch != nil {
				h.testAfterDispatch(ev)
			}
			return
		}
		bucket.mu.Lock()
		gen.mu.RUnlock()
		h.deliverLockedBucket(gen, ev.wire.TenantID, bucket, ev)
		if h.testAfterDispatch != nil {
			h.testAfterDispatch(ev)
		}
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
	if h.testAfterDispatch != nil {
		h.testAfterDispatch(ev)
	}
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
