package domain

import (
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

func TestEgressRuleNormalize(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   EgressRule
		want EgressRule
		err  error
	}{
		{"domain lowercased", EgressRule{Domain: " API.Example.com. ", Action: "allow"}, EgressRule{Domain: "api.example.com", Action: "allow"}, nil},
		{"wildcard", EgressRule{Domain: "*.github.com", Action: "allow", Ports: []int32{443, 443, 22}}, EgressRule{Domain: "*.github.com", Action: "allow", Ports: []int32{22, 443}}, nil},
		{"cidr masked", EgressRule{CIDR: "10.1.2.3/16", Action: "allow", Ports: []int32{5432}}, EgressRule{CIDR: "10.1.0.0/16", Action: "allow", Ports: []int32{5432}}, nil},
		{"single ip", EgressRule{CIDR: "203.0.113.9", Action: "deny"}, EgressRule{CIDR: "203.0.113.9/32", Action: "deny"}, nil},
		{"v4-mapped deny canonicalized", EgressRule{CIDR: "::ffff:8.8.8.8/128", Action: "deny"}, EgressRule{CIDR: "8.8.8.8/32", Action: "deny"}, nil},
		{"v4-mapped single ip canonicalized", EgressRule{CIDR: "::ffff:8.8.8.8", Action: "deny"}, EgressRule{CIDR: "8.8.8.8/32", Action: "deny"}, nil},
		{"v4-mapped /96 deny canonicalized", EgressRule{CIDR: "::ffff:0:0/96", Action: "deny"}, EgressRule{CIDR: "0.0.0.0/0", Action: "deny"}, nil},
		{"v4-mapped /96 allow metadata", EgressRule{CIDR: "::ffff:0:0/96", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"v4-mapped /95 allow metadata", EgressRule{CIDR: "::ffff:0:0/95", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"v4-mapped private allow canonicalized", EgressRule{CIDR: "::ffff:10.1.2.3/104", Action: "allow"}, EgressRule{CIDR: "10.0.0.0/8", Action: "allow"}, nil},
		{"metadata allow", EgressRule{CIDR: "169.254.169.254/32", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Oracle metadata allow", EgressRule{CIDR: "192.0.0.192", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"mapped Oracle metadata allow", EgressRule{CIDR: "::ffff:192.0.0.192/128", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Tencent metadata normalized", EgressRule{Domain: " Metadata.TencentYun.Com. ", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"Tencent wildcard normalized", EgressRule{Domain: " *.TencentYun.Com. ", Action: "allow"}, EgressRule{Domain: "*.tencentyun.com", Action: "allow"}, nil},
		{"TLD wildcard", EgressRule{Domain: "*.COM", Action: "allow"}, EgressRule{Domain: "*.com", Action: "allow"}, nil},
		{"metadata subdomain wildcard", EgressRule{Domain: "*.Metadata.TencentYun.Com.", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"GCP short metadata normalized", EgressRule{Domain: " METADATA. ", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"everything allow", EgressRule{CIDR: "0.0.0.0/0", Action: "allow"}, EgressRule{}, ErrEgressMetadata},
		{"metadata deny ok", EgressRule{CIDR: "169.254.169.254/32", Action: "deny"}, EgressRule{CIDR: "169.254.169.254/32", Action: "deny"}, nil},
		{"both", EgressRule{Domain: "a.com", CIDR: "10.0.0.0/8", Action: "allow"}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad port", EgressRule{Domain: "a.com", Action: "allow", Ports: []int32{70000}}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad action", EgressRule{Domain: "a.com", Action: "maybe"}, EgressRule{}, ErrEgressRuleInvalid},
		{"bad cidr", EgressRule{CIDR: "10.0.0.0/40", Action: "allow"}, EgressRule{}, ErrEgressRuleInvalid},
	} {
		got, err := tc.in.Normalize()
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.err)
			continue
		}
		if err == nil && (got.Domain != tc.want.Domain || got.CIDR != tc.want.CIDR || len(got.Ports) != len(tc.want.Ports)) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if !(EgressRule{CIDR: "10.0.0.0/8", Action: "allow"}).Private() || (EgressRule{CIDR: "203.0.113.0/24", Action: "allow"}).Private() {
		t.Error("Private")
	}
}

func TestEgressRulePrivateEquivalence(t *testing.T) {
	// Verify EgressRule.Private() <=> OverlapsPrivate(P) for every valid allow CIDR rule,
	// and Private() == false for invalid/metadata/deny/domain rules.
	cidrs := []string{
		"10.0.0.0/8", "10.1.2.3/16", "172.0.0.0/11", "172.0.0.0/12", "172.16.0.0/12", "172.32.0.0/12",
		"192.128.0.0/9", "192.168.0.0/16", "192.0.0.0/24", "192.0.0.192/32", "169.254.0.0/16",
		"100.64.0.0/10", "100.64.0.0/16", "127.0.0.0/8", "126.0.0.0/7", "8.0.0.0/6", "2.0.0.0/7",
		"0.0.0.0/8", "224.0.0.0/4", "240.0.0.0/4", "203.0.113.0/24", "8.8.8.8/32",
		"::ffff:10.0.0.0/104", "::ffff:172.0.0.0/107", "::ffff:8.8.8.8/128", "::ffff:0:0/96", "::ffff:0:0/95",
		"64:ff9b::172.0.0.0/107", "64:ff9b::10.0.0.0/104", "64:ff9b::8.8.8.8/128",
		"64:ff9b:1:0001:0002:0300::/128", "64:ff9b:1::0808:0808/128", "64:ff9b:1:0808:0008:0800::/128",
		"2002:ac00::/27", "2002:0a00::/24", "2002:0808:0808::/48",
		"::ffff:0:ac00:0/107", "::ffff:0:0808:0808/128",
		"2001:0000:0808:0808::53e0:0000/107", "2001:0000:0808:0808::f7f7:f7f7/128",
		"::5efe:10.0.0.0/104", "::5efe:8.8.8.8/128",
		"fc00::/8", "fd01::/16", "fe00::/8", "fe00::/9", "fe80::/10", "fea0::/11", "ff00::/8",
		"2001:db8::/32", "2001:db8::1/128",
	}
	// Exhaustive IPv4 /8 sweep + ancestor sweeps around private & transition boundaries.
	var sweep []string
	sweep = append(sweep, cidrs...)
	for i := range 256 {
		sweep = append(sweep, netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(i), 0, 0, 0}), 8).String())
	}
	for _, a := range []string{
		"10.0.0.0", "172.16.0.0", "192.168.0.0", "100.64.0.0", "127.0.0.1", "0.0.0.0",
		"224.0.0.0", "240.0.0.0", "203.0.113.9",
		"::ffff:172.16.0.0", "64:ff9b::172.16.0.0", "2002:ac10::1",
		"::ffff:0:172.16.0.0", "2001:0000:0808:0808::53ef:ffff", "::5efe:172.16.0.0",
		"fc00::", "fea0::", "2001:db8::1",
	} {
		addr := netip.MustParseAddr(a)
		minBits := 0
		if addr.Is6() {
			minBits = max(0, addr.BitLen()-40)
		}
		for bits := minBits; bits <= addr.BitLen(); bits++ {
			sweep = append(sweep, netip.PrefixFrom(addr, bits).Masked().String())
		}
	}
	for _, raw := range sweep {
		r := EgressRule{CIDR: raw, Action: egress.ActionAllow}
		p, err := r.Proxy()
		got := r.Private()
		if err != nil {
			if got {
				t.Errorf("invalid allow CIDR %s: Private() = true, want false", raw)
			}
			continue
		}
		want := egress.OverlapsPrivate(p.CIDR)
		if got != want {
			t.Errorf("EgressRule{CIDR: %q}.Private() = %v, OverlapsPrivate(%s) = %v", raw, got, p.CIDR, want)
		}
		// Deny rules must always report Private() == false.
		if (EgressRule{CIDR: raw, Action: egress.ActionDeny}).Private() {
			t.Errorf("deny CIDR %s must report Private() = false", raw)
		}
	}
	// Spot-check EG-2 supernets explicitly.
	for _, raw := range []string{"172.0.0.0/11", "192.128.0.0/9", "64:ff9b::172.0.0.0/107", "::ffff:172.0.0.0/107", "2002:ac00::/27"} {
		if !(EgressRule{CIDR: raw, Action: egress.ActionAllow}).Private() {
			t.Errorf("EG-2: %s must report Private() = true", raw)
		}
	}
	// CoveredBy must also canonicalize IPv4-mapped CIDRs.
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	allows := []EgressRule{{CIDR: "10.20.0.0/16", Action: egress.ActionAllow, Ports: []int32{5432}}}
	if !(EgressRule{CIDR: "::ffff:10.20.3.0/120", Action: egress.ActionAllow, Ports: []int32{5432}}).CoveredBy(allows, now) {
		t.Error("EG-1: CoveredBy failed for IPv4-mapped child CIDR")
	}
	mappedAllows := []EgressRule{{CIDR: "::ffff:10.20.0.0/112", Action: egress.ActionAllow, Ports: []int32{5432}}}
	if !(EgressRule{CIDR: "10.20.3.0/24", Action: egress.ActionAllow, Ports: []int32{5432}}).CoveredBy(mappedAllows, now) {
		t.Error("EG-1: CoveredBy failed for IPv4-mapped parent CIDR")
	}
}

func TestEgressRuleCoveredBy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	soon := now.Add(time.Hour)
	later := now.Add(2 * time.Hour)
	tenant := []EgressRule{
		{Domain: "*.example.com", Action: "allow"},
		{Domain: "git.corp.test", Action: "allow", Ports: []int32{22, 443}},
		{CIDR: "10.20.0.0/16", Action: "allow", Ports: []int32{5432}},
		{Domain: "old.test", Action: "allow", ExpiresAt: &past},
		{Domain: "temporary.test", Action: "allow", ExpiresAt: &soon},
		{Domain: "evil.example.com", Action: "deny"},
	}
	for _, tc := range []struct {
		name string
		r    EgressRule
		want bool
	}{
		{"subdomain under wildcard", EgressRule{Domain: "api.example.com", Action: "allow"}, true},
		{"narrower wildcard", EgressRule{Domain: "*.api.example.com", Action: "allow"}, true},
		{"wildcard does not cover apex", EgressRule{Domain: "example.com", Action: "allow"}, false},
		{"exact with port subset", EgressRule{Domain: "git.corp.test", Action: "allow", Ports: []int32{22}}, true},
		{"port not covered", EgressRule{Domain: "git.corp.test", Action: "allow", Ports: []int32{80}}, false},
		{"cidr inside", EgressRule{CIDR: "10.20.3.0/24", Action: "allow", Ports: []int32{5432}}, true},
		{"cidr wider", EgressRule{CIDR: "10.0.0.0/8", Action: "allow", Ports: []int32{5432}}, false},
		{"expired tenant rule", EgressRule{Domain: "old.test", Action: "allow"}, false},
		{"shorter expiry", EgressRule{Domain: "temporary.test", Action: "allow", ExpiresAt: &soon}, true},
		{"later expiry", EgressRule{Domain: "temporary.test", Action: "allow", ExpiresAt: &later}, false},
		{"permanent over temporary", EgressRule{Domain: "temporary.test", Action: "allow"}, false},
		{"deny never needs approval", EgressRule{Domain: "anything.test", Action: "deny"}, true},
		{"uncovered", EgressRule{Domain: "pypi.org", Action: "allow"}, false},
	} {
		if got := tc.r.CoveredBy(tenant, now); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestBuildEgressPolicy(t *testing.T) {
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	p := BuildEgressPolicy([]EgressRule{
		{Domain: "api.example.com", Action: "allow"},
		{Domain: "old.test", Action: "allow", ExpiresAt: &past},
		{CIDR: "10.0.0.0/8", Action: "deny"},
	}, []string{"github.com", "github.com", ""}, now)
	if len(p.Rules) != 3 || p.Rules[0].Domain != "github.com" {
		t.Fatalf("policy: %+v", p.Rules)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !p.DomainAllowed("api.example.com", 443, now) || p.DomainAllowed("old.test", 443, now) {
		t.Fatal("expired rules must not be delivered")
	}
	for _, tc := range []struct {
		providerType string
		baseURL      string
		want         string
	}{
		{ModelProviderAnthropic, "", "api.anthropic.com"},
		{ModelProviderOpenAI, "", "api.openai.com"},
		{ModelProviderOpenAI, "https://API.Example.com/v1", "api.example.com"},
		{ModelProviderOpenAI, "http://10.0.0.5:8080", ""},
		{"unknown", "", ""},
	} {
		if got := ModelProviderDomain(tc.providerType, tc.baseURL); got != tc.want {
			t.Errorf("ModelProviderDomain(%q, %q) = %q, want %q", tc.providerType, tc.baseURL, got, tc.want)
		}
	}
	for _, preset := range EgressPresets {
		for _, d := range preset.Domains {
			if _, err := (EgressRule{Domain: d, Action: "allow"}).Normalize(); err != nil {
				t.Errorf("preset %s domain %s: %v", preset.Key, d, err)
			}
		}
	}
}

func TestCapabilityEgressTargets(t *testing.T) {
	now := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		url    string
		want   EgressTarget
		parsed bool
	}{
		{"https://MCP.Example.com/x", EgressTarget{"mcp.example.com", 443}, true},
		{"https://mcp.example.com:8443/x", EgressTarget{"mcp.example.com", 8443}, true},
		{"https://10.0.0.1/x", EgressTarget{}, false},
		{"::bad", EgressTarget{}, false},
	}
	for _, c := range cases {
		got, ok := RemoteTarget(c.url)
		if ok != c.parsed || got != c.want {
			t.Errorf("%s: %+v %v", c.url, got, ok)
		}
	}
	past := now.Add(-time.Hour)
	rules := []EgressRule{
		{Domain: "*.example.com", Action: "allow"},
		{Domain: "api.example.org", Ports: []int32{8443}, Action: "allow"},
		{Domain: "evil.example.com", Action: "deny"},
		{Domain: "old.example.net", Action: "allow", ExpiresAt: &past},
	}
	statuses := []struct {
		t    EgressTarget
		want string
	}{
		{EgressTarget{"mcp.example.com", 443}, EgressAllowed},
		{EgressTarget{"mcp.example.com", 8443}, EgressMissing},
		{EgressTarget{"api.example.org", 8443}, EgressAllowed},
		{EgressTarget{"evil.example.com", 443}, EgressDenied},
		{EgressTarget{"old.example.net", 443}, EgressMissing},
		{EgressTarget{"github.com", 443}, EgressMissing},
	}
	for _, c := range statuses {
		if got := EgressTargetStatus(c.t, rules, now); got != c.want {
			t.Errorf("%+v: got %s, want %s", c.t, got, c.want)
		}
	}
	if got := EgressTargetStatus(EgressTarget{"github.com", 443}, PresetRules([]string{"github.com"}), now); got != EgressAllowed {
		t.Errorf("preset: %s", got)
	}
}

func TestObjectStoreEgressRules(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		secure   bool
		want     []string
	}{
		{"oss-cn-hangzhou.aliyuncs.com", true, []string{"oss-cn-hangzhou.aliyuncs.com:443", "snaps.oss-cn-hangzhou.aliyuncs.com:443"}},
		{"MinIO.internal:9000", false, []string{"minio.internal:9000", "snaps.minio.internal:9000"}},
		{"10.0.0.5:9000", false, []string{"10.0.0.5/32:9000"}},
		{"169.254.169.254", false, nil},
		{"bad:port", true, nil},
	} {
		var got []string
		for _, r := range ObjectStoreEgressRules(tc.endpoint, tc.secure, "snaps") {
			n, err := r.Normalize()
			if err != nil {
				t.Fatalf("%s: %v", tc.endpoint, err)
			}
			for _, p := range n.Ports {
				target := n.Domain
				if n.CIDR != "" {
					target = n.CIDR
				}
				got = append(got, target+":"+strconv.Itoa(int(p)))
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.endpoint, got, tc.want)
		}
	}
}

func TestPlatformEndpointEgressRules(t *testing.T) {
	for addr, want := range map[string]string{
		"enroll.opengent.example:7445": "enroll.opengent.example|:7445",
		"10.1.2.3:7445":                "|10.1.2.3/32:7445",
		"169.254.169.254:80":           "",
		"no-port":                      "",
	} {
		got := ""
		for _, r := range PlatformEndpointEgressRules(addr) {
			n, err := r.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			got = n.Domain + "|" + n.CIDR + ":" + strconv.Itoa(int(n.Ports[0]))
			if r.Platform != (n.Domain != "") {
				t.Errorf("%s: platform = %v", addr, r.Platform)
			}
			if p, err := r.Proxy(); err != nil || p.Platform != r.Platform {
				t.Errorf("%s: proxy rule %+v %v", addr, p, err)
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}

func TestModelProviderDelivery(t *testing.T) {
	for _, tc := range []struct {
		mode                         string
		canSubstitute, directAllowed bool
		want                         string
	}{
		{CredentialSubstitute, true, true, DeliverSubstitute},
		{CredentialSubstitute, true, false, DeliverSubstitute},
		{CredentialSubstitute, false, true, DeliverDirect},
		{CredentialSubstitute, false, false, DeliverNone},
		{CredentialDirect, true, true, DeliverDirect},
		{CredentialDirect, true, false, DeliverSubstitute},
		{CredentialDirect, false, true, DeliverDirect},
		{CredentialDirect, false, false, DeliverNone},
	} {
		if got := ModelProviderDelivery(tc.mode, tc.canSubstitute, tc.directAllowed); got != tc.want {
			t.Errorf("%s substitute=%v direct=%v: %s, want %s", tc.mode, tc.canSubstitute, tc.directAllowed, got, tc.want)
		}
	}
	if ModelProviderReachedDirectly(CredentialSubstitute, true) || !ModelProviderReachedDirectly(CredentialSubstitute, false) ||
		!ModelProviderReachedDirectly(CredentialDirect, true) {
		t.Error("only providers that may be reached directly belong in the model provider preset")
	}
	if ValidateCredentialMode("proxy") == nil || ValidateCredentialMode(CredentialDirect) != nil {
		t.Error("credential mode validation")
	}
}

func TestEgressTargetStatusTemporaryRule(t *testing.T) {
	now := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	rules := []EgressRule{{Domain: "mcp.example.com", Action: "allow", ExpiresAt: &expires}}
	target := EgressTarget{Domain: "mcp.example.com", Port: 443}
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"before expiry", now, EgressAllowed},
		{"at expiry", expires, EgressMissing},
		{"after expiry", expires.Add(time.Second), EgressMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EgressTargetStatus(target, rules, tc.at); got != tc.want {
				t.Errorf("EgressTargetStatus = %s, want %s", got, tc.want)
			}
		})
	}
	if target.Rule().CoveredBy(rules, now) {
		t.Fatal("a temporary allow must not authorize a permanent rule")
	}
	rules = append(rules, EgressRule{Domain: "mcp.example.com", Action: "deny", ExpiresAt: &expires})
	if got := EgressTargetStatus(target, rules, now); got != EgressDenied {
		t.Errorf("temporary deny must take priority, got %s", got)
	}
}
