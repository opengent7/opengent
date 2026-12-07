package policy

import (
	"errors"
	"fmt"
	"net/netip"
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
	if hasCIDR && r.Action == ActionAllow && overlapsMetadata(r.CIDR) {
		return fmt.Errorf("cidr %s covers a cloud metadata address and cannot be allowed", r.CIDR)
	}
	return nil
}

func (r Rule) ports() []uint16 {
	if len(r.Ports) == 0 {
		return DefaultPorts
	}
	return r.Ports
}

func (r Rule) active(now time.Time) bool { return r.ExpiresAt.IsZero() || now.Before(r.ExpiresAt) }

// *.example.com 仅匹配子域名，不匹配 example.com 本身。
func (r Rule) matchDomain(host string) bool {
	if r.Domain == "" {
		return false
	}
	p := strings.ToLower(r.Domain)
	if suffix, ok := strings.CutPrefix(p, "*."); ok {
		return strings.HasSuffix(host, "."+suffix)
	}
	return host == p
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
	if host == "" || IsMetadataHost(host) {
		return false
	}
	allowed := false
	for _, r := range p.Rules {
		if !r.active(now) || !r.matchDomain(host) || (port != 0 && !slices.Contains(r.ports(), port)) {
			continue
		}
		if r.Action == ActionDeny {
			return false
		}
		allowed = true
	}
	return allowed
}

// 云元数据永不放行；拒绝优先；私网须显式 CIDR 允许；公网在 viaDomain 或命中 CIDR 允许时放行。
func (p Policy) AddressAllowed(addr netip.Addr, port uint16, viaDomain bool, now time.Time) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.WithZone("").Unmap()
	if IsMetadata(addr) {
		return false
	}
	explicit := false
	for _, r := range p.Rules {
		if !r.active(now) || !r.CIDR.IsValid() || !r.CIDR.Contains(addr) || !slices.Contains(r.ports(), port) {
			continue
		}
		if r.Action == ActionDeny {
			return false
		}
		explicit = true
	}
	if explicit {
		return true
	}
	if IsPrivate(addr) {
		return false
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
	if host == "" || !p.DomainAllowed(host, port, now) {
		return false
	}
	platform := false
	for _, r := range p.Rules {
		if !r.active(now) || !slices.Contains(r.ports(), port) {
			continue
		}
		if r.Action == ActionDeny && r.CIDR.IsValid() && r.CIDR.Contains(addr) {
			return false
		}
		if r.Platform && r.Action == ActionAllow && r.matchDomain(host) {
			platform = true
		}
	}
	return platform
}

func NormalizeHost(h string) string {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if host, _, ok := strings.Cut(h, ":"); ok && !strings.Contains(host, ":") {
		h = host
	}
	if validDomainPattern(h) != nil || strings.HasPrefix(h, "*.") {
		return ""
	}
	return h
}

func validDomainPattern(p string) error {
	name := strings.TrimPrefix(strings.ToLower(p), "*.")
	if name == "" || len(name) > 253 || strings.Contains(name, "*") {
		return fmt.Errorf("invalid domain %q", p)
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("invalid domain %q", p)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return fmt.Errorf("invalid domain %q", p)
			}
		}
	}
	return nil
}

var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.23/32"),    // 腾讯云
	netip.MustParsePrefix("169.254.169.254/32"), // AWS / GCP / Azure / OpenStack
	netip.MustParsePrefix("169.254.170.2/32"),   // AWS ECS 任务元数据
	netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Compute Cloud Classic
	netip.MustParsePrefix("100.100.100.200/32"), // 阿里云
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6
	netip.MustParsePrefix("fd20:ce::254/128"),   // GCP IPv6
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
	for _, metadataHost := range metadataHosts {
		if isMetadataHostNormalized(host, metadataHost) {
			return true
		}
	}
	return false
}

func isMetadataHostNormalized(host, metadataHost string) bool {
	return host == metadataHost || strings.HasSuffix(host, "."+metadataHost)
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

func IsMetadata(a netip.Addr) bool {
	if !a.IsValid() {
		return false
	}
	a = a.WithZone("").Unmap()
	if isMetadataUnmapped(a) {
		return true
	}
	if a.Is6() {
		for _, v4 := range embeddedIPv4s(a) {
			if isMetadataUnmapped(v4) {
				return true
			}
		}
	}
	return false
}

func isMetadataUnmapped(a netip.Addr) bool {
	for _, p := range metadataPrefixes {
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
		for _, v4 := range embeddedIPv4s(a) {
			if isPrivateUnmapped(v4) {
				return true
			}
		}
	}
	return false
}

func isPrivateUnmapped(a netip.Addr) bool {
	for _, p := range privatePrefixes {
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
}

var (
	allIPv4          = netip.MustParsePrefix("0.0.0.0/0")
	embeddedV4Spaces = []embeddedV4Space{
		{container: netip.MustParsePrefix("::ffff:0:0/96"), byteOffset: 12, bitOffset: 96},
		{container: nat64, byteOffset: 12, bitOffset: 96},
		{container: sixToFour, byteOffset: 2, bitOffset: 16},
		{container: v4Compatible, byteOffset: 12, bitOffset: 96},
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
			v4Addr := netip.AddrFrom4([4]byte{b[sp.byteOffset], b[sp.byteOffset+1], b[sp.byteOffset+2], b[sp.byteOffset+3]})
			v4Prefix = netip.PrefixFrom(v4Addr, min(p.Bits()-sp.bitOffset, 32)).Masked()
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
		hasShortLayout := false
		if b[8] == 0 {
			if b[6] != 0 {
				hasShortLayout = true
				v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[6], b[7], b[9], b[10]}), 32)
				if overlapsAnyIPv4(v4, targets) {
					return true
				}
			}
			if b[7] != 0 {
				hasShortLayout = true
				v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[7], b[9], b[10], b[11]}), 32)
				if overlapsAnyIPv4(v4, targets) {
					return true
				}
			}
			if b[9] != 0 {
				hasShortLayout = true
				v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]}), 24+min(p.Bits()-96, 8)).Masked()
				if overlapsAnyIPv4(v4, targets) {
					return true
				}
			}
		}
		if !hasShortLayout || p.Bits() < 128 || b[12] != 0 || b[13] != 0 || b[14] != 0 || b[15] != 0 {
			v4 := netip.PrefixFrom(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), min(p.Bits()-96, 32)).Masked()
			if overlapsAnyIPv4(v4, targets) {
				return true
			}
		}
	}
	return false
}

func overlapsMetadata(p netip.Prefix) bool {
	p = p.Masked()
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	for _, m := range metadataPrefixes {
		if p.Overlaps(m) {
			return true
		}
	}
	return embeddedIPv4Overlaps(p, metadataPrefixes)
}

// 沙箱平台无法在匹配时排除元数据域名，故覆盖元数据或其子域名的通配不可翻译；includeApex 表示平台通配含顶级域（如 Daytona）。
func WildcardMatchesMetadataHost(suffix string, includeApex bool) bool {
	suffix = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(suffix)), ".")
	for _, host := range metadataHosts {
		if strings.HasSuffix(host, "."+suffix) || isMetadataHostNormalized(suffix, host) || (includeApex && host == suffix) {
			return true
		}
	}
	return false
}

func OverlapsPrivate(p netip.Prefix) bool {
	p = p.Masked()
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	for _, q := range privatePrefixes {
		if p.Overlaps(q) {
			return true
		}
	}
	if embeddedIPv4Overlaps(p, privatePrefixes) {
		return true
	}
	return overlapsMetadata(p)
}

// 刻意不将 IPv6 过渡前缀判为 WithinPrivate：沙箱平台翻译会省略 WithinPrivate 拒绝规则，而平台红线不覆盖过渡前缀。
func WithinPrivate(p netip.Prefix) bool {
	p = p.Masked()
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	for _, q := range append(slices.Clone(privatePrefixes), metadataPrefixes...) {
		if q.Bits() <= p.Bits() && q.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

func MetadataPrefixes() []netip.Prefix { return slices.Clone(metadataPrefixes) }
