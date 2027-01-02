package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	maxSniffBytes              = 32 << 10
	HeaderPublicOnly           = "X-OpenGent-Egress-Public-Only"
	HeaderPublicOnlyEnforced   = "enforced"
	defaultProxyDNSCacheTTL    = 5 * time.Second
	maxProxyDNSCacheEntries    = 4096
	maxProxyPolicyCacheEntries = 256
	maxProxyPolicyCacheScore   = 3
	connectBufPoolInitSize     = 4096
	defaultHappyEyeballsDelay  = 250 * time.Millisecond
)

var (
	proxyPolicyHashSeed = maphash.MakeSeed()
	emptyPolicyMatcher  = &Matcher{}
)

type cachedPolicyMatcher struct {
	hash    uint64
	rules   []Rule
	matcher *Matcher
	score   uint32
}

func bumpPolicyScore(e *cachedPolicyMatcher) {
	for {
		s := atomic.LoadUint32(&e.score)
		if s >= maxProxyPolicyCacheScore || atomic.CompareAndSwapUint32(&e.score, s, s+1) {
			return
		}
	}
}

type proxyDNSKey struct {
	host string
	all  bool
}

type Proxy struct {
	Tables          *Tables
	Resolve         func(ctx context.Context, host string) ([]netip.Addr, error)
	ResolveAll      func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial            func(ctx context.Context, network, address string) (net.Conn, error)
	Report          Reporter
	Now             func() time.Time
	Logger          *slog.Logger
	SniffTimeout    time.Duration
	DialTimeout     time.Duration
	BlockPrivate    bool
	DisableDNSCache bool

	dnsTTL            time.Duration
	dnsSF             singleflight.Group
	dnsMu             sync.RWMutex
	dnsCache          map[proxyDNSKey]int
	dnsSlots          []dnsCacheSlot[proxyDNSKey]
	dnsHand           int
	dnsMinExp         time.Time
	policyCompileFn   func(Policy) *Matcher
	policySF          singleflight.Group
	policyMRU         atomic.Pointer[cachedPolicyMatcher]
	policyMu          sync.RWMutex
	policyCache       map[uint64][]*cachedPolicyMatcher
	policySlots       []*cachedPolicyMatcher
	policyHand        int
	dialFallbackDelay time.Duration
	sweeper           flowSweeper
}

func (p *Proxy) Close() {
	p.sweeper.close(p)
}

func (p *Proxy) isClosed() bool {
	return p != nil && p.sweeper.isClosed()
}

func (p *Proxy) now() time.Time {
	if p != nil && p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Proxy) trackFlow(pol *flowPolicy) bool {
	return p.sweeper.track(p, pol)
}

func (p *Proxy) untrackFlow(pol *flowPolicy) {
	p.sweeper.untrack(pol)
}

func (p *Proxy) effectiveDNSTTL() time.Duration {
	if p.dnsTTL > 0 {
		return p.dnsTTL
	}
	return defaultProxyDNSCacheTTL
}

func (p *Proxy) cachedProxyAddrs(key proxyDNSKey, now time.Time) ([]netip.Addr, bool) {
	p.dnsMu.RLock()
	addrs, ok := lookupDNSCacheSlot(p.dnsCache, p.dnsSlots, key, now)
	p.dnsMu.RUnlock()
	return addrs, ok
}

func canCacheProxyAddrs(addrs []netip.Addr, blockPrivate bool) bool {
	if len(addrs) == 0 {
		return false
	}
	for _, raw := range addrs {
		a := raw.WithZone("").Unmap()
		if !a.IsValid() || ForbiddenAddr(a) || IsMetadata(a) || IsLoopbackAddr(a) {
			return false
		}
		if blockPrivate && IsPrivate(a) {
			return false
		}
	}
	return true
}

func (p *Proxy) storeCachedProxyAddrs(key proxyDNSKey, addrs []netip.Addr, now time.Time) {
	ttl := p.effectiveDNSTTL()
	p.dnsMu.Lock()
	storeDNSCacheSlot(&p.dnsCache, &p.dnsSlots, &p.dnsHand, &p.dnsMinExp, maxProxyDNSCacheEntries, key, addrs, now.Add(ttl), now)
	p.dnsMu.Unlock()
}

func (p *Proxy) resolveHost(ctx context.Context, name string, publicOnly bool) ([]netip.Addr, error) {
	resolveFn := p.Resolve
	if publicOnly {
		resolveFn = p.ResolveAll
	}
	if resolveFn == nil {
		return nil, errors.New("no dns resolver configured")
	}
	timeout := p.DialTimeout
	if timeout <= 0 {
		timeout = dnsLookupTimeout
	}
	if p.DisableDNSCache {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		addrs, err := resolveFn(rctx, name)
		cancel()
		return addrs, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := proxyDNSKey{host: name, all: publicOnly}
	if addrs, ok := p.cachedProxyAddrs(key, p.now()); ok {
		return addrs, nil
	}
	sfKey := "ip4:" + name
	if publicOnly {
		sfKey = "ip:" + name
	}
	blockPrivateCache := p.BlockPrivate || publicOnly
	ch := p.dnsSF.DoChan(sfKey, func() (any, error) {
		if addrs, ok := p.cachedProxyAddrs(key, p.now()); ok {
			return addrs, nil
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		addrs, err := resolveFn(rctx, name)
		cancel()
		if err != nil || len(addrs) == 0 {
			return addrs, err
		}
		cloned := slices.Clone(addrs)
		if canCacheProxyAddrs(cloned, blockPrivateCache) {
			p.storeCachedProxyAddrs(key, cloned, p.now())
		}
		return cloned, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		addrs, _ := res.Val.([]netip.Addr)
		return addrs, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Proxy) ServeTransparent(ctx context.Context, l net.Listener, port uint16) error {
	return p.serve(ctx, l, func(ctx context.Context, conn net.Conn) { p.handleTransparent(ctx, conn, port) })
}

func (p *Proxy) ServeConnect(ctx context.Context, l net.Listener) error {
	return p.serve(ctx, l, func(ctx context.Context, conn net.Conn) { p.handleConnect(ctx, conn) })
}

func (p *Proxy) serve(ctx context.Context, l net.Listener, handle func(context.Context, net.Conn)) error {
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var activeMu sync.Mutex
	active := make(map[net.Conn]struct{})
	closeActive := func() {
		activeMu.Lock()
		conns := make([]net.Conn, 0, len(active))
		for conn := range active {
			conns = append(conns, conn)
		}
		activeMu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	stop := make(chan struct{})
	go func() {
		select {
		case <-runCtx.Done():
			_ = l.Close()
			closeActive()
		case <-stop:
		}
	}()
	defer func() {
		cancel()
		close(stop)
		_ = l.Close()
		closeActive()
		wg.Wait()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if runCtx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return fmt.Errorf("accept: %w", err)
		}
		activeMu.Lock()
		if runCtx.Err() != nil {
			activeMu.Unlock()
			_ = conn.Close()
			continue
		}
		active[conn] = struct{}{}
		activeMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				activeMu.Lock()
				delete(active, conn)
				activeMu.Unlock()
			}()
			defer func() { _ = conn.Close() }()
			handle(runCtx, conn)
		}()
	}
}

type policyMatcher interface {
	DomainAllowed(host string, port uint16, now time.Time) bool
	AddressAllowed(addr netip.Addr, port uint16, viaDomain bool, now time.Time) bool
	PlatformAddressAllowed(host string, addr netip.Addr, port uint16, now time.Time) bool
}

func (p *Proxy) clientMatcher(conn net.Conn) *flowPolicy {
	from, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		return nil
	}
	c, _, ok := p.Tables.Current().lookupMatcher(from.Addr())
	if !ok {
		p.Report.Blocked(BlockEvent{ClientIP: from.Addr(), Reason: ReasonUnknownClient})
		return nil
	}
	return p.Tables.flowPolicy(c)
}

func policyRulesEqual(a, b []Rule) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	_ = b[len(a)-1]
	for i := range a {
		ra := &a[i]
		rb := &b[i]
		if ra.Platform != rb.Platform ||
			len(ra.Ports) != len(rb.Ports) ||
			ra.Action != rb.Action ||
			ra.Domain != rb.Domain ||
			ra.CIDR != rb.CIDR {
			return false
		}
		if ra.ExpiresAt != rb.ExpiresAt && !ra.ExpiresAt.Equal(rb.ExpiresAt) {
			return false
		}
		switch len(ra.Ports) {
		case 0:
		case 1:
			if ra.Ports[0] != rb.Ports[0] {
				return false
			}
		case 2:
			if ra.Ports[0] != rb.Ports[0] || ra.Ports[1] != rb.Ports[1] {
				return false
			}
		default:
			if !slices.Equal(ra.Ports, rb.Ports) {
				return false
			}
		}
	}
	return true
}

func clonePolicyRules(rules []Rule) []Rule {
	cloned := make([]Rule, len(rules))
	copy(cloned, rules)
	totalPorts := 0
	for i := range cloned {
		totalPorts += len(cloned[i].Ports)
	}
	var portsBuf []uint16
	if totalPorts > 0 {
		portsBuf = make([]uint16, totalPorts)
	}
	off := 0
	for i := range cloned {
		n := len(cloned[i].Ports)
		if n == 0 {
			cloned[i].Ports = nil
			continue
		}
		dst := portsBuf[off : off+n : off+n]
		copy(dst, cloned[i].Ports)
		cloned[i].Ports = dst
		off += n
	}
	return cloned
}

func hashPolicyRules(rules []Rule) uint64 {
	var h maphash.Hash
	h.SetSeed(proxyPolicyHashSeed)
	var stackBuf [4096]byte
	buf := stackBuf[:0]
	const flushAt = len(stackBuf) - 512

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rules))) //nolint:gosec // 策略规则数远小于 uint32 上限
	for i := range rules {
		if len(buf) >= flushAt {
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
		r := &rules[i]
		if len(r.Domain) <= 512 && len(r.Action) <= 64 && len(r.Ports) <= 64 {
			zone := ""
			if r.CIDR.IsValid() && !r.CIDR.Addr().Is4() {
				zone = r.CIDR.Addr().Zone()
			}
			if len(zone) <= 64 {
				need := 4 + len(r.Domain) + 1 + 16 + 4 + len(zone) + 2 + 4 + len(r.Action) + 13 + 1 + 4 + 2*len(r.Ports)
				if need <= cap(buf) {
					if cap(buf)-len(buf) < need {
						_, _ = h.Write(buf)
						buf = buf[:0]
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Domain))) //nolint:gosec // 域名长度远小于 uint32 上限
					buf = append(buf, r.Domain...)
					if !r.CIDR.IsValid() {
						buf = append(buf, 0)
					} else {
						addr := r.CIDR.Addr()
						if addr.Is4() {
							buf = append(buf, 1)
							a4 := addr.As4()
							buf = append(buf, a4[:]...)
						} else {
							buf = append(buf, 2)
							a16 := addr.As16()
							buf = append(buf, a16[:]...)
							buf = binary.LittleEndian.AppendUint32(buf, uint32(len(zone))) //nolint:gosec // zone 长度远小于 uint32 上限
							buf = append(buf, zone...)
						}
						buf = binary.LittleEndian.AppendUint16(buf, uint16(r.CIDR.Bits())) //nolint:gosec // 前缀位长在 [0,128]
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Action))) //nolint:gosec // 动作字符串长度远小于 uint32 上限
					buf = append(buf, r.Action...)
					if r.ExpiresAt.IsZero() {
						buf = append(buf, 0)
					} else {
						buf = append(buf, 1)
						buf = binary.LittleEndian.AppendUint64(buf, uint64(r.ExpiresAt.Unix()))       //nolint:gosec // 按原始位模式编码时间戳
						buf = binary.LittleEndian.AppendUint32(buf, uint32(r.ExpiresAt.Nanosecond())) //nolint:gosec // 纳秒在 [0, 1e9)
					}
					if r.Platform {
						buf = append(buf, 1)
					} else {
						buf = append(buf, 0)
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Ports))) //nolint:gosec // 端口数量远小于 uint32 上限
					for _, port := range r.Ports {
						buf = binary.LittleEndian.AppendUint16(buf, port)
					}
					continue
				}
			}
		}
		if len(buf) > 0 {
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
		hashSinglePolicyRule(&h, r)
	}
	if len(buf) > 0 {
		_, _ = h.Write(buf)
	}
	return h.Sum64()
}

func hashSinglePolicyRule(h *maphash.Hash, r *Rule) {
	var num [16]byte
	binary.LittleEndian.PutUint32(num[:4], uint32(len(r.Domain))) //nolint:gosec // 域名长度远小于 uint32 上限
	_, _ = h.Write(num[:4])
	_, _ = h.WriteString(r.Domain)
	if !r.CIDR.IsValid() {
		_ = h.WriteByte(0)
	} else {
		addr := r.CIDR.Addr()
		if addr.Is4() {
			_ = h.WriteByte(1)
			a4 := addr.As4()
			_, _ = h.Write(a4[:])
		} else {
			_ = h.WriteByte(2)
			a16 := addr.As16()
			_, _ = h.Write(a16[:])
			zone := addr.Zone()
			binary.LittleEndian.PutUint32(num[:4], uint32(len(zone))) //nolint:gosec // zone 长度远小于 uint32 上限
			_, _ = h.Write(num[:4])
			_, _ = h.WriteString(zone)
		}
		binary.LittleEndian.PutUint16(num[:2], uint16(r.CIDR.Bits())) //nolint:gosec // 前缀位长在 [0,128]
		_, _ = h.Write(num[:2])
	}
	binary.LittleEndian.PutUint32(num[:4], uint32(len(r.Action))) //nolint:gosec // 动作字符串长度远小于 uint32 上限
	_, _ = h.Write(num[:4])
	_, _ = h.WriteString(r.Action)
	if r.ExpiresAt.IsZero() {
		_ = h.WriteByte(0)
	} else {
		_ = h.WriteByte(1)
		binary.LittleEndian.PutUint64(num[:8], uint64(r.ExpiresAt.Unix()))         //nolint:gosec // 按原始位模式编码时间戳
		binary.LittleEndian.PutUint32(num[8:12], uint32(r.ExpiresAt.Nanosecond())) //nolint:gosec // 纳秒在 [0, 1e9)
		_, _ = h.Write(num[:12])
	}
	if r.Platform {
		_ = h.WriteByte(1)
	} else {
		_ = h.WriteByte(0)
	}
	binary.LittleEndian.PutUint32(num[:4], uint32(len(r.Ports))) //nolint:gosec // 端口数量远小于 uint32 上限
	_, _ = h.Write(num[:4])
	for _, port := range r.Ports {
		binary.LittleEndian.PutUint16(num[:2], port)
		_, _ = h.Write(num[:2])
	}
}

func digestPolicyRules(rules []Rule) [32]byte {
	s := getRulesDigestScratch()
	buf := s.buf[:0]
	h := s.h
	flushed := false

	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(rules))) //nolint:gosec // 策略规则数远小于 uint32 上限
	for i := range rules {
		if len(buf) >= rulesDigestFlushThreshold {
			if !flushed {
				h.Reset()
				flushed = true
			}
			_, _ = h.Write(buf)
			buf = buf[:0]
		}
		r := &rules[i]
		if len(r.Domain) <= rulesDigestChunkSize && len(r.Action) <= rulesDigestChunkSize && len(r.Ports) <= rulesDigestChunkSize/4 {
			zone := ""
			if r.CIDR.IsValid() && !r.CIDR.Addr().Is4() {
				zone = r.CIDR.Addr().Zone()
			}
			if len(zone) <= rulesDigestChunkSize {
				need := 4 + len(r.Domain) + 1 + 16 + 4 + len(zone) + 4 + 4 + len(r.Action) + 13 + 1 + 4 + 4*len(r.Ports)
				if need <= cap(buf) {
					if cap(buf)-len(buf) < need {
						if !flushed {
							h.Reset()
							flushed = true
						}
						_, _ = h.Write(buf)
						buf = buf[:0]
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Domain))) //nolint:gosec // 域名长度远小于 uint32 上限
					buf = append(buf, r.Domain...)
					if !r.CIDR.IsValid() {
						buf = append(buf, 0)
					} else {
						addr := r.CIDR.Addr()
						if addr.Is4() {
							buf = append(buf, 1)
							a4 := addr.As4()
							buf = append(buf, a4[:]...)
						} else {
							buf = append(buf, 2)
							a16 := addr.As16()
							buf = append(buf, a16[:]...)
							buf = binary.LittleEndian.AppendUint32(buf, uint32(len(zone))) //nolint:gosec // zone 长度远小于 uint32 上限
							buf = append(buf, zone...)
						}
						buf = binary.LittleEndian.AppendUint32(buf, uint32(r.CIDR.Bits())) //nolint:gosec // 前缀位长在 [0,128]
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Action))) //nolint:gosec // 动作字符串长度远小于 uint32 上限
					buf = append(buf, r.Action...)
					if r.ExpiresAt.IsZero() {
						buf = append(buf, 0)
					} else {
						buf = append(buf, 1)
						buf = binary.LittleEndian.AppendUint64(buf, uint64(r.ExpiresAt.Unix()))       //nolint:gosec // 按原始位模式编码时间戳
						buf = binary.LittleEndian.AppendUint32(buf, uint32(r.ExpiresAt.Nanosecond())) //nolint:gosec // 纳秒在 [0, 1e9)
					}
					if r.Platform {
						buf = append(buf, 1)
					} else {
						buf = append(buf, 0)
					}
					buf = binary.LittleEndian.AppendUint32(buf, uint32(len(r.Ports))) //nolint:gosec // 端口数量远小于 uint32 上限
					for _, port := range r.Ports {
						buf = binary.LittleEndian.AppendUint32(buf, uint32(port))
					}
					continue
				}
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
		s.writePolicyRule(r)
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

func (s *rulesDigestScratch) writePolicyRule(r *Rule) {
	s.writeLenString(r.Domain)
	if !r.CIDR.IsValid() {
		s.writeByte(0)
	} else {
		addr := r.CIDR.Addr()
		if addr.Is4() {
			s.writeByte(1)
			a4 := addr.As4()
			s.ensure(4)
			s.buf = append(s.buf, a4[:]...)
		} else {
			s.writeByte(2)
			a16 := addr.As16()
			s.ensure(16)
			s.buf = append(s.buf, a16[:]...)
			s.writeLenString(addr.Zone())
		}
		s.writeUint32(uint32(r.CIDR.Bits())) //nolint:gosec // 前缀位长在 [0,128]
	}
	s.writeLenString(r.Action)
	if r.ExpiresAt.IsZero() {
		s.writeByte(0)
	} else {
		s.writeByte(1)
		s.writeUint64(uint64(r.ExpiresAt.Unix()))       //nolint:gosec // 按原始位模式编码时间戳
		s.writeUint32(uint32(r.ExpiresAt.Nanosecond())) //nolint:gosec // 纳秒在 [0, 1e9)
	}
	if r.Platform {
		s.writeByte(1)
	} else {
		s.writeByte(0)
	}
	s.writeUint32(uint32(len(r.Ports))) //nolint:gosec // 端口数量远小于 uint32 上限
	for _, port := range r.Ports {
		s.writeUint32(uint32(port))
	}
}

func (p *Proxy) lookupCachedPolicyLocked(h uint64, rules []Rule) *cachedPolicyMatcher {
	for _, e := range p.policyCache[h] {
		if policyRulesEqual(rules, e.rules) {
			return e
		}
	}
	return nil
}

func (p *Proxy) removePolicyFromBucketLocked(old *cachedPolicyMatcher) {
	bucket := p.policyCache[old.hash]
	for i, e := range bucket {
		if e == old {
			last := len(bucket) - 1
			bucket[i] = bucket[last]
			bucket[last] = nil
			bucket = bucket[:last]
			if len(bucket) == 0 {
				delete(p.policyCache, old.hash)
			} else {
				p.policyCache[old.hash] = bucket
			}
			return
		}
	}
}

func (p *Proxy) insertPolicyLocked(entry *cachedPolicyMatcher) *cachedPolicyMatcher {
	if p.policyCache == nil {
		p.policyCache = make(map[uint64][]*cachedPolicyMatcher)
	}
	if existing := p.lookupCachedPolicyLocked(entry.hash, entry.rules); existing != nil {
		bumpPolicyScore(existing)
		return existing
	}
	if len(p.policySlots) < maxProxyPolicyCacheEntries {
		p.policySlots = append(p.policySlots, entry)
		p.policyCache[entry.hash] = append(p.policyCache[entry.hash], entry)
		return entry
	}
	n := len(p.policySlots)
	h := p.policyHand
	if h < 0 || h >= n {
		h = n - 1
	}
	var victim int
	for {
		slot := p.policySlots[h]
		sc := atomic.LoadUint32(&slot.score)
		if sc == 0 {
			victim = h
			break
		}
		atomic.StoreUint32(&slot.score, sc-1)
		h--
		if h < 0 {
			h = n - 1
		}
	}
	old := p.policySlots[victim]
	p.removePolicyFromBucketLocked(old)
	p.policySlots[victim] = entry
	p.policyCache[entry.hash] = append(p.policyCache[entry.hash], entry)
	h = victim - 1
	if h < 0 {
		h = n - 1
	}
	p.policyHand = h
	return entry
}

func (p *Proxy) runPolicyCompile(pol Policy) *Matcher {
	if p.policyCompileFn != nil {
		return p.policyCompileFn(pol)
	}
	return pol.Compile()
}

func (p *Proxy) compilePolicy(pol Policy) *Matcher {
	if len(pol.Rules) == 0 {
		return emptyPolicyMatcher
	}
	if mru := p.policyMRU.Load(); mru != nil && policyRulesEqual(pol.Rules, mru.rules) {
		bumpPolicyScore(mru)
		return mru.matcher
	}

	h := hashPolicyRules(pol.Rules)
	p.policyMu.RLock()
	entry := p.lookupCachedPolicyLocked(h, pol.Rules)
	p.policyMu.RUnlock()
	if entry != nil {
		bumpPolicyScore(entry)
		p.policyMRU.Store(entry)
		return entry.matcher
	}

	digest := digestPolicyRules(pol.Rules)
	v, _, _ := p.policySF.Do(string(digest[:]), func() (any, error) {
		p.policyMu.RLock()
		if existing := p.lookupCachedPolicyLocked(h, pol.Rules); existing != nil {
			p.policyMu.RUnlock()
			bumpPolicyScore(existing)
			p.policyMRU.Store(existing)
			return existing, nil
		}
		p.policyMu.RUnlock()

		cloned := clonePolicyRules(pol.Rules)
		ch := hashPolicyRules(cloned)
		compiled := p.runPolicyCompile(Policy{Rules: cloned})
		candidate := &cachedPolicyMatcher{
			hash:    ch,
			rules:   cloned,
			matcher: compiled,
		}

		p.policyMu.Lock()
		stored := p.insertPolicyLocked(candidate)
		p.policyMu.Unlock()
		p.policyMRU.Store(stored)
		return stored, nil
	})
	shared := v.(*cachedPolicyMatcher)
	if policyRulesEqual(pol.Rules, shared.rules) {
		return shared.matcher
	}
	fallback := clonePolicyRules(pol.Rules)
	return p.runPolicyCompile(Policy{Rules: fallback})
}

func (p *Proxy) policyFor(c Client, pol Policy) *flowPolicy {
	if p.Tables != nil && c.IP.IsValid() {
		return p.Tables.flowPolicy(c)
	}
	return newFlowPolicyAt(c, p.compilePolicy(pol), time.Time{}, p.now())
}

func (p *Proxy) handleTransparent(ctx context.Context, conn net.Conn, port uint16) {
	p.transparentWithMatcher(ctx, conn, port, p.clientMatcher(conn))
}

func (p *Proxy) TransparentAs(ctx context.Context, conn net.Conn, port uint16, c Client, pol Policy) {
	p.transparentWithMatcher(ctx, conn, port, p.policyFor(c, pol))
}

func (p *Proxy) transparentWithMatcher(ctx context.Context, conn net.Conn, port uint16, pol *flowPolicy) {
	if pol == nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	host, prefix, sb := sniffHostPooled(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if host == "" {
		if sb != nil {
			putTLSSniffBuf(sb)
		}
		p.Report.Blocked(BlockEvent{Client: pol.client, Port: port, Reason: ReasonNoTarget})
		return
	}
	flow, upstream, ok := p.connectTarget(ctx, pol, host, port, false)
	if !ok {
		if sb != nil {
			putTLSSniffBuf(sb)
		}
		return
	}
	defer flow.close()
	if !flow.attachClient(ctx, conn) {
		if sb != nil {
			putTLSSniffBuf(sb)
		}
		return
	}
	_, err := upstream.Write(prefix)
	if sb != nil {
		putTLSSniffBuf(sb)
	}
	if err != nil {
		return
	}
	pipe(conn, upstream)
}

func (p *Proxy) handleConnect(ctx context.Context, conn net.Conn) {
	p.connectWithMatcher(ctx, conn, p.clientMatcher(conn))
}

// external: Drain CONNECT request headers before writing 403 so unread kernel buffers do not trigger TCP RST.
func (p *Proxy) RejectUnknownConnect(conn net.Conn) {
	if p.SniffTimeout > 0 {
		_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	}
	br := getBufioReader(io.LimitReader(conn, maxSniffBytes))
	req, err := http.ReadRequest(br)
	if err == nil {
		_ = req.Body.Close()
	}
	putBufioReader(br)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return
	}
	if p.SniffTimeout > 0 {
		_ = conn.SetWriteDeadline(time.Now().Add(p.SniffTimeout))
	}
	_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
	_ = conn.SetWriteDeadline(time.Time{})
}

func (p *Proxy) ConnectAs(ctx context.Context, conn net.Conn, c Client, pol Policy) {
	p.connectWithMatcher(ctx, conn, p.policyFor(c, pol))
}

func (p *Proxy) connectWithMatcher(ctx context.Context, conn net.Conn, pol *flowPolicy) {
	if pol == nil {
		p.RejectUnknownConnect(conn)
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(p.SniffTimeout))
	req, ok := readConnectRequest(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if !ok {
		return
	}
	if req.status != 0 {
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
		if req.status == http.StatusMethodNotAllowed {
			_, _ = io.WriteString(conn, "HTTP/1.1 405 Method Not Allowed\r\nConnection: close\r\n\r\n")
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
		return
	}
	flow, upstream, ok := p.connectTarget(ctx, pol, req.host, req.port, req.publicOnly)
	if !ok {
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
		return
	}
	defer flow.close()
	if !flow.attachClient(ctx, conn) {
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
		return
	}
	connectOK := "HTTP/1.1 200 Connection Established\r\n\r\n"
	if req.publicOnly {
		connectOK = "HTTP/1.1 200 Connection Established\r\n" + HeaderPublicOnly + ": " + HeaderPublicOnlyEnforced + "\r\n\r\n"
	}
	if _, err := io.WriteString(conn, connectOK); err != nil {
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
		return
	}
	if len(req.trailing) > 0 {
		_, err := upstream.Write(req.trailing)
		if req.cb != nil {
			putConnectBuf(req.cb)
		}
		if err != nil {
			return
		}
	} else if req.cb != nil {
		putConnectBuf(req.cb)
	}
	pipe(conn, upstream)
}

func isStrictPublicDisallowed(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
	return !a.IsValid() || IsPrivate(a) || ForbiddenAddr(a) || IsLoopbackAddr(a) || IsMetadata(a)
}

func (p *Proxy) connectTarget(ctx context.Context, pol *flowPolicy, host string, port uint16, publicOnly bool) (*activeFlow, net.Conn, bool) {
	if p.isClosed() {
		return nil, nil, false
	}
	c := pol.client
	var addrs []netip.Addr
	viaDomain := false
	if ip, err := netip.ParseAddr(host); err == nil {
		unmapped := ip.Unmap()
		if publicOnly && isStrictPublicDisallowed(unmapped) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: unmapped, Port: port, Reason: ReasonAddressNotAllow})
			return nil, nil, false
		}
		addrs = []netip.Addr{unmapped}
	} else {
		name := NormalizeHost(host)
		if name == "" || !pol.domainAllowed(name, port, p.now()) {
			p.Report.Blocked(BlockEvent{Client: c, Host: host, Port: port, Reason: ReasonDomainNotAllow})
			return nil, nil, false
		}
		addrs, err = p.resolveHost(ctx, name, publicOnly)
		if err != nil || len(addrs) == 0 {
			p.Report.Blocked(BlockEvent{Client: c, Host: name, Port: port, Reason: ReasonResolveFailed})
			return nil, nil, false
		}
		host, viaDomain = name, true
	}
	if publicOnly {
		for _, raw := range addrs {
			a := raw.Unmap()
			if isStrictPublicDisallowed(a) {
				p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
				return nil, nil, false
			}
		}
	}
	var stackCandidates [8]netip.Addr
	candidates := stackCandidates[:0]
	for _, raw := range addrs {
		a := raw.Unmap()
		if !a.Is4() {
			continue
		}
		if slices.Contains(candidates, a) {
			continue
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return nil, nil, false
	}
	if len(candidates) == 1 {
		return p.connectTargetSingle(ctx, pol, host, port, viaDomain, publicOnly, candidates[0])
	}
	return p.connectTargetMulti(ctx, pol, host, port, viaDomain, publicOnly, candidates)
}

func (p *Proxy) connectTargetSingle(
	ctx context.Context,
	pol *flowPolicy,
	host string,
	port uint16,
	viaDomain bool,
	publicOnly bool,
	a netip.Addr,
) (*activeFlow, net.Conn, bool) {
	c := pol.client
	flow := &activeFlow{proxy: p, policy: pol, host: host, addr: a, port: port, viaDomain: viaDomain, publicOnly: publicOnly}
	flowCtx, ok := flow.register(ctx)
	if !ok {
		p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
		return nil, nil, false
	}
	dctx, cancel := context.WithTimeout(flowCtx, p.DialTimeout)
	conn, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(a, port).String())
	cancel()
	p.sweeper.unregisterDial(flow)
	if err == nil && flow.setUpstreamAndCheck(conn) {
		return flow, conn, true
	}
	revoked := flowCtx.Err() != nil
	flow.close()
	if revoked || err == nil {
		return nil, nil, false
	}
	p.Logger.DebugContext(ctx, "egress dial failed", "instance_id", c.InstanceID, "host", host, "port", port, "error", err)
	return nil, nil, false
}

type dialAttemptResult struct {
	flow  *activeFlow
	conn  net.Conn
	err   error
	ok    bool
	fatal bool
	lost  bool
}

func (p *Proxy) connectTargetMulti(
	ctx context.Context,
	pol *flowPolicy,
	host string,
	port uint16,
	viaDomain bool,
	publicOnly bool,
	candidates []netip.Addr,
) (*activeFlow, net.Conn, bool) {
	c := pol.client
	delay := p.dialFallbackDelay
	if delay <= 0 {
		delay = defaultHappyEyeballsDelay
	}
	raceCtx, raceCancel := context.WithCancel(ctx)
	var (
		wg      sync.WaitGroup
		claimed atomic.Bool
		results = make(chan dialAttemptResult, len(candidates))
	)

	var timer *time.Timer
	stopTimer := func() {
		if timer != nil {
			timer.Stop()
		}
	}
	defer stopTimer()

	isRaceFatal := func() bool {
		if ctx.Err() != nil || p.isClosed() {
			return true
		}
		now := p.now()
		m := pol.current(now)
		if m == nil {
			return true
		}
		if viaDomain && !m.DomainAllowed(host, port, now) {
			return true
		}
		return false
	}

	abort := func() (*activeFlow, net.Conn, bool) {
		raceCancel()
		wg.Wait()
		for {
			select {
			case res := <-results:
				if res.ok && res.flow != nil {
					res.flow.close()
				}
			default:
				return nil, nil, false
			}
		}
	}

	nextIdx := 0
	inFlight := 0
	startNext := func() bool {
		for nextIdx < len(candidates) {
			if raceCtx.Err() != nil || isRaceFatal() {
				return false
			}
			a := candidates[nextIdx]
			nextIdx++
			flow := &activeFlow{proxy: p, policy: pol, host: host, addr: a, port: port, viaDomain: viaDomain, publicOnly: publicOnly}
			flowCtx, ok := flow.register(ctx)
			if !ok {
				if raceCtx.Err() != nil || isRaceFatal() {
					return false
				}
				p.Report.Blocked(BlockEvent{Client: c, Host: host, Addr: a, Port: port, Reason: ReasonAddressNotAllow})
				continue
			}
			inFlight++
			wg.Add(1)
			go func(addr netip.Addr, fl *activeFlow, fCtx context.Context) {
				defer wg.Done()
				dctx, cancel := context.WithTimeout(fCtx, p.DialTimeout)
				stopRace := context.AfterFunc(raceCtx, cancel)
				conn, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(addr, port).String())
				stopRace()
				cancel()
				p.sweeper.unregisterDial(fl)
				if err == nil {
					if !fl.setUpstreamAndCheck(conn) {
						fl.close()
						results <- dialAttemptResult{fatal: isRaceFatal()}
						return
					}
					if !claimed.CompareAndSwap(false, true) {
						fl.close()
						results <- dialAttemptResult{lost: true}
						return
					}
					raceCancel()
					results <- dialAttemptResult{flow: fl, conn: conn, ok: true}
					return
				}
				fatal := fCtx.Err() != nil && isRaceFatal()
				fl.close()
				results <- dialAttemptResult{err: err, fatal: fatal}
			}(a, flow, flowCtx)
			return true
		}
		return false
	}

	if !startNext() {
		return abort()
	}

	var timerCh <-chan time.Time
	armTimer := func() {
		if nextIdx >= len(candidates) {
			stopTimer()
			timerCh = nil
			return
		}
		if timer == nil {
			timer = time.NewTimer(delay)
		} else {
			timer.Reset(delay)
		}
		timerCh = timer.C
	}
	armTimer()

	var lastErr error
	for inFlight > 0 {
		select {
		case res := <-results:
			inFlight--
			if res.ok {
				raceCancel()
				wg.Wait()
				return res.flow, res.conn, true
			}
			if res.fatal {
				return abort()
			}
			if !res.lost && res.err != nil {
				lastErr = res.err
			}
			if nextIdx < len(candidates) && raceCtx.Err() == nil {
				if startNext() {
					armTimer()
				}
			}
		case <-timerCh:
			timerCh = nil
			if startNext() {
				armTimer()
			}
		case <-ctx.Done():
			return abort()
		}
	}
	raceCancel()
	wg.Wait()
	if lastErr != nil && p.Logger != nil {
		p.Logger.DebugContext(ctx, "egress dial failed", "instance_id", c.InstanceID, "host", host, "port", port, "error", lastErr)
	}
	return nil, nil, false
}

var (
	bufioReaderPool = sync.Pool{
		New: func() any {
			return bufio.NewReaderSize(nil, connectBufPoolInitSize)
		},
	}
	connectBufPool = sync.Pool{
		New: func() any {
			return &connectBuf{buf: make([]byte, connectBufPoolInitSize)}
		},
	}
	crlfBytes     = []byte("\r\n")
	crlfcrlfBytes = []byte("\r\n\r\n")
	lflfBytes     = []byte("\n\n")
	connectPrefix = []byte("CONNECT ")
)

type connectBuf struct {
	buf []byte
}

func getBufioReader(r io.Reader) *bufio.Reader {
	br, _ := bufioReaderPool.Get().(*bufio.Reader)
	if br == nil {
		return bufio.NewReaderSize(r, connectBufPoolInitSize)
	}
	br.Reset(r)
	return br
}

func putBufioReader(br *bufio.Reader) {
	br.Reset(nil)
	bufioReaderPool.Put(br)
}

func getConnectBuf() *connectBuf {
	cb, _ := connectBufPool.Get().(*connectBuf)
	if cb == nil {
		return &connectBuf{buf: make([]byte, connectBufPoolInitSize)}
	}
	return cb
}

func putConnectBuf(cb *connectBuf) {
	if cap(cb.buf) > tlsMaxRecordLen {
		cb.buf = make([]byte, connectBufPoolInitSize)
	} else {
		cb.buf = cb.buf[:cap(cb.buf)]
	}
	connectBufPool.Put(cb)
}

type parsedConnect struct {
	status     int
	host       string
	port       uint16
	publicOnly bool
	trailing   []byte
	cb         *connectBuf
}

func readConnectRequest(conn net.Conn) (parsedConnect, bool) {
	cb := getConnectBuf()
	buf := cb.buf[:cap(cb.buf)]
	if len(buf) > maxSniffBytes {
		buf = buf[:maxSniffBytes]
	}
	n := 0
	headEnd := -1
	fallback := false
	for {
		if n == maxSniffBytes {
			putConnectBuf(cb)
			return parsedConnect{}, false
		}
		if n == len(buf) {
			newCap := min(len(buf)*2, maxSniffBytes)
			grown := make([]byte, newCap)
			copy(grown, buf[:n])
			buf = grown
			cb.buf = buf
		}
		m, err := conn.Read(buf[n:])
		if m > 0 {
			searchFrom := max(0, n-3)
			n += m
			if !bytes.HasPrefix(buf[:n], connectPrefix[:min(n, len(connectPrefix))]) {
				fallback = true
				break
			}
			if idx := bytes.Index(buf[searchFrom:n], crlfcrlfBytes); idx >= 0 {
				headEnd = searchFrom + idx + 4
				break
			}
			if bytes.Contains(buf[searchFrom:n], lflfBytes) {
				fallback = true
				break
			}
		}
		if err != nil {
			if n == 0 {
				putConnectBuf(cb)
				return parsedConnect{}, false
			}
			fallback = true
			break
		}
	}
	if !fallback && headEnd > 0 {
		if res, ok := parseConnectFast(buf[:headEnd]); ok {
			if headEnd < n {
				res.trailing = buf[headEnd:n]
				res.cb = cb
			} else {
				putConnectBuf(cb)
			}
			return res, true
		}
	}
	return readConnectFallback(conn, cb, buf[:n])
}

func readConnectFallback(conn net.Conn, cb *connectBuf, already []byte) (parsedConnect, bool) {
	alreadyReader := bytes.NewReader(already)
	rem := int64(maxSniffBytes - len(already))
	var r io.Reader
	if rem > 0 {
		r = io.MultiReader(alreadyReader, io.LimitReader(conn, rem))
	} else {
		r = alreadyReader
	}
	br := getBufioReader(r)
	req, err := http.ReadRequest(br)
	if err != nil {
		putBufioReader(br)
		putConnectBuf(cb)
		return parsedConnect{}, false
	}
	if req.Method != http.MethodConnect {
		putBufioReader(br)
		putConnectBuf(cb)
		return parsedConnect{status: http.StatusMethodNotAllowed}, true
	}
	host, portStr, err := net.SplitHostPort(req.Host)
	port, perr := strconv.ParseUint(portStr, 10, 16)
	if err != nil || perr != nil || port == 0 {
		putBufioReader(br)
		putConnectBuf(cb)
		return parsedConnect{status: http.StatusBadRequest}, true
	}
	publicOnly := slices.ContainsFunc(req.Header.Values(HeaderPublicOnly), func(v string) bool {
		return strings.TrimSpace(v) == "1"
	})
	var trailing []byte
	bn := br.Buffered()
	unconsumed := alreadyReader.Len()
	if bn > 0 || unconsumed > 0 {
		trailing = make([]byte, 0, bn+unconsumed)
		if bn > 0 {
			peek, _ := br.Peek(bn)
			trailing = append(trailing, peek...)
		}
		if unconsumed > 0 {
			trailing = append(trailing, already[len(already)-unconsumed:]...)
		}
	}
	putBufioReader(br)
	putConnectBuf(cb)
	return parsedConnect{
		host:       host,
		port:       uint16(port),
		publicOnly: publicOnly,
		trailing:   trailing,
	}, true
}

// external: RFC 7230 §3.2.6 HTTP header field-name token characters.
var httpTokenTable = [256]bool{
	'!': true, '#': true, '$': true, '%': true, '&': true, '\'': true, '*': true,
	'+': true, '-': true, '.': true, '^': true, '_': true, '`': true, '|': true, '~': true,
	'0': true, '1': true, '2': true, '3': true, '4': true, '5': true, '6': true, '7': true, '8': true, '9': true,
	'A': true, 'B': true, 'C': true, 'D': true, 'E': true, 'F': true, 'G': true, 'H': true, 'I': true, 'J': true,
	'K': true, 'L': true, 'M': true, 'N': true, 'O': true, 'P': true, 'Q': true, 'R': true, 'S': true, 'T': true,
	'U': true, 'V': true, 'W': true, 'X': true, 'Y': true, 'Z': true,
	'a': true, 'b': true, 'c': true, 'd': true, 'e': true, 'f': true, 'g': true, 'h': true, 'i': true, 'j': true,
	'k': true, 'l': true, 'm': true, 'n': true, 'o': true, 'p': true, 'q': true, 'r': true, 's': true, 't': true,
	'u': true, 'v': true, 'w': true, 'x': true, 'y': true, 'z': true,
}

func equalFoldASCIIBytes(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := range len(b) {
		c1, c2 := b[i], s[i]
		if c1 == c2 {
			continue
		}
		if c1 >= 'A' && c1 <= 'Z' {
			c1 += 'a' - 'A'
		}
		if c2 >= 'A' && c2 <= 'Z' {
			c2 += 'a' - 'A'
		}
		if c1 != c2 {
			return false
		}
	}
	return true
}

func trimASCIIHTTPWS(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	return b
}

func parsePortBytes(b []byte) (uint16, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var n uint32
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint32(c-'0')
		if n > 65535 {
			return 0, false
		}
	}
	if n == 0 {
		return 0, false
	}
	return uint16(n), true
}

func parseConnectFast(head []byte) (parsedConnect, bool) {
	if len(head) < len(connectPrefix)+len(" HTTP/1.1\r\n\r\n") || !bytes.HasPrefix(head, connectPrefix) {
		return parsedConnect{}, false
	}
	lineEnd := bytes.Index(head, crlfBytes)
	if lineEnd < 0 || lineEnd+2 > len(head)-2 {
		return parsedConnect{}, false
	}
	reqLine := head[len(connectPrefix):lineEnd]
	sp := bytes.IndexByte(reqLine, ' ')
	if sp <= 0 || sp+1 >= len(reqLine) {
		return parsedConnect{}, false
	}
	target := reqLine[:sp]
	proto := reqLine[sp+1:]
	if len(proto) != 8 || (string(proto) != "HTTP/1.1" && string(proto) != "HTTP/1.0") {
		return parsedConnect{}, false
	}
	for _, c := range target {
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '?' || c == '#' || c == '@' || c == '\\' {
			return parsedConnect{}, false
		}
	}

	headers := head[lineEnd+2 : len(head)-2]
	seenHost := false
	publicOnly := false
	for len(headers) > 0 {
		end := bytes.Index(headers, crlfBytes)
		if end <= 0 {
			return parsedConnect{}, false
		}
		line := headers[:end]
		headers = headers[end+2:]
		if line[0] == ' ' || line[0] == '\t' {
			return parsedConnect{}, false
		}
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			return parsedConnect{}, false
		}
		name := line[:colon]
		val := line[colon+1:]
		for _, c := range name {
			if !httpTokenTable[c] {
				return parsedConnect{}, false
			}
		}
		for _, c := range val {
			if (c < 0x20 && c != '\t') || c >= 0x7f {
				return parsedConnect{}, false
			}
		}
		switch {
		case equalFoldASCIIBytes(name, "Host"):
			if seenHost {
				return parsedConnect{}, false
			}
			seenHost = true
			if !bytes.Equal(trimASCIIHTTPWS(val), target) {
				return parsedConnect{}, false
			}
		case equalFoldASCIIBytes(name, HeaderPublicOnly):
			tv := trimASCIIHTTPWS(val)
			if len(tv) == 1 && tv[0] == '1' {
				publicOnly = true
			}
		case equalFoldASCIIBytes(name, "Transfer-Encoding"), equalFoldASCIIBytes(name, "Content-Length"):
			return parsedConnect{}, false
		}
	}

	if target[0] == '[' {
		host, portStr, err := net.SplitHostPort(string(target))
		port, perr := strconv.ParseUint(portStr, 10, 16)
		if err != nil || perr != nil || port == 0 {
			return parsedConnect{status: http.StatusBadRequest}, true
		}
		return parsedConnect{host: host, port: uint16(port), publicOnly: publicOnly}, true
	}
	colon := bytes.LastIndexByte(target, ':')
	if colon < 0 || bytes.IndexByte(target[:colon], ':') >= 0 || bytes.IndexByte(target, '[') >= 0 || bytes.IndexByte(target, ']') >= 0 {
		return parsedConnect{status: http.StatusBadRequest}, true
	}
	port, ok := parsePortBytes(target[colon+1:])
	if !ok {
		return parsedConnect{status: http.StatusBadRequest}, true
	}
	return parsedConnect{
		host:       string(target[:colon]),
		port:       port,
		publicOnly: publicOnly,
	}, true
}

func sniffHostPooled(conn net.Conn) (string, []byte, *tlsSniffBuf) {
	sb := getTLSSniffBuf()
	capRaw := min(cap(sb.raw), maxSniffBytes)
	n, err := conn.Read(sb.raw[:capRaw])
	if n == 0 {
		putTLSSniffBuf(sb)
		return "", nil, nil
	}
	sb.raw = sb.raw[:n]
	if sb.raw[0] == tlsRecordTypeHandshake {
		host := sniffTLSClientHello(conn, sb)
		return host, sb.raw, sb
	}
	var rec bytes.Buffer
	rec.Write(sb.raw)
	rem := int64(maxSniffBytes - n)
	var r io.Reader
	if err == nil && rem > 0 {
		r = io.MultiReader(bytes.NewReader(sb.raw), io.TeeReader(io.LimitReader(conn, rem), &rec))
	} else {
		r = bytes.NewReader(sb.raw)
	}
	br := getBufioReader(r)
	req, reqErr := http.ReadRequest(br)
	putBufioReader(br)
	putTLSSniffBuf(sb)
	if reqErr != nil || req.Method == http.MethodConnect {
		return "", nil, nil
	}
	return req.Host, rec.Bytes(), nil
}

func ensureSniffBytes(conn net.Conn, sb *tlsSniffBuf, need int) bool {
	if need > maxSniffBytes {
		return false
	}
	if len(sb.raw) >= need {
		return true
	}
	if cap(sb.raw) < need {
		newCap := min(max(need, cap(sb.raw)*2), maxSniffBytes)
		grown := make([]byte, len(sb.raw), newCap)
		copy(grown, sb.raw)
		sb.raw = grown
	}
	cur := len(sb.raw)
	limit := min(cap(sb.raw), maxSniffBytes)
	m, err := io.ReadAtLeast(conn, sb.raw[cur:limit], need-cur)
	sb.raw = sb.raw[:cur+m]
	return err == nil && len(sb.raw) >= need
}

func sniffTLSClientHello(conn net.Conn, sb *tlsSniffBuf) string {
	if !ensureSniffBytes(conn, sb, 5) {
		return ""
	}
	if sb.raw[0] != tlsRecordTypeHandshake || sb.raw[1] != 0x03 || sb.raw[2] > 0x04 {
		return ""
	}
	recLen := int(sb.raw[3])<<8 | int(sb.raw[4])
	if recLen == 0 || recLen > tlsMaxRecordLen || 5+recLen > tlsMaxClientHelloLen {
		return ""
	}
	if !ensureSniffBytes(conn, sb, 5+recLen) {
		return ""
	}
	rec1 := sb.raw[5 : 5+recLen]
	if len(rec1) >= 4 {
		if rec1[0] != tlsHandshakeClientHello {
			return ""
		}
		msgLen := int(rec1[1])<<16 | int(rec1[2])<<8 | int(rec1[3])
		if msgLen == 0 || 4+msgLen > tlsMaxClientHelloLen {
			return ""
		}
		if 4+msgLen <= len(rec1) {
			sni, ok := parseClientHelloSNI(rec1[4 : 4+msgLen])
			if !ok || len(sni) == 0 {
				return ""
			}
			return string(sni)
		}
	}

	sb.buf = append(sb.buf[:0], rec1...)
	pos := 5 + recLen
	readNext := func() bool {
		if !ensureSniffBytes(conn, sb, pos+5) {
			return false
		}
		if sb.raw[pos] != tlsRecordTypeHandshake || sb.raw[pos+1] != 0x03 || sb.raw[pos+2] > 0x04 {
			return false
		}
		rlen := int(sb.raw[pos+3])<<8 | int(sb.raw[pos+4])
		if rlen == 0 || rlen > tlsMaxRecordLen || len(sb.buf)+rlen > tlsMaxClientHelloLen {
			return false
		}
		if !ensureSniffBytes(conn, sb, pos+5+rlen) {
			return false
		}
		sb.buf = append(sb.buf, sb.raw[pos+5:pos+5+rlen]...)
		pos += 5 + rlen
		return true
	}

	for len(sb.buf) < 4 {
		if !readNext() {
			return ""
		}
	}
	if sb.buf[0] != tlsHandshakeClientHello {
		return ""
	}
	msgLen := int(sb.buf[1])<<16 | int(sb.buf[2])<<8 | int(sb.buf[3])
	if msgLen == 0 || 4+msgLen > tlsMaxClientHelloLen {
		return ""
	}
	for len(sb.buf) < 4+msgLen {
		if !readNext() {
			return ""
		}
	}
	sni, ok := parseClientHelloSNI(sb.buf[4 : 4+msgLen])
	if !ok || len(sni) == 0 {
		return ""
	}
	return string(sni)
}

const (
	tlsRecordTypeHandshake  = 0x16
	tlsHandshakeClientHello = 0x01
	tlsExtServerName        = 0x0000
	tlsSNIHostName          = 0x00
	// external: RFC 5246 §6.2.1 / RFC 8446 §5.1 maximum TLS plaintext record length.
	tlsMaxRecordLen      = 16384
	tlsMaxClientHelloLen = maxSniffBytes
	tlsSniffPoolBufSize  = 4096
)

type tlsSniffBuf struct {
	raw []byte
	buf []byte
}

var tlsSniffPool = sync.Pool{
	New: func() any {
		return &tlsSniffBuf{
			raw: make([]byte, 0, tlsSniffPoolBufSize),
			buf: make([]byte, 0, tlsSniffPoolBufSize),
		}
	},
}

func getTLSSniffBuf() *tlsSniffBuf {
	sb, _ := tlsSniffPool.Get().(*tlsSniffBuf)
	if sb == nil {
		return &tlsSniffBuf{
			raw: make([]byte, 0, tlsSniffPoolBufSize),
			buf: make([]byte, 0, tlsSniffPoolBufSize),
		}
	}
	sb.raw = sb.raw[:0]
	sb.buf = sb.buf[:0]
	return sb
}

func putTLSSniffBuf(sb *tlsSniffBuf) {
	if cap(sb.raw) > tlsMaxRecordLen {
		sb.raw = make([]byte, 0, tlsSniffPoolBufSize)
	} else {
		sb.raw = sb.raw[:0]
	}
	if cap(sb.buf) > tlsMaxRecordLen {
		sb.buf = make([]byte, 0, tlsSniffPoolBufSize)
	} else {
		sb.buf = sb.buf[:0]
	}
	tlsSniffPool.Put(sb)
}

func parseClientHelloSNI(body []byte) ([]byte, bool) {
	if len(body) < 35 {
		return nil, false
	}
	pos := 34
	sidLen := int(body[pos])
	pos++
	if sidLen > 32 || pos+sidLen+2 > len(body) {
		return nil, false
	}
	pos += sidLen

	csLen := int(body[pos])<<8 | int(body[pos+1])
	pos += 2
	if csLen < 2 || csLen%2 != 0 || pos+csLen+1 > len(body) {
		return nil, false
	}
	pos += csLen

	compLen := int(body[pos])
	pos++
	if compLen < 1 || pos+compLen > len(body) {
		return nil, false
	}
	pos += compLen

	if pos == len(body) {
		return nil, true
	}
	if pos+2 > len(body) {
		return nil, false
	}
	extTotalLen := int(body[pos])<<8 | int(body[pos+1])
	pos += 2
	if pos+extTotalLen != len(body) {
		return nil, false
	}

	var sni []byte
	seenSNI := false
	for pos < len(body) {
		if pos+4 > len(body) {
			return nil, false
		}
		extType := uint16(body[pos])<<8 | uint16(body[pos+1])
		extLen := int(body[pos+2])<<8 | int(body[pos+3])
		pos += 4
		if pos+extLen > len(body) {
			return nil, false
		}
		if extType == tlsExtServerName {
			if seenSNI {
				return nil, false
			}
			seenSNI = true
			extData := body[pos : pos+extLen]
			if len(extData) < 2 {
				return nil, false
			}
			listLen := int(extData[0])<<8 | int(extData[1])
			if listLen == 0 || 2+listLen != len(extData) {
				return nil, false
			}
			list := extData[2:]
			for len(list) > 0 {
				if len(list) < 3 {
					return nil, false
				}
				nameType := list[0]
				nameLen := int(list[1])<<8 | int(list[2])
				if nameLen == 0 || 3+nameLen > len(list) {
					return nil, false
				}
				name := list[3 : 3+nameLen]
				list = list[3+nameLen:]
				if nameType != tlsSNIHostName {
					continue
				}
				if len(sni) != 0 || name[len(name)-1] == '.' {
					return nil, false
				}
				sni = name
			}
		}
		pos += extLen
	}
	return sni, true
}

const egressPipeBufSize = 32 << 10

var egressPipeBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, egressPipeBufSize)
		return &b
	},
}

type (
	onlyReader struct{ io.Reader }
	onlyWriter struct{ io.Writer }
)

func supportsZeroCopyPair(a, b net.Conn) bool {
	return isSpliceableConn(a) && isSpliceableConn(b)
}

func isSpliceableConn(c net.Conn) bool {
	switch c.(type) {
	case *net.TCPConn, *net.UnixConn:
		return true
	default:
		return false
	}
}

func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	zeroCopy := supportsZeroCopyPair(a, b)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		if zeroCopy {
			_, _ = io.Copy(dst, src)
		} else {
			bufp, _ := egressPipeBufPool.Get().(*[]byte)
			if bufp == nil {
				buf := make([]byte, egressPipeBufSize)
				bufp = &buf
			}
			defer egressPipeBufPool.Put(bufp)
			_, _ = io.CopyBuffer(onlyWriter{dst}, onlyReader{src}, *bufp)
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}
