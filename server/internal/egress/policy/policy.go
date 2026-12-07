// Package policy 定义纯 Go 出站规则与目标地址校验，不依赖代理或 HTTP 传输。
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
	// ActionAllow 放行匹配的目标，但不能覆盖拒绝规则或云元数据红线。
	ActionAllow = "allow"
	// ActionDeny 拒绝匹配的目标，优先于允许规则。
	ActionDeny = "deny"
)

// DefaultPorts 是规则未指定端口时的默认端口。
var DefaultPorts = []uint16{80, 443}

// Rule 是一条出站规则：域名（精确或 `*.` 通配）或 IP / CIDR，加端口与动作。ExpiresAt 为零表示永久。
type Rule struct {
	Domain    string       `json:"domain,omitempty"`
	CIDR      netip.Prefix `json:"cidr,omitzero"`
	Ports     []uint16     `json:"ports,omitempty"`
	Action    string       `json:"action"`
	ExpiresAt time.Time    `json:"expires_at,omitzero"`
	// Platform marks an endpoint the platform itself serves (instance enrollment, credential substitution, object
	// storage). Its domain may resolve to a private address: private deployments name these endpoints with internal
	// hostnames. Only the control plane sets it; older proxies ignore the field and keep blocking private addresses.
	Platform bool `json:"platform,omitempty"`
}

// Validate 校验规则。云元数据地址不能被任何允许规则覆盖；元数据域名不能被精确规则或落在其名下的通配规则放行，
// 更宽的通配（如 `*.com`）可以放行，元数据域名由 DomainAllowed 在匹配时排除。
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

// matchDomain 报告规则的域名模式是否匹配 host（host 已规范化为小写、无结尾点）。
// `*.example.com` 匹配任意层级的子域名，不匹配 example.com 本身。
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

// Policy 是一个实例适用的规则集合（租户级 + 项目级，由控制面合并后下发）。
type Policy struct {
	Rules []Rule `json:"rules"`
}

// Validate 校验全部规则。
func (p Policy) Validate() error {
	for i, r := range p.Rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i, err)
		}
	}
	return nil
}

// DomainAllowed 报告 host 在 port 上是否允许访问：至少一条生效的允许规则匹配，且没有拒绝规则匹配（拒绝优先）。
// port 为 0 时只看域名（DNS 应答时尚不知道端口）。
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

// AddressAllowed 报告目标地址能否连接：云元数据地址永不放行；拒绝规则优先；私有地址段只有被允许规则显式覆盖时才放行；
// 公网地址在 viaDomain（已通过域名规则）时放行，否则需要 CIDR 允许规则。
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

// PlatformAddressAllowed 报告 host 已被平台端点规则（Rule.Platform）在 port 上放行时，它解析到的私有地址能否连接：
// 只放行 RFC 1918 / CGNAT / ULA 这类内网地址；云元数据、回环、链路本地、未指定（含 0.0.0.0/8）与组播地址照常拒绝，
// 拒绝规则照常优先。公网地址仍由 AddressAllowed 判定。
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

// NormalizeHost 把主机名规范化为小写、去掉结尾的点与端口；不是合法主机名时返回空字符串。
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

// 云元数据地址：任何规则都不能放行（需求文档 §8.6.7）。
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
		// Only wildcards that live entirely inside a metadata namespace are
		// rejected. Broader wildcards such as *.com or *.google.internal are
		// accepted because DomainAllowed excludes metadata hostnames at match
		// time, so they can never reach a metadata name.
		if wildcard && isMetadataHostNormalized(suffix, host) {
			return true
		}
	}
	return false
}

// IsMetadataHost reports whether host is a cloud metadata hostname or one of
// its subdomains. It accepts the same case and trailing-dot forms as DNS.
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

// 私有与特殊地址段：默认拒绝，只能被 CIDR 允许规则显式放行。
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

// IsMetadata 报告地址是否是云元数据地址（含 IPv4 映射、IPv4 兼容、NAT64 含本地 NAT64 64:ff9b:1::/48 与 6to4 内嵌的云元数据 IPv4 地址）。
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

// IsPrivate 报告地址是否属于私有或特殊地址段，包含以 IPv4 映射 / 兼容、NAT64（含本地 NAT64 64:ff9b:1::/48）与 6to4 形式内嵌私有 IPv4 的 IPv6 地址。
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

// embeddedIPv4Overlaps 报告 IPv6 前缀 p 在各内嵌 IPv4 过渡前缀（含 RFC 8215 / RFC 6052 本地 NAT64 /48、/56、/64、/96）
// 中覆盖的 IPv4 地址范围是否与 targets 中的任一 IPv4 前缀相交。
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

// WildcardMatchesMetadataHost 报告通配 `*.suffix` 在平台侧是否可能匹配云元数据主机名（M7-6）：平台按域名放行时不能像出站
// 代理那样在匹配时排除元数据主机名，因此覆盖任何元数据主机名（或其子域名）的通配都不能翻译。includeApex 表示平台的
// 通配同时匹配顶级的 suffix 本身（Daytona）。
func WildcardMatchesMetadataHost(suffix string, includeApex bool) bool {
	suffix = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(suffix)), ".")
	for _, host := range metadataHosts {
		if strings.HasSuffix(host, "."+suffix) || isMetadataHostNormalized(suffix, host) || (includeApex && host == suffix) {
			return true
		}
	}
	return false
}

// OverlapsPrivate 报告网段是否与私有或特殊地址段（含云元数据地址及 IPv6 过渡前缀内嵌的私有/元数据 IPv4）有交集。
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

// WithinPrivate 报告网段是否完全落在某个私有或特殊地址段（或云元数据地址）内。
// 刻意不把 IPv6 过渡前缀（NAT64 / 6to4 / IPv4-compatible）判为 WithinPrivate：
// 沙箱平台翻译（TranslatePlatformEgress）会省略 WithinPrivate 的显式拒绝规则，而平台默认红线网段不覆盖这些过渡前缀。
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

// MetadataPrefixes 返回云元数据地址（副本）。
func MetadataPrefixes() []netip.Prefix { return slices.Clone(metadataPrefixes) }
