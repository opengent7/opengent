package relay

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	resultCIDRDenied  = "cidr_denied"
	resultRateLimited = "rate_limited"
)

const (
	// 超上限时直接按限流拒绝新来源，保持内存有界。
	maxTrackedSources = 1 << 16
	sourceIdle        = time.Minute
)

// 读取 ClientHello 前校验来源限额；IPv6 按 /64 聚合，防单机轮换地址绕过。
type admission struct {
	allow   []netip.Prefix
	rate    rate.Limit
	burst   int
	perIP   int
	maxConc int

	mu      sync.Mutex
	total   int
	sources map[netip.Addr]*source
}

type source struct {
	lim    *rate.Limiter
	active int
	last   time.Time
}

func newAdmission(allow []netip.Prefix, perIPRate float64, burst, perIP, maxConc int) *admission {
	return &admission{
		allow: allow, rate: rate.Limit(perIPRate), burst: burst, perIP: perIP, maxConc: maxConc,
		sources: map[netip.Addr]*source{},
	}
}

func sourceKey(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.Addr()
	}
	return a
}

func remoteIP(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

func (a *admission) admit(ip netip.Addr, now time.Time) (func(), string) {
	if len(a.allow) > 0 {
		ok := false
		for _, p := range a.allow {
			if p.Contains(ip) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, resultCIDRDenied
		}
	}
	key := sourceKey(ip)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.total >= a.maxConc {
		return nil, resultRateLimited
	}
	s, ok := a.sources[key]
	if !ok {
		if len(a.sources) >= maxTrackedSources {
			return nil, resultRateLimited
		}
		s = &source{lim: rate.NewLimiter(a.rate, a.burst)}
		a.sources[key] = s
	}
	s.last = now
	if s.active >= a.perIP || !s.lim.AllowN(now, 1) {
		return nil, resultRateLimited
	}
	s.active++
	a.total++
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			s.active--
			a.total--
		})
	}, ""
}

func (a *admission) sweep(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.sources {
		if s.active == 0 && now.Sub(s.last) >= sourceIdle {
			delete(a.sources, k)
		}
	}
}
