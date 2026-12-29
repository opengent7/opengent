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

func matcherNextExpiryAfter(m policyMatcher, after time.Time) time.Time {
	switch v := m.(type) {
	case nil:
		return time.Time{}
	case interface{ NextExpiryAfter(time.Time) time.Time }:
		return v.NextExpiryAfter(after)
	case interface{ EarliestExpiry() time.Time }:
		exp := v.EarliestExpiry()
		if !after.IsZero() && !after.Before(exp) {
			return time.Time{}
		}
		return exp
	case Policy:
		var next time.Time
		for i := range v.Rules {
			exp := v.Rules[i].ExpiresAt
			if exp.IsZero() || (!after.IsZero() && !after.Before(exp)) {
				continue
			}
			if next.IsZero() || exp.Before(next) {
				next = exp
			}
		}
		return next
	default:
		return time.Time{}
	}
}

func newPolicySnapshotAt(m policyMatcher, until, after time.Time) *policySnapshot {
	return &policySnapshot{
		matcher:        m,
		until:          until,
		earliestExpiry: matcherNextExpiryAfter(m, after),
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
	proxy    *Proxy
	cancel   context.CancelFunc
	upstream net.Conn
	client   net.Conn
}

type aborter interface {
	Abort() error
}

func forceCloseConn(c net.Conn) {
	if c == nil {
		return
	}
	if a, ok := c.(aborter); ok {
		_ = a.Abort()
		return
	}
	_ = c.Close()
}

type connCloseQueue struct {
	mu      sync.Mutex
	queue   []net.Conn
	head    int
	workers int
}

var fallbackClientCloser connCloseQueue

func (q *connCloseQueue) enqueue(conns ...net.Conn) {
	if len(conns) == 0 {
		return
	}
	q.mu.Lock()
	q.queue = append(q.queue, conns...)
	pending := len(q.queue) - q.head
	need := min(pending, maxRevokeCloseWorkers-q.workers)
	if need > 0 {
		q.workers += need
	}
	q.mu.Unlock()
	for range need {
		go q.drain()
	}
}

func (q *connCloseQueue) drain() {
	for {
		q.mu.Lock()
		if q.head >= len(q.queue) {
			q.queue = nil
			q.head = 0
			q.workers--
			q.mu.Unlock()
			return
		}
		c := q.queue[q.head]
		q.queue[q.head] = nil
		q.head++
		if q.head >= len(q.queue) {
			q.queue = q.queue[:0]
			q.head = 0
		} else if q.head >= 64 && q.head*2 >= len(q.queue) {
			n := copy(q.queue, q.queue[q.head:])
			clear(q.queue[n:])
			q.queue = q.queue[:n]
			q.head = 0
		}
		q.mu.Unlock()
		forceCloseConn(c)
	}
}

func closeRevokedFlows(revoked []revokedFlow) {
	if len(revoked) == 0 {
		return
	}
	var firstProxy *Proxy
	sameProxy := true
	var clients []net.Conn
	for _, r := range revoked {
		if r.cancel != nil {
			r.cancel()
		}
		if r.upstream != nil {
			forceCloseConn(r.upstream)
		}
		if r.client != nil {
			if a, ok := r.client.(aborter); ok {
				_ = a.Abort()
				continue
			}
			if len(clients) == 0 {
				firstProxy = r.proxy
			} else if r.proxy != firstProxy {
				sameProxy = false
			}
			clients = append(clients, r.client)
		}
	}
	if len(clients) == 0 {
		return
	}
	if sameProxy {
		if firstProxy != nil {
			firstProxy.sweeper.clientCloser.enqueue(clients...)
		} else {
			fallbackClientCloser.enqueue(clients...)
		}
		return
	}
	for _, r := range revoked {
		if r.client == nil {
			continue
		}
		if _, ok := r.client.(aborter); ok {
			continue
		}
		if r.proxy != nil {
			r.proxy.sweeper.clientCloser.enqueue(r.client)
		} else {
			fallbackClientCloser.enqueue(r.client)
		}
	}
}

type flowPolicy struct {
	client Client
	snap   atomic.Pointer[policySnapshot]
	mu     sync.Mutex
	active map[*activeFlow]struct{}
}

func newFlowPolicy(client Client, matcher policyMatcher, until time.Time) *flowPolicy {
	return newFlowPolicyAt(client, matcher, until, time.Time{})
}

func newFlowPolicyAt(client Client, matcher policyMatcher, until, now time.Time) *flowPolicy {
	p := &flowPolicy{client: client}
	p.snap.Store(newPolicySnapshotAt(matcher, until, now))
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
	return p.replaceCollectAt(next, until, time.Time{})
}

func (p *flowPolicy) replaceCollectAt(next policyMatcher, until, fallbackNow time.Time) []revokedFlow {
	p.mu.Lock()
	oldSnap := p.snap.Load()
	var (
		revoked []revokedFlow
		minNow  time.Time
	)
	for f := range p.active {
		now := f.proxy.now()
		if minNow.IsZero() || now.Before(minNow) {
			minNow = now
		}
		var nextMatcher policyMatcher
		if until.IsZero() || now.Before(until) {
			nextMatcher = next
		}
		if !f.allowed(oldSnap.current(now), now) || !f.allowed(nextMatcher, now) {
			revoked = append(revoked, f.markRevokedLocked())
			delete(p.active, f)
		}
	}
	evalAt := minNow
	if evalAt.IsZero() {
		evalAt = fallbackNow
	}
	p.snap.Store(newPolicySnapshotAt(next, until, evalAt))
	p.mu.Unlock()
	return revoked
}

func (p *flowPolicy) sweepExpiredCollect(proxy *Proxy, revoked []revokedFlow) []revokedFlow {
	p.mu.Lock()
	snap := p.snap.Load()
	if snap == nil {
		for f := range p.active {
			revoked = append(revoked, f.markRevokedLocked())
			delete(p.active, f)
		}
		p.mu.Unlock()
		return revoked
	}
	var (
		baseNow    time.Time
		hasBaseNow bool
		minNow     time.Time
	)
	if proxy != nil {
		baseNow = proxy.now()
		hasBaseNow = true
		minNow = baseNow
	}
	for f := range p.active {
		var now time.Time
		if hasBaseNow && f.proxy == proxy {
			now = baseNow
		} else {
			now = f.proxy.now()
		}
		if minNow.IsZero() || now.Before(minNow) {
			minNow = now
		}
		if !f.allowed(snap.current(now), now) {
			revoked = append(revoked, f.markRevokedLocked())
			delete(p.active, f)
		}
	}
	if !minNow.IsZero() && !snap.earliestExpiry.IsZero() && !minNow.Before(snap.earliestExpiry) {
		nextRuleExpiry := matcherNextExpiryAfter(snap.matcher, minNow)
		if !nextRuleExpiry.Equal(snap.earliestExpiry) {
			p.snap.Store(&policySnapshot{
				matcher:        snap.matcher,
				until:          snap.until,
				earliestExpiry: nextRuleExpiry,
			})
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
	r := revokedFlow{proxy: f.proxy, cancel: f.cancel}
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
	now := f.proxy.now()
	snap := p.snap.Load()
	if f.proxy.isClosed() || ctx.Err() != nil || !f.allowed(snap.current(now), now) {
		p.mu.Unlock()
		return nil, false
	}
	if regNext := matcherNextExpiryAfter(snap.matcher, now); !regNext.IsZero() && (snap.earliestExpiry.IsZero() || regNext.Before(snap.earliestExpiry)) {
		p.snap.Store(&policySnapshot{
			matcher:        snap.matcher,
			until:          snap.until,
			earliestExpiry: regNext,
		})
	}
	flowCtx, cancel := context.WithCancel(ctx)
	f.cancel = cancel
	f.done = flowCtx.Done()
	if p.active == nil {
		p.active = make(map[*activeFlow]struct{})
	}
	p.active[f] = struct{}{}
	p.mu.Unlock()

	if !f.proxy.sweeper.registerDial(f, cancel) {
		p.mu.Lock()
		delete(p.active, f)
		f.revoked = true
		p.mu.Unlock()
		cancel()
		return nil, false
	}
	return flowCtx, true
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
	closedFlag   atomic.Bool
	clientCloser connCloseQueue
	mu           sync.Mutex
	policies     map[*flowPolicy]int
	dialing      map[*activeFlow]context.CancelFunc
	total        int
	running      bool
	closed       bool
	stopCh       chan struct{}
	wg           sync.WaitGroup
}

func (s *flowSweeper) isClosed() bool {
	return s.closedFlag.Load()
}

func (s *flowSweeper) registerDial(f *activeFlow, cancel context.CancelFunc) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	if s.dialing == nil {
		s.dialing = make(map[*activeFlow]context.CancelFunc)
	}
	s.dialing[f] = cancel
	s.mu.Unlock()
	return true
}

func (s *flowSweeper) unregisterDial(f *activeFlow) {
	s.mu.Lock()
	delete(s.dialing, f)
	s.mu.Unlock()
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
	var dialCancels []context.CancelFunc
	if len(s.dialing) > 0 {
		dialCancels = make([]context.CancelFunc, 0, len(s.dialing))
		for _, cancel := range s.dialing {
			dialCancels = append(dialCancels, cancel)
		}
		clear(s.dialing)
	}
	if s.running {
		close(s.stopCh)
		s.running = false
		s.stopCh = nil
	}
	s.mu.Unlock()

	for _, cancel := range dialCancels {
		cancel()
	}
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
		revoked = p.sweepExpiredCollect(proxy, revoked)
	}
	closeRevokedFlows(revoked)
}
