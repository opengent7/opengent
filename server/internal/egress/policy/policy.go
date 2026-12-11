package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	ActionAllow = "allow"
	ActionDeny  = "deny"
)

var DefaultPorts = []uint16{80, 443}

type Rule struct {
	Domain    string       `json:"domain,omitempty"`
	CIDR      netip.Prefix `json:"cidr,omitzero"`
	Ports     []uint16     `json:"ports,omitempty"`
	Action    string       `json:"action"`
	ExpiresAt time.Time    `json:"expires_at,omitzero"`
	// 仅控制面标记平台自有端点（允许解析到私网）；旧版代理忽略该字段并继续拒绝私网。
	Platform bool `json:"platform,omitempty"`
}

func (r Rule) Validate() error {
	hasDomain, hasCIDR := r.Domain != "", r.CIDR.IsValid()
	if hasDomain == hasCIDR {
		return errors.New("a rule must have exactly one of domain or cidr")
	}
	if hasDomain {
		if r.Action == ActionAllow && coversMetadataHost(r.Domain) {
			return fmt.Errorf("domain %s covers a cloud metadata hostname and cannot be allowed", r.Domain)
		}
		if err := validDomainPattern(r.Domain); err != nil {
			return err
		}
	}
	if r.Action != ActionAllow && r.Action != ActionDeny {
		return fmt.Errorf("unknown action %q", r.Action)
	}
	if slices.Contains(r.Ports, 0) {
		return errors.New("port 0 is not allowed")
	}
	if hasCIDR && r.Action == ActionAllow && OverlapsMetadata(r.CIDR) {
		return fmt.Errorf("cidr %s covers a cloud metadata address and cannot be allowed", r.CIDR)
	}
	if hasCIDR && r.Action == ActionAllow && OverlapsForbiddenOrLoopback(r.CIDR) {
		return fmt.Errorf("cidr %s covers a loopback, link-local, unspecified, or multicast address and cannot be allowed", r.CIDR)
	}
	return nil
}

func containsPort(ports []uint16, port uint16) bool {
	if len(ports) == 0 {
		ports = DefaultPorts
	}
	for _, p := range ports {
		if p == port {
			return true
		}
	}
	return false
}

func (r Rule) active(now time.Time) bool { return r.ExpiresAt.IsZero() || now.Before(r.ExpiresAt) }

func lowerASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func hasDomainSuffix(host, suffix string) bool {
	return len(host) > len(suffix) && host[len(host)-len(suffix)-1] == '.' && host[len(host)-len(suffix):] == suffix
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func matchDomainSlow(pattern, host string) bool {
	p := strings.ToLower(pattern)
	if suffix, ok := strings.CutPrefix(p, "*."); ok {
		return hasDomainSuffix(host, suffix)
	}
	return host == p
}

// *.example.com 仅匹配子域名，不匹配 example.com 本身。
func (r Rule) matchDomain(host string) bool {
	p := r.Domain
	if p == "" {
		return false
	}
	if len(p) >= 2 && p[0] == '*' && p[1] == '.' {
		suffix := p[2:]
		if len(host) <= len(suffix) {
			if !isASCIIString(suffix) {
				return matchDomainSlow(p, host)
			}
			return false
		}
		if host[len(host)-len(suffix)-1] != '.' {
			if !isASCIIString(suffix) {
				return matchDomainSlow(p, host)
			}
			return false
		}
		tail := host[len(host)-len(suffix):]
		for i := 0; i < len(suffix); i++ {
			c := suffix[i]
			if c >= 0x80 {
				return matchDomainSlow(p, host)
			}
			if lowerASCIIByte(c) != tail[i] {
				return false
			}
		}
		return true
	}
	if len(host) != len(p) {
		if len(p) > len(host) && !isASCIIString(p) {
			return matchDomainSlow(p, host)
		}
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c >= 0x80 {
			return matchDomainSlow(p, host)
		}
		if lowerASCIIByte(c) != host[i] {
			return false
		}
	}
	return true
}

type Policy struct {
	Rules []Rule `json:"rules"`
}

func (p Policy) Validate() error {
	for i, r := range p.Rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i, err)
		}
	}
	return nil
}

// 拒绝优先；port==0 仅匹配域名（DNS 阶段）。
func (p Policy) DomainAllowed(host string, port uint16, now time.Time) bool {
	host = NormalizeHost(host)
	if host == "" || isMetadataNormalized(host) {
		return false
	}
	allowed := false
	for i := range p.Rules {
		r := &p.Rules[i]
		if !r.active(now) || !r.matchDomain(host) || (port != 0 && !containsPort(r.Ports, port)) {
			continue
		}
		if r.Action == ActionDeny {
			return false
		}
		if r.Action == ActionAllow {
			allowed = true
		}
	}
	return allowed
}

// CanonicalPrefix 将前缀规范化为掩码形态，并将 ::ffff:0:0/96（bits >= 96）映射前缀还原为等价的 IPv4 前缀。
func CanonicalPrefix(p netip.Prefix) netip.Prefix {
	if !p.IsValid() {
		return p
	}
	p = p.Masked()
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	return p
}

func prefixContainsDirect(cidr netip.Prefix, addr netip.Addr) bool {
	return CanonicalPrefix(cidr).Contains(addr)
}

// denyPrefixMatchesAddr 匹配拒绝 CIDR（已规范化映射前缀、覆盖 ::ffff:0:0/96 的 IPv6 超网，以及 IPv6 过渡地址中内嵌的 IPv4）。
func denyPrefixMatchesAddr(cidr netip.Prefix, addr netip.Addr, v4s *[4]netip.Addr, v4n int) bool {
	c := CanonicalPrefix(cidr)
	if !c.IsValid() {
		return false
	}
	if c.Contains(addr) {
		return true
	}
	if addr.Is4() && c.Addr().Is6() && c.Overlaps(v4Mapped) && c.Contains(netip.AddrFrom16(addr.As16())) {
		return true
	}
	if v4n > 0 {
		cIsV6OverMapped := c.Addr().Is6() && c.Overlaps(v4Mapped)
		for i := range v4n {
			v4 := v4s[i]
			if c.Contains(v4) {
				return true
			}
			if cIsV6OverMapped && c.Contains(netip.AddrFrom16(v4.As16())) {
				return true
			}
		}
	}
	return false
}

// 云元数据永不放行；拒绝优先；私网须显式 CIDR 允许；公网在 viaDomain 或命中 CIDR 允许时放行。
func (p Policy) AddressAllowed(addr netip.Addr, port uint16, viaDomain bool, now time.Time) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.WithZone("").Unmap()
	var v4s [4]netip.Addr
	v4n := 0
	if forbiddenUnmapped(addr) || addr.IsLoopback() {
		return false
	}
	if addr.Is6() {
		v4s, v4n = embeddedIPv4s(addr)
		for i := range v4n {
			if forbiddenUnmapped(v4s[i]) || v4s[i].IsLoopback() {
				return false
			}
		}
	}
	explicit := false
	for i := range p.Rules {
		r := &p.Rules[i]
		if !r.CIDR.IsValid() || !r.active(now) || !containsPort(r.Ports, port) {
			continue
		}
		if r.Action == ActionDeny {
			if denyPrefixMatchesAddr(r.CIDR, addr, &v4s, v4n) {
				return false
			}
			continue
		}
		if r.Action == ActionAllow && prefixContainsDirect(r.CIDR, addr) {
			explicit = true
		}
	}
	if explicit {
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
func (p Policy) PlatformAddressAllowed(host string, addr netip.Addr, port uint16, now time.Time) bool {
	if !addr.IsValid() {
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
	var v4s [4]netip.Addr
	v4n := 0
	if addr.Is6() {
		v4s, v4n = embeddedIPv4s(addr)
	}
	platform := false
	for i := range p.Rules {
		r := &p.Rules[i]
		if !r.active(now) {
			continue
		}
		if r.Action == ActionDeny {
			if r.Domain != "" && (port == 0 || containsPort(r.Ports, port)) && r.matchDomain(host) {
				return false
			}
			if r.CIDR.IsValid() && containsPort(r.Ports, port) && denyPrefixMatchesAddr(r.CIDR, addr, &v4s, v4n) {
				return false
			}
			continue
		}
		if r.Platform && r.Action == ActionAllow && r.Domain != "" && containsPort(r.Ports, port) && r.matchDomain(host) {
			platform = true
		}
	}
	return platform
}

func NormalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if host, port, ok := strings.Cut(h, ":"); ok {
		if strings.IndexByte(port, ':') >= 0 || !validPort(port) {
			return ""
		}
		h = host
	}
	h = strings.TrimSuffix(h, ".")
	h = strings.ToLower(h)
	if !isValidDomainLower(h, false) {
		return ""
	}
	return h
}

func validPort(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	var n uint32
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + uint32(c-'0')
	}
	return n > 0 && n <= 65535
}

func isValidDomainLower(p string, allowWildcard bool) bool {
	name := p
	if allowWildcard {
		name = strings.TrimPrefix(name, "*.")
	}
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	labelStart := 0
	for i := 0; i <= len(name); i++ {
		if i == len(name) || name[i] == '.' {
			labelLen := i - labelStart
			if labelLen == 0 || labelLen > 63 || name[labelStart] == '-' || name[i-1] == '-' {
				return false
			}
			labelStart = i + 1
			continue
		}
		c := name[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func validDomainPattern(p string) error {
	if !isValidDomainLower(strings.ToLower(p), true) {
		return fmt.Errorf("invalid domain %q", p)
	}
	return nil
}

var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.23/32"),    // 腾讯云
	netip.MustParsePrefix("169.254.169.254/32"), // AWS / GCP / Azure / OpenStack
	netip.MustParsePrefix("169.254.170.2/32"),   // AWS ECS 任务元数据
	netip.MustParsePrefix("169.254.170.23/32"),  // AWS EKS Pod Identity
	netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Compute Cloud Classic
	netip.MustParsePrefix("100.100.100.200/32"), // 阿里云
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6
	netip.MustParsePrefix("fd00:ec2::23/128"),   // AWS EKS Pod Identity IPv6
	netip.MustParsePrefix("fd20:ce::254/128"),   // GCP IPv6
}

var forbiddenOrLoopbackPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

var metadataHosts = []string{
	"instance-data.ec2.internal",
	"metadata",
	"metadata.google.internal",
	"metadata.goog",
	"metadata.tencentyun.com",
}

func coversMetadataHost(pattern string) bool {
	pattern = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(pattern)), ".")
	suffix, wildcard := strings.CutPrefix(pattern, "*.")
	for _, host := range metadataHosts {
		if !wildcard && isMetadataHostNormalized(pattern, host) {
			return true
		}
		// 仅拒绝落在元数据命名空间内的通配；更宽通配（如 *.com）允许，由 DomainAllowed 在匹配时排除元数据域名。
		if wildcard && isMetadataHostNormalized(suffix, host) {
			return true
		}
	}
	return false
}

func IsMetadataHost(host string) bool {
	host = NormalizeHost(host)
	if host == "" {
		return false
	}
	return isMetadataNormalized(host)
}

func isMetadataNormalized(host string) bool {
	for _, metadataHost := range metadataHosts {
		if isMetadataHostNormalized(host, metadataHost) {
			return true
		}
	}
	return false
}

func isMetadataHostNormalized(host, metadataHost string) bool {
	return host == metadataHost || hasDomainSuffix(host, metadataHost)
}

var privatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

var (
	privateAndMetadataPrefixes   []netip.Prefix
	privateAndMetadataPrefixesV4 []netip.Prefix
	privateAndMetadataPrefixesV6 []netip.Prefix
	metadataPrefixesV6           []netip.Prefix
)

func init() {
	privateAndMetadataPrefixes = append(slices.Clone(privatePrefixes), metadataPrefixes...)
	for _, p := range privateAndMetadataPrefixes {
		if p.Addr().Is4() {
			privateAndMetadataPrefixesV4 = append(privateAndMetadataPrefixesV4, p)
		} else {
			privateAndMetadataPrefixesV6 = append(privateAndMetadataPrefixesV6, p)
		}
	}
	for _, p := range metadataPrefixes {
		if p.Addr().Is6() {
			metadataPrefixesV6 = append(metadataPrefixesV6, p)
		}
	}
}

func IsMetadata(a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	a = a.WithZone("").Unmap()
	if isMetadataUnmapped(a) {
		return true
	}
	if a.Is6() {
		v4s, n := embeddedIPv4s(a)
		for i := range n {
			if isMetadataUnmapped(v4s[i]) {
				return true
			}
		}
	}
	return false
}

func isMetadataUnmapped(a netip.Addr) bool {
	if a.Is4() {
		b := a.As4()
		switch b[0] {
		case 169:
			return b[1] == 254 && ((b[2] == 169 && b[3] == 254) || (b[2] == 0 && b[3] == 23) || (b[2] == 170 && (b[3] == 2 || b[3] == 23)))
		case 100:
			return b == [4]byte{100, 100, 100, 200}
		case 192:
			return b == [4]byte{192, 0, 0, 192}
		default:
			return false
		}
	}
	for _, p := range metadataPrefixesV6 {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func IsPrivate(a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	a = a.WithZone("").Unmap()
	if isPrivateUnmapped(a) {
		return true
	}
	if a.Is6() {
		v4s, n := embeddedIPv4s(a)
		for i := range n {
			if isPrivateUnmapped(v4s[i]) {
				return true
			}
		}
	}
	return false
}

func isPrivateUnmapped(a netip.Addr) bool {
	if a.Is4() {
		b := a.As4()
		switch b[0] {
		case 0, 10, 127:
			return true
		case 100:
			return b[1]&0xc0 == 64
		case 169:
			return b[1] == 254
		case 172:
			return b[1]&0xf0 == 16
		case 192:
			return b[1] == 168 || (b[1] == 0 && b[2] == 0 && b[3] == 192)
		default:
			return b[0] >= 224
		}
	}
	for _, p := range privateAndMetadataPrefixesV6 {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type embeddedV4Space struct {
	container  netip.Prefix
	byteOffset int
	bitOffset  int
	invert     bool
}

var (
	allIPv4          = netip.MustParsePrefix("0.0.0.0/0")
	embeddedV4Spaces = []embeddedV4Space{
		{container: v4Mapped, byteOffset: 12, bitOffset: 96},
		{container: siitTranslated, byteOffset: 12, bitOffset: 96},
		{container: nat64, byteOffset: 12, bitOffset: 96},
		{container: sixToFour, byteOffset: 2, bitOffset: 16},
		{container: teredo, byteOffset: 4, bitOffset: 32},
		{container: teredo, byteOffset: 12, bitOffset: 96, invert: true},
		{container: v4Compatible, byteOffset: 12, bitOffset: 96},
		{container: isatapLinkLocalLocal, byteOffset: 12, bitOffset: 96},
		{container: isatapLinkLocalGlobal, byteOffset: 12, bitOffset: 96},
		{container: isatapUnspecLocal, byteOffset: 12, bitOffset: 96},
		{container: isatapUnspecGlobal, byteOffset: 12, bitOffset: 96},
	}
)

func overlapsAnyIPv4(v4Prefix netip.Prefix, targets []netip.Prefix) bool {
	for _, t := range targets {
		if t.Addr().Is4() && v4Prefix.Overlaps(t) {
			return true
		}
	}
	return false
}

func embeddedIPv4Overlaps(p netip.Prefix, targets []netip.Prefix) bool {
	if !p.Addr().Is6() {
		return false
	}
	for _, sp := range embeddedV4Spaces {
		if !p.Overlaps(sp.container) {
			continue
		}
		var v4Prefix netip.Prefix
		if p.Bits() <= sp.container.Bits() || p.Bits() <= sp.bitOffset {
			v4Prefix = allIPv4
		} else {
			b := p.Addr().As16()
			v4 := [4]byte{b[sp.byteOffset], b[sp.byteOffset+1], b[sp.byteOffset+2], b[sp.byteOffset+3]}
			if sp.invert {
				v4 = [4]byte{^v4[0], ^v4[1], ^v4[2], ^v4[3]}
			}
			v4Prefix = netip.PrefixFrom(netip.AddrFrom4(v4), min(p.Bits()-sp.bitOffset, 32)).Masked()
		}
		if overlapsAnyIPv4(v4Prefix, targets) {
			return true
		}
	}
	if p.Overlaps(nat64Local) {
		if p.Bits() <= 96 {
			return overlapsAnyIPv4(allIPv4, targets)
		}
		b := p.Addr().As16()
		k := p.Bits() - 96
		// 64:ff9b:1::/96（b[6..11] 全零）仅按 /96 提取。
		if b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0 {
			v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), k).Masked()
			return overlapsAnyIPv4(v4, targets)
		}
		hasShortLayout := false
		if b[8] == 0 {
			hasShortLayout = true
			for _, v4 := range [3]netip.Prefix{
				netip.PrefixFrom(netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]}), 32),
				netip.PrefixFrom(netip.AddrFrom4([4]byte{b[7], b[9], b[10], b[11]}), 32),
				netip.PrefixFrom(netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]}), 24+min(k, 8)).Masked(),
			} {
				if overlapsAnyIPv4(v4, targets) {
					return true
				}
			}
		}
		if !hasShortLayout || p.Bits() < 128 || b[12] != 0 || b[13] != 0 || b[14] != 0 || b[15] != 0 {
			v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), k).Masked()
			if overlapsAnyIPv4(v4, targets) {
				return true
			}
		}
	}
	return false
}

func OverlapsMetadata(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	p = CanonicalPrefix(p)
	for _, m := range metadataPrefixes {
		if p.Overlaps(m) {
			return true
		}
	}
	return embeddedIPv4Overlaps(p, metadataPrefixes)
}

func OverlapsForbiddenOrLoopback(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	p = CanonicalPrefix(p)
	for _, f := range forbiddenOrLoopbackPrefixes {
		if p.Overlaps(f) {
			return true
		}
	}
	if embeddedIPv4Overlaps(p, forbiddenOrLoopbackPrefixes) {
		return true
	}
	return OverlapsMetadata(p)
}

// 沙箱平台无法在匹配时排除元数据域名，故覆盖元数据或其子域名的通配不可翻译；includeApex 表示平台通配含顶级域（如 Daytona）。
func WildcardMatchesMetadataHost(suffix string, includeApex bool) bool {
	suffix = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(suffix)), ".")
	for _, host := range metadataHosts {
		if hasDomainSuffix(host, suffix) || isMetadataHostNormalized(suffix, host) || (includeApex && host == suffix) {
			return true
		}
	}
	return false
}

func OverlapsPrivate(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	p = CanonicalPrefix(p)
	for _, q := range privatePrefixes {
		if p.Overlaps(q) {
			return true
		}
	}
	if embeddedIPv4Overlaps(p, privatePrefixes) {
		return true
	}
	return OverlapsMetadata(p)
}

// 刻意不将 IPv6 过渡前缀判为 WithinPrivate：沙箱平台翻译会省略 WithinPrivate 拒绝规则，而平台红线不覆盖过渡前缀。
func WithinPrivate(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	p = CanonicalPrefix(p)
	candidates := privateAndMetadataPrefixesV6
	if p.Addr().Is4() {
		candidates = privateAndMetadataPrefixesV4
	}
	for _, q := range candidates {
		if q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

func MetadataPrefixes() []netip.Prefix { return slices.Clone(metadataPrefixes) }

// ParsePrivateAllowlist 解析平台级模型网关私网放行白名单条目（支持 CIDR、IP 字面量、主机名或 http(s) URL）。
// 严禁放行云元数据、链路本地、未指定、组播或回环地址/网段。
func ParsePrivateAllowlist(entries []string) ([]netip.Prefix, []string, error) {
	var cidrs []netip.Prefix
	var hosts []string
	seenHosts := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "://") {
			u, err := url.Parse(entry)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
				return nil, nil, fmt.Errorf("invalid private allowlist URL %q", raw)
			}
			entry = u.Hostname()
		}
		if p, err := netip.ParsePrefix(entry); err == nil {
			p = CanonicalPrefix(p)
			if OverlapsForbiddenOrLoopback(p) {
				return nil, nil, fmt.Errorf("private allowlist CIDR %q overlaps forbidden or loopback addresses", raw)
			}
			cidrs = append(cidrs, p)
			continue
		}
		if a, err := netip.ParseAddr(strings.Trim(entry, "[]")); err == nil {
			if ForbiddenAddr(a) || IsLoopbackAddr(a) {
				return nil, nil, fmt.Errorf("private allowlist IP %q is forbidden or loopback", raw)
			}
			a = a.WithZone("").Unmap()
			cidrs = append(cidrs, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		host := NormalizeHost(entry)
		if host == "" || strings.ContainsAny(host, "/*:?@# \t\r\n") {
			return nil, nil, fmt.Errorf("invalid private allowlist host %q", raw)
		}
		if ForbiddenHost(host) || IsLoopbackHost(host) {
			return nil, nil, fmt.Errorf("private allowlist host %q is forbidden or loopback", raw)
		}
		if _, dup := seenHosts[host]; !dup {
			seenHosts[host] = struct{}{}
			hosts = append(hosts, host)
		}
	}
	return cidrs, hosts, nil
}
