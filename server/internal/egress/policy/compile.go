package policy

import (
	"encoding/binary"
	"math/bits"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Matcher 是 Policy 的不可变预编译形态，供代理与 DNS 热路径零分配并发查询。
type Matcher struct {
	exact    map[string][]compiledDomainRule
	wildcard map[string][]compiledDomainRule
	v4Trie   cidr4Trie
	v6Trie   cidr6Trie
}

type compiledPorts struct {
	count uint8
	p0    uint16
	p1    uint16
	extra []uint16
}

func compilePorts(ports []uint16) compiledPorts {
	if len(ports) == 0 {
		ports = DefaultPorts
	}
	switch len(ports) {
	case 0:
		return compiledPorts{}
	case 1:
		return compiledPorts{count: 1, p0: ports[0]}
	case 2:
		return compiledPorts{count: 2, p0: ports[0], p1: ports[1]}
	default:
		return compiledPorts{count: 3, extra: slices.Clone(ports)}
	}
}

func (cp compiledPorts) contains(port uint16) bool {
	switch cp.count {
	case 0:
		return false
	case 1:
		return port == cp.p0
	case 2:
		return port == cp.p0 || port == cp.p1
	default:
		for _, p := range cp.extra {
			if p == port {
				return true
			}
		}
		return false
	}
}

type compiledDomainRule struct {
	ports     compiledPorts
	expiresAt time.Time
	deny      bool
	platform  bool
}

func (r *compiledDomainRule) active(now time.Time) bool {
	return r.expiresAt.IsZero() || now.Before(r.expiresAt)
}

type compiledCIDRRule struct {
	ports     compiledPorts
	expiresAt time.Time
	deny      bool
}

func (r *compiledCIDRRule) active(now time.Time) bool {
	return r.expiresAt.IsZero() || now.Before(r.expiresAt)
}

// Compile 将 Policy 编译为不可变、并发安全的 Matcher。
func (p Policy) Compile() *Matcher {
	m := &Matcher{}
	var v4Root *v4BuildNode
	var v6Root *v6BuildNode
	v4HasDeny := false
	v6HasDeny := false

	for i := range p.Rules {
		r := &p.Rules[i]
		if r.Action != ActionAllow && r.Action != ActionDeny {
			continue
		}
		deny := r.Action == ActionDeny
		ports := compilePorts(r.Ports)

		if r.Domain != "" {
			dr := compiledDomainRule{
				ports:     ports,
				expiresAt: r.ExpiresAt,
				deny:      deny,
				platform:  r.Platform,
			}
			pat := strings.ToLower(r.Domain)
			if suffix, ok := strings.CutPrefix(pat, "*."); ok {
				if m.wildcard == nil {
					m.wildcard = make(map[string][]compiledDomainRule)
				}
				m.wildcard[suffix] = append(m.wildcard[suffix], dr)
			} else {
				if m.exact == nil {
					m.exact = make(map[string][]compiledDomainRule)
				}
				m.exact[pat] = append(m.exact[pat], dr)
			}
		}

		if r.CIDR.IsValid() {
			c := CanonicalPrefix(r.CIDR)
			cr := compiledCIDRRule{
				ports:     ports,
				expiresAt: r.ExpiresAt,
				deny:      deny,
			}
			if c.Addr().Is4() {
				b := c.Addr().As4()
				insertV4(&v4Root, binary.BigEndian.Uint32(b[:]), c.Bits(), cr)
				if deny {
					v4HasDeny = true
				}
			} else {
				b := c.Addr().As16()
				insertV6(&v6Root, binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:]), c.Bits(), cr)
				if deny {
					v6HasDeny = true
					// 规范化后仍覆盖 ::ffff:0:0/96 的 IPv6 拒绝超网（bits < 96）覆盖全部映射 IPv4 及内嵌 IPv4。
					if c.Overlaps(v4Mapped) {
						insertV4(&v4Root, 0, 0, cr)
						v4HasDeny = true
					}
				}
			}
		}
	}

	m.v4Trie = flattenV4(v4Root, v4HasDeny)
	m.v6Trie = flattenV6(v6Root, v6HasDeny)
	return m
}

// 拒绝优先；port==0 仅匹配域名（DNS 阶段）。
func (m *Matcher) DomainAllowed(host string, port uint16, now time.Time) bool {
	host = NormalizeHost(host)
	if host == "" || isMetadataNormalized(host) || m == nil {
		return false
	}
	allowed := false
	if rules := m.exact[host]; len(rules) > 0 {
		for i := range rules {
			r := &rules[i]
			if !r.active(now) || (port != 0 && !r.ports.contains(port)) {
				continue
			}
			if r.deny {
				return false
			}
			allowed = true
		}
	}
	if len(m.wildcard) > 0 {
		for i := 0; i < len(host); i++ {
			if host[i] != '.' {
				continue
			}
			rules := m.wildcard[host[i+1:]]
			for j := range rules {
				r := &rules[j]
				if !r.active(now) || (port != 0 && !r.ports.contains(port)) {
					continue
				}
				if r.deny {
					return false
				}
				allowed = true
			}
		}
	}
	return allowed
}

// 云元数据永不放行；拒绝优先；私网须显式 CIDR 允许；公网在 viaDomain 或命中 CIDR 允许时放行。
func (m *Matcher) AddressAllowed(addr netip.Addr, port uint16, viaDomain bool, now time.Time) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.WithZone("").Unmap()
	if addr.Is4() {
		if forbiddenUnmapped(addr) || addr.IsLoopback() {
			return false
		}
		if m != nil && len(m.v4Trie.nodes) > 0 {
			allowed, denied := m.v4Trie.match(addr, port, now)
			if denied {
				return false
			}
			if allowed {
				return true
			}
		}
		if isPrivateUnmapped(addr) {
			return false
		}
		return viaDomain
	}

	if forbiddenUnmapped(addr) || addr.IsLoopback() {
		return false
	}
	v4s, v4n := embeddedIPv4s(addr)
	for i := range v4n {
		if forbiddenUnmapped(v4s[i]) || v4s[i].IsLoopback() {
			return false
		}
	}
	var allowed bool
	if m != nil {
		if len(m.v6Trie.nodes) > 0 {
			var denied bool
			allowed, denied = m.v6Trie.match(addr, port, now)
			if denied {
				return false
			}
		}
		if m.v4Trie.hasDeny && v4n > 0 {
			for i := range v4n {
				if m.v4Trie.isDenied(v4s[i], port, now) {
					return false
				}
			}
		}
	}
	if allowed {
		return true
	}
	if isPrivateUnmapped(addr) {
		return false
	}
	for i := range v4n {
		if isPrivateUnmapped(v4s[i]) {
			return false
		}
	}
	return viaDomain
}

// 仅放行平台端点解析出的 RFC1918/CGNAT/ULA 私网地址；红线/回环/链路本地与拒绝规则仍拒绝，公网走 AddressAllowed。
func (m *Matcher) PlatformAddressAllowed(host string, addr netip.Addr, port uint16, now time.Time) bool {
	if !addr.IsValid() || m == nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	if ForbiddenAddr(addr) || !IsPrivate(addr) || IsLoopbackAddr(addr) {
		return false
	}
	host = NormalizeHost(host)
	if host == "" || isMetadataNormalized(host) {
		return false
	}

	platform := false
	if rules := m.exact[host]; len(rules) > 0 {
		for i := range rules {
			r := &rules[i]
			if !r.active(now) {
				continue
			}
			if r.deny {
				if port == 0 || r.ports.contains(port) {
					return false
				}
				continue
			}
			if r.platform && r.ports.contains(port) {
				platform = true
			}
		}
	}
	if len(m.wildcard) > 0 {
		for i := 0; i < len(host); i++ {
			if host[i] != '.' {
				continue
			}
			rules := m.wildcard[host[i+1:]]
			for j := range rules {
				r := &rules[j]
				if !r.active(now) {
					continue
				}
				if r.deny {
					if port == 0 || r.ports.contains(port) {
						return false
					}
					continue
				}
				if r.platform && r.ports.contains(port) {
					platform = true
				}
			}
		}
	}
	if !platform {
		return false
	}

	if addr.Is4() {
		return !m.v4Trie.isDenied(addr, port, now)
	}
	if m.v6Trie.isDenied(addr, port, now) {
		return false
	}
	if m.v4Trie.hasDeny {
		v4s, v4n := embeddedIPv4s(addr)
		for i := range v4n {
			if m.v4Trie.isDenied(v4s[i], port, now) {
				return false
			}
		}
	}
	return true
}

// --- IPv4 压缩二叉基数树 ---

type v4BuildNode struct {
	prefix uint32
	bits   int
	child  [2]*v4BuildNode
	rules  []compiledCIDRRule
}

type v4TrieNode struct {
	prefix  uint32
	bits    int
	child   [2]int
	ruleOff int
	ruleLen int
}

type cidr4Trie struct {
	nodes   []v4TrieNode
	rules   []compiledCIDRRule
	hasDeny bool
}

func v4Bit(addr uint32, pos int) int {
	return int((addr >> (31 - pos)) & 1)
}

func v4Mask(addr uint32, n int) uint32 {
	if n == 0 {
		return 0
	}
	return addr & (^uint32(0) << (32 - n))
}

func v4PrefixContains(pfx uint32, plen int, addr uint32) bool {
	return plen == 0 || (pfx^addr)>>(32-plen) == 0
}

func insertV4(root **v4BuildNode, pfx uint32, plen int, r compiledCIDRRule) {
	cur := root
	for {
		n := *cur
		if n == nil {
			*cur = &v4BuildNode{prefix: pfx, bits: plen, rules: []compiledCIDRRule{r}}
			return
		}
		common := min(bits.LeadingZeros32(n.prefix^pfx), min(n.bits, plen))
		if common == n.bits {
			if plen == n.bits {
				n.rules = append(n.rules, r)
				return
			}
			cur = &n.child[v4Bit(pfx, n.bits)]
			continue
		}
		if common == plen {
			parent := &v4BuildNode{prefix: pfx, bits: plen, rules: []compiledCIDRRule{r}}
			parent.child[v4Bit(n.prefix, plen)] = n
			*cur = parent
			return
		}
		branch := &v4BuildNode{prefix: v4Mask(pfx, common), bits: common}
		branch.child[v4Bit(n.prefix, common)] = n
		branch.child[v4Bit(pfx, common)] = &v4BuildNode{prefix: pfx, bits: plen, rules: []compiledCIDRRule{r}}
		*cur = branch
		return
	}
}

func flattenV4(root *v4BuildNode, hasDeny bool) cidr4Trie {
	if root == nil {
		return cidr4Trie{}
	}
	t := cidr4Trie{hasDeny: hasDeny}
	var visit func(n *v4BuildNode) int
	visit = func(n *v4BuildNode) int {
		idx := len(t.nodes)
		ruleOff := len(t.rules)
		t.rules = append(t.rules, n.rules...)
		t.nodes = append(t.nodes, v4TrieNode{
			prefix:  n.prefix,
			bits:    n.bits,
			child:   [2]int{-1, -1},
			ruleOff: ruleOff,
			ruleLen: len(n.rules),
		})
		if n.child[0] != nil {
			t.nodes[idx].child[0] = visit(n.child[0])
		}
		if n.child[1] != nil {
			t.nodes[idx].child[1] = visit(n.child[1])
		}
		return idx
	}
	visit(root)
	return t
}

func (t *cidr4Trie) match(addr netip.Addr, port uint16, now time.Time) (allowed, denied bool) {
	if len(t.nodes) == 0 {
		return false, false
	}
	b := addr.As4()
	ip := binary.BigEndian.Uint32(b[:])
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v4PrefixContains(n.prefix, n.bits, ip) {
			break
		}
		end := n.ruleOff + n.ruleLen
		for i := n.ruleOff; i < end; i++ {
			r := &t.rules[i]
			if !r.active(now) || !r.ports.contains(port) {
				continue
			}
			if r.deny {
				return false, true
			}
			allowed = true
		}
		if n.bits == 32 {
			break
		}
		idx = n.child[v4Bit(ip, n.bits)]
	}
	return allowed, false
}

func (t *cidr4Trie) isDenied(addr netip.Addr, port uint16, now time.Time) bool {
	if !t.hasDeny || len(t.nodes) == 0 {
		return false
	}
	b := addr.As4()
	ip := binary.BigEndian.Uint32(b[:])
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v4PrefixContains(n.prefix, n.bits, ip) {
			break
		}
		end := n.ruleOff + n.ruleLen
		for i := n.ruleOff; i < end; i++ {
			r := &t.rules[i]
			if r.deny && r.active(now) && r.ports.contains(port) {
				return true
			}
		}
		if n.bits == 32 {
			break
		}
		idx = n.child[v4Bit(ip, n.bits)]
	}
	return false
}

// --- IPv6 压缩二叉基数树 ---

type v6BuildNode struct {
	hi, lo uint64
	bits   int
	child  [2]*v6BuildNode
	rules  []compiledCIDRRule
}

type v6TrieNode struct {
	hi, lo  uint64
	bits    int
	child   [2]int
	ruleOff int
	ruleLen int
}

type cidr6Trie struct {
	nodes   []v6TrieNode
	rules   []compiledCIDRRule
	hasDeny bool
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

func v6PrefixContains(pHi, pLo uint64, plen int, aHi, aLo uint64) bool {
	switch {
	case plen == 0:
		return true
	case plen <= 64:
		return (pHi^aHi)>>(64-plen) == 0
	default:
		return pHi == aHi && (pLo^aLo)>>(128-plen) == 0
	}
}

func insertV6(root **v6BuildNode, hi, lo uint64, plen int, r compiledCIDRRule) {
	cur := root
	for {
		n := *cur
		if n == nil {
			*cur = &v6BuildNode{hi: hi, lo: lo, bits: plen, rules: []compiledCIDRRule{r}}
			return
		}
		common := v6LCP(n.hi, n.lo, hi, lo, min(n.bits, plen))
		if common == n.bits {
			if plen == n.bits {
				n.rules = append(n.rules, r)
				return
			}
			cur = &n.child[v6Bit(hi, lo, n.bits)]
			continue
		}
		if common == plen {
			parent := &v6BuildNode{hi: hi, lo: lo, bits: plen, rules: []compiledCIDRRule{r}}
			parent.child[v6Bit(n.hi, n.lo, plen)] = n
			*cur = parent
			return
		}
		bHi, bLo := v6Mask(hi, lo, common)
		branch := &v6BuildNode{hi: bHi, lo: bLo, bits: common}
		branch.child[v6Bit(n.hi, n.lo, common)] = n
		branch.child[v6Bit(hi, lo, common)] = &v6BuildNode{hi: hi, lo: lo, bits: plen, rules: []compiledCIDRRule{r}}
		*cur = branch
		return
	}
}

func flattenV6(root *v6BuildNode, hasDeny bool) cidr6Trie {
	if root == nil {
		return cidr6Trie{}
	}
	t := cidr6Trie{hasDeny: hasDeny}
	var visit func(n *v6BuildNode) int
	visit = func(n *v6BuildNode) int {
		idx := len(t.nodes)
		ruleOff := len(t.rules)
		t.rules = append(t.rules, n.rules...)
		t.nodes = append(t.nodes, v6TrieNode{
			hi:      n.hi,
			lo:      n.lo,
			bits:    n.bits,
			child:   [2]int{-1, -1},
			ruleOff: ruleOff,
			ruleLen: len(n.rules),
		})
		if n.child[0] != nil {
			t.nodes[idx].child[0] = visit(n.child[0])
		}
		if n.child[1] != nil {
			t.nodes[idx].child[1] = visit(n.child[1])
		}
		return idx
	}
	visit(root)
	return t
}

func (t *cidr6Trie) match(addr netip.Addr, port uint16, now time.Time) (allowed, denied bool) {
	if len(t.nodes) == 0 {
		return false, false
	}
	b := addr.As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v6PrefixContains(n.hi, n.lo, n.bits, hi, lo) {
			break
		}
		end := n.ruleOff + n.ruleLen
		for i := n.ruleOff; i < end; i++ {
			r := &t.rules[i]
			if !r.active(now) || !r.ports.contains(port) {
				continue
			}
			if r.deny {
				return false, true
			}
			allowed = true
		}
		if n.bits == 128 {
			break
		}
		idx = n.child[v6Bit(hi, lo, n.bits)]
	}
	return allowed, false
}

func (t *cidr6Trie) isDenied(addr netip.Addr, port uint16, now time.Time) bool {
	if !t.hasDeny || len(t.nodes) == 0 {
		return false
	}
	b := addr.As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	for idx := 0; idx >= 0; {
		n := &t.nodes[idx]
		if !v6PrefixContains(n.hi, n.lo, n.bits, hi, lo) {
			break
		}
		end := n.ruleOff + n.ruleLen
		for i := n.ruleOff; i < end; i++ {
			r := &t.rules[i]
			if r.deny && r.active(now) && r.ports.contains(port) {
				return true
			}
		}
		if n.bits == 128 {
			break
		}
		idx = n.child[v6Bit(hi, lo, n.bits)]
	}
	return false
}
