package relay

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// 来源检查的拒绝原因（与指标 result 标签对应）。
const (
	resultCIDRDenied  = "cidr_denied"
	resultRateLimited = "rate_limited"
)

const (
	// maxTrackedSources 限制按来源记录的条目数：大量不同来源同时出现时，新来源直接按限流拒绝，内存有界。
	maxTrackedSources = 1 << 16
	// sourceIdle 之后没有连接的来源被清理（令牌桶早已回满，清理不改变限流结果）。
	sourceIdle = time.Minute
)

// admission 在读取 ClientHello 之前做来源检查：allow_cidrs、每个来源的新建速率与并发、全局并发。
// IPv6 按 /64 计为同一来源，避免单个主机轮换地址绕过限额。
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

// sourceKey 把地址归一为限额的计数单位：IPv4（含 IPv4 映射的 IPv6）按单个地址，IPv6 按 /64。
func sourceKey(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.Addr()
	}
	return a
}

// remoteIP 取连接的来源地址；取不到时返回零值（只会被 allow_cidrs 拒绝，限额按同一个来源计）。
func remoteIP(c net.Conn) netip.Addr {
	if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

// admit 返回释放函数，或拒绝原因。拒绝时不占用任何名额。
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

// sweep 清理一段时间没有新连接、也没有活跃连接的来源。
func (a *admission) sweep(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.sources {
		if s.active == 0 && now.Sub(s.last) >= sourceIdle {
			delete(a.sources, k)
		}
	}
}
