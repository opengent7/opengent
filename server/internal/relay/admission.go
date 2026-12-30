package relay

import (
	"encoding/binary"
	"math/bits"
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
	maxTrackedSources = 1 << 16
	sourceIdle        = time.Minute
)

type v4BuildNode struct {
	prefix   uint32
	bits     int
	terminal bool
	child    [2]*v4BuildNode
}

type v4PrefixNode struct {
	prefix   uint32
	bits     int
	terminal bool
	child    [2]int
}

type v4PrefixTrie struct {
	nodes []v4PrefixNode
}

func v4Bit(ip uint32, pos int) int {
	return int((ip >> (31 - pos)) & 1)
}

func v4Mask(ip uint32, n int) uint32 {
	if n == 0 {
		return 0
	}
	return ip & (^uint32(0) << (32 - n))
}

func v4LCP(a, b uint32, maxBits int) int {
	return min(bits.LeadingZeros32(a^b), maxBits)
}

func v4PrefixMatches(prefix uint32, plen int, ip uint32) bool {
	if plen == 0 {
		return true
	}
	return (prefix^ip)>>(32-plen) == 0
}

func insertV4Prefix(root **v4BuildNode, prefix uint32, plen int) {
	cur := root
	for {
		n := *cur
		if n == nil {
			*cur = &v4BuildNode{prefix: prefix, bits: plen, terminal: true}
			return
		}
		common := v4LCP(n.prefix, prefix, min(n.bits, plen))
		if common == n.bits {
			if n.terminal {
				return
			}
			if plen == n.bits {
				n.terminal = true
				n.child[0] = nil
				n.child[1] = nil
				return
			}
			cur = &n.child[v4Bit(prefix, n.bits)]
			continue
		}
		if common == plen {
			*cur = &v4BuildNode{prefix: prefix, bits: plen, terminal: true}
			return
		}
		branch := &v4BuildNode{
			prefix: v4Mask(prefix, common),
			bits:   common,
		}
		branch.child[v4Bit(n.prefix, common)] = n
		branch.child[v4Bit(prefix, common)] = &v4BuildNode{prefix: prefix, bits: plen, terminal: true}
		*cur = branch
		return
	}
}

func flattenV4PrefixTrie(root *v4BuildNode) v4PrefixTrie {
	if root == nil {
		return v4PrefixTrie{}
	}
	var countNodes func(*v4BuildNode) int
	countNodes = func(n *v4BuildNode) int {
		if n == nil {
			return 0
		}
		return 1 + countNodes(n.child[0]) + countNodes(n.child[1])
	}
	nodes := make([]v4PrefixNode, 0, countNodes(root))
	var visit func(*v4BuildNode) int
	visit = func(n *v4BuildNode) int {
		idx := len(nodes)
		nodes = append(nodes, v4PrefixNode{
			prefix:   n.prefix,
			bits:     n.bits,
			terminal: n.terminal,
			child:    [2]int{-1, -1},
		})
		if n.child[0] != nil {
			nodes[idx].child[0] = visit(n.child[0])
		}
		if n.child[1] != nil {
			nodes[idx].child[1] = visit(n.child[1])
		}
		return idx
	}
	visit(root)
	return v4PrefixTrie{nodes: nodes}
}

func (t *v4PrefixTrie) contains(ip uint32) bool {
	if len(t.nodes) == 0 {
		return false
	}
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v4PrefixMatches(n.prefix, n.bits, ip) {
			return false
		}
		if n.terminal {
			return true
		}
		if n.bits == 32 {
			return false
		}
		idx = n.child[v4Bit(ip, n.bits)]
	}
	return false
}

type v6BuildNode struct {
	hi, lo   uint64
	bits     int
	terminal bool
	child    [2]*v6BuildNode
}

type v6PrefixNode struct {
	hi, lo   uint64
	bits     int
	terminal bool
	child    [2]int
}

type v6PrefixTrie struct {
	nodes []v6PrefixNode
}

func v6Bit(hi, lo uint64, pos int) int {
	if pos < 64 {
		return int((hi >> (63 - pos)) & 1)
	}
	return int((lo >> (127 - pos)) & 1)
}

func v6Mask(hi, lo uint64, n int) (uint64, uint64) {
	switch {
	case n == 0:
		return 0, 0
	case n <= 64:
		return hi & (^uint64(0) << (64 - n)), 0
	default:
		return hi, lo & (^uint64(0) << (128 - n))
	}
}

func v6LCP(aHi, aLo, bHi, bLo uint64, maxBits int) int {
	var lcp int
	if x := aHi ^ bHi; x != 0 {
		lcp = bits.LeadingZeros64(x)
	} else {
		lcp = 64 + bits.LeadingZeros64(aLo^bLo)
	}
	return min(lcp, maxBits)
}

func v6PrefixMatches(pHi, pLo uint64, plen int, aHi, aLo uint64) bool {
	switch {
	case plen == 0:
		return true
	case plen <= 64:
		return (pHi^aHi)>>(64-plen) == 0
	default:
		return pHi == aHi && (pLo^aLo)>>(128-plen) == 0
	}
}

func insertV6Prefix(root **v6BuildNode, hi, lo uint64, plen int) {
	cur := root
	for {
		n := *cur
		if n == nil {
			*cur = &v6BuildNode{hi: hi, lo: lo, bits: plen, terminal: true}
			return
		}
		common := v6LCP(n.hi, n.lo, hi, lo, min(n.bits, plen))
		if common == n.bits {
			if n.terminal {
				return
			}
			if plen == n.bits {
				n.terminal = true
				n.child[0] = nil
				n.child[1] = nil
				return
			}
			cur = &n.child[v6Bit(hi, lo, n.bits)]
			continue
		}
		if common == plen {
			*cur = &v6BuildNode{hi: hi, lo: lo, bits: plen, terminal: true}
			return
		}
		bHi, bLo := v6Mask(hi, lo, common)
		branch := &v6BuildNode{hi: bHi, lo: bLo, bits: common}
		branch.child[v6Bit(n.hi, n.lo, common)] = n
		branch.child[v6Bit(hi, lo, common)] = &v6BuildNode{hi: hi, lo: lo, bits: plen, terminal: true}
		*cur = branch
		return
	}
}

func flattenV6PrefixTrie(root *v6BuildNode) v6PrefixTrie {
	if root == nil {
		return v6PrefixTrie{}
	}
	var countNodes func(*v6BuildNode) int
	countNodes = func(n *v6BuildNode) int {
		if n == nil {
			return 0
		}
		return 1 + countNodes(n.child[0]) + countNodes(n.child[1])
	}
	nodes := make([]v6PrefixNode, 0, countNodes(root))
	var visit func(*v6BuildNode) int
	visit = func(n *v6BuildNode) int {
		idx := len(nodes)
		nodes = append(nodes, v6PrefixNode{
			hi:       n.hi,
			lo:       n.lo,
			bits:     n.bits,
			terminal: n.terminal,
			child:    [2]int{-1, -1},
		})
		if n.child[0] != nil {
			nodes[idx].child[0] = visit(n.child[0])
		}
		if n.child[1] != nil {
			nodes[idx].child[1] = visit(n.child[1])
		}
		return idx
	}
	visit(root)
	return v6PrefixTrie{nodes: nodes}
}

func (t *v6PrefixTrie) contains(hi, lo uint64) bool {
	if len(t.nodes) == 0 {
		return false
	}
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v6PrefixMatches(n.hi, n.lo, n.bits, hi, lo) {
			return false
		}
		if n.terminal {
			return true
		}
		if n.bits == 128 {
			return false
		}
		idx = n.child[v6Bit(hi, lo, n.bits)]
	}
	return false
}

type prefixSet struct {
	v4 v4PrefixTrie
	v6 v6PrefixTrie
}

func compilePrefixSet(prefixes []netip.Prefix) *prefixSet {
	if len(prefixes) == 0 {
		return nil
	}
	var v4Root *v4BuildNode
	var v6Root *v6BuildNode
	for _, raw := range prefixes {
		if !raw.IsValid() {
			continue
		}
		p := raw.Masked()
		addr := p.Addr()
		if addr.Is4() {
			b := addr.As4()
			insertV4Prefix(&v4Root, binary.BigEndian.Uint32(b[:]), p.Bits())
		} else {
			b := addr.As16()
			insertV6Prefix(&v6Root, binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:]), p.Bits())
		}
	}
	if v4Root == nil && v6Root == nil {
		return nil
	}
	return &prefixSet{
		v4: flattenV4PrefixTrie(v4Root),
		v6: flattenV6PrefixTrie(v6Root),
	}
}

func (s *prefixSet) contains(addr netip.Addr) bool {
	if s == nil || !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	if addr.Is4() {
		b := addr.As4()
		return s.v4.contains(binary.BigEndian.Uint32(b[:]))
	}
	b := addr.As16()
	return s.v6.contains(binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:]))
}

type admission struct {
	hasAllow bool
	allow    *prefixSet
	rate     rate.Limit
	burst    int
	perIP    int
	maxConc  int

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
		hasAllow: len(allow) > 0,
		allow:    compilePrefixSet(allow),
		rate:     rate.Limit(perIPRate), burst: burst, perIP: perIP, maxConc: maxConc,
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
	if a.hasAllow && !a.allow.contains(ip) {
		return nil, resultCIDRDenied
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
