package egress

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const (
	flowCheckInterval     = 2 * time.Second
	tunnelPolicyLifetime  = 55 * time.Second
	maxRevokeCloseWorkers = 32
)

type policySnapshot struct {
	matcher        policyMatcher
	until          time.Time
	earliestExpiry time.Time
}

func matcherEarliestExpiry(m policyMatcher) time.Time {
	switch v := m.(type) {
	case nil:
		return time.Time{}
	case interface{ EarliestExpiry() time.Time }:
		return v.EarliestExpiry()
	case Policy:
		var earliest time.Time
		for i := range v.Rules {
			exp := v.Rules[i].ExpiresAt
			if !exp.IsZero() && (earliest.IsZero() || exp.Before(earliest)) {
				earliest = exp
			}
		}
		return earliest
	default:
		return time.Time{}
	}
}

func newPolicySnapshot(m policyMatcher, until time.Time) *policySnapshot {
	return &policySnapshot{
		matcher:        m,
		until:          until,
		earliestExpiry: matcherEarliestExpiry(m),
	}
}

func (s *policySnapshot) current(now time.Time) policyMatcher {
	if s == nil || (!s.until.IsZero() && !now.Before(s.until)) {
		return nil
	}
	return s.matcher
}

func (s *policySnapshot) nextExpiry() time.Time {
	if s == nil {
		return time.Time{}
	}
	if s.until.IsZero() {
		return s.earliestExpiry
	}
	if s.earliestExpiry.IsZero() || s.until.Before(s.earliestExpiry) {
		return s.until
	}
	return s.earliestExpiry
}

type revokedFlow struct {
	cancel   context.CancelFunc
	upstream net.Conn
	client   net.Conn
}

func closeRevokedFlows(revoked []revokedFlow) {
	if len(revoked) == 0 {
		return
	}
	var clients []net.Conn
	for _, r := range revoked {
		if r.cancel != nil {
			r.cancel()
		}
		if r.upstream != nil {
			_ = r.upstream.Close()
		}
		if r.client != nil {
			clients = append(clients, r.client)
		}
	}
	if len(clients) == 0 {
		return
	}
	if len(clients) == 1 {
		go func(c net.Conn) {
			_ = c.Close()
		}(clients[0])
		return
	}
	workers := min(len(clients), maxRevokeCloseWorkers)
	var next atomic.Int64
	for range workers {
		go func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= len(clients) {
					return
				}
				_ = clients[i].Close()
			}
		}()
	}
}

type flowPolicy struct {
	client Client
	snap   atomic.Pointer[policySnapshot]
	mu     sync.Mutex
	active map[*activeFlow]struct{}
}

func newFlowPolicy(client Client, matcher policyMatcher, until time.Time) *flowPolicy {
	p := &flowPolicy{client: client}
	p.snap.Store(newPolicySnapshot(matcher, until))
	return p
}

func (p *flowPolicy) matches(c Client) bool {
	return p.client.InstanceID == c.InstanceID && p.client.TenantID == c.TenantID &&
		p.client.ProjectID == c.ProjectID && p.client.IP.Unmap() == c.IP.Unmap()
}

func (p *flowPolicy) current(now time.Time) policyMatcher {
	return p.snap.Load().current(now)
}

func (p *flowPolicy) domainAllowed(host string, port uint16, now time.Time) bool {
	m := p.current(now)
	return m != nil && m.DomainAllowed(host, port, now)
}

func (p *flowPolicy) extendUntil(matcher *Matcher, lifetime time.Duration, nowFn func() time.Time) bool {
	if matcher == nil || lifetime <= 0 {
		return false
	}
	p.mu.Lock()
	now := time.Now()
	if nowFn != nil {
		now = nowFn()
	}
	cur := p.snap.Load()
	if cur != nil &&
		cur.matcher == policyMatcher(matcher) &&
		(cur.until.IsZero() || now.Before(cur.until)) &&
		(cur.earliestExpiry.IsZero() || now.Before(cur.earliestExpiry)) {
		p.snap.Store(&policySnapshot{
			matcher:        matcher,
			until:          now.Add(lifetime),
			earliestExpiry: cur.earliestExpiry,
		})
		p.mu.Unlock()
		return true
	}
	p.mu.Unlock()
	return false
}

func (p *flowPolicy) replaceCollect(next policyMatcher, until time.Time) []revokedFlow {
	nextSnap := newPolicySnapshot(next, until)
	p.mu.Lock()
	oldSnap := p.snap.Load()
	var revoked []revokedFlow
	for f := range p.active {
		now := f.proxy.now()
		if !f.allowed(oldSnap.current(now), now) || !f.allowed(nextSnap.current(now), now) {
			revoked = append(revoked, f.markRevokedLocked())
			delete(p.active, f)
		}
	}
	p.snap.Store(nextSnap)
	p.mu.Unlock()
	return revoked
}

func (p *flowPolicy) sweepExpiredCollect(revoked []revokedFlow) []revokedFlow {
	p.mu.Lock()
	snap := p.snap.Load()
	for f := range p.active {
		now := f.proxy.now()
		if !f.allowed(snap.current(now), now) {
			revoked = append(revoked, f.markRevokedLocked())
			delete(p.active, f)
		}
	}
	p.mu.Unlock()
	return revoked
}

func (p *flowPolicy) revokeAllForProxyCollect(proxy *Proxy, revoked []revokedFlow) []revokedFlow {
	p.mu.Lock()
	for f := range p.active {
		if f.proxy != proxy {
			continue
		}
		revoked = append(revoked, f.markRevokedLocked())
		delete(p.active, f)
	}
	p.mu.Unlock()
	return revoked
}

type activeFlow struct {
	proxy      *Proxy
	policy     *flowPolicy
	host       string
	addr       netip.Addr
	port       uint16
	viaDomain  bool
	publicOnly bool

	done           <-chan struct{}
	cancel         context.CancelFunc
	stopAfter      func() bool
	tracked        bool
	upstream       net.Conn
	client         net.Conn
	revoked        bool
	upstreamClosed bool
	clientClosed   bool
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

func (f *activeFlow) markRevokedLocked() revokedFlow {
	f.revoked = true
	r := revokedFlow{cancel: f.cancel}
	if f.upstream != nil && !f.upstreamClosed {
		f.upstreamClosed = true
		r.upstream = f.upstream
	}
	if f.client != nil && !f.clientClosed {
		f.clientClosed = true
		r.client = f.client
	}
	return r
}

func (f *activeFlow) register(ctx context.Context) (context.Context, bool) {
	if f.proxy.isClosed() {
		return nil, false
	}
	p := f.policy
	p.mu.Lock()
	defer p.mu.Unlock()
	now := f.proxy.now()
	if f.proxy.isClosed() || ctx.Err() != nil || !f.allowed(p.current(now), now) {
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

func (f *activeFlow) setUpstreamAndCheck(conn net.Conn) bool {
	p := f.policy
	p.mu.Lock()
	now := f.proxy.now()
	valid := !f.revoked && !f.proxy.isClosed() && f.allowed(p.current(now), now)
	if valid {
		select {
		case <-f.done:
			valid = false
		default:
		}
	}
	if !valid {
		p.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
		return false
	}
	f.upstream = conn
	p.mu.Unlock()
	return true
}

func (f *activeFlow) attachClient(ctx context.Context, client net.Conn) bool {
	p := f.policy
	if !f.proxy.trackFlow(p) {
		p.mu.Lock()
		delete(p.active, f)
		r := f.markRevokedLocked()
		p.mu.Unlock()
		closeRevokedFlows([]revokedFlow{r})
		_ = client.Close()
		return false
	}
	p.mu.Lock()
	now := f.proxy.now()
	if f.revoked || f.proxy.isClosed() || ctx.Err() != nil || !f.allowed(p.current(now), now) {
		delete(p.active, f)
		r := f.markRevokedLocked()
		p.mu.Unlock()
		f.proxy.untrackFlow(p)
		closeRevokedFlows([]revokedFlow{r})
		_ = client.Close()
		return false
	}
	f.client = client
	f.tracked = true
	p.mu.Unlock()
	f.stopAfter = context.AfterFunc(ctx, f.revoke)
	return true
}

func (f *activeFlow) revoke() {
	p := f.policy
	p.mu.Lock()
	delete(p.active, f)
	r := f.markRevokedLocked()
	p.mu.Unlock()
	closeRevokedFlows([]revokedFlow{r})
}

func (f *activeFlow) close() {
	if f.stopAfter != nil {
		f.stopAfter()
	}
	p := f.policy
	p.mu.Lock()
	delete(p.active, f)
	cancel := f.cancel
	var up net.Conn
	if f.upstream != nil && !f.upstreamClosed {
		f.upstreamClosed = true
		up = f.upstream
	}
	tracked := f.tracked
	f.tracked = false
	p.mu.Unlock()
	if tracked {
		f.proxy.untrackFlow(p)
	}
	if cancel != nil {
		cancel()
	}
	if up != nil {
		_ = up.Close()
	}
}

type flowSweeper struct {
	closedFlag atomic.Bool
	mu         sync.Mutex
	policies   map[*flowPolicy]int
	total      int
	running    bool
	closed     bool
	stopCh     chan struct{}
	wg         sync.WaitGroup
}

func (s *flowSweeper) isClosed() bool {
	return s.closedFlag.Load()
}

func (s *flowSweeper) track(proxy *Proxy, p *flowPolicy) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	if s.policies == nil {
		s.policies = make(map[*flowPolicy]int)
	}
	s.policies[p]++
	s.total++
	if !s.running {
		stopCh := make(chan struct{})
		s.stopCh = stopCh
		s.running = true
		s.wg.Add(1)
		go s.loop(proxy, stopCh)
	}
	s.mu.Unlock()
	return true
}

func (s *flowSweeper) untrack(p *flowPolicy) {
	s.mu.Lock()
	if n := s.policies[p]; n <= 1 {
		delete(s.policies, p)
	} else {
		s.policies[p] = n - 1
	}
	if s.total > 0 {
		s.total--
	}
	if s.total == 0 && s.running {
		close(s.stopCh)
		s.running = false
		s.stopCh = nil
	}
	s.mu.Unlock()
}

func (s *flowSweeper) close(proxy *Proxy) {
	s.mu.Lock()
	s.closed = true
	s.closedFlag.Store(true)
	policies := make([]*flowPolicy, 0, len(s.policies))
	for p := range s.policies {
		policies = append(policies, p)
	}
	if s.running {
		close(s.stopCh)
		s.running = false
		s.stopCh = nil
	}
	s.mu.Unlock()

	var revoked []revokedFlow
	for _, p := range policies {
		revoked = p.revokeAllForProxyCollect(proxy, revoked)
	}
	closeRevokedFlows(revoked)
	s.wg.Wait()
}

func (s *flowSweeper) loop(proxy *Proxy, stopCh <-chan struct{}) {
	defer s.wg.Done()
	tick := time.NewTicker(flowCheckInterval)
	defer tick.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-tick.C:
			s.sweep(proxy)
		}
	}
}

func (s *flowSweeper) sweep(proxy *Proxy) {
	now := proxy.now()
	var candidates []*flowPolicy
	s.mu.Lock()
	for p := range s.policies {
		snap := p.snap.Load()
		if snap == nil {
			candidates = append(candidates, p)
			continue
		}
		exp := snap.nextExpiry()
		if !exp.IsZero() && !now.Before(exp) {
			candidates = append(candidates, p)
		}
	}
	s.mu.Unlock()
	if len(candidates) == 0 {
		return
	}
	var revoked []revokedFlow
	for _, p := range candidates {
		revoked = p.sweepExpiredCollect(revoked)
	}
	closeRevokedFlows(revoked)
}
