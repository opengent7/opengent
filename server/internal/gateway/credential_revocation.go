package gateway

import (
	"context"
	"time"
)

const credentialRecheckInterval = time.Second

type credentialIdentity struct {
	instanceID string
	serial     string
}

type credentialWatch struct {
	timer    *time.Timer
	cancel   context.CancelFunc
	requests map[context.Context]context.CancelFunc
}

func (watch *credentialWatch) stop() {
	watch.timer.Stop()
	watch.cancel()
	for _, cancel := range watch.requests {
		cancel()
	}
}

func (p *CredentialProxy) watchCredential(parent context.Context, id credentialIdentity, expires time.Time) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadline(parent, expires)
	if p.Resolver == nil || ctx.Err() != nil {
		return ctx, cancel
	}
	p.watchMu.Lock()
	if p.closed {
		p.watchMu.Unlock()
		cancel()
		return ctx, cancel
	}
	if p.watches == nil {
		p.watches = make(map[credentialIdentity]*credentialWatch)
	}
	watch := p.watches[id]
	if watch == nil {
		lifetime, stop := context.WithCancel(context.Background())
		watch = &credentialWatch{cancel: stop, requests: make(map[context.Context]context.CancelFunc)}
		p.watches[id] = watch
		watch.timer = time.AfterFunc(credentialRecheckInterval, func() {
			p.recheckCredential(lifetime, id, watch)
		})
	}
	watch.requests[ctx] = cancel
	p.watchMu.Unlock()

	release := func() {
		p.watchMu.Lock()
		defer p.watchMu.Unlock()
		if p.watches[id] != watch {
			return
		}
		delete(watch.requests, ctx)
		if len(watch.requests) == 0 {
			delete(p.watches, id)
			watch.stop()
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

func (p *CredentialProxy) recheckCredential(lifetime context.Context, id credentialIdentity, watch *credentialWatch) {
	if lifetime.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(lifetime, credentialRecheckInterval)
	_, err := p.Resolver.ResolveCaller(ctx, id.instanceID, id.serial)
	valid := err == nil && ctx.Err() == nil
	cancel()

	p.watchMu.Lock()
	if p.watches[id] != watch {
		p.watchMu.Unlock()
		return
	}
	if valid {
		watch.timer.Reset(credentialRecheckInterval)
		p.watchMu.Unlock()
		return
	}
	delete(p.watches, id)
	p.watchMu.Unlock()
	watch.stop()
}
