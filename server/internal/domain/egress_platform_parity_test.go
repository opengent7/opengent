package domain

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/provider"
)

type platformDomainRef struct {
	pattern string
	label   string
	soft    []string
}

func translatePlatformEgressRef(rules []egress.Rule, platformAddrs []string, spec provider.EgressSpec) (provider.NativeEgress, []EgressLoss, error) {
	canDenyFirst := spec.DenyCIDRs && spec.DenyOverridesAllow
	if !spec.PrivateDenied && !canDenyFirst {
		return provider.NativeEgress{}, nil, ErrEgressRedLineUnenforceable
	}
	out := provider.NativeEgress{Platform: platformEntries(platformAddrs)}
	losses := lossSetRef{}

	var allows []platformDomainRef
	var denies []egress.Rule
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			losses.add(LossRuleInvalid, true, ruleLabelRef(r))
			continue
		}
		if r.Action == egress.ActionDeny {
			denies = append(denies, r)
			continue
		}
		if r.CIDR.IsValid() {
			switch {
			case egress.OverlapsPrivate(r.CIDR):
				losses.add(LossPrivateNotSupported, true, ruleLabelRef(r))
			case r.CIDR.Addr().Is6() && !r.CIDR.Addr().Is4In6() && !spec.IPv6:
				losses.add(LossIPv6Unsupported, true, ruleLabelRef(r))
			default:
				losses.add(LossCIDRPorts, true, ruleLabelRef(r))
			}
			continue
		}
		if d, ok := translateDomainAllowRef(r, spec, losses); ok {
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
				for _, a := range allows {
					if !dropDomains[a.pattern] {
						dropDomains[a.pattern] = true
						losses.add(LossDenyNotExpressible, true, a.label)
					}
				}
			}
			continue
		}
		denyDomain := strings.ToLower(d.Domain)
		for _, a := range allows {
			if dropDomains[a.pattern] || !domainSetsIntersectRef(a.pattern, spec.WildcardIncludesApex, denyDomain) {
				continue
			}
			covered := denyCoversAllowRef(denyDomain, a.pattern, spec.WildcardIncludesApex) && portsCover(d.Ports, spec)
			switch {
			case covered:
				dropDomains[a.pattern] = true
			case spec.DenyDomains && spec.DenyOverridesAllow:
				if !slices.Contains(out.DenyDomains, denyDomain) {
					out.DenyDomains = append(out.DenyDomains, denyDomain)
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
	out = normalizeNativeRef(out)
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

func normalizeNativeRef(p provider.NativeEgress) provider.NativeEgress {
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

func translateDomainAllowRef(r egress.Rule, spec provider.EgressSpec, losses lossSetRef) (platformDomainRef, bool) {
	label := ruleLabelRef(r)
	pattern := strings.ToLower(r.Domain)
	suffix, wildcard := strings.CutPrefix(pattern, "*.")
	switch {
	case !spec.Domains:
		losses.add(LossDomainUnsupported, true, label)
		return platformDomainRef{}, false
	case wildcard && !spec.Wildcards:
		losses.add(LossWildcardUnsupported, true, label)
		return platformDomainRef{}, false
	case wildcard && egress.WildcardMatchesMetadataHost(suffix, spec.WildcardIncludesApex):
		losses.add(LossMetadataHost, true, label)
		return platformDomainRef{}, false
	case !wildcard && egress.IsMetadataHost(pattern):
		losses.add(LossMetadataHost, true, label)
		return platformDomainRef{}, false
	}
	ports := ruleProxyPortsRef(r)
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
		return platformDomainRef{}, false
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
	return platformDomainRef{pattern: pattern, label: label, soft: soft}, true
}

func ruleProxyPortsRef(r egress.Rule) []uint16 {
	if len(r.Ports) == 0 {
		return slices.Clone(egress.DefaultPorts)
	}
	p := slices.Clone(r.Ports)
	slices.Sort(p)
	return slices.Compact(p)
}

func ruleLabelRef(r egress.Rule) string {
	s := r.Domain
	if r.CIDR.IsValid() {
		s = r.CIDR.String()
	}
	ports := ruleProxyPortsRef(r)
	if slices.Equal(ports, egress.DefaultPorts) {
		return s
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = fmt.Sprintf("%d", p)
	}
	return s + ":" + strings.Join(parts, ",")
}

func domainSetsIntersectRef(allow string, includeApex bool, deny string) bool {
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

func denyCoversAllowRef(deny, allow string, includeApex bool) bool {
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

type lossSetRef map[string]*EgressLoss

func (s lossSetRef) add(code string, dropped bool, rule string) {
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

func (s lossSetRef) list() []EgressLoss {
	out := make([]EgressLoss, 0, len(s))
	for _, l := range s {
		r := slices.Clone(l.Rules)
		slices.Sort(r)
		out = append(out, EgressLoss{Code: l.Code, Dropped: l.Dropped, Rules: r})
	}
	slices.SortFunc(out, func(a, b EgressLoss) int { return strings.Compare(a.Code, b.Code) })
	return out
}

func assertTranslateParity(t *testing.T, rules []egress.Rule, addrs []string, spec provider.EgressSpec) {
	t.Helper()
	gotOut, gotLosses, gotErr := TranslatePlatformEgress(rules, addrs, spec)
	wantOut, wantLosses, wantErr := translatePlatformEgressRef(rules, addrs, spec)

	if (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) {
		t.Fatalf("error mismatch:\n got: %v\nwant: %v\nspec=%+v\nrules=%+v", gotErr, wantErr, spec, rules)
	}
	if !reflect.DeepEqual(gotOut, wantOut) {
		t.Fatalf("NativeEgress mismatch:\n got: %#v\nwant: %#v\nspec=%+v\nrules=%+v", gotOut, wantOut, spec, rules)
	}
	if !reflect.DeepEqual(gotLosses, wantLosses) {
		t.Fatalf("EgressLoss mismatch:\n got: %#v\nwant: %#v\nspec=%+v\nrules=%+v", gotLosses, wantLosses, spec, rules)
	}
	if gotErr == nil {
		assertRedLine(t, gotOut, spec)
	}
}

func TestTranslatePlatformEgressBoundaryParity(t *testing.T) {
	specApexWeb := provider.EgressSpec{
		Domains: true, Wildcards: true, WildcardIncludesApex: true, DomainPorts: []uint16{80, 443},
		PlainHTTP: true, PrivateDenied: true,
	}
	specApexFull := provider.EgressSpec{
		Domains: true, Wildcards: true, WildcardIncludesApex: true, DomainPorts: []uint16{80, 443},
		PlainHTTP: true, IPv6: true, DenyCIDRs: true, DenyDomains: true, DenyOverridesAllow: true,
	}

	cases := []struct {
		name  string
		rules []egress.Rule
		spec  provider.EgressSpec
	}{
		{
			name: "duplicate allow pattern preserves first label on unexpressible deny",
			rules: []egress.Rule{
				allowD("example.com", 443),
				allowD("EXAMPLE.COM", 80, 443),
				denyD("example.com", 443),
			},
			spec: specE2B,
		},
		{
			name: "duplicate allow pattern preserves all soft losses when surviving",
			rules: []egress.Rule{
				allowD("*.example.com", 443),
				allowD("*.EXAMPLE.COM", 80, 443),
			},
			spec: specDaytona,
		},
		{
			name: "deny order: covering deny before non-covering deny suppresses loss and deny domain",
			rules: []egress.Rule{
				allowD("api.example.com"),
				denyD("api.example.com", 80, 443),
				denyD("api.example.com", 443),
			},
			spec: specFull,
		},
		{
			name: "deny order: non-covering deny before covering deny retains deny domain",
			rules: []egress.Rule{
				allowD("api.example.com"),
				denyD("api.example.com", 443),
				denyD("api.example.com", 80, 443),
			},
			spec: specFull,
		},
		{
			name: "deny order: covering domain deny before unexpressible cidr deny",
			rules: []egress.Rule{
				allowD("github.com"),
				allowD("gitlab.com"),
				denyD("github.com"),
				cidrRule("198.51.100.0/24", egress.ActionDeny),
				cidrRule("203.0.113.0/24", egress.ActionDeny),
			},
			spec: specE2B,
		},
		{
			name: "mixed-case deny domains normalize case-insensitively to enforce deny precedence",
			rules: []egress.Rule{
				allowD("*.github.com"),
				allowD("sub.github.com"),
				allowD("a.sub.github.com"),
				denyD("GitHub.COM"),
				denyD("Sub.github.com"),
				denyD("*.Sub.github.com"),
			},
			spec: specFull,
		},
		{
			name: "wildcard apex with covering wildcard deny drops descendant silently and wildcard with loss",
			rules: []egress.Rule{
				allowD("*.example.com"),
				allowD("api.example.com"),
				denyD("*.example.com"),
			},
			spec: specApexWeb,
		},
		{
			name: "wildcard apex with full deny domains and repeated broad wildcards after dead tail",
			rules: []egress.Rule{
				allowD("a.b.example.com"),
				allowD("c.b.example.com"),
				allowD("*.example.com"),
				denyD("a.b.example.com"),
				denyD("c.b.example.com"),
				denyD("*.b.example.com", 443),
				denyD("*.example.com", 443),
				denyD("*.example.com", 443),
			},
			spec: specApexFull,
		},
		{
			name: "single-label domains exact and wildcard",
			rules: []egress.Rule{
				allowD("corp"),
				allowD("*.corp"),
				allowD("a.corp"),
				denyD("corp", 443),
				denyD("*.corp", 443),
			},
			spec: specApexFull,
		},
		{
			name: "unexpressible ipv6 cidr deny followed by expressible ipv4 cidr deny",
			rules: []egress.Rule{
				allowD("github.com"),
				cidrRule("2001:db8::/32", egress.ActionDeny),
				cidrRule("198.51.100.0/24", egress.ActionDeny),
			},
			spec: provider.EgressSpec{Domains: true, DenyCIDRs: true, DenyOverridesAllow: true},
		},
		{
			name: "daytona apex dropped by deny triggers wildcard_includes_apex loss",
			rules: []egress.Rule{
				allowD("*.example.com"),
				allowD("example.com"),
				denyD("example.com", 80, 443),
			},
			spec: specApexWeb,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertTranslateParity(t, tc.rules, platformAddrs, tc.spec)
		})
	}
}

func TestTranslatePlatformEgressRandomizedDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x10a11ce, 0x20b0b)) //nolint:gosec // Deterministic seeded RNG for differential parity testing.

	specs := []provider.EgressSpec{
		specE2B,
		specVercel,
		specDaytona,
		specFull,
		specNoRedLine,
		{Domains: true, Wildcards: true, WildcardIncludesApex: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, PrivateDenied: true},
		{Domains: true, Wildcards: true, WildcardIncludesApex: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, IPv6: true, DenyCIDRs: true, DenyDomains: true, DenyOverridesAllow: true},
		{Domains: true, Wildcards: false, DomainPorts: []uint16{443}, PlainHTTP: false, PrivateDenied: true, OpenResolver: true},
		{Domains: false, PrivateDenied: true},
		{Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443, 8443}, PlainHTTP: false, DenyCIDRs: true, DenyOverridesAllow: true, MaxRules: 18, MaxDomains: 8},
		{Domains: true, Wildcards: true, WildcardIncludesApex: true, PlainHTTP: false, PrivateDenied: true, MaxDomains: 6},
	}

	domainPool := []string{
		"com",
		"*.com",
		"b.com",
		"*.b.com",
		"a.b.com",
		"*.a.b.com",
		"x.a.b.com",
		"y.a.b.com",
		"*.x.a.b.com",
		"z.x.a.b.com",
		"B.COM",
		"A.b.com",
		"*.A.b.com",
		"Sub.a.b.com",
		"*.Sub.a.b.com",
		"example.org",
		"*.example.org",
		"api.example.org",
		"corp",
		"*.corp",
		"svc.corp",
		"metadata.google.internal",
		"*.google.internal",
		"bad domain",
	}

	cidrPool := []string{
		"198.51.100.0/24",
		"203.0.113.7/32",
		"10.1.0.0/16",
		"169.254.169.254/32",
		"8.0.0.0/6",
		"2001:db8::/32",
		"fc00::/7",
		"::ffff:198.51.100.1/128",
	}

	portChoices := [][]uint16{
		nil,
		{80},
		{443},
		{80, 443},
		{443, 80, 443},
		{22},
		{443, 5432},
		{80, 8443},
		{0, 443},
	}

	addrChoices := [][]string{
		nil,
		platformAddrs,
		{"169.254.169.254:80", "HUB.Example.net:7446", "[::ffff:203.0.113.9]:443", "bad"},
	}

	const trials = 600
	for trial := range trials {
		spec := specs[rng.IntN(len(specs))]
		addrs := addrChoices[rng.IntN(len(addrChoices))]
		nRules := rng.IntN(45)
		rules := make([]egress.Rule, 0, nRules)
		allowOnly := trial%5 == 0

		for range nRules {
			action := egress.ActionAllow
			if !allowOnly && rng.IntN(100) < 42 {
				action = egress.ActionDeny
			}
			ports := slices.Clone(portChoices[rng.IntN(len(portChoices))])
			if rng.IntN(100) < 15 {
				rules = append(rules, egress.Rule{
					CIDR:   netip.MustParsePrefix(cidrPool[rng.IntN(len(cidrPool))]),
					Ports:  ports,
					Action: action,
				})
				continue
			}
			rules = append(rules, egress.Rule{
				Domain: domainPool[rng.IntN(len(domainPool))],
				Ports:  ports,
				Action: action,
			})
		}

		gotOut, gotLosses, gotErr := TranslatePlatformEgress(rules, addrs, spec)
		wantOut, wantLosses, wantErr := translatePlatformEgressRef(rules, addrs, spec)

		if (gotErr == nil) != (wantErr == nil) || (gotErr != nil && !errors.Is(gotErr, wantErr) && gotErr.Error() != wantErr.Error()) {
			t.Fatalf("trial %d: err mismatch:\n got: %v\nwant: %v\nspec=%+v\nrules=%+v", trial, gotErr, wantErr, spec, rules)
		}
		if gotErr != nil && wantErr != nil && gotErr.Error() != wantErr.Error() {
			t.Fatalf("trial %d: err text mismatch:\n got: %q\nwant: %q", trial, gotErr.Error(), wantErr.Error())
		}
		if !reflect.DeepEqual(gotOut, wantOut) {
			t.Fatalf("trial %d: NativeEgress mismatch:\n got: %#v\nwant: %#v\nspec=%+v\nrules=%+v", trial, gotOut, wantOut, spec, rules)
		}
		if !reflect.DeepEqual(gotLosses, wantLosses) {
			t.Fatalf("trial %d: EgressLoss mismatch:\n got: %#v\nwant: %#v\nspec=%+v\nrules=%+v", trial, gotLosses, wantLosses, spec, rules)
		}
		if gotErr == nil {
			assertRedLine(t, gotOut, spec)
		}
	}
}

func TestTranslatePlatformEgressMixedCaseDenyPrecedence(t *testing.T) {
	t.Run("exact mixed-case deny drops allow", func(t *testing.T) {
		got, _, err := TranslatePlatformEgress([]egress.Rule{
			allowD("example.com"),
			denyD("Example.COM"),
		}, nil, specFull)
		if err != nil {
			t.Fatalf("TranslatePlatformEgress: %v", err)
		}
		if len(got.AllowDomains) != 0 {
			t.Fatalf("AllowDomains = %v, want empty (mixed-case deny must drop allow)", got.AllowDomains)
		}
	})

	t.Run("wildcard mixed-case deny drops subdomain allow", func(t *testing.T) {
		got, _, err := TranslatePlatformEgress([]egress.Rule{
			allowD("api.example.com"),
			denyD("*.Example.COM"),
		}, nil, specFull)
		if err != nil {
			t.Fatalf("TranslatePlatformEgress: %v", err)
		}
		if len(got.AllowDomains) != 0 {
			t.Fatalf("AllowDomains = %v, want empty (wildcard mixed-case deny must drop subdomain allow)", got.AllowDomains)
		}
	})

	t.Run("narrow mixed-case deny emits lowercase DenyDomains on specFull", func(t *testing.T) {
		got, _, err := TranslatePlatformEgress([]egress.Rule{
			allowD("*.example.com"),
			denyD("Sub.Example.COM"),
		}, nil, specFull)
		if err != nil {
			t.Fatalf("TranslatePlatformEgress: %v", err)
		}
		if !slices.Equal(got.AllowDomains, []string{"*.example.com"}) {
			t.Fatalf("AllowDomains = %v, want [*.example.com]", got.AllowDomains)
		}
		if !slices.Equal(got.DenyDomains, []string{"sub.example.com"}) {
			t.Fatalf("DenyDomains = %v, want [sub.example.com]", got.DenyDomains)
		}
	})

	t.Run("narrow mixed-case deny drops wildcard allow with loss when native deny unsupported", func(t *testing.T) {
		got, losses, err := TranslatePlatformEgress([]egress.Rule{
			allowD("*.example.com"),
			denyD("Sub.Example.COM"),
		}, nil, specE2B)
		if err != nil {
			t.Fatalf("TranslatePlatformEgress: %v", err)
		}
		if len(got.AllowDomains) != 0 {
			t.Fatalf("AllowDomains = %v, want empty", got.AllowDomains)
		}
		found := false
		for _, l := range losses {
			if l.Code == LossDenyNotExpressible && l.Dropped {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected LossDenyNotExpressible loss, got %+v", losses)
		}
	})

	t.Run("mixed-case apex deny drops WildcardIncludesApex allow when native deny unsupported", func(t *testing.T) {
		got, losses, err := TranslatePlatformEgress([]egress.Rule{
			allowD("*.example.com"),
			denyD("Example.COM"),
		}, nil, specDaytona)
		if err != nil {
			t.Fatalf("TranslatePlatformEgress: %v", err)
		}
		if len(got.AllowDomains) != 0 {
			t.Fatalf("AllowDomains = %v, want empty", got.AllowDomains)
		}
		found := false
		for _, l := range losses {
			if l.Code == LossDenyNotExpressible && l.Dropped {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected LossDenyNotExpressible loss, got %+v", losses)
		}
	})
}
