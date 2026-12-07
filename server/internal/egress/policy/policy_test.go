package policy

import (
	"net/netip"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)

func testPolicy() Policy {
	return Policy{Rules: []Rule{
		{Domain: "github.com", Action: ActionAllow},
		{Domain: "*.githubusercontent.com", Action: ActionAllow},
		{Domain: "registry.npmjs.org", Action: ActionAllow, Ports: []uint16{443}},
		{Domain: "*.example.com", Action: ActionAllow},
		{Domain: "evil.example.com", Action: ActionDeny},
		{Domain: "old.test", Action: ActionAllow, ExpiresAt: now.Add(-time.Minute)},
		{Domain: "git.corp.test", Action: ActionAllow, Ports: []uint16{443, 22}},
		{CIDR: netip.MustParsePrefix("10.20.0.0/16"), Action: ActionAllow, Ports: []uint16{22}},
		{CIDR: netip.MustParsePrefix("203.0.113.0/24"), Action: ActionAllow, Ports: []uint16{5432}},
		{CIDR: netip.MustParsePrefix("198.51.100.0/24"), Action: ActionDeny},
	}}
}

func TestDomainAllowed(t *testing.T) {
	p := testPolicy()
	for _, tc := range []struct {
		host string
		port uint16
		want bool
	}{
		{"github.com", 443, true},
		{"GitHub.com.", 80, true},
		{"github.com:443", 443, true},
		{"api.github.com", 443, false},
		{"raw.githubusercontent.com", 443, true},
		{"a.b.githubusercontent.com", 443, true},
		{"githubusercontent.com", 443, false},
		{"registry.npmjs.org", 443, true},
		{"registry.npmjs.org", 80, false},
		{"registry.npmjs.org", 0, true},
		{"api.example.com", 443, true},
		{"evil.example.com", 443, false},
		{"old.test", 443, false},
		{"git.corp.test", 22, true},
		{"example.org", 443, false},
		{"", 443, false},
		{"bad host", 443, false},
		{"*.example.com", 443, false},
	} {
		if got := p.DomainAllowed(tc.host, tc.port, now); got != tc.want {
			t.Errorf("DomainAllowed(%q, %d) = %v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
}

func TestAddressAllowed(t *testing.T) {
	p := testPolicy()
	for _, tc := range []struct {
		addr      string
		port      uint16
		viaDomain bool
		want      bool
	}{
		{"140.82.112.3", 443, true, true},
		{"140.82.112.3", 443, false, false},
		{"10.20.1.5", 22, false, true},
		{"10.20.1.5", 443, false, false},
		{"10.20.1.5", 443, true, false},
		{"10.30.1.5", 443, true, false},
		{"127.0.0.1", 443, true, false},
		{"169.254.169.254", 80, true, false},
		{"169.254.0.23", 80, true, false},
		{"192.0.0.192", 80, true, false},
		{"100.100.100.200", 80, true, false},
		{"fd20:ce::254", 80, true, false},
		{"203.0.113.9", 5432, false, true},
		{"198.51.100.7", 443, true, false},
		{"::ffff:169.254.169.254", 80, true, false},
		{"::ffff:192.0.0.192", 80, true, false},
	} {
		if got := p.AddressAllowed(netip.MustParseAddr(tc.addr), tc.port, tc.viaDomain, now); got != tc.want {
			t.Errorf("AddressAllowed(%s, %d, %v) = %v, want %v", tc.addr, tc.port, tc.viaDomain, got, tc.want)
		}
	}
	unsafe := Policy{Rules: []Rule{{CIDR: netip.MustParsePrefix("0.0.0.0/0"), Action: ActionAllow, Ports: []uint16{80}}}}
	if unsafe.AddressAllowed(netip.MustParseAddr("169.254.169.254"), 80, false, now) {
		t.Fatal("metadata address must never be allowed")
	}
}

func TestPlatformAddressAllowed(t *testing.T) {
	p := Policy{Rules: []Rule{
		{Domain: "enroll.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true},
		{Domain: "*.minio.corp.test", Action: ActionAllow, Ports: []uint16{9000}, Platform: true},
		{Domain: "tenant.corp.test", Action: ActionAllow, Ports: []uint16{8443}},
		{CIDR: netip.MustParsePrefix("10.66.0.0/16"), Action: ActionDeny, Ports: []uint16{8443}},
		{Domain: "old.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true, ExpiresAt: now.Add(-time.Minute)},
	}}
	for _, tc := range []struct {
		host string
		addr string
		port uint16
		want bool
	}{
		{"enroll.corp.test", "10.43.0.10", 8443, true},
		{"ENROLL.corp.test.", "192.168.1.5", 8443, true},
		{"snaps.minio.corp.test", "100.64.1.2", 9000, true},
		{"enroll.corp.test", "10.43.0.10", 443, false},
		{"tenant.corp.test", "10.43.0.10", 8443, false},
		{"enroll.corp.test", "10.66.1.1", 8443, false},
		{"enroll.corp.test", "127.0.0.1", 8443, false},
		{"enroll.corp.test", "::1", 8443, false},
		{"enroll.corp.test", "64:ff9b::7f00:1", 8443, false},
		{"enroll.corp.test", "64:ff9b:1::7f00:1", 8443, false},
		{"enroll.corp.test", "::7f00:1", 8443, false},
		{"enroll.corp.test", "2002:7f00:1::1", 8443, false},
		{"enroll.corp.test", "64:ff9b::0a00:0001", 8443, true},
		{"enroll.corp.test", "169.254.169.254", 8443, false},
		{"enroll.corp.test", "64:ff9b::a9fe:a9fe", 8443, false},
		{"enroll.corp.test", "169.254.10.1", 8443, false},
		{"enroll.corp.test", "0.0.188.7", 8443, false},
		{"enroll.corp.test", "224.0.0.251", 8443, false},
		{"enroll.corp.test", "140.82.112.3", 8443, false},
		{"old.corp.test", "10.43.0.10", 8443, false},
	} {
		if got := p.PlatformAddressAllowed(tc.host, netip.MustParseAddr(tc.addr), tc.port, now); got != tc.want {
			t.Errorf("PlatformAddressAllowed(%s, %s, %d) = %v, want %v", tc.host, tc.addr, tc.port, got, tc.want)
		}
	}
}

func TestRuleValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    Rule
		ok   bool
	}{
		{"domain", Rule{Domain: "github.com", Action: ActionAllow}, true},
		{"wildcard", Rule{Domain: "*.github.com", Action: ActionAllow}, true},
		{"cidr", Rule{CIDR: netip.MustParsePrefix("10.0.0.0/8"), Action: ActionAllow}, true},
		{"deny metadata", Rule{CIDR: netip.MustParsePrefix("169.254.169.254/32"), Action: ActionDeny}, true},
		{"allow metadata", Rule{CIDR: netip.MustParsePrefix("169.254.0.0/16"), Action: ActionAllow}, false},
		{"allow Oracle metadata", Rule{CIDR: netip.MustParsePrefix("192.0.0.192/32"), Action: ActionAllow}, false},
		{"allow mapped Oracle metadata", Rule{CIDR: netip.MustParsePrefix("::ffff:192.0.0.192/128"), Action: ActionAllow}, false},
		{"allow NAT64 AWS metadata", Rule{CIDR: netip.MustParsePrefix("64:ff9b::a9fe:a9fe/128"), Action: ActionAllow}, false},
		{"allow NAT64 Oracle metadata", Rule{CIDR: netip.MustParsePrefix("64:ff9b::c000:00c0/128"), Action: ActionAllow}, false},
		{"allow full NAT64 prefix", Rule{CIDR: netip.MustParsePrefix("64:ff9b::/96"), Action: ActionAllow}, false},
		{"allow local NAT64 /48 metadata", Rule{CIDR: netip.MustParsePrefix("64:ff9b:1:a9fe:00a9:fe00:0808:0808/128"), Action: ActionAllow}, false},
		{"allow local NAT64 /56 metadata", Rule{CIDR: netip.MustParsePrefix("64:ff9b:1:00a9:00fe:a9fe:0808:0808/128"), Action: ActionAllow}, false},
		{"allow local NAT64 /64 metadata", Rule{CIDR: netip.MustParsePrefix("64:ff9b:1::00a9:fea9:fe08:0808/100"), Action: ActionAllow}, false},
		{"allow local NAT64 public IPv4", Rule{CIDR: netip.MustParsePrefix("64:ff9b:1::0808:0808/128"), Action: ActionAllow}, true},
		{"allow 6to4 metadata", Rule{CIDR: netip.MustParsePrefix("2002:a9fe:a9fe::/48"), Action: ActionAllow}, false},
		{"allow broad mapped metadata", Rule{CIDR: netip.MustParsePrefix("::ffff:0:0/95"), Action: ActionAllow}, false},
		{"allow NAT64 public IPv4", Rule{CIDR: netip.MustParsePrefix("64:ff9b::0808:0808/128"), Action: ActionAllow}, true},
		{"allow GCP IPv6 metadata", Rule{CIDR: netip.MustParsePrefix("fd20:ce::254/128"), Action: ActionAllow}, false},
		{"allow metadata host", Rule{Domain: "metadata.google.internal", Action: ActionAllow}, false},
		{"allow metadata subdomain", Rule{Domain: "token.metadata.google.internal", Action: ActionAllow}, false},
		{"allow wildcard under metadata host", Rule{Domain: "*.metadata.google.internal", Action: ActionAllow}, false},
		{"allow wildcard deep under metadata host", Rule{Domain: "*.v1.metadata.tencentyun.com", Action: ActionAllow}, false},
		{"allow wildcard under short metadata host", Rule{Domain: "*.metadata", Action: ActionAllow}, false},
		{"allow broader metadata wildcard", Rule{Domain: "*.google.internal", Action: ActionAllow}, true},
		{"allow TLD wildcard", Rule{Domain: "*.com", Action: ActionAllow}, true},
		{"allow EC2 metadata host", Rule{Domain: "instance-data.ec2.internal", Action: ActionAllow}, false},
		{"allow Tencent metadata host", Rule{Domain: "metadata.tencentyun.com", Action: ActionAllow}, false},
		{"allow Tencent wildcard", Rule{Domain: "*.tencentyun.com", Action: ActionAllow}, true},
		{"deny metadata host", Rule{Domain: "metadata.tencentyun.com", Action: ActionDeny}, true},
		{"allow GCP short metadata host", Rule{Domain: "metadata", Action: ActionAllow}, false},
		{"allow GCP metadata goog host", Rule{Domain: "metadata.goog", Action: ActionAllow}, false},
		{"allow everything", Rule{CIDR: netip.MustParsePrefix("0.0.0.0/0"), Action: ActionAllow}, false},
		{"both", Rule{Domain: "a.com", CIDR: netip.MustParsePrefix("10.0.0.0/8"), Action: ActionAllow}, false},
		{"neither", Rule{Action: ActionAllow}, false},
		{"bad wildcard", Rule{Domain: "a.*.com", Action: ActionAllow}, false},
		{"bad action", Rule{Domain: "a.com", Action: "maybe"}, false},
		{"port zero", Rule{Domain: "a.com", Action: ActionAllow, Ports: []uint16{0}}, false},
	} {
		if err := tc.r.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate() = %v", tc.name, err)
		}
	}
}

func TestMetadataHostsAreAlwaysDenied(t *testing.T) {
	unsafe := Policy{Rules: []Rule{
		{Domain: "metadata", Action: ActionAllow},
		{Domain: "metadata.tencentyun.com", Action: ActionAllow},
		{Domain: "*.metadata.tencentyun.com", Action: ActionAllow},
	}}
	for _, host := range []string{
		"metadata", "METADATA.", "metadata.tencentyun.com", "Metadata.TencentYun.Com.",
		"token.metadata.tencentyun.com", "metadata.google.internal", "metadata.goog",
	} {
		if unsafe.DomainAllowed(host, 80, now) {
			t.Errorf("metadata host %q was allowed by an unvalidated policy", host)
		}
		if !IsMetadataHost(host) {
			t.Errorf("IsMetadataHost(%q) = false", host)
		}
	}
	if IsMetadataHost("api.tencentyun.com") || IsMetadataHost("example-metadata.com") {
		t.Fatal("ordinary domains must not be classified as metadata")
	}
}

func TestBroadWildcardsExcludeMetadataHosts(t *testing.T) {
	p := Policy{Rules: []Rule{
		{Domain: "*.com", Action: ActionAllow},
		{Domain: "*.internal", Action: ActionAllow},
		{Domain: "*.goog", Action: ActionAllow},
	}}
	if err := p.Validate(); err != nil {
		t.Fatalf("broad wildcards must validate: %v", err)
	}
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"api.tencentyun.com", true},
		{"registry.npmjs.com", true},
		{"metadata.tencentyun.com", false},
		{"Token.Metadata.TencentYun.Com.", false},
		{"svc.google.internal", true},
		{"metadata.google.internal", false},
		{"instance-data.ec2.internal", false},
		{"storage.goog", true},
		{"metadata.goog", false},
	} {
		for _, port := range []uint16{0, 443} {
			if got := p.DomainAllowed(tc.host, port, now); got != tc.want {
				t.Errorf("DomainAllowed(%q, %d) = %v, want %v", tc.host, port, got, tc.want)
			}
		}
	}
}

func TestTransitionPrefixPrivateHelpers(t *testing.T) {
	for _, tc := range []struct {
		cidr        string
		wantOverlap bool
		wantWithin  bool
	}{
		{"64:ff9b::/96", true, false},
		{"64:ff9b::/64", true, false},
		{"64:ff9b::0a00:0000/104", true, false},
		{"64:ff9b::0808:0808/128", false, false},
		{"64:ff9b:1::/48", true, false},
		{"64:ff9b:1::0a00:0000/104", true, false},
		{"64:ff9b:1:0a00:0000:0100:0808:0808/128", true, false},
		{"64:ff9b:1:0808:0008:0800::/128", false, false},
		{"64:ff9b:1::0808:0808/128", false, false},
		{"2002::/16", true, false},
		{"2002:0a00::/24", true, false},
		{"2002:0808:0808::/48", false, false},
		{"::/96", true, false},
		{"::10.0.0.0/104", true, false},
		{"::8.8.8.8/128", false, false},
		{"::ffff:10.0.0.0/104", true, true},
	} {
		p := netip.MustParsePrefix(tc.cidr)
		if got := OverlapsPrivate(p); got != tc.wantOverlap {
			t.Errorf("OverlapsPrivate(%s) = %v, want %v", tc.cidr, got, tc.wantOverlap)
		}
		if got := WithinPrivate(p); got != tc.wantWithin {
			t.Errorf("WithinPrivate(%s) = %v, want %v", tc.cidr, got, tc.wantWithin)
		}
	}
}

func TestIsMetadataAndAddressAllowedTransitionAndZone(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, raw := range []string{
		"169.254.169.254",
		"192.0.0.192",
		"fd00:ec2::254%eth0",
		"64:ff9b::a9fe:a9fe",
		"64:ff9b::c000:00c0",
		"64:ff9b:1:a9fe:00a9:fe00:0808:0808",
		"64:ff9b:1:00a9:00fe:a9fe:0808:0808",
		"2002:c000:00c0::1",
	} {
		addr := netip.MustParseAddr(raw)
		if !IsMetadata(addr) {
			t.Errorf("IsMetadata(%s) = false, want true", raw)
		}
		if (Policy{}).AddressAllowed(addr, 80, true, now) {
			t.Errorf("AddressAllowed(%s, viaDomain=true) = true, want false", raw)
		}
	}
	p := Policy{Rules: []Rule{
		{CIDR: netip.MustParsePrefix("2001:db8::/32"), Action: ActionDeny, Ports: []uint16{443}},
	}}
	if p.AddressAllowed(netip.MustParseAddr("2001:db8::1%eth0"), 443, true, now) {
		t.Fatal("zoned IPv6 address bypassed explicit ActionDeny CIDR rule")
	}
}
