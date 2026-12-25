package egress

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	TunnelModeConnect     = "connect"
	TunnelModeTransparent = "transparent"
)

const (
	blockFlushInterval     = 10 * time.Second
	maxMatcherCacheEntries = 1024
)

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

	matcherMu    sync.RWMutex
	matcherCache map[[32]byte]*Matcher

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
		matcherCache: make(map[[32]byte]*Matcher),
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

var rulesDigestBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 2048)
		return &b
	},
}

func digestEgressRules(r *tunnelv1.EgressRules) [32]byte {
	bp, _ := rulesDigestBufPool.Get().(*[]byte)
	var buf []byte
	if bp != nil {
		buf = (*bp)[:0]
	}
	rules := r.GetRules()
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rules))) //nolint:gosec // 策略规则数远小于 uint32 上限
	for _, pr := range rules {
		if pr == nil {
			buf = append(buf, 0)
			continue
		}
		buf = append(buf, 1)
		domain := pr.GetDomain()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(domain))) //nolint:gosec // 域名长度远小于 uint32 上限
		buf = append(buf, domain...)
		cidr := pr.GetCidr()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(cidr))) //nolint:gosec // CIDR 字符串长度远小于 uint32 上限
		buf = append(buf, cidr...)
		action := pr.GetAction()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(action))) //nolint:gosec // 动作字符串长度远小于 uint32 上限
		buf = append(buf, action...)
		buf = binary.LittleEndian.AppendUint64(buf, uint64(pr.GetExpiresAtUnix())) //nolint:gosec // 按原始位模式编码有符号时间戳
		if pr.GetPlatform() {
			buf = append(buf, 1)
		} else {
			buf = append(buf, 0)
		}
		ports := pr.GetPorts()
		buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ports))) //nolint:gosec // 端口数量远小于 uint32 上限
		for _, port := range ports {
			buf = binary.LittleEndian.AppendUint32(buf, port)
		}
	}
	sum := sha256.Sum256(buf)
	if bp != nil {
		if cap(buf) <= 64<<10 {
			*bp = buf[:0]
			rulesDigestBufPool.Put(bp)
		}
	}
	return sum
}

func (t *TunnelEgress) compileCachedRules(rules *tunnelv1.EgressRules) (*Matcher, error) {
	digest := digestEgressRules(rules)
	t.matcherMu.RLock()
	m := t.matcherCache[digest]
	t.matcherMu.RUnlock()
	if m != nil {
		return m, nil
	}
	pol, err := PolicyFromProto(rules)
	if err == nil {
		err = pol.Validate()
	}
	if err != nil {
		return nil, err
	}
	compiled := pol.Compile()
	t.matcherMu.Lock()
	if t.matcherCache == nil {
		t.matcherCache = make(map[[32]byte]*Matcher)
	}
	if existing := t.matcherCache[digest]; existing != nil {
		t.matcherMu.Unlock()
		return existing, nil
	}
	if len(t.matcherCache) >= maxMatcherCacheEntries {
		clear(t.matcherCache)
	}
	t.matcherCache[digest] = compiled
	t.matcherMu.Unlock()
	return compiled, nil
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
		revoked := previous.replaceCollect(matcher, t.now().Add(tunnelPolicyLifetime))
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
				revoked = previous.replaceCollect(matcher, t.now().Add(tunnelPolicyLifetime))
			}
			t.mu.Unlock()
			closeRevokedFlows(revoked)
			return nil
		}
		revoked = previous.replaceCollect(nil, time.Time{})
	}
	t.policies[instanceID] = newFlowPolicy(client, matcher, t.now().Add(tunnelPolicyLifetime))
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
