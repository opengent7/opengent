package gateway

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	credentialRecheckInterval       = time.Second
	credentialRecheckMaxConcurrency = 16
	credentialRecheckBatchSize      = 256
	credentialWatchShards           = 64
	credentialRecheckPhases         = 4
)

var canceledCredentialContext = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

type credentialIdentity struct {
	instanceID string
	serial     string
}

func (id credentialIdentity) shardIndex() uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := range len(id.instanceID) {
		h ^= uint64(id.instanceID[i])
		h *= prime64
	}
	h ^= 0
	h *= prime64
	for i := range len(id.serial) {
		h ^= uint64(id.serial[i])
		h *= prime64
	}
	return (h ^ (h >> 32)) & (credentialWatchShards - 1)
}

type credentialWatchShard struct {
	mu      sync.RWMutex
	closed  bool
	watches map[credentialIdentity]*credentialWatch
	_       [64]byte
}

type credentialRevocationState struct {
	shards       [credentialWatchShards]credentialWatchShard
	activeShards atomic.Int64
	closed       atomic.Bool
	loopMu       sync.Mutex
	loopActive   bool
	loopGen      uint64
	timer        *time.Timer
	nextSlot     int
	initialRound bool
	loopCtx      func() context.Context
	loopCancel   context.CancelFunc
}

type credentialWatch struct {
	mu             sync.Mutex
	stopped        bool
	lifetimeCtx    func() context.Context
	lifetimeCancel context.CancelFunc
	inFlight       atomic.Bool
	nextReqID      uint64
	firstID        uint64
	firstCancel    context.CancelFunc
	requests       map[uint64]context.CancelFunc
}

func (watch *credentialWatch) ctx() context.Context {
	watch.mu.Lock()
	if watch.stopped {
		watch.mu.Unlock()
		return canceledCredentialContext
	}
	if watch.lifetimeCtx == nil {
		lifetime, stop := context.WithCancel(context.Background()) //nolint:gosec // canceled in watch.stop()
		watch.lifetimeCtx = func() context.Context { return lifetime }
		watch.lifetimeCancel = stop
	}
	c := watch.lifetimeCtx()
	watch.mu.Unlock()
	return c
}

func (watch *credentialWatch) addRequestLocked(cancel context.CancelFunc) uint64 {
	watch.nextReqID++
	reqID := watch.nextReqID
	if watch.firstID == 0 {
		watch.firstID = reqID
		watch.firstCancel = cancel
		return reqID
	}
	if watch.requests == nil {
		watch.requests = make(map[uint64]context.CancelFunc, 2)
	}
	watch.requests[reqID] = cancel
	return reqID
}

func (watch *credentialWatch) removeRequestLocked(reqID uint64) bool {
	if watch.firstID == reqID {
		watch.firstID = 0
		watch.firstCancel = nil
		for k, v := range watch.requests {
			watch.firstID = k
			watch.firstCancel = v
			delete(watch.requests, k)
			break
		}
	} else if watch.requests != nil {
		delete(watch.requests, reqID)
	}
	return watch.firstID == 0 && len(watch.requests) == 0
}

func (watch *credentialWatch) stop() {
	watch.mu.Lock()
	watch.stopped = true
	firstCancel := watch.firstCancel
	watch.firstID = 0
	watch.firstCancel = nil
	reqs := watch.requests
	watch.requests = nil
	lifetimeCancel := watch.lifetimeCancel
	watch.lifetimeCancel = nil
	watch.mu.Unlock()
	if lifetimeCancel != nil {
		lifetimeCancel()
	}
	if firstCancel != nil {
		firstCancel()
	}
	for _, cancel := range reqs {
		cancel()
	}
}

func (p *CredentialProxy) closeWatches() {
	p.rev.closed.Store(true)
	p.rev.loopMu.Lock()
	p.stopRevocationLoopLocked()
	p.rev.timer = nil
	p.rev.loopMu.Unlock()

	var all []*credentialWatch
	for i := range p.rev.shards {
		shard := &p.rev.shards[i]
		shard.mu.Lock()
		shard.closed = true
		if len(shard.watches) > 0 {
			for _, w := range shard.watches {
				all = append(all, w)
			}
			shard.watches = nil
		}
		shard.mu.Unlock()
	}
	p.rev.activeShards.Store(0)
	for _, watch := range all {
		watch.stop()
	}
}

func (p *CredentialProxy) watchCount() int {
	total := 0
	for i := range p.rev.shards {
		shard := &p.rev.shards[i]
		shard.mu.RLock()
		total += len(shard.watches)
		shard.mu.RUnlock()
	}
	return total
}

func (p *CredentialProxy) lookupWatch(id credentialIdentity) *credentialWatch {
	shard := &p.rev.shards[id.shardIndex()]
	shard.mu.RLock()
	w := shard.watches[id]
	shard.mu.RUnlock()
	return w
}

func (p *CredentialProxy) revocationLoopRunning() bool {
	p.rev.loopMu.Lock()
	running := p.rev.loopActive
	p.rev.loopMu.Unlock()
	return running
}

func (p *CredentialProxy) firstPhaseDelay() time.Duration {
	interval := p.effectiveRecheckInterval()
	d := interval/2 + interval/(credentialRecheckPhases*2)
	if d <= 0 {
		return time.Nanosecond
	}
	return d
}

func (p *CredentialProxy) nextPhaseDelayLocked(firedSlot int) time.Duration {
	interval := p.effectiveRecheckInterval()
	if p.rev.initialRound {
		if firedSlot < credentialRecheckPhases-1 {
			d := interval / (credentialRecheckPhases * 2)
			if d <= 0 {
				return time.Nanosecond
			}
			return d
		}
		p.rev.initialRound = false
	}
	d := interval / credentialRecheckPhases
	if d <= 0 {
		return time.Nanosecond
	}
	return d
}

func (p *CredentialProxy) armTimerLocked(delay time.Duration) {
	if p.rev.timer != nil {
		p.rev.timer.Reset(delay)
		return
	}
	gen := p.rev.loopGen
	p.rev.timer = time.AfterFunc(delay, func() {
		p.onRevocationTimer(gen)
	})
}

func (p *CredentialProxy) startRevocationLoopLocked() {
	if p.rev.loopActive || p.rev.closed.Load() {
		return
	}
	p.rev.loopActive = true
	p.rev.nextSlot = 0
	p.rev.initialRound = true
	p.armTimerLocked(p.firstPhaseDelay())
}

func (p *CredentialProxy) stopRevocationLoopLocked() {
	p.rev.loopActive = false
	if p.rev.timer != nil {
		if !p.rev.timer.Stop() {
			p.rev.loopGen++
			p.rev.timer = nil
		}
	}
	if p.rev.loopCancel != nil {
		p.rev.loopCancel()
		p.rev.loopCancel = nil
		p.rev.loopCtx = nil
	}
}

func (p *CredentialProxy) ensureRevocationLoop() {
	p.rev.loopMu.Lock()
	if !p.rev.closed.Load() && p.rev.activeShards.Load() > 0 {
		p.startRevocationLoopLocked()
	}
	p.rev.loopMu.Unlock()
}

func (p *CredentialProxy) maybeStopRevocationLoop() {
	p.rev.loopMu.Lock()
	if p.rev.activeShards.Load() == 0 {
		p.stopRevocationLoopLocked()
	}
	p.rev.loopMu.Unlock()
}

func (p *CredentialProxy) onRevocationTimer(gen uint64) {
	p.rev.loopMu.Lock()
	if !p.rev.loopActive || p.rev.loopGen != gen || p.rev.closed.Load() || p.rev.activeShards.Load() == 0 {
		p.rev.loopMu.Unlock()
		return
	}
	if p.rev.loopCtx == nil {
		loopCtx, loopCancel := context.WithCancel(context.Background()) //nolint:gosec // canceled in stopRevocationLoopLocked()
		p.rev.loopCtx = func() context.Context { return loopCtx }
		p.rev.loopCancel = loopCancel
	}
	loopCtx := p.rev.loopCtx()
	slot := p.rev.nextSlot
	p.rev.nextSlot = (slot + 1) & (credentialRecheckPhases - 1)
	delay := p.nextPhaseDelayLocked(slot)
	p.armTimerLocked(delay)
	p.rev.loopMu.Unlock()

	p.dispatchRevocationSlot(loopCtx, slot)
}

func (p *CredentialProxy) watchCredential(parent context.Context, id credentialIdentity, expires time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadline(parent, expires)
	if p.Resolver == nil || ctx.Err() != nil {
		return ctx, cancel
	}
	if p.rev.closed.Load() {
		cancel()
		return ctx, cancel
	}

	shard := &p.rev.shards[id.shardIndex()]
	var (
		watch *credentialWatch
		reqID uint64
	)
	shard.mu.RLock()
	if shard.closed {
		shard.mu.RUnlock()
		cancel()
		return ctx, cancel
	}
	if cur := shard.watches[id]; cur != nil {
		cur.mu.Lock()
		if !cur.stopped {
			reqID = cur.addRequestLocked(cancel)
			watch = cur
		}
		cur.mu.Unlock()
	}
	shard.mu.RUnlock()

	if watch == nil {
		startedFirst := false
		shard.mu.Lock()
		if shard.closed {
			shard.mu.Unlock()
			cancel()
			return ctx, cancel
		}
		if shard.watches == nil {
			shard.watches = make(map[credentialIdentity]*credentialWatch)
		}
		watch = shard.watches[id]
		if watch == nil {
			watch = &credentialWatch{
				nextReqID:   1,
				firstID:     1,
				firstCancel: cancel,
			}
			reqID = 1
			wasEmpty := len(shard.watches) == 0
			shard.watches[id] = watch
			if wasEmpty {
				startedFirst = p.rev.activeShards.Add(1) == 1
			}
		} else {
			watch.mu.Lock()
			reqID = watch.addRequestLocked(cancel)
			watch.mu.Unlock()
		}
		shard.mu.Unlock()
		if startedFirst {
			p.ensureRevocationLoop()
		}
	}

	release := func() {
		shard.mu.RLock()
		if shard.watches[id] != watch {
			shard.mu.RUnlock()
			return
		}
		watch.mu.Lock()
		empty := watch.removeRequestLocked(reqID)
		watch.mu.Unlock()
		shard.mu.RUnlock()
		if !empty {
			return
		}

		var (
			toStop        *credentialWatch
			droppedToZero bool
		)
		shard.mu.Lock()
		if shard.watches[id] == watch {
			watch.mu.Lock()
			if watch.firstID == 0 && len(watch.requests) == 0 {
				watch.stopped = true
				delete(shard.watches, id)
				toStop = watch
				if len(shard.watches) == 0 {
					droppedToZero = p.rev.activeShards.Add(-1) == 0
				}
			}
			watch.mu.Unlock()
		}
		shard.mu.Unlock()
		if droppedToZero {
			p.maybeStopRevocationLoop()
		}
		if toStop != nil {
			toStop.stop()
		}
	}
	stop := context.AfterFunc(ctx, release)
	return ctx, func() {
		if stop() {
			release()
		}
		cancel()
	}
}

type dueCredentialWatch struct {
	id    credentialIdentity
	watch *credentialWatch
}

func (p *CredentialProxy) effectiveRecheckInterval() time.Duration {
	if p.recheckInterval > 0 {
		return p.recheckInterval
	}
	return credentialRecheckInterval
}

func (p *CredentialProxy) recheckSemaphore() chan struct{} {
	p.recheckSemOnce.Do(func() {
		p.recheckSem = make(chan struct{}, credentialRecheckMaxConcurrency)
	})
	return p.recheckSem
}

func (p *CredentialProxy) acquireRecheckSlot(loopCtx, ctx context.Context) bool {
	if loopCtx.Err() != nil || ctx.Err() != nil {
		return false
	}
	sem := p.recheckSemaphore()
	select {
	case sem <- struct{}{}:
		if loopCtx.Err() != nil || ctx.Err() != nil {
			<-sem
			return false
		}
		return true
	case <-loopCtx.Done():
		return false
	case <-ctx.Done():
		return false
	}
}

func (p *CredentialProxy) releaseRecheckSlot() {
	<-p.recheckSemaphore()
}

func hasActiveCredentialWatch(chunk []dueCredentialWatch) bool {
	for _, item := range chunk {
		if item.watch.ctx().Err() == nil {
			return true
		}
	}
	return false
}

func claimNextRecheckUnit(next *atomic.Int64, limit int64) (int, bool) {
	for {
		cur := next.Load()
		if cur >= limit {
			return 0, false
		}
		if next.CompareAndSwap(cur, cur+1) {
			return int(cur), true
		}
	}
}

func (p *CredentialProxy) dispatchRecheckUnits(
	loopCtx context.Context,
	total int,
	deadline time.Time,
	runUnit func(int),
	expireUnit func(int),
) {
	if total <= credentialRecheckMaxConcurrency {
		for i := range total {
			go runUnit(i)
		}
		return
	}

	var next atomic.Int64
	limit := int64(total)
	tickCtx, tickCancel := context.WithDeadline(loopCtx, deadline)
	stopSweep := context.AfterFunc(tickCtx, func() {
		defer tickCancel()
		start := int(next.Swap(limit))
		for i := start; i < total; i++ {
			expireUnit(i)
		}
	})

	for range credentialRecheckMaxConcurrency {
		go func() {
			for {
				i, ok := claimNextRecheckUnit(&next, limit)
				if !ok {
					return
				}
				if i == total-1 && stopSweep() {
					tickCancel()
				}
				runUnit(i)
			}
		}()
	}
}

func (p *CredentialProxy) dispatchRevocationSlot(loopCtx context.Context, slot int) {
	if p.rev.closed.Load() || loopCtx.Err() != nil {
		return
	}
	deadline := time.Now().Add(p.effectiveRecheckInterval())
	var due []dueCredentialWatch
	for s := slot; s < credentialWatchShards; s += credentialRecheckPhases {
		shard := &p.rev.shards[s]
		shard.mu.RLock()
		if !shard.closed && len(shard.watches) > 0 && loopCtx.Err() == nil {
			for id, watch := range shard.watches {
				if watch.inFlight.CompareAndSwap(false, true) {
					due = append(due, dueCredentialWatch{id: id, watch: watch})
				}
			}
		}
		shard.mu.RUnlock()
	}
	if len(due) == 0 {
		return
	}

	if batchResolver, ok := p.Resolver.(BatchCredentialCallerResolver); ok && len(due) > 1 {
		p.dispatchCredentialBatches(loopCtx, batchResolver, due, deadline)
		return
	}

	p.dispatchRecheckUnits(
		loopCtx,
		len(due),
		deadline,
		func(i int) {
			item := due[i]
			p.recheckSingleCredential(loopCtx, item.id, item.watch, deadline)
		},
		func(i int) {
			item := due[i]
			defer item.watch.inFlight.Store(false)
			if loopCtx.Err() == nil && item.watch.ctx().Err() == nil {
				p.revokeWatch(item.id, item.watch)
			}
		},
	)
}

func (p *CredentialProxy) recheckSingleCredential(loopCtx context.Context, id credentialIdentity, watch *credentialWatch, deadline time.Time) {
	defer watch.inFlight.Store(false)
	if loopCtx.Err() != nil {
		return
	}
	lifetime := watch.ctx()
	if lifetime.Err() != nil {
		return
	}
	ctx, cancel := context.WithDeadline(lifetime, deadline)
	defer cancel()

	if !p.acquireRecheckSlot(loopCtx, ctx) {
		if loopCtx.Err() == nil && lifetime.Err() == nil {
			p.revokeWatch(id, watch)
		}
		return
	}

	var err error
	func() {
		defer p.releaseRecheckSlot()
		if loopCtx.Err() != nil || ctx.Err() != nil {
			return
		}
		_, err = p.Resolver.ResolveCaller(ctx, id.instanceID, id.serial)
	}()
	if loopCtx.Err() != nil || lifetime.Err() != nil {
		return
	}
	valid := err == nil && ctx.Err() == nil
	if !valid {
		p.revokeWatch(id, watch)
	}
}

func (p *CredentialProxy) dispatchCredentialBatches(loopCtx context.Context, resolver BatchCredentialCallerResolver, due []dueCredentialWatch, deadline time.Time) {
	numChunks := (len(due) + credentialRecheckBatchSize - 1) / credentialRecheckBatchSize
	p.dispatchRecheckUnits(
		loopCtx,
		numChunks,
		deadline,
		func(c int) {
			start := c * credentialRecheckBatchSize
			end := min(start+credentialRecheckBatchSize, len(due))
			p.recheckCredentialChunk(loopCtx, resolver, due[start:end], deadline)
		},
		func(c int) {
			start := c * credentialRecheckBatchSize
			end := min(start+credentialRecheckBatchSize, len(due))
			chunk := due[start:end]
			defer func() {
				for _, item := range chunk {
					item.watch.inFlight.Store(false)
				}
			}()
			if loopCtx.Err() != nil {
				return
			}
			for _, item := range chunk {
				if loopCtx.Err() != nil {
					return
				}
				if item.watch.ctx().Err() == nil {
					p.revokeWatch(item.id, item.watch)
				}
			}
		},
	)
}

func (p *CredentialProxy) recheckCredentialChunk(loopCtx context.Context, resolver BatchCredentialCallerResolver, chunk []dueCredentialWatch, deadline time.Time) {
	defer func() {
		for _, item := range chunk {
			item.watch.inFlight.Store(false)
		}
	}()
	if loopCtx.Err() != nil || !hasActiveCredentialWatch(chunk) {
		return
	}
	ctx, cancel := context.WithDeadline(loopCtx, deadline)
	defer cancel()

	if !p.acquireRecheckSlot(loopCtx, ctx) {
		if loopCtx.Err() != nil {
			return
		}
		for _, item := range chunk {
			if item.watch.ctx().Err() == nil {
				p.revokeWatch(item.id, item.watch)
			}
		}
		return
	}

	var (
		active  []dueCredentialWatch
		callers []CredentialCaller
		results map[CredentialCaller]bool
		err     error
	)
	func() {
		defer p.releaseRecheckSlot()
		active = make([]dueCredentialWatch, 0, len(chunk))
		callers = make([]CredentialCaller, 0, len(chunk))
		for _, item := range chunk {
			if item.watch.ctx().Err() != nil {
				continue
			}
			active = append(active, item)
			callers = append(callers, CredentialCaller{InstanceID: item.id.instanceID, CertSerial: item.id.serial})
		}
		if len(active) == 0 || ctx.Err() != nil {
			return
		}
		results, err = resolver.ResolveCallers(ctx, callers)
	}()
	if len(active) == 0 || loopCtx.Err() != nil {
		return
	}
	timedOut := ctx.Err() != nil
	for i, item := range active {
		if item.watch.ctx().Err() != nil {
			continue
		}
		if err != nil || timedOut || !results[callers[i]] {
			p.revokeWatch(item.id, item.watch)
		}
	}
}

func (p *CredentialProxy) revokeWatch(id credentialIdentity, watch *credentialWatch) {
	shard := &p.rev.shards[id.shardIndex()]
	var (
		toStop        *credentialWatch
		droppedToZero bool
	)
	shard.mu.Lock()
	if shard.watches[id] == watch {
		delete(shard.watches, id)
		toStop = watch
		if len(shard.watches) == 0 {
			droppedToZero = p.rev.activeShards.Add(-1) == 0
		}
	}
	shard.mu.Unlock()
	if droppedToZero {
		p.maybeStopRevocationLoop()
	}
	if toStop != nil {
		toStop.stop()
	}
}
