package domain

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/provider"
)

// 测试用的平台能力（plan-m7-sandbox-drivers.md 5.2 的各列）。
var (
	specE2B = provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, DenyCIDRs: true,
		PrivateDenied: true, OpenResolver: true,
	}
	specVercel = provider.EgressSpec{
		Domains: true, Wildcards: true, IPv6: true, DenyCIDRs: true, DenyOverridesAllow: true,
	}
	specDaytona = provider.EgressSpec{
		Domains: true, Wildcards: true, WildcardIncludesApex: true, PlainHTTP: true, PrivateDenied: true, MaxDomains: 100, MaxRules: 110,
	}
	// specFull 有域名拒绝且拒绝优先（OpenSandbox / SPACE 一类）。
	specFull = provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, IPv6: true, DenyCIDRs: true,
		DenyDomains: true, DenyOverridesAllow: true,
	}
	specNoRedLine = provider.EgressSpec{Domains: true, Wildcards: true, DenyCIDRs: true}
)

func allowD(d string, ports ...uint16) egress.Rule {
	return egress.Rule{Domain: d, Ports: ports, Action: egress.ActionAllow}
}

func denyD(d string, ports ...uint16) egress.Rule {
	return egress.Rule{Domain: d, Ports: ports, Action: egress.ActionDeny}
}

func cidrRule(c, action string, ports ...uint16) egress.Rule {
	return egress.Rule{CIDR: netip.MustParsePrefix(c), Ports: ports, Action: action}
}

var platformAddrs = []string{"203.0.113.10:7445", "hub.example.net:7446"}

func lossCodes(ls []EgressLoss) map[string]EgressLoss {
	m := map[string]EgressLoss{}
	for _, l := range ls {
		m[l.Code] = l
	}
	return m
}

func TestTranslatePlatformEgress(t *testing.T) {
	type want struct {
		allow       []string
		denyCIDRs   []string // 只检查包含
		denyDomains []string
		losses      map[string][]string // 代码 → 规则；nil 值只检查代码存在
		dropped     []string            // 应为 Dropped 的损失代码
		noLosses    bool
		err         error
	}
	cases := []struct {
		name  string
		rules []egress.Rule
		spec  provider.EgressSpec
		want  want
	}{
		{
			name: "red line cannot be guaranteed", rules: []egress.Rule{allowD("github.com")}, spec: specNoRedLine,
			want: want{err: ErrEgressRedLineUnenforceable},
		},
		{
			name: "exact domain with default ports on e2b is exact apart from the open resolver", rules: []egress.Rule{allowD("github.com")},
			spec: specE2B, want: want{allow: []string{"github.com"}, losses: map[string][]string{LossDNSResolverOpen: {}}},
		},
		{
			name: "no domains on e2b means no open resolver", rules: nil, spec: specE2B,
			want: want{allow: []string{}, noLosses: true},
		},
		{
			name: "https only on e2b also opens plain http", rules: []egress.Rule{allowD("api.example.com", 443)}, spec: specE2B,
			want: want{allow: []string{"api.example.com"}, losses: map[string][]string{LossPortNotEnforced: {"api.example.com:443"}, LossDNSResolverOpen: {}}},
		},
		{
			name: "non web port on e2b is unreachable and dropped", rules: []egress.Rule{allowD("git.example.com", 22)}, spec: specE2B,
			want: want{allow: []string{}, losses: map[string][]string{LossPortUnreachable: {"git.example.com:22"}}, dropped: []string{LossPortUnreachable}},
		},
		{
			name: "mixed ports on e2b keep the web port", rules: []egress.Rule{allowD("db.example.com", 443, 5432)}, spec: specE2B,
			want: want{
				allow:  []string{"db.example.com"},
				losses: map[string][]string{LossPortUnreachable: {"db.example.com:443,5432"}, LossPortNotEnforced: {"db.example.com:443,5432"}, LossDNSResolverOpen: {}},
			},
		},
		{
			name: "vercel matches by sni on any port and not plain http", rules: []egress.Rule{allowD("github.com")}, spec: specVercel,
			want: want{allow: []string{"github.com"}, losses: map[string][]string{LossPortNotEnforced: {"github.com"}, LossPlainHTTPUnsupported: {"github.com"}}},
		},
		{
			name: "plain http only on vercel is dropped", rules: []egress.Rule{allowD("deb.example.org", 80)}, spec: specVercel,
			want: want{allow: []string{}, losses: map[string][]string{LossPlainHTTPUnsupported: {"deb.example.org:80"}}, dropped: []string{LossPlainHTTPUnsupported}},
		},
		{
			name: "wildcards dropped when unsupported", rules: []egress.Rule{allowD("*.github.com"), allowD("github.com")},
			spec: provider.EgressSpec{Domains: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, PrivateDenied: true},
			want: want{allow: []string{"github.com"}, losses: map[string][]string{LossWildcardUnsupported: {"*.github.com"}}, dropped: []string{LossWildcardUnsupported}},
		},
		{
			name: "domains dropped when unsupported", rules: []egress.Rule{allowD("github.com")},
			spec: provider.EgressSpec{PrivateDenied: true},
			want: want{allow: []string{}, losses: map[string][]string{LossDomainUnsupported: {"github.com"}}, dropped: []string{LossDomainUnsupported}},
		},
		{
			name:  "wildcards that may match metadata hostnames are dropped",
			rules: []egress.Rule{allowD("*.google.internal"), allowD("*.internal"), allowD("*.com"), allowD("*.goog"), allowD("*.github.com")},
			spec:  specE2B,
			want: want{
				allow:   []string{"*.github.com"},
				losses:  map[string][]string{LossMetadataHost: {"*.com", "*.goog", "*.google.internal", "*.internal"}, LossDNSResolverOpen: {}},
				dropped: []string{LossMetadataHost},
			},
		},
		{
			name: "daytona wildcard includes the apex", rules: []egress.Rule{allowD("*.npmjs.org")}, spec: specDaytona,
			want: want{allow: []string{"*.npmjs.org"}, losses: map[string][]string{LossWildcardIncludesApex: {"*.npmjs.org"}, LossPortNotEnforced: {"*.npmjs.org"}}},
		},
		{
			name: "daytona wildcard with the apex also allowed", rules: []egress.Rule{allowD("*.npmjs.org"), allowD("npmjs.org")}, spec: specDaytona,
			want: want{allow: []string{"*.npmjs.org", "npmjs.org"}, losses: map[string][]string{LossPortNotEnforced: nil}},
		},
		{
			name: "cidr allows are dropped because platform cidrs ignore ports",
			rules: []egress.Rule{
				cidrRule("203.0.113.0/24", egress.ActionAllow), cidrRule("198.51.100.7/32", egress.ActionAllow, 5432),
				cidrRule("10.1.0.0/16", egress.ActionAllow, 22), cidrRule("2001:db8::/32", egress.ActionAllow),
			},
			spec: specDaytona,
			want: want{
				allow: []string{},
				losses: map[string][]string{
					LossCIDRPorts: {"198.51.100.7/32:5432", "203.0.113.0/24"}, LossPrivateNotSupported: {"10.1.0.0/16:22"},
					LossIPv6Unsupported: {"2001:db8::/32"},
				},
				dropped: []string{LossCIDRPorts, LossPrivateNotSupported, LossIPv6Unsupported},
			},
		},
		{
			name:  "cidr allow overlapping private ranges is dropped even when partly public",
			rules: []egress.Rule{cidrRule("8.0.0.0/6", egress.ActionAllow)}, spec: specVercel,
			want: want{allow: []string{}, losses: map[string][]string{LossPrivateNotSupported: {"8.0.0.0/6"}}},
		},
		{
			name:  "invalid rules are dropped",
			rules: []egress.Rule{cidrRule("169.254.169.254/32", egress.ActionAllow), {Domain: "a b", Action: egress.ActionAllow}},
			spec:  specE2B,
			want:  want{allow: []string{}, losses: map[string][]string{LossRuleInvalid: nil}, dropped: []string{LossRuleInvalid}},
		},
		{
			name: "deny equal to an allow removes it without loss", rules: []egress.Rule{allowD("github.com"), denyD("github.com")},
			spec: specE2B, want: want{allow: []string{}, noLosses: true},
		},
		{
			name: "deny inside a wildcard drops the wildcard on e2b", rules: []egress.Rule{allowD("*.github.com"), allowD("gitlab.com"), denyD("gist.github.com")},
			spec: specE2B,
			want: want{
				allow:   []string{"gitlab.com"},
				losses:  map[string][]string{LossDenyNotExpressible: {"*.github.com"}, LossDNSResolverOpen: {}},
				dropped: []string{LossDenyNotExpressible},
			},
		},
		{
			name: "deny inside a wildcard is expressed where domain denies win", rules: []egress.Rule{allowD("*.github.com"), denyD("gist.github.com")},
			spec: specFull, want: want{allow: []string{"*.github.com"}, denyDomains: []string{"gist.github.com"}, noLosses: true},
		},
		{
			name: "deny inside a wildcard on vercel drops the wildcard", rules: []egress.Rule{allowD("*.github.com"), denyD("gist.github.com")},
			spec: specVercel, want: want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"*.github.com"}}},
		},
		{
			name: "wildcard deny covers exact allows", rules: []egress.Rule{allowD("a.example.com"), allowD("example.com"), denyD("*.example.com")},
			spec: specE2B, want: want{allow: []string{"example.com"}, losses: map[string][]string{LossDNSResolverOpen: {}}},
		},
		{
			name: "daytona apex makes a wildcard deny not covering", rules: []egress.Rule{allowD("*.example.com"), denyD("*.example.com")},
			spec: specDaytona, want: want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"*.example.com"}}},
		},
		{
			name: "daytona apex deny intersects the wildcard", rules: []egress.Rule{allowD("*.example.com"), denyD("example.com")},
			spec: specDaytona, want: want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"*.example.com"}}},
		},
		{
			name: "port limited deny does not cover the web ports", rules: []egress.Rule{allowD("api.example.com"), denyD("api.example.com", 443)},
			spec: specE2B, want: want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"api.example.com"}}},
		},
		{
			name: "deny with all web ports covers on e2b", rules: []egress.Rule{allowD("api.example.com", 443), denyD("api.example.com", 80, 443)},
			spec: specE2B, want: want{allow: []string{}, noLosses: true},
		},
		{
			name: "unrelated deny is ignored", rules: []egress.Rule{allowD("github.com"), denyD("evil.example")},
			spec: specE2B, want: want{allow: []string{"github.com"}, losses: map[string][]string{LossDNSResolverOpen: {}}},
		},
		{
			name: "public cidr deny on e2b drops every domain allow", rules: []egress.Rule{allowD("github.com"), allowD("*.npmjs.org"), cidrRule("198.51.100.0/24", egress.ActionDeny)},
			spec: specE2B,
			want: want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"*.npmjs.org", "github.com"}}, dropped: []string{LossDenyNotExpressible}},
		},
		{
			name: "public cidr deny is expressed on vercel", rules: []egress.Rule{allowD("github.com"), cidrRule("198.51.100.0/24", egress.ActionDeny)},
			spec: specVercel, want: want{allow: []string{"github.com"}, denyCIDRs: []string{"198.51.100.0/24"}},
		},
		{
			name:  "ipv6 deny on an ipv4 only deny-first platform drops domains",
			rules: []egress.Rule{allowD("github.com"), cidrRule("2001:db8::/32", egress.ActionDeny)},
			spec:  provider.EgressSpec{Domains: true, DenyCIDRs: true, DenyOverridesAllow: true},
			want:  want{allow: []string{}, losses: map[string][]string{LossDenyNotExpressible: {"github.com"}}},
		},
		{
			name: "private cidr deny needs nothing", rules: []egress.Rule{allowD("github.com"), cidrRule("10.0.0.0/8", egress.ActionDeny)},
			spec: specE2B, want: want{allow: []string{"github.com"}, losses: map[string][]string{LossDNSResolverOpen: {}}},
		},
		{
			name: "red line denies are always added where denies win", rules: []egress.Rule{allowD("github.com")}, spec: specVercel,
			want: want{allow: []string{"github.com"}, denyCIDRs: []string{"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8", "fc00::/7", "fe80::/10", "192.0.0.192/32"}},
		},
		{
			name:  "too many rules",
			rules: []egress.Rule{allowD("a.example.com"), allowD("b.example.com"), allowD("c.example.com")},
			spec:  provider.EgressSpec{Domains: true, PrivateDenied: true, MaxRules: 4},
			want:  want{err: ErrEgressPolicyTooLarge},
		},
		{
			name:  "too many domains",
			rules: []egress.Rule{allowD("a.example.com"), allowD("b.example.com")},
			spec:  provider.EgressSpec{Domains: true, PrivateDenied: true, MaxDomains: 1},
			want:  want{err: ErrEgressPolicyTooLarge},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, losses, err := TranslatePlatformEgress(tc.rules, platformAddrs, tc.spec)
			if tc.want.err != nil {
				if !errors.Is(err, tc.want.err) {
					t.Fatalf("err = %v, want %v", err, tc.want.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Platform, []string{"203.0.113.10:7445", "hub.example.net:7446"}) {
				t.Errorf("platform = %v", got.Platform)
			}
			if !slices.Equal(got.AllowDomains, tc.want.allow) {
				t.Errorf("allow = %v, want %v", got.AllowDomains, tc.want.allow)
			}
			for _, c := range tc.want.denyCIDRs {
				if !slices.Contains(got.DenyCIDRs, c) {
					t.Errorf("deny cidrs %v lack %s", got.DenyCIDRs, c)
				}
			}
			if tc.want.denyDomains != nil && !slices.Equal(got.DenyDomains, tc.want.denyDomains) {
				t.Errorf("deny domains = %v, want %v", got.DenyDomains, tc.want.denyDomains)
			}
			codes := lossCodes(losses)
			if tc.want.noLosses && len(losses) > 0 {
				t.Errorf("unexpected losses %+v", losses)
			}
			for code, rules := range tc.want.losses {
				l, ok := codes[code]
				if !ok {
					t.Errorf("missing loss %s in %+v", code, losses)
					continue
				}
				if rules != nil && !slices.Equal(l.Rules, rules) && (len(rules) != 0 || len(l.Rules) != 0) {
					t.Errorf("loss %s rules = %v, want %v", code, l.Rules, rules)
				}
			}
			if tc.want.losses != nil {
				for code := range codes {
					if _, ok := tc.want.losses[code]; !ok {
						t.Errorf("unexpected loss %s: %+v", code, codes[code])
					}
				}
			}
			for _, code := range tc.want.dropped {
				if !codes[code].Dropped {
					t.Errorf("loss %s should be marked dropped", code)
				}
			}
			assertRedLine(t, got, tc.spec)
		})
	}
}

// assertRedLine 检查翻译结果不放行任何元数据地址或主机名（AGENTS.md §3.6）。
func assertRedLine(t *testing.T, got provider.NativeEgress, spec provider.EgressSpec) {
	t.Helper()
	for _, d := range got.AllowDomains {
		if suffix, ok := strings.CutPrefix(d, "*."); ok {
			if egress.WildcardMatchesMetadataHost(suffix, spec.WildcardIncludesApex) {
				t.Errorf("allowed wildcard %s may match a metadata hostname", d)
			}
		} else if egress.IsMetadataHost(d) {
			t.Errorf("allowed metadata hostname %s", d)
		}
	}
	for _, p := range got.Platform {
		if strings.HasPrefix(p, "169.254.") || strings.Contains(p, "fd00:ec2") {
			t.Errorf("platform address %s is a metadata address", p)
		}
	}
	if spec.DenyCIDRs && spec.DenyOverridesAllow {
		for _, m := range egress.MetadataPrefixes() {
			if m.Addr().Is6() && !spec.IPv6 {
				continue
			}
			if !slices.ContainsFunc(got.DenyCIDRs, func(c string) bool {
				p := netip.MustParsePrefix(c)
				return p.Bits() <= m.Bits() && p.Contains(m.Addr())
			}) {
				t.Errorf("deny cidrs %v do not cover metadata %s", got.DenyCIDRs, m)
			}
		}
	}
}

func TestRedLineDenyCoversMetadataAndPrivate(t *testing.T) {
	covered := func(a netip.Addr) bool {
		return slices.ContainsFunc(RedLineDenyPrefixes(), func(p netip.Prefix) bool { return p.Contains(a) })
	}
	for _, m := range egress.MetadataPrefixes() {
		if !covered(m.Addr()) {
			t.Errorf("metadata %s not covered by the red line denies", m)
		}
	}
	for _, a := range []string{"169.254.169.254", "10.0.0.1", "172.16.5.5", "192.168.1.1", "100.100.100.200", "127.0.0.1", "fd00:ec2::254", "fe80::1"} {
		if !covered(netip.MustParseAddr(a)) {
			t.Errorf("%s not covered by the red line denies", a)
		}
	}
}

func TestTranslatePlatformEgressPlatformAddrs(t *testing.T) {
	got, _, err := TranslatePlatformEgress(nil, []string{
		"169.254.169.254:80", "[fd00:ec2::254]:80", "metadata.google.internal:80", "HUB.Example.net:7446", "bad", "host:0",
		"::ffff:203.0.113.9:443", "[::ffff:203.0.113.9]:443", "hub.example.net:7446",
	}, specE2B)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"203.0.113.9:443", "hub.example.net:7446"}; !slices.Equal(got.Platform, want) {
		t.Fatalf("platform = %v, want %v", got.Platform, want)
	}
}

func TestMinimalPlatformEgress(t *testing.T) {
	m := MinimalPlatformEgress(platformAddrs, specE2B)
	if !m.Minimal || len(m.AllowDomains) != 0 || len(m.DenyCIDRs) != 0 || len(m.Platform) != 2 {
		t.Fatalf("minimal e2b = %+v", m)
	}
	v := MinimalPlatformEgress(platformAddrs, specVercel)
	if !slices.Contains(v.DenyCIDRs, "169.254.0.0/16") || !slices.Contains(v.DenyCIDRs, "fc00::/7") {
		t.Fatalf("minimal vercel lacks red line denies: %+v", v)
	}
	full, _, err := TranslatePlatformEgress([]egress.Rule{allowD("github.com")}, platformAddrs, specE2B)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Tightens(full) || full.Tightens(m) {
		t.Fatal("minimal must tighten the full policy and not the other way round")
	}
}

func TestNativeEgressDigestAndTightens(t *testing.T) {
	a := provider.NativeEgress{Platform: []string{"b:1", "a:1"}, AllowDomains: []string{"x.com", "y.com"}}
	b := provider.NativeEgress{Platform: []string{"a:1", "b:1", "a:1"}, AllowDomains: []string{"y.com", "x.com"}, DenyCIDRs: []string{}}
	if a.Digest() != b.Digest() {
		t.Fatal("digest must not depend on order, duplicates or nil slices")
	}
	cases := []struct {
		name     string
		old, new provider.NativeEgress
		tightens bool
	}{
		{"same", a, a, false},
		{"allow added", a, provider.NativeEgress{Platform: a.Platform, AllowDomains: []string{"x.com", "y.com", "z.com"}}, false},
		{"allow removed", a, provider.NativeEgress{Platform: a.Platform, AllowDomains: []string{"x.com"}}, true},
		{"wildcard narrowed", provider.NativeEgress{AllowDomains: []string{"*.x.com"}}, provider.NativeEgress{AllowDomains: []string{"a.x.com"}}, true},
		{"deny added", a, provider.NativeEgress{Platform: a.Platform, AllowDomains: a.AllowDomains, DenyCIDRs: []string{"1.2.3.0/24"}}, true},
		{"deny removed", provider.NativeEgress{DenyCIDRs: []string{"1.2.3.0/24"}}, provider.NativeEgress{}, false},
		{"domain deny added", a, provider.NativeEgress{Platform: a.Platform, AllowDomains: a.AllowDomains, DenyDomains: []string{"x.com"}}, true},
		{"platform address changed", a, provider.NativeEgress{Platform: []string{"a:1"}, AllowDomains: a.AllowDomains}, true},
	}
	for _, tc := range cases {
		if got := tc.new.Tightens(tc.old); got != tc.tightens {
			t.Errorf("%s: tightens = %v, want %v", tc.name, got, tc.tightens)
		}
	}
}

func TestValidateSandboxEgressMode(t *testing.T) {
	for m, ok := range map[string]bool{"tunnel": true, "platform": true, "": false, "proxy": false} {
		if err := ValidateSandboxEgressMode(m); (err == nil) != ok {
			t.Errorf("%q: err = %v", m, err)
		}
	}
}
