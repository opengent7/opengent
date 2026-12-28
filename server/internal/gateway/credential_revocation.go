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
)

type credentialIdentity struct {
	instanceID string
	serial     string
}

type credentialWatch struct {
	mu       sync.Mutex
	stopped  bool
	ctx      func() context.Context
	cancel   context.CancelFunc
	inFlight atomic.Bool
	requests map[context.Context]context.CancelFunc
}

func (watch *credentialWatch) stop() {
	watch.mu.Lock()
	watch.stopped = true
	reqs := watch.requests
	watch.requests = nil
	watch.mu.Unlock()
	watch.cancel()
	for _, cancel := range reqs {
		cancel()
	}
}

func (p *CredentialProxy) startRevocationLoopLocked() {
	if p.revocationStop != nil {
		return
	}
	stopCh := make(chan struct{})
	loopCtx, loopCancel := context.WithCancel(context.Background())
	p.revocationStop = stopCh
	p.revocationCancel = loopCancel
	go p.runRevocationLoop(loopCtx, stopCh)
}

func (p *CredentialProxy) stopRevocationLoopLocked() {
	if p.revocationStop != nil {
		close(p.revocationStop)
		p.revocationStop = nil
	}
	if p.revocationCancel != nil {
		p.revocationCancel()
		p.revocationCancel = nil
	}
}

func (p *CredentialProxy) watchCredential(parent context.Context, id credentialIdentity, expires time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadline(parent, expires)
	if p.Resolver == nil || ctx.Err() != nil {
		return ctx, cancel
	}

	var watch *credentialWatch
	p.watchMu.RLock()
	if p.closed {
		p.watchMu.RUnlock()
		cancel()
		return ctx, cancel
	}
	if cur := p.watches[id]; cur != nil {
		cur.mu.Lock()
		if !cur.stopped {
			cur.requests[ctx] = cancel
			watch = cur
		}
		cur.mu.Unlock()
	}
	p.watchMu.RUnlock()

	if watch == nil {
		p.watchMu.Lock()
		if p.closed {
			p.watchMu.Unlock()
			cancel()
			return ctx, cancel
		}
		if p.watches == nil {
			p.watches = make(map[credentialIdentity]*credentialWatch)
		}
		watch = p.watches[id]
		if watch == nil {
			lifetime, stop := context.WithCancel(context.Background())
			watch = &credentialWatch{
				ctx:      func() context.Context { return lifetime },
				cancel:   stop,
				requests: make(map[context.Context]context.CancelFunc),
			}
			p.watches[id] = watch
			p.startRevocationLoopLocked()
		}
		watch.mu.Lock()
		watch.requests[ctx] = cancel
		watch.mu.Unlock()
		p.watchMu.Unlock()
	}

	release := func() {
		p.watchMu.RLock()
		if p.watches[id] != watch {
			p.watchMu.RUnlock()
			return
		}
		watch.mu.Lock()
		delete(watch.requests, ctx)
		empty := len(watch.requests) == 0
		watch.mu.Unlock()
		p.watchMu.RUnlock()
		if !empty {
			return
		}

		var toStop *credentialWatch
		p.watchMu.Lock()
		if p.watches[id] == watch {
			watch.mu.Lock()
			if len(watch.requests) == 0 {
				watch.stopped = true
				delete(p.watches, id)
				toStop = watch
				if len(p.watches) == 0 {
					p.stopRevocationLoopLocked()
				}
			}
			watch.mu.Unlock()
		}
		p.watchMu.Unlock()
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

func (p *CredentialProxy) runRevocationLoop(loopCtx context.Context, stopCh <-chan struct{}) {
	ticker := time.NewTicker(p.effectiveRecheckInterval())
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			p.dispatchRevocationTick(loopCtx)
		}
	}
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

func (p *CredentialProxy) dispatchRevocationTick(loopCtx context.Context) {
	deadline := time.Now().Add(p.effectiveRecheckInterval())
	p.watchMu.RLock()
	if p.closed || len(p.watches) == 0 || loopCtx.Err() != nil {
		p.watchMu.RUnlock()
		return
	}
	due := make([]dueCredentialWatch, 0, len(p.watches))
	for id, watch := range p.watches {
		if watch.inFlight.CompareAndSwap(false, true) {
			due = append(due, dueCredentialWatch{id: id, watch: watch})
		}
	}
	p.watchMu.RUnlock()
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
	var toStop *credentialWatch
	p.watchMu.Lock()
	if p.watches[id] == watch {
		delete(p.watches, id)
		toStop = watch
		if len(p.watches) == 0 {
			p.stopRevocationLoopLocked()
		}
	}
	p.watchMu.Unlock()
	if toStop != nil {
		toStop.stop()
	}
}
