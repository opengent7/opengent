package egress

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	flowCheckInterval    = 2 * time.Second
	tunnelPolicyLifetime = 55 * time.Second
)

type flowPolicy struct {
	client  Client
	mu      sync.Mutex
	matcher policyMatcher
	until   time.Time
	active  map[*activeFlow]struct{}
}

func (p *flowPolicy) matches(c Client) bool {
	return p.client.InstanceID == c.InstanceID && p.client.TenantID == c.TenantID &&
		p.client.ProjectID == c.ProjectID && p.client.IP.Unmap() == c.IP.Unmap()
}

func (p *flowPolicy) current(now time.Time) policyMatcher {
	if !p.until.IsZero() && !now.Before(p.until) {
		return nil
	}
	return p.matcher
}

func (p *flowPolicy) domainAllowed(host string, port uint16, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := p.current(now)
	return m != nil && m.DomainAllowed(host, port, now)
}

func (p *flowPolicy) replace(next policyMatcher, until time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for f := range p.active {
		now := f.proxy.Now()
		if !f.allowed(p.current(now), now) || !f.allowed(next, now) {
			f.cancel()
		}
	}
	p.matcher, p.until = next, until
}

type activeFlow struct {
	proxy      *Proxy
	policy     *flowPolicy
	host       string
	addr       netip.Addr
	port       uint16
	viaDomain  bool
	publicOnly bool
	done       <-chan struct{}
	cancel     context.CancelFunc
	upstream   net.Conn
}

func (f *activeFlow) allowed(m policyMatcher, now time.Time) bool {
	if m == nil || (f.viaDomain && !m.DomainAllowed(f.host, f.port, now)) {
		return false
	}
	if f.publicOnly && isStrictPublicDisallowed(f.addr) {
		return false
	}
	if (!f.proxy.BlockPrivate || !IsPrivate(f.addr)) && m.AddressAllowed(f.addr, f.port, f.viaDomain, now) {
		return true
	}
	return !f.publicOnly && f.viaDomain && m.PlatformAddressAllowed(f.host, f.addr, f.port, now)
}

func (f *activeFlow) register(ctx context.Context) (context.Context, bool) {
	p := f.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	now := f.proxy.Now()
	if ctx.Err() != nil || !f.allowed(p.current(now), now) {
		return nil, false
	}
	ctx, f.cancel = context.WithCancel(ctx)
	f.done = ctx.Done()
	if p.active == nil {
		p.active = make(map[*activeFlow]struct{})
	}
	p.active[f] = struct{}{}
	return ctx, true
}

func (f *activeFlow) valid() bool {
	p := f.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	now := f.proxy.Now()
	select {
	case <-f.done:
		return false
	default:
		return f.allowed(p.current(now), now)
	}
}

func (f *activeFlow) close() {
	f.policy.mu.Lock()
	delete(f.policy.active, f)
	f.policy.mu.Unlock()
	f.cancel()
	if f.upstream != nil {
		_ = f.upstream.Close()
	}
}

func (f *activeFlow) watch(client net.Conn) {
	tick := time.NewTicker(flowCheckInterval)
	defer tick.Stop()
	for {
		select {
		case <-f.done:
		case <-tick.C:
			if f.valid() {
				continue
			}
		}
		f.policy.mu.Lock()
		_, active := f.policy.active[f]
		f.policy.mu.Unlock()
		if active {
			_ = f.upstream.Close()
			_ = client.Close()
		}
		return
	}
}
