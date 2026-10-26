package domain

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/provider"
)

// 沙箱目标的出站方式（M7-6，plan-m7-sandbox-drivers.md 第五节）：tunnel（默认）经实例主动隧道交给 Gateway 判定（D-061）；
// platform 把出站规则翻译为沙箱平台的原生策略，出站直连互联网。
const (
	// SandboxEgressModeTunnel 表示由 OpenGent 隧道出站代理执行规则。
	SandboxEgressModeTunnel = "tunnel"
	// SandboxEgressModePlatform 表示由沙箱平台执行可表达的出站规则。
	SandboxEgressModePlatform = "platform"
)

// ErrInvalidEgressMode 表示出站方式不是 tunnel 或 platform。
var ErrInvalidEgressMode = errors.New("egress_mode must be tunnel or platform")

// ValidateSandboxEgressMode 校验沙箱目标的出站方式。
func ValidateSandboxEgressMode(m string) error {
	if m != SandboxEgressModeTunnel && m != SandboxEgressModePlatform {
		return ErrInvalidEgressMode
	}
	return nil
}

// 翻译失败（整个策略不能下发）。
var (
	// ErrEgressPolicyTooLarge 表示翻译结果超过平台的条数上限：实例不能以 platform 方式启动，运行中的实例回退到最小策略。
	ErrEgressPolicyTooLarge = errors.New("EGRESS_POLICY_TOO_LARGE: the translated egress policy exceeds the platform's rule limit")
	// ErrEgressRedLineUnenforceable 表示平台既不固定拒绝私有与元数据地址、也没有优先于放行的 CIDR 拒绝：红线无法保证。
	ErrEgressRedLineUnenforceable = errors.New("the sandbox platform cannot guarantee that cloud metadata and private addresses stay blocked")
)

// 翻译损失的代码（plan-m7-sandbox-drivers.md 5.3）。Dropped 的损失表示规则没有下发（实例失去这部分访问）；其余表示规则
// 已下发但语义与 Gateway 判定不完全相同。
const (
	// LossPortNotEnforced：平台的域名规则不分端口，放行的端口多于规则（只有带该 SNI / Host 的连接能通过）。
	LossPortNotEnforced = "port_not_enforced"
	// LossPortUnreachable：规则中的部分端口平台不能按域名匹配（E2B 只在 80 / 443），这些端口不可达；全部端口都不可达时丢弃。
	LossPortUnreachable = "port_unreachable"
	// LossPlainHTTPUnsupported：平台只按 TLS SNI 匹配域名，明文 HTTP（80）不可达。
	LossPlainHTTPUnsupported = "plain_http_unsupported"
	// LossCIDRPorts：平台的 CIDR 规则不分端口，按端口放行的 CIDR 规则会放开整个网段的全部端口，丢弃。
	LossCIDRPorts = "cidr_ports"
	// LossDenyNotExpressible：拒绝规则落在放行之内而平台不能"挖洞"，丢弃覆盖它的放行。
	LossDenyNotExpressible = "deny_not_expressible"
	// LossWildcardIncludesApex：平台的 `*.x.com` 同时放行 x.com（Daytona），x.com 本身没有被放行时属于放宽，接受并标注。
	LossWildcardIncludesApex = "wildcard_includes_apex"
	// LossWildcardUnsupported：平台不支持通配，丢弃。
	LossWildcardUnsupported = "wildcard_unsupported"
	// LossDomainUnsupported：平台不能按域名放行，丢弃。
	LossDomainUnsupported = "domain_unsupported"
	// LossPrivateNotSupported：放行私有或特殊地址段的规则，丢弃（沙箱平台本来就到不了租户内网）。
	LossPrivateNotSupported = "private_not_supported"
	// LossIPv6Unsupported：平台的规则不支持 IPv6，丢弃。
	LossIPv6Unsupported = "ipv6_unsupported"
	// LossMetadataHost：通配可能匹配云元数据主机名（平台不能在匹配时排除），丢弃。
	LossMetadataHost = "metadata_host"
	// LossDNSResolverOpen：列出域名时平台完全放行一个公共解析器（E2B 的 8.8.8.8），可以经 DNS 查询外传少量数据。
	LossDNSResolverOpen = "dns_resolver_open"
	// LossRuleInvalid：规则无效，丢弃。
	LossRuleInvalid = "rule_invalid"
)

// EgressLoss 是一类翻译损失与受影响的规则（规则写作 `域名` / `CIDR`，非默认端口时加 `:端口`）。
type EgressLoss struct {
	Code    string
	Dropped bool
	Rules   []string
}

// redLineDeny 是支持优先于放行的 CIDR 拒绝的平台总是追加的拒绝网段（AGENTS.md §3.6、plan 5.4 第 1 点）：链路本地（含
// 169.254.169.254）、RFC 1918、CGNAT（含阿里云 100.100.100.200）、回环、0.0.0.0/8、IPv6 ULA（含 fd00:ec2::254）与链路本地，
// 以及不在这些网段内的其他元数据地址（Oracle 192.0.0.192）。
var redLineDeny = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.192/32"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

// RedLineDenyPrefixes 返回红线拒绝网段（副本）。
func RedLineDenyPrefixes() []netip.Prefix { return slices.Clone(redLineDeny) }

// platformDomain 是翻译中的一条域名放行。
type platformDomain struct {
	pattern string
	label   string
	// soft 是规则保留时才记录的损失代码（规则被拒绝去掉时不再报告）。
	soft []string
}

// TranslatePlatformEgress 把实例适用的出站规则（BuildEgressPolicy 的结果：预设 + 租户级 + 项目级，已去掉过期规则）翻译为
// 沙箱平台的原生策略（M7-6，plan-m7-sandbox-drivers.md 5.3、5.4）。原则是"失败即收紧"：不能精确表达的规则只能翻译得更窄，
// 损失逐类返回。platformAddrs 是平台地址（host:port），总是放行（云元数据地址除外）。
//
// 规则：
//   - 云元数据地址与主机名任何情况下不放行：可能匹配元数据主机名的通配丢弃；与私有、特殊或元数据地址段相交的 CIDR 放行丢弃；
//     支持优先于放行的 CIDR 拒绝的平台总是追加红线网段；两种保证都没有的平台返回 ErrEgressRedLineUnenforceable。
//   - 平台的 CIDR 规则不分端口，而出站规则的 CIDR 总是限定端口（未写时为 80、443）：CIDR 放行一律丢弃（cidr_ports）。
//   - 拒绝规则：平台能表达且优先时照样下发；完全覆盖某条放行时直接去掉该放行；落在放行之内而平台不能挖洞时丢弃该放行
//     （deny_not_expressible）。公网 CIDR 拒绝在不能优先于域名放行的平台上可能被任何域名放行绕过，因此丢弃全部域名放行。
//   - 条数超过平台上限时返回 ErrEgressPolicyTooLarge（整个策略不下发）。
func TranslatePlatformEgress(rules []egress.Rule, platformAddrs []string, spec provider.EgressSpec) (provider.NativeEgress, []EgressLoss, error) {
	canDenyFirst := spec.DenyCIDRs && spec.DenyOverridesAllow
	if !spec.PrivateDenied && !canDenyFirst {
		return provider.NativeEgress{}, nil, ErrEgressRedLineUnenforceable
	}
	out := provider.NativeEgress{Platform: platformEntries(platformAddrs)}
	losses := lossSet{}

	var allows []platformDomain
	var denies []egress.Rule
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			losses.add(LossRuleInvalid, true, ruleLabel(r))
			continue
		}
		if r.Action == egress.ActionDeny {
			denies = append(denies, r)
			continue
		}
		if r.CIDR.IsValid() {
			switch {
			case egress.OverlapsPrivate(r.CIDR):
				losses.add(LossPrivateNotSupported, true, ruleLabel(r))
			case r.CIDR.Addr().Is6() && !r.CIDR.Addr().Is4In6() && !spec.IPv6:
				losses.add(LossIPv6Unsupported, true, ruleLabel(r))
			default:
				losses.add(LossCIDRPorts, true, ruleLabel(r))
			}
			continue
		}
		if d, ok := translateDomainAllow(r, spec, losses); ok {
			allows = append(allows, d)
		}
	}
	dropDomains := map[string]bool{}
	for _, d := range denies {
		if d.CIDR.IsValid() {
			isV6 := d.CIDR.Addr().Is6() && !d.CIDR.Addr().Is4In6()
			switch {
			case egress.WithinPrivate(d.CIDR):
				// 已被平台固定拒绝或红线网段覆盖。
			case canDenyFirst && (!isV6 || spec.IPv6):
				out.DenyCIDRs = append(out.DenyCIDRs, d.CIDR.Masked().String())
			default:
				// 任何域名放行都可能解析到这个网段，平台的放行又优先于拒绝：丢弃全部域名放行。
				for _, a := range allows {
					if !dropDomains[a.pattern] {
						dropDomains[a.pattern] = true
						losses.add(LossDenyNotExpressible, true, a.label)
					}
				}
			}
			continue
		}
		for _, a := range allows {
			if dropDomains[a.pattern] || !domainSetsIntersect(a.pattern, spec.WildcardIncludesApex, d.Domain) {
				continue
			}
			covered := denyCoversAllow(d.Domain, a.pattern, spec.WildcardIncludesApex) && portsCover(d.Ports, spec)
			switch {
			case covered:
				// 拒绝完全覆盖这条放行：去掉放行与 Gateway 判定一致，不算损失。
				dropDomains[a.pattern] = true
			case spec.DenyDomains && spec.DenyOverridesAllow:
				if !slices.Contains(out.DenyDomains, d.Domain) {
					out.DenyDomains = append(out.DenyDomains, d.Domain)
				}
			default:
				dropDomains[a.pattern] = true
				losses.add(LossDenyNotExpressible, true, a.label)
			}
		}
	}
	for _, a := range allows {
		if dropDomains[a.pattern] {
			continue
		}
		if !slices.Contains(out.AllowDomains, a.pattern) {
			out.AllowDomains = append(out.AllowDomains, a.pattern)
		}
		for _, code := range a.soft {
			losses.add(code, false, a.label)
		}
	}
	// 通配同时放行顶级域（Daytona）：顶级域本身没有被放行时属于放宽，接受并标注。
	if spec.WildcardIncludesApex {
		for _, a := range allows {
			apex, ok := strings.CutPrefix(a.pattern, "*.")
			if ok && !dropDomains[a.pattern] && !slices.Contains(out.AllowDomains, apex) {
				losses.add(LossWildcardIncludesApex, false, a.label)
			}
		}
	}
	if canDenyFirst {
		for _, p := range redLineDeny {
			if p.Addr().Is6() && !spec.IPv6 {
				continue
			}
			out.DenyCIDRs = append(out.DenyCIDRs, p.String())
		}
	}
	if spec.OpenResolver && len(out.AllowDomains) > 0 {
		losses.add(LossDNSResolverOpen, false, "")
	}
	out = normalizeNative(out)
	total := len(out.Platform) + len(out.AllowDomains) + len(out.DenyCIDRs) + len(out.DenyDomains)
	if spec.MaxRules > 0 && total > spec.MaxRules {
		return provider.NativeEgress{}, losses.list(), fmt.Errorf("%w (%d rules, limit %d)", ErrEgressPolicyTooLarge, total, spec.MaxRules)
	}
	if spec.MaxDomains > 0 && len(out.AllowDomains)+len(out.DenyDomains) > spec.MaxDomains {
		return provider.NativeEgress{}, losses.list(), fmt.Errorf("%w (%d domains, limit %d)", ErrEgressPolicyTooLarge,
			len(out.AllowDomains)+len(out.DenyDomains), spec.MaxDomains)
	}
	return out, losses.list(), nil
}

// MinimalPlatformEgress 返回只放行平台地址的最小策略（收紧在 60 秒内未生效、或翻译失败时的回退；目标改回 tunnel 时
// 运行中实例的策略）。spec 支持优先于放行的 CIDR 拒绝时同样追加红线网段。
func MinimalPlatformEgress(platformAddrs []string, spec provider.EgressSpec) provider.NativeEgress {
	out := provider.NativeEgress{Platform: platformEntries(platformAddrs), Minimal: true}
	if spec.DenyCIDRs && spec.DenyOverridesAllow {
		for _, p := range redLineDeny {
			if !p.Addr().Is6() || spec.IPv6 {
				out.DenyCIDRs = append(out.DenyCIDRs, p.String())
			}
		}
	}
	return normalizeNative(out)
}

// platformEntries 规范化平台地址：只保留有效的 host:port，去掉云元数据地址。
func platformEntries(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		host, port, err := net.SplitHostPort(strings.TrimSpace(a))
		if err != nil || host == "" {
			continue
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if egress.IsMetadata(ip) {
				continue
			}
			host = ip.Unmap().String()
		} else {
			host = strings.ToLower(host)
			if egress.IsMetadataHost(host) {
				continue
			}
		}
		out = append(out, net.JoinHostPort(host, port))
	}
	return out
}

func normalizeNative(p provider.NativeEgress) provider.NativeEgress {
	for _, s := range []*[]string{&p.Platform, &p.AllowDomains, &p.DenyCIDRs, &p.DenyDomains} {
		v := slices.Clone(*s)
		slices.Sort(v)
		*s = slices.Compact(v)
		if *s == nil {
			*s = []string{}
		}
	}
	return p
}

// translateDomainAllow 翻译一条域名放行：返回 false 表示丢弃（损失已记录）。
func translateDomainAllow(r egress.Rule, spec provider.EgressSpec, losses lossSet) (platformDomain, bool) {
	label := ruleLabel(r)
	pattern := strings.ToLower(r.Domain)
	suffix, wildcard := strings.CutPrefix(pattern, "*.")
	switch {
	case !spec.Domains:
		losses.add(LossDomainUnsupported, true, label)
		return platformDomain{}, false
	case wildcard && !spec.Wildcards:
		losses.add(LossWildcardUnsupported, true, label)
		return platformDomain{}, false
	case wildcard && egress.WildcardMatchesMetadataHost(suffix, spec.WildcardIncludesApex):
		losses.add(LossMetadataHost, true, label)
		return platformDomain{}, false
	case !wildcard && egress.IsMetadataHost(pattern):
		losses.add(LossMetadataHost, true, label)
		return platformDomain{}, false
	}
	ports := ruleProxyPorts(r)
	usable := func(p uint16) bool {
		return (spec.DomainPorts == nil || slices.Contains(spec.DomainPorts, p)) && (spec.PlainHTTP || p != 80)
	}
	var reachable, unmatched []uint16
	for _, p := range ports {
		switch {
		case usable(p):
			reachable = append(reachable, p)
		case p != 80 || spec.PlainHTTP:
			unmatched = append(unmatched, p)
		}
	}
	dropped := len(reachable) == 0
	var soft []string
	note := func(code string) {
		if dropped {
			losses.add(code, true, label)
		} else {
			soft = append(soft, code)
		}
	}
	if !spec.PlainHTTP && slices.Contains(ports, 80) {
		note(LossPlainHTTPUnsupported)
	}
	if len(unmatched) > 0 {
		note(LossPortUnreachable)
	}
	if dropped {
		return platformDomain{}, false
	}
	// 平台在 DomainPorts（nil 为任意端口）上按域名放行：比规则多出的可用端口即"端口不受限"。
	notEnforced := spec.DomainPorts == nil
	for _, p := range spec.DomainPorts {
		if usable(p) && !slices.Contains(ports, p) {
			notEnforced = true
		}
	}
	if notEnforced {
		soft = append(soft, LossPortNotEnforced)
	}
	return platformDomain{pattern: pattern, label: label, soft: soft}, true
}

func ruleProxyPorts(r egress.Rule) []uint16 {
	if len(r.Ports) == 0 {
		return slices.Clone(egress.DefaultPorts)
	}
	p := slices.Clone(r.Ports)
	slices.Sort(p)
	return slices.Compact(p)
}

// ruleLabel 是界面展示的规则：域名或 CIDR，端口不是默认的 80、443 时加 `:端口`。
func ruleLabel(r egress.Rule) string {
	s := r.Domain
	if r.CIDR.IsValid() {
		s = r.CIDR.String()
	}
	ports := ruleProxyPorts(r)
	if slices.Equal(ports, egress.DefaultPorts) {
		return s
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(int(p))
	}
	return s + ":" + strings.Join(parts, ",")
}

// domainSetsIntersect 报告平台侧的放行模式 allow（includeApex 为平台通配语义）与拒绝模式 deny（OpenGent 语义：通配不含顶级）
// 匹配的主机名是否可能相交。
func domainSetsIntersect(allow string, includeApex bool, deny string) bool {
	as, aw := strings.CutPrefix(allow, "*.")
	ds, dw := strings.CutPrefix(deny, "*.")
	switch {
	case !aw && !dw:
		return as == ds
	case !aw && dw:
		return strings.HasSuffix(as, "."+ds)
	case aw && !dw:
		return strings.HasSuffix(ds, "."+as) || (includeApex && ds == as)
	}
	return as == ds || strings.HasSuffix(as, "."+ds) || strings.HasSuffix(ds, "."+as)
}

// denyCoversAllow 报告拒绝模式 deny 是否覆盖平台侧放行模式 allow 匹配的全部主机名。
func denyCoversAllow(deny, allow string, includeApex bool) bool {
	ds, dw := strings.CutPrefix(deny, "*.")
	as, aw := strings.CutPrefix(allow, "*.")
	if !dw {
		return !aw && as == ds
	}
	if !aw {
		return strings.HasSuffix(as, "."+ds)
	}
	if includeApex {
		return strings.HasSuffix(as, "."+ds)
	}
	return as == ds || strings.HasSuffix(as, "."+ds)
}

// portsCover 报告拒绝规则的端口是否覆盖放行在平台上实际放开的端口（平台域名规则不分端口：拒绝必须覆盖平台能匹配的全部
// 端口；DomainPorts 为 nil 时平台放开任意端口，而规则总是限定端口，因此不覆盖）。
func portsCover(denyPorts []uint16, spec provider.EgressSpec) bool {
	dp := denyPorts
	if len(dp) == 0 {
		dp = egress.DefaultPorts
	}
	open := spec.DomainPorts
	if open == nil {
		return false
	}
	for _, p := range open {
		if (p != 80 || spec.PlainHTTP) && !slices.Contains(dp, p) {
			return false
		}
	}
	return true
}

// lossSet 按代码汇总损失（保持首次出现的顺序）。
type lossSet map[string]*EgressLoss

func (s lossSet) add(code string, dropped bool, rule string) {
	l, ok := s[code]
	if !ok {
		l = &EgressLoss{Code: code}
		s[code] = l
	}
	l.Dropped = l.Dropped || dropped
	if rule != "" && !slices.Contains(l.Rules, rule) {
		l.Rules = append(l.Rules, rule)
	}
}

func (s lossSet) list() []EgressLoss {
	out := make([]EgressLoss, 0, len(s))
	for _, l := range s {
		r := slices.Clone(l.Rules)
		slices.Sort(r)
		out = append(out, EgressLoss{Code: l.Code, Dropped: l.Dropped, Rules: r})
	}
	slices.SortFunc(out, func(a, b EgressLoss) int { return strings.Compare(a.Code, b.Code) })
	return out
}
