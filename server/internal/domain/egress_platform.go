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
	LossWildcardIncludesApex = "wildcard_includes_apex"
	LossWildcardUnsupported  = "wildcard_unsupported"
	LossDomainUnsupported    = "domain_unsupported"
	LossPrivateNotSupported  = "private_not_supported"
	LossIPv6Unsupported      = "ipv6_unsupported"
	LossMetadataHost         = "metadata_host"
	// external: E2B unconditionally allows 8.8.8.8 whenever allowlist domains are configured, enabling DNS exfiltration.
	LossDNSResolverOpen = "dns_resolver_open"
	LossRuleInvalid     = "rule_invalid"
)

type EgressLoss struct {
	Code    string
	Dropped bool
	Rules   []string
}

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

const (
	softPlainHTTPUnsupported uint8 = 1 << iota
	softPortUnreachable
	softPortNotEnforced
)

type platformDomain struct {
	pattern  string
	label    string
	soft     uint8
	uniqueID int
}

type uniqueAllowDomain struct {
	pattern  string
	label    string
	base     string
	wildcard bool
}

func TranslatePlatformEgress(rules []egress.Rule, platformAddrs []string, spec provider.EgressSpec) (provider.NativeEgress, []EgressLoss, error) {
	canDenyFirst := spec.DenyCIDRs && spec.DenyOverridesAllow
	if !spec.PrivateDenied && !canDenyFirst {
		return provider.NativeEgress{}, nil, ErrEgressRedLineUnenforceable
	}
	out := provider.NativeEgress{Platform: platformEntries(platformAddrs)}
	losses := lossSet{}

	allows := make([]platformDomain, 0, len(rules))
	var denies []egress.Rule
	hasWildcardDeny := false
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			losses.add(LossRuleInvalid, true, ruleLabel(r))
			continue
		}
		if r.Action == egress.ActionDeny {
			if !r.CIDR.IsValid() {
				r.Domain = strings.ToLower(r.Domain)
				if strings.HasPrefix(r.Domain, "*.") {
					hasWildcardDeny = true
				}
			}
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

	if len(denies) == 0 {
		out.AllowDomains = make([]string, 0, len(allows))
		hasWildcardAllow := false
		for _, a := range allows {
			out.AllowDomains = append(out.AllowDomains, a.pattern)
			recordSoftLosses(losses, a.soft, a.label)
			if spec.WildcardIncludesApex && strings.HasPrefix(a.pattern, "*.") {
				hasWildcardAllow = true
			}
		}
		if spec.WildcardIncludesApex && hasWildcardAllow {
			exactAllows := make(map[string]struct{}, len(allows))
			for _, a := range allows {
				if !strings.HasPrefix(a.pattern, "*.") {
					exactAllows[a.pattern] = struct{}{}
				}
			}
			for _, a := range allows {
				if apex, ok := strings.CutPrefix(a.pattern, "*."); ok {
					if _, found := exactAllows[apex]; !found {
						losses.add(LossWildcardIncludesApex, false, a.label)
					}
				}
			}
		}
	} else {
		uniqueAllows := make([]uniqueAllowDomain, 0, len(allows))
		exactByBase := make(map[string]int, len(allows))
		var wildByBase map[string]int
		for i := range allows {
			a := &allows[i]
			base, wildcard := strings.CutPrefix(a.pattern, "*.")
			if wildcard {
				if wildByBase == nil {
					wildByBase = make(map[string]int)
				}
				if id, exists := wildByBase[base]; exists {
					a.uniqueID = id
					continue
				}
				id := len(uniqueAllows)
				wildByBase[base] = id
				uniqueAllows = append(uniqueAllows, uniqueAllowDomain{
					pattern:  a.pattern,
					label:    a.label,
					base:     base,
					wildcard: true,
				})
				a.uniqueID = id
				continue
			}
			if id, exists := exactByBase[base]; exists {
				a.uniqueID = id
				continue
			}
			id := len(uniqueAllows)
			exactByBase[base] = id
			uniqueAllows = append(uniqueAllows, uniqueAllowDomain{
				pattern:  a.pattern,
				label:    a.label,
				base:     base,
				wildcard: false,
			})
			a.uniqueID = id
		}

		var descBySuffix map[string][]int
		if hasWildcardDeny && len(uniqueAllows) > 0 {
			descBySuffix = make(map[string][]int, len(uniqueAllows))
			for id, a := range uniqueAllows {
				base := a.base
				for i := 0; i < len(base); i++ {
					if base[i] == '.' {
						suf := base[i+1:]
						descBySuffix[suf] = append(descBySuffix[suf], id)
					}
				}
			}
		}

		dropped := make([]bool, len(uniqueAllows))
		liveAllows := len(uniqueAllows)
		canDenyDomain := spec.DenyDomains && spec.DenyOverridesAllow
		var denyDomainSeen map[string]struct{}
		addDenyDomain := func(dom string) {
			if denyDomainSeen == nil {
				denyDomainSeen = make(map[string]struct{})
			}
			if _, exists := denyDomainSeen[dom]; !exists {
				denyDomainSeen[dom] = struct{}{}
				out.DenyDomains = append(out.DenyDomains, dom)
			}
		}
		applyDeny := func(id int, d egress.Rule, pc bool) {
			if dropped[id] {
				return
			}
			a := uniqueAllows[id]
			if pc && denyCoversAllow(d.Domain, a.pattern, spec.WildcardIncludesApex) {
				dropped[id] = true
				liveAllows--
			} else if canDenyDomain {
				addDenyDomain(d.Domain)
			} else {
				dropped[id] = true
				liveAllows--
				losses.add(LossDenyNotExpressible, true, a.label)
			}
		}

		for _, d := range denies {
			if d.CIDR.IsValid() {
				isV6 := d.CIDR.Addr().Is6() && !d.CIDR.Addr().Is4In6()
				switch {
				case egress.WithinPrivate(d.CIDR):
				case canDenyFirst && (!isV6 || spec.IPv6):
					out.DenyCIDRs = append(out.DenyCIDRs, d.CIDR.Masked().String())
				default:
					if liveAllows > 0 {
						for id, a := range uniqueAllows {
							if !dropped[id] {
								dropped[id] = true
								losses.add(LossDenyNotExpressible, true, a.label)
							}
						}
						liveAllows = 0
					}
				}
				continue
			}
			if liveAllows == 0 {
				continue
			}
			pc := portsCover(d.Ports, spec)
			if !pc && canDenyDomain {
				if _, already := denyDomainSeen[d.Domain]; already {
					continue
				}
			}
			ds, dw := strings.CutPrefix(d.Domain, "*.")
			if !dw {
				if id, ok := exactByBase[ds]; ok {
					applyDeny(id, d, pc)
				}
				if len(wildByBase) > 0 {
					if spec.WildcardIncludesApex {
						if id, ok := wildByBase[ds]; ok {
							applyDeny(id, d, pc)
						}
					}
					for i := 0; i < len(ds); i++ {
						if ds[i] == '.' {
							if id, ok := wildByBase[ds[i+1:]]; ok {
								applyDeny(id, d, pc)
							}
						}
					}
				}
				continue
			}
			if len(wildByBase) > 0 {
				if id, ok := wildByBase[ds]; ok {
					applyDeny(id, d, pc)
				}
				for i := 0; i < len(ds); i++ {
					if ds[i] == '.' {
						if id, ok := wildByBase[ds[i+1:]]; ok {
							applyDeny(id, d, pc)
						}
					}
				}
			}
			if list := descBySuffix[ds]; len(list) > 0 {
				switch {
				case pc:
					for _, id := range list {
						if !dropped[id] {
							dropped[id] = true
							liveAllows--
						}
					}
					delete(descBySuffix, ds)
				case canDenyDomain:
					for len(list) > 0 && dropped[list[len(list)-1]] {
						list = list[:len(list)-1]
					}
					if len(list) == 0 {
						delete(descBySuffix, ds)
					} else {
						descBySuffix[ds] = list
						addDenyDomain(d.Domain)
					}
				default:
					for _, id := range list {
						if !dropped[id] {
							dropped[id] = true
							liveAllows--
							losses.add(LossDenyNotExpressible, true, uniqueAllows[id].label)
						}
					}
					delete(descBySuffix, ds)
				}
			}
		}

		out.AllowDomains = make([]string, 0, liveAllows)
		for id, a := range uniqueAllows {
			if !dropped[id] {
				out.AllowDomains = append(out.AllowDomains, a.pattern)
			}
		}
		for _, a := range allows {
			if dropped[a.uniqueID] {
				continue
			}
			recordSoftLosses(losses, a.soft, a.label)
		}
		if spec.WildcardIncludesApex && len(wildByBase) > 0 && liveAllows > 0 {
			for _, a := range allows {
				if dropped[a.uniqueID] {
					continue
				}
				if apex, ok := strings.CutPrefix(a.pattern, "*."); ok {
					if apexID, hasApex := exactByBase[apex]; !hasApex || dropped[apexID] {
						losses.add(LossWildcardIncludesApex, false, a.label)
					}
				}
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
		v := *s
		if len(v) > 1 {
			slices.Sort(v)
			v = slices.Compact(v)
		}
		if v == nil {
			v = []string{}
		}
		*s = v
	}
	return p
}

func recordSoftLosses(losses lossSet, flags uint8, label string) {
	if flags == 0 {
		return
	}
	if flags&softPlainHTTPUnsupported != 0 {
		losses.add(LossPlainHTTPUnsupported, false, label)
	}
	if flags&softPortUnreachable != 0 {
		losses.add(LossPortUnreachable, false, label)
	}
	if flags&softPortNotEnforced != 0 {
		losses.add(LossPortNotEnforced, false, label)
	}
}

func translateDomainAllow(r egress.Rule, spec provider.EgressSpec, losses lossSet) (platformDomain, bool) {
	ports := ruleProxyPorts(r)
	label := ruleLabelWithPorts(r, ports)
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
	usable := func(p uint16) bool {
		return (spec.DomainPorts == nil || slices.Contains(spec.DomainPorts, p)) && (spec.PlainHTTP || p != 80)
	}
	hasReachable := false
	hasUnmatched := false
	hasPort80 := false
	for _, p := range ports {
		if p == 80 {
			hasPort80 = true
		}
		switch {
		case usable(p):
			hasReachable = true
		case p != 80 || spec.PlainHTTP:
			hasUnmatched = true
		}
	}
	dropped := !hasReachable
	var soft uint8
	if !spec.PlainHTTP && hasPort80 {
		if dropped {
			losses.add(LossPlainHTTPUnsupported, true, label)
		} else {
			soft |= softPlainHTTPUnsupported
		}
	}
	if hasUnmatched {
		if dropped {
			losses.add(LossPortUnreachable, true, label)
		} else {
			soft |= softPortUnreachable
		}
	}
	if dropped {
		return platformDomain{}, false
	}
	notEnforced := spec.DomainPorts == nil
	for _, p := range spec.DomainPorts {
		if usable(p) && !slices.Contains(ports, p) {
			notEnforced = true
			break
		}
	}
	if notEnforced {
		soft |= softPortNotEnforced
	}
	return platformDomain{pattern: pattern, label: label, soft: soft}, true
}

func ruleProxyPorts(r egress.Rule) []uint16 {
	if len(r.Ports) == 0 {
		return egress.DefaultPorts
	}
	sortedUnique := true
	for i := 1; i < len(r.Ports); i++ {
		if r.Ports[i] <= r.Ports[i-1] {
			sortedUnique = false
			break
		}
	}
	if sortedUnique {
		return r.Ports
	}
	p := slices.Clone(r.Ports)
	slices.Sort(p)
	return slices.Compact(p)
}

func ruleLabel(r egress.Rule) string {
	return ruleLabelWithPorts(r, ruleProxyPorts(r))
}

func ruleLabelWithPorts(r egress.Rule, ports []uint16) string {
	s := r.Domain
	if r.CIDR.IsValid() {
		s = r.CIDR.String()
	}
	if slices.Equal(ports, egress.DefaultPorts) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 1 + len(ports)*6)
	b.WriteString(s)
	b.WriteByte(':')
	var buf [8]byte
	for i, p := range ports {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(strconv.AppendUint(buf[:0], uint64(p), 10))
	}
	return b.String()
}

func hasDotSuffix(s, suffix string) bool {
	return len(s) > len(suffix) && s[len(s)-len(suffix)-1] == '.' && s[len(s)-len(suffix):] == suffix
}

func denyCoversAllow(deny, allow string, includeApex bool) bool {
	ds, dw := strings.CutPrefix(deny, "*.")
	as, aw := strings.CutPrefix(allow, "*.")
	if !dw {
		return !aw && as == ds
	}
	if !aw {
		return hasDotSuffix(as, ds)
	}
	if includeApex {
		return hasDotSuffix(as, ds)
	}
	return as == ds || hasDotSuffix(as, ds)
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
	if rule != "" {
		l.Rules = append(l.Rules, rule)
	}
}

func (s lossSet) list() []EgressLoss {
	out := make([]EgressLoss, 0, len(s))
	for _, l := range s {
		var r []string
		if len(l.Rules) > 0 {
			slices.Sort(l.Rules)
			l.Rules = slices.Compact(l.Rules)
			r = l.Rules
		}
		out = append(out, EgressLoss{Code: l.Code, Dropped: l.Dropped, Rules: r})
	}
	slices.SortFunc(out, func(a, b EgressLoss) int { return strings.Compare(a.Code, b.Code) })
	return out
}
