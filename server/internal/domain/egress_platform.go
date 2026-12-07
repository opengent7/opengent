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

const (
	SandboxEgressModeTunnel   = "tunnel"
	SandboxEgressModePlatform = "platform"
)

var ErrInvalidEgressMode = errors.New("egress_mode must be tunnel or platform")

func ValidateSandboxEgressMode(m string) error {
	if m != SandboxEgressModeTunnel && m != SandboxEgressModePlatform {
		return ErrInvalidEgressMode
	}
	return nil
}

var (
	ErrEgressPolicyTooLarge       = errors.New("EGRESS_POLICY_TOO_LARGE: the translated egress policy exceeds the platform's rule limit")
	ErrEgressRedLineUnenforceable = errors.New("the sandbox platform cannot guarantee that cloud metadata and private addresses stay blocked")
)

const (
	LossPortNotEnforced      = "port_not_enforced"
	LossPortUnreachable      = "port_unreachable"
	LossPlainHTTPUnsupported = "plain_http_unsupported"
	LossCIDRPorts            = "cidr_ports"
	LossDenyNotExpressible   = "deny_not_expressible"
	// Daytona 等平台 `*.x.com` 会同时放行 apex，接受并标注放宽。
	LossWildcardIncludesApex = "wildcard_includes_apex"
	LossWildcardUnsupported  = "wildcard_unsupported"
	LossDomainUnsupported    = "domain_unsupported"
	LossPrivateNotSupported  = "private_not_supported"
	LossIPv6Unsupported      = "ipv6_unsupported"
	LossMetadataHost         = "metadata_host"
	// E2B 列出域名时会完全放行 8.8.8.8，存在 DNS 外传风险。
	LossDNSResolverOpen = "dns_resolver_open"
	LossRuleInvalid     = "rule_invalid"
)

type EgressLoss struct {
	Code    string
	Dropped bool
	Rules   []string
}

// 强制红线拒绝：链路本地/RFC1918/回环/0.0.0.0/8/CGNAT(含阿里云元数据)/IPv6 ULA(含 AWS IMDS)/Oracle 元数据 192.0.0.192。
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

func RedLineDenyPrefixes() []netip.Prefix { return slices.Clone(redLineDeny) }

type platformDomain struct {
	pattern string
	label   string
	// 仅在规则最终保留时记入损失，被拒绝丢弃时不报。
	soft []string
}

// 失败即收紧：无法保障红线阻断时报错；CIDR 放行不分端口一律丢弃；
// 无法挖洞的拒绝规则丢弃对应放行，公网 CIDR 拒绝无法优先于域名放行时丢弃全部域名放行。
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

// allow 按 includeApex 解释，OpenGent 拒绝通配永远不含 apex。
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
