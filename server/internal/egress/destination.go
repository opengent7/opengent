package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/egress/policy"
)

var ErrForbiddenDestination = policy.ErrForbiddenDestination

func ForbiddenAddr(a netip.Addr) bool { return policy.ForbiddenAddr(a) }

func IsLoopbackAddr(a netip.Addr) bool { return policy.IsLoopbackAddr(a) }

func ForbiddenHost(host string) bool { return policy.ForbiddenHost(host) }

func IsPrivateHost(host string) bool { return policy.IsPrivateHost(host) }

func CheckURL(u *url.URL) error { return policy.CheckURL(u) }

func CheckRawURL(raw string) error { return policy.CheckRawURL(raw) }

func DialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrForbiddenDestination, address)
	}
	if ForbiddenAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrForbiddenDestination, ap.Addr())
	}
	return nil
}

func DialControlNoLoopback(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrForbiddenDestination, address)
	}
	if ForbiddenAddr(ap.Addr()) || policy.IsLoopbackAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrForbiddenDestination, ap.Addr())
	}
	return nil
}

type Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

const (
	defaultDNSCacheTTL = 5 * time.Second
	maxDNSCacheEntries = 1024
	maxDNSCacheScore   = 3
	dnsLookupTimeout   = 10 * time.Second
)

type dnsCacheSlot[K comparable] struct {
	key     K
	addrs   []netip.Addr
	expires time.Time
	score   uint32
}

func lookupDNSCacheSlot[K comparable](index map[K]int, slots []dnsCacheSlot[K], key K, now time.Time) ([]netip.Addr, bool) {
	idx, ok := index[key]
	if !ok {
		return nil, false
	}
	slot := &slots[idx]
	if !now.Before(slot.expires) {
		return nil, false
	}
	for {
		s := atomic.LoadUint32(&slot.score)
		if s >= maxDNSCacheScore || atomic.CompareAndSwapUint32(&slot.score, s, s+1) {
			break
		}
	}
	return slot.addrs, true
}

func recomputeMinDNSExpiry[K comparable](slots []dnsCacheSlot[K]) time.Time {
	var minExp time.Time
	for i := range slots {
		exp := slots[i].expires
		if minExp.IsZero() || exp.Before(minExp) {
			minExp = exp
		}
	}
	return minExp
}

func storeDNSCacheSlot[K comparable](
	index *map[K]int,
	slots *[]dnsCacheSlot[K],
	hand *int,
	minExp *time.Time,
	maxEntries int,
	key K,
	addrs []netip.Addr,
	expires time.Time,
	now time.Time,
) {
	if maxEntries <= 0 {
		return
	}
	if *index == nil {
		*index = make(map[K]int)
	}
	if idx, ok := (*index)[key]; ok {
		slot := &(*slots)[idx]
		oldExp := slot.expires
		slot.addrs = addrs
		slot.expires = expires
		if s := atomic.LoadUint32(&slot.score); s < maxDNSCacheScore {
			atomic.StoreUint32(&slot.score, s+1)
		}
		if minExp.IsZero() || expires.Before(*minExp) {
			*minExp = expires
		} else if !oldExp.After(*minExp) && expires.After(*minExp) {
			*minExp = recomputeMinDNSExpiry(*slots)
		}
		return
	}
	if len(*slots) < maxEntries {
		idx := len(*slots)
		*slots = append(*slots, dnsCacheSlot[K]{
			key:     key,
			addrs:   addrs,
			expires: expires,
		})
		(*index)[key] = idx
		if minExp.IsZero() || expires.Before(*minExp) {
			*minExp = expires
		}
		return
	}
	s := *slots
	n := len(s)
	h := *hand
	if h < 0 || h >= n {
		h = 0
	}
	victim := -1
	if minExp.IsZero() || !now.Before(*minExp) {
		var nextMin time.Time
		idx := h
		for range n {
			exp := s[idx].expires
			if !now.Before(exp) {
				victim = idx
				break
			}
			if nextMin.IsZero() || exp.Before(nextMin) {
				nextMin = exp
			}
			idx++
			if idx == n {
				idx = 0
			}
		}
		if victim < 0 {
			*minExp = nextMin
		}
	}
	if victim < 0 {
		for {
			slot := &s[h]
			if !now.Before(slot.expires) {
				victim = h
				break
			}
			sc := atomic.LoadUint32(&slot.score)
			if sc == 0 {
				victim = h
				break
			}
			atomic.StoreUint32(&slot.score, sc-1)
			h++
			if h == n {
				h = 0
			}
		}
	}
	delete(*index, s[victim].key)
	s[victim] = dnsCacheSlot[K]{
		key:     key,
		addrs:   addrs,
		expires: expires,
	}
	(*index)[key] = victim
	if minExp.IsZero() || expires.Before(*minExp) {
		*minExp = expires
	}
	h = victim + 1
	if h == n {
		h = 0
	}
	*hand = h
}

type GuardedDialer struct {
	Dialer              net.Dialer
	Lookup              Lookup
	BlockLoopback       bool
	BlockDNSLoopback    bool
	BlockPrivate        bool
	AllowedPrivateCIDRs []netip.Prefix
	AllowedPrivateHosts []string

	now            func() time.Time
	dnsTTL         time.Duration
	sf             singleflight.Group
	dnsMu          sync.RWMutex
	dnsCache       map[string]int
	dnsSlots       []dnsCacheSlot[string]
	dnsHand        int
	dnsMinExp      time.Time
	allowOnce      sync.Once
	allowedCIDRs   *policy.PrefixSet
	allowedHostSet map[string]struct{}
}

type GuardOptions struct {
	BlockLoopback       bool
	BlockDNSLoopback    bool
	BlockPrivate        bool
	Direct              bool
	AllowedPrivateCIDRs []netip.Prefix
	AllowedPrivateHosts []string
}

func ParsePrivateAllowlist(entries []string) ([]netip.Prefix, []string, error) {
	return policy.ParsePrivateAllowlist(entries)
}

func (d *GuardedDialer) initAllowlist() {
	d.allowOnce.Do(func() {
		if len(d.AllowedPrivateCIDRs) > 0 {
			d.allowedCIDRs = policy.CompilePrefixSet(d.AllowedPrivateCIDRs)
		}
		if len(d.AllowedPrivateHosts) > 0 {
			m := make(map[string]struct{}, len(d.AllowedPrivateHosts))
			for _, h := range d.AllowedPrivateHosts {
				if nh := policy.NormalizeHost(h); nh != "" {
					m[nh] = struct{}{}
				}
			}
			d.allowedHostSet = m
		}
	})
}

func (d *GuardedDialer) isAllowedPrivateHost(host string) bool {
	if len(d.AllowedPrivateHosts) == 0 {
		return false
	}
	norm := policy.NormalizeHost(host)
	if norm == "" || ForbiddenHost(norm) || policy.IsLoopbackHost(norm) {
		return false
	}
	d.initAllowlist()
	_, ok := d.allowedHostSet[norm]
	return ok
}

func (d *GuardedDialer) isAllowedPrivateAddr(a netip.Addr) bool {
	if len(d.AllowedPrivateCIDRs) == 0 || !a.IsValid() || ForbiddenAddr(a) || policy.IsLoopbackAddr(a) {
		return false
	}
	d.initAllowlist()
	return d.allowedCIDRs.Contains(a)
}

func (d *GuardedDialer) isAllowedPrivate(host string, a netip.Addr) bool {
	if ForbiddenHost(host) || ForbiddenAddr(a) || policy.IsLoopbackAddr(a) {
		return false
	}
	return d.isAllowedPrivateHost(host) || d.isAllowedPrivateAddr(a)
}

type blockLoopbackCtxKey struct{}

type allowProxyLoopbackCtxKey struct{}

func isDirectLiteralIP(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" || a.Is4In6() {
		return false
	}
	if a.Is6() && !a.IsLoopback() && policy.IsLoopbackAddr(a) {
		return false
	}
	return true
}

func (d *GuardedDialer) shouldBlockLoopback(ctx context.Context, host string) bool {
	if d.BlockLoopback {
		return true
	}
	if ctx.Value(allowProxyLoopbackCtxKey{}) == true {
		return false
	}
	if ctx.Value(blockLoopbackCtxKey{}) == true {
		return true
	}
	if !d.BlockDNSLoopback {
		return false
	}
	return !isDirectLiteralIP(host)
}

func (d *GuardedDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	blockLoopback := d.BlockPrivate || d.shouldBlockLoopback(ctx, host)
	if ForbiddenHost(host) || (blockLoopback && policy.IsLoopbackHost(host)) {
		return nil, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var candidates []netip.Addr
	for _, a := range addrs {
		if ForbiddenAddr(a) || (blockLoopback && policy.IsLoopbackAddr(a)) ||
			(d.BlockPrivate && policy.IsPrivate(a) && !d.isAllowedPrivate(host, a)) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a)
		}
		switch {
		case strings.HasSuffix(network, "4") && !a.Unmap().Is4(), strings.HasSuffix(network, "6") && a.Unmap().Is4():
			continue
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return nil, &net.DNSError{Err: "no suitable address", Name: host, IsNotFound: true}
	}
	dialer := d.Dialer
	next := dialer.Control
	dialer.Control = func(network, address string, c syscall.RawConn) error {
		if err := DialControl(network, address, c); err != nil {
			return err
		}
		if blockLoopback {
			if ap, perr := netip.ParseAddrPort(address); perr != nil || policy.IsLoopbackAddr(ap.Addr()) {
				return fmt.Errorf("%w: loopback address %s", ErrForbiddenDestination, address)
			}
		}
		if d.BlockPrivate {
			if ap, perr := netip.ParseAddrPort(address); perr != nil || (policy.IsPrivate(ap.Addr()) && !d.isAllowedPrivate(host, ap.Addr())) {
				return fmt.Errorf("%w: private address %s", ErrForbiddenDestination, address)
			}
		}
		if next != nil {
			return next(network, address, c)
		}
		return nil
	}
	var firstErr error
	for _, a := range candidates {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}

func (d *GuardedDialer) currentTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *GuardedDialer) effectiveDNSTTL() time.Duration {
	if d.dnsTTL > 0 {
		return d.dnsTTL
	}
	return defaultDNSCacheTTL
}

func (d *GuardedDialer) dnsCacheKey(host string) string {
	if norm := policy.NormalizeHost(host); norm != "" {
		return norm
	}
	return strings.ToLower(host)
}

func (d *GuardedDialer) cachedAddrs(key string, now time.Time) ([]netip.Addr, bool) {
	d.dnsMu.RLock()
	addrs, ok := lookupDNSCacheSlot(d.dnsCache, d.dnsSlots, key, now)
	d.dnsMu.RUnlock()
	return addrs, ok
}

func (d *GuardedDialer) canCacheResolved(host string, addrs []netip.Addr) bool {
	if len(addrs) == 0 {
		return false
	}
	blockLoopback := d.BlockPrivate || d.BlockLoopback || d.BlockDNSLoopback
	for _, a := range addrs {
		if !a.IsValid() || ForbiddenAddr(a) || IsMetadata(a) {
			return false
		}
		if blockLoopback && policy.IsLoopbackAddr(a) {
			return false
		}
		if d.BlockPrivate && policy.IsPrivate(a) && !d.isAllowedPrivate(host, a) {
			return false
		}
	}
	return true
}

func (d *GuardedDialer) storeCachedAddrs(key string, addrs []netip.Addr, now time.Time) {
	ttl := d.effectiveDNSTTL()
	d.dnsMu.Lock()
	storeDNSCacheSlot(&d.dnsCache, &d.dnsSlots, &d.dnsHand, &d.dnsMinExp, maxDNSCacheEntries, key, addrs, now.Add(ttl), now)
	d.dnsMu.Unlock()
}

func (d *GuardedDialer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := d.dnsCacheKey(host)
	if addrs, ok := d.cachedAddrs(key, d.currentTime()); ok {
		return addrs, nil
	}
	ch := d.sf.DoChan(key, func() (any, error) {
		if addrs, ok := d.cachedAddrs(key, d.currentTime()); ok {
			return addrs, nil
		}
		timeout := dnsLookupTimeout
		if d.Dialer.Timeout > 0 && d.Dialer.Timeout < timeout {
			timeout = d.Dialer.Timeout
		}
		lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()

		var (
			addrs []netip.Addr
			err   error
		)
		if d.Lookup != nil {
			addrs, err = d.Lookup(lookupCtx, host)
		} else {
			addrs, err = net.DefaultResolver.LookupNetIP(lookupCtx, "ip", host)
		}
		if err != nil || len(addrs) == 0 {
			return addrs, err
		}
		cloned := slices.Clone(addrs)
		if d.canCacheResolved(host, cloned) {
			d.storeCachedAddrs(key, cloned, d.currentTime())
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

func GuardTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	return guardTransport(base, lookup, false, false, false)
}

func GuardDNSNoLoopbackTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	return guardTransport(base, lookup, false, true, false)
}

const DefaultPublicResponseHeaderTimeout = 30 * time.Second

func GuardPublicTransport(base *http.Transport, lookup Lookup) http.RoundTripper {
	if base == nil {
		base, _ = http.DefaultTransport.(*http.Transport)
	}
	direct := base.Clone()
	direct.Proxy = nil
	if direct.ResponseHeaderTimeout == 0 {
		direct.ResponseHeaderTimeout = DefaultPublicResponseHeaderTimeout
	}
	return guardTransport(direct, lookup, true, true, true)
}

func guardTransport(base *http.Transport, lookup Lookup, blockLoopback, blockDNSLoopback, blockPrivate bool) http.RoundTripper {
	return GuardTransportWithOptions(base, lookup, GuardOptions{
		BlockLoopback:    blockLoopback,
		BlockDNSLoopback: blockDNSLoopback,
		BlockPrivate:     blockPrivate,
	})
}

func GuardTransportWithOptions(base *http.Transport, lookup Lookup, opts GuardOptions) http.RoundTripper {
	if base == nil {
		base, _ = http.DefaultTransport.(*http.Transport)
	}
	tr := base.Clone()
	if opts.Direct {
		tr.Proxy = nil
	}
	if tr.MaxIdleConns < 256 {
		tr.MaxIdleConns = 256
	}
	if tr.MaxIdleConnsPerHost < 64 {
		tr.MaxIdleConnsPerHost = 64
	}
	// external: http.Transport.Clone writes "h2" into ALPN, but overriding DialContext disables Go auto-HTTP/2 unless ForceAttemptHTTP2 is preserved.
	if tr.TLSClientConfig != nil && slices.Contains(tr.TLSClientConfig.NextProtos, "h2") {
		tr.ForceAttemptHTTP2 = true
	}
	normHosts := make([]string, 0, len(opts.AllowedPrivateHosts))
	for _, h := range opts.AllowedPrivateHosts {
		if nh := policy.NormalizeHost(h); nh != "" {
			normHosts = append(normHosts, nh)
		}
	}
	d := &GuardedDialer{
		Dialer:              net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second},
		Lookup:              lookup,
		BlockLoopback:       opts.BlockLoopback,
		BlockDNSLoopback:    opts.BlockDNSLoopback,
		BlockPrivate:        opts.BlockPrivate,
		AllowedPrivateCIDRs: slices.Clone(opts.AllowedPrivateCIDRs),
		AllowedPrivateHosts: normHosts,
	}
	if len(d.AllowedPrivateCIDRs) > 0 || len(d.AllowedPrivateHosts) > 0 {
		d.initAllowlist()
	}
	tr.DialContext = d.DialContext
	return &guardedTransport{
		base:             tr,
		dialer:           d,
		blockLoopback:    opts.BlockLoopback,
		blockDNSLoopback: opts.BlockDNSLoopback,
		blockPrivate:     opts.BlockPrivate,
	}
}

func NewGuardedClientWithOptions(base *http.Transport, lookup Lookup, opts GuardOptions) *http.Client {
	return &http.Client{
		Transport:     GuardTransportWithOptions(base, lookup, opts),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type guardedTransport struct {
	base             *http.Transport
	dialer           *GuardedDialer
	blockLoopback    bool
	blockDNSLoopback bool
	blockPrivate     bool
}

func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	viaProxy, err := t.check(req)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	if viaProxy {
		if !t.blockLoopback && t.blockDNSLoopback {
			req = req.WithContext(context.WithValue(req.Context(), allowProxyLoopbackCtxKey{}, true))
		}
	} else if req.URL != nil && (t.blockLoopback || t.blockDNSLoopback) {
		if t.blockLoopback || !isDirectLiteralIP(req.URL.Hostname()) {
			req = req.WithContext(context.WithValue(req.Context(), blockLoopbackCtxKey{}, true))
		}
	}
	return t.base.RoundTrip(req)
}

func (t *guardedTransport) check(req *http.Request) (bool, error) {
	if req.URL == nil {
		return false, ErrForbiddenDestination
	}
	host := req.URL.Hostname()
	isLit := isDirectLiteralIP(host)
	blockLoopback := t.blockPrivate || t.blockLoopback || (t.blockDNSLoopback && !isLit)
	if ForbiddenHost(host) || (blockLoopback && policy.IsLoopbackHost(host)) {
		return false, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
	}
	if t.blockPrivate && policy.IsPrivateHost(host) {
		allowed := t.dialer.isAllowedPrivateHost(host)
		if !allowed {
			if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && t.dialer.isAllowedPrivateAddr(a) {
				allowed = true
			}
		}
		if !allowed {
			return false, fmt.Errorf("%w: %s", ErrForbiddenDestination, host)
		}
	}
	if t.base.Proxy == nil {
		return false, nil
	}
	if pu, err := t.base.Proxy(req); err != nil || pu == nil {
		return false, nil //nolint:nilerr // 代理选择出错时由底层 Transport 报告
	}
	if isLit {
		return true, nil
	}
	addrs, err := t.dialer.resolve(req.Context(), host)
	if err != nil {
		return false, err
	}
	for _, a := range addrs {
		if ForbiddenAddr(a) || ((t.blockLoopback || t.blockDNSLoopback || t.blockPrivate) && policy.IsLoopbackAddr(a)) ||
			(t.blockPrivate && policy.IsPrivate(a) && !t.dialer.isAllowedPrivate(host, a)) {
			return false, fmt.Errorf("%w: %s resolves to %s", ErrForbiddenDestination, host, a)
		}
	}
	return true, nil
}

func (t *guardedTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func NewDirectDNSNoLoopbackClient(lookup Lookup) *http.Client {
	return NewGuardedClientWithOptions(nil, lookup, GuardOptions{Direct: true, BlockDNSLoopback: true})
}

func NewDirectNoLoopbackClient(lookup Lookup) *http.Client {
	return NewGuardedClientWithOptions(nil, lookup, GuardOptions{Direct: true, BlockLoopback: true, BlockDNSLoopback: true})
}
