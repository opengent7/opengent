package egress

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	TunnelModeConnect     = "connect"
	TunnelModeTransparent = "transparent"
)

const (
	blockFlushInterval        = 10 * time.Second
	maxMatcherCacheEntries    = 4096
	maxMatcherCacheScore      = 3
	rulesDigestChunkSize      = 32 << 10
	rulesDigestFlushThreshold = 28 << 10
)

type cachedTunnelMatcher struct {
	digest  [32]byte
	matcher *Matcher
	used    uint32
}

func bumpMatcherUsed(e *cachedTunnelMatcher) {
	for {
		s := atomic.LoadUint32(&e.used)
		if s >= maxMatcherCacheScore || atomic.CompareAndSwapUint32(&e.used, s, s+1) {
			return
		}
	}
}

type TunnelEgressConfig struct {
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)
	ResolveAll   func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial         func(ctx context.Context, network, address string) (net.Conn, error)
	SendBlocks   func(ctx context.Context, msg *tunnelv1.AgentMessage) error
	Now          func() time.Time
	Logger       *slog.Logger
	BlockPrivate bool
}

type TunnelEgress struct {
	proxy   *Proxy
	batcher *BlockBatcher
	now     func() time.Time

	compileRulesFn  func(*tunnelv1.EgressRules) (*Matcher, error)
	matcherSF       singleflight.Group
	matcherMu       sync.RWMutex
	matcherCache    map[[32]byte]*cachedTunnelMatcher
	matcherSlots    []*cachedTunnelMatcher
	matcherHand     int
	matcherCacheCap int

	mu       sync.RWMutex
	policies map[string]*flowPolicy
}

func NewTunnelEgress(cfg TunnelEgressConfig) *TunnelEgress {
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	defaultResolve := cfg.Resolve == nil
	if defaultResolve {
		cfg.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		}
		if cfg.ResolveAll == nil {
			cfg.ResolveAll = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
	}
	if cfg.Dial == nil {
		d := net.Dialer{Control: DialControlNoLoopback}
		cfg.Dial = d.DialContext
	}
	t := &TunnelEgress{
		now:          cfg.Now,
		matcherCache: make(map[[32]byte]*cachedTunnelMatcher),
		policies:     map[string]*flowPolicy{},
	}
	t.batcher = &BlockBatcher{Send: cfg.SendBlocks, Logger: cfg.Logger}
	t.proxy = &Proxy{
		Resolve: cfg.Resolve, ResolveAll: cfg.ResolveAll, Dial: cfg.Dial, Report: t, Now: cfg.Now, Logger: cfg.Logger,
		SniffTimeout: 10 * time.Second, DialTimeout: 10 * time.Second, BlockPrivate: cfg.BlockPrivate,
	}
	return t
}

func (t *TunnelEgress) Close() {
	if t.proxy != nil {
		t.proxy.Close()
	}
}

func (t *TunnelEgress) Run(ctx context.Context) {
	tick := time.NewTicker(blockFlushInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			t.batcher.Flush(fctx)
			cancel()
			return
		case <-tick.C:
			t.batcher.Flush(ctx)
		}
	}
}

type rulesDigestScratch struct {
	h       hash.Hash
	buf     []byte
	sum     [sha256.Size]byte
	flushed bool
}

var rulesDigestPool = sync.Pool{
	New: func() any {
		return &rulesDigestScratch{
			h:   sha256.New(),
			buf: make([]byte, 0, rulesDigestChunkSize),
		}
	},
}

func getRulesDigestScratch() *rulesDigestScratch {
	s, _ := rulesDigestPool.Get().(*rulesDigestScratch)
	if s == nil {
		return &rulesDigestScratch{
			h:   sha256.New(),
			buf: make([]byte, 0, rulesDigestChunkSize),
		}
	}
	s.buf = s.buf[:0]
	s.flushed = false
	return s
}

func putRulesDigestScratch(s *rulesDigestScratch) {
	if s == nil {
		return
	}
	if s.flushed {
		s.h.Reset()
		s.flushed = false
	}
	if cap(s.buf) > rulesDigestChunkSize {
		s.buf = make([]byte, 0, rulesDigestChunkSize)
	} else {
		s.buf = s.buf[:0]
	}
	rulesDigestPool.Put(s)
}

func (s *rulesDigestScratch) flush() {
	if len(s.buf) == 0 {
		return
	}
	if !s.flushed {
		s.h.Reset()
		s.flushed = true
	}
	_, _ = s.h.Write(s.buf)
	s.buf = s.buf[:0]
}

func (s *rulesDigestScratch) ensure(n int) {
	if cap(s.buf)-len(s.buf) < n {
		s.flush()
	}
}

func (s *rulesDigestScratch) writeByte(b byte) {
	s.ensure(1)
	s.buf = append(s.buf, b)
}

func (s *rulesDigestScratch) writeUint32(v uint32) {
	s.ensure(4)
	s.buf = binary.LittleEndian.AppendUint32(s.buf, v)
}

func (s *rulesDigestScratch) writeUint64(v uint64) {
	s.ensure(8)
	s.buf = binary.LittleEndian.AppendUint64(s.buf, v)
}

func (s *rulesDigestScratch) writeString(str string) {
	if len(str) == 0 {
		return
	}
	if len(str) <= cap(s.buf)-len(s.buf) {
		s.buf = append(s.buf, str...)
		return
	}
	s.flush()
	if len(str) <= cap(s.buf) {
		s.buf = append(s.buf, str...)
		return
	}
	if !s.flushed {
		s.h.Reset()
		s.flushed = true
	}
	chunk := s.buf[:cap(s.buf)]
	for off := 0; off < len(str); {
		n := copy(chunk, str[off:])
		_, _ = s.h.Write(chunk[:n])
		off += n
	}
	s.buf = s.buf[:0]
}

func (s *rulesDigestScratch) writeLenString(str string) {
	s.writeUint32(uint32(len(str))) //nolint:gosec // 字符串长度远小于 uint32 上限
	s.writeString(str)
}

func (s *rulesDigestScratch) writeOversizedRule(pr *tunnelv1.EgressRule) {
	s.writeByte(1)
	s.writeLenString(pr.GetDomain())
	s.writeLenString(pr.GetCidr())
	s.writeLenString(pr.GetAction())
	s.writeUint64(uint64(pr.GetExpiresAtUnix())) //nolint:gosec // 按原始位模式编码有符号时间戳
	if pr.GetPlatform() {
		s.writeByte(1)
	} else {
		s.writeByte(0)
	}
	ports := pr.GetPorts()
	s.writeUint32(uint32(len(ports))) //nolint:gosec // 端口数量远小于 uint32 上限
	for _, port := range ports {
		s.writeUint32(port)
	}
}

func digestEgressRules(r *tunnelv1.EgressRules) [32]byte {
	s := getRulesDigestScratch()
	buf := s.buf[:0]
	h := s.h
	flushed := false

	rules := r.GetRules()
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rules))) //nolint:gosec // 策略规则数远小于 uint32 上限
	for _, pr := range rules {
		if len(buf) >= rulesDigestFlushThreshold {
			if !flushed {
				h.Reset()
				flushed = true
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
		if pr == nil {
			buf = append(buf, 0)
			continue
		}
		domain := pr.GetDomain()
		cidr := pr.GetCidr()
		action := pr.GetAction()
		ports := pr.GetPorts()
		if len(domain) <= rulesDigestChunkSize && len(cidr) <= rulesDigestChunkSize &&
			len(action) <= rulesDigestChunkSize && len(ports) <= rulesDigestChunkSize/4 {
			need := 1 + 4 + len(domain) + 4 + len(cidr) + 4 + len(action) + 8 + 1 + 4 + 4*len(ports)
			if need <= cap(buf) {
				if cap(buf)-len(buf) < need {
					if !flushed {
						h.Reset()
						flushed = true
					}
					_, _ = h.Write(buf)
					buf = buf[:0]
				}
				buf = append(buf, 1)
				buf = binary.LittleEndian.AppendUint32(buf, uint32(len(domain))) //nolint:gosec // 域名长度远小于 uint32 上限
				buf = append(buf, domain...)
				buf = binary.LittleEndian.AppendUint32(buf, uint32(len(cidr))) //nolint:gosec // CIDR 字符串长度远小于 uint32 上限
				buf = append(buf, cidr...)
				buf = binary.LittleEndian.AppendUint32(buf, uint32(len(action))) //nolint:gosec // 动作字符串长度远小于 uint32 上限
				buf = append(buf, action...)
				buf = binary.LittleEndian.AppendUint64(buf, uint64(pr.GetExpiresAtUnix())) //nolint:gosec // 按原始位模式编码有符号时间戳
				if pr.GetPlatform() {
					buf = append(buf, 1)
				} else {
					buf = append(buf, 0)
				}
				buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ports))) //nolint:gosec // 端口数量远小于 uint32 上限
				for _, port := range ports {
					buf = binary.LittleEndian.AppendUint32(buf, port)
				}
				continue
			}
		}
		if len(buf) > 0 {
			if !flushed {
				h.Reset()
				flushed = true
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
		s.buf = buf
		s.flushed = flushed
		s.writeOversizedRule(pr)
		buf = s.buf
		flushed = s.flushed
	}

	var sum [sha256.Size]byte
	if !flushed {
		sum = sha256.Sum256(buf)
	} else {
		if len(buf) > 0 {
			_, _ = h.Write(buf)
		}
		h.Sum(s.sum[:0])
		sum = s.sum
	}
	s.buf = buf[:0]
	s.flushed = flushed
	putRulesDigestScratch(s)
	return sum
}

func compileProtoRules(rules *tunnelv1.EgressRules) (*Matcher, error) {
	pol, err := PolicyFromProto(rules)
	if err == nil {
		err = pol.Validate()
	}
	if err != nil {
		return nil, err
	}
	return pol.Compile(), nil
}

func (t *TunnelEgress) matcherCacheCapacity() int {
	if t.matcherCacheCap > 0 {
		return t.matcherCacheCap
	}
	return maxMatcherCacheEntries
}

func (t *TunnelEgress) insertMatcherLocked(digest [32]byte, compiled *Matcher) *Matcher {
	if t.matcherCache == nil {
		t.matcherCache = make(map[[32]byte]*cachedTunnelMatcher)
	}
	if existing := t.matcherCache[digest]; existing != nil {
		bumpMatcherUsed(existing)
		return existing.matcher
	}
	entry := &cachedTunnelMatcher{
		digest:  digest,
		matcher: compiled,
	}
	capLimit := t.matcherCacheCapacity()
	if len(t.matcherSlots) < capLimit {
		t.matcherSlots = append(t.matcherSlots, entry)
		t.matcherCache[digest] = entry
		return compiled
	}
	n := len(t.matcherSlots)
	h := t.matcherHand
	if h < 0 || h >= n {
		h = n - 1
	}
	var victim int
	for {
		slot := t.matcherSlots[h]
		sc := atomic.LoadUint32(&slot.used)
		if sc == 0 {
			victim = h
			break
		}
		atomic.StoreUint32(&slot.used, sc-1)
		h--
		if h < 0 {
			h = n - 1
		}
	}
	old := t.matcherSlots[victim]
	delete(t.matcherCache, old.digest)
	t.matcherSlots[victim] = entry
	t.matcherCache[digest] = entry
	h = victim - 1
	if h < 0 {
		h = n - 1
	}
	t.matcherHand = h
	return compiled
}

func (t *TunnelEgress) compileCachedRules(rules *tunnelv1.EgressRules) (*Matcher, error) {
	digest := digestEgressRules(rules)
	t.matcherMu.RLock()
	entry := t.matcherCache[digest]
	t.matcherMu.RUnlock()
	if entry != nil {
		bumpMatcherUsed(entry)
		return entry.matcher, nil
	}
	v, err, _ := t.matcherSF.Do(string(digest[:]), func() (any, error) {
		t.matcherMu.RLock()
		if existing := t.matcherCache[digest]; existing != nil {
			t.matcherMu.RUnlock()
			bumpMatcherUsed(existing)
			return existing.matcher, nil
		}
		t.matcherMu.RUnlock()

		compileFn := t.compileRulesFn
		if compileFn == nil {
			compileFn = compileProtoRules
		}
		compiled, err := compileFn(rules)
		if err != nil {
			return nil, err
		}

		t.matcherMu.Lock()
		stored := t.insertMatcherLocked(digest, compiled)
		t.matcherMu.Unlock()
		return stored, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*Matcher), nil
}

func (t *TunnelEgress) SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error {
	var matched *tunnelv1.EgressInstance
	var rules *tunnelv1.EgressRules
	for _, in := range p.GetInstances() {
		if in.GetInstanceId() != instanceID {
			continue
		}
		r := p.GetPolicies()[in.GetPolicy()]
		if r == nil || matched != nil {
			t.Forget(instanceID)
			return fmt.Errorf("invalid egress policy of %s", instanceID)
		}
		matched = in
		rules = r
	}
	if matched == nil {
		t.Forget(instanceID)
		return nil
	}
	client := Client{
		InstanceID: instanceID,
		TenantID:   matched.GetTenantId(),
		ProjectID:  matched.GetProjectId(),
		Policy:     matched.GetPolicy(),
	}
	matcher, err := t.compileCachedRules(rules)
	if err != nil {
		t.Forget(instanceID)
		return fmt.Errorf("egress policy of %s: %w", instanceID, err)
	}

	t.mu.RLock()
	previous := t.policies[instanceID]
	if previous != nil && previous.matches(client) {
		if previous.extendUntil(matcher, tunnelPolicyLifetime, t.now) {
			t.mu.RUnlock()
			return nil
		}
		now := t.now()
		revoked := previous.replaceCollectAt(matcher, now.Add(tunnelPolicyLifetime), now)
		t.mu.RUnlock()
		closeRevokedFlows(revoked)
		return nil
	}
	t.mu.RUnlock()

	t.mu.Lock()
	var revoked []revokedFlow
	if previous := t.policies[instanceID]; previous != nil {
		if previous.matches(client) {
			if !previous.extendUntil(matcher, tunnelPolicyLifetime, t.now) {
				now := t.now()
				revoked = previous.replaceCollectAt(matcher, now.Add(tunnelPolicyLifetime), now)
			}
			t.mu.Unlock()
			closeRevokedFlows(revoked)
			return nil
		}
		revoked = previous.replaceCollect(nil, time.Time{})
	}
	now := t.now()
	t.policies[instanceID] = newFlowPolicyAt(client, matcher, now.Add(tunnelPolicyLifetime), now)
	t.mu.Unlock()
	closeRevokedFlows(revoked)
	return nil
}

func (t *TunnelEgress) Forget(instanceID string) {
	t.mu.Lock()
	var revoked []revokedFlow
	if p := t.policies[instanceID]; p != nil {
		revoked = p.replaceCollect(nil, time.Time{})
		delete(t.policies, instanceID)
	}
	t.mu.Unlock()
	closeRevokedFlows(revoked)
}

func (t *TunnelEgress) Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn) {
	t.mu.RLock()
	p := t.policies[instanceID]
	t.mu.RUnlock()
	switch mode {
	case TunnelModeConnect:
		t.proxy.connectWithMatcher(ctx, conn, p)
	case TunnelModeTransparent:
		t.proxy.transparentWithMatcher(ctx, conn, port, p)
	}
}

func (t *TunnelEgress) Blocked(e BlockEvent) {
	l := BlockLine{
		Time: t.now(), Msg: blockedMessage, Reason: e.Reason, InstanceID: e.Client.InstanceID, TenantID: e.Client.TenantID,
		Host: e.Host, Port: uint32(e.Port),
	}
	if e.Addr.IsValid() {
		l.Addr = e.Addr.String()
	}
	t.batcher.Add(l)
}
