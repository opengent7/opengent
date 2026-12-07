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
		{"api.github.com", 443, false}, // 精确规则不匹配子域名
		{"raw.githubusercontent.com", 443, true},
		{"a.b.githubusercontent.com", 443, true},
		{"githubusercontent.com", 443, false}, // 通配不匹配自身
		{"registry.npmjs.org", 443, true},
		{"registry.npmjs.org", 80, false},
		{"registry.npmjs.org", 0, true}, // DNS 阶段不看端口
		{"api.example.com", 443, true},
		{"evil.example.com", 443, false}, // 拒绝优先
		{"old.test", 443, false},         // 已过期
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
		{"140.82.112.3", 443, true, true},    // 域名已放行的公网地址
		{"140.82.112.3", 443, false, false},  // 直连 IP 需要 CIDR 规则
		{"10.20.1.5", 22, false, true},       // 私有地址被 CIDR 规则显式放行
		{"10.20.1.5", 443, false, false},     // 端口不在规则中
		{"10.20.1.5", 443, true, false},      // 域名解析到私有地址：没有覆盖该端口的显式规则，拒绝
		{"10.30.1.5", 443, true, false},      // 域名解析到私有地址（DNS 重绑定）
		{"127.0.0.1", 443, true, false},      // 回环
		{"169.254.169.254", 80, true, false}, // 元数据永不放行
		{"169.254.0.23", 80, true, false},    // 腾讯云元数据永不放行
		{"192.0.0.192", 80, true, false},     // Oracle Classic 元数据不是私网地址，但仍永久拒绝
		{"100.100.100.200", 80, true, false},
		{"fd20:ce::254", 80, true, false},
		{"203.0.113.9", 5432, false, true},
		{"198.51.100.7", 443, true, false}, // 拒绝规则优先于域名放行
		{"::ffff:169.254.169.254", 80, true, false},
		{"::ffff:192.0.0.192", 80, true, false},
	} {
		if got := p.AddressAllowed(netip.MustParseAddr(tc.addr), tc.port, tc.viaDomain, now); got != tc.want {
			t.Errorf("AddressAllowed(%s, %d, %v) = %v, want %v", tc.addr, tc.port, tc.viaDomain, got, tc.want)
		}
	}
	// 即使有覆盖元数据地址的允许规则（未经校验），元数据地址仍然拒绝。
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
		{"enroll.corp.test", "10.43.0.10", 443, false},          // 不是平台端点的端口
		{"tenant.corp.test", "10.43.0.10", 8443, false},         // 普通规则：私有地址仍拒绝
		{"enroll.corp.test", "10.66.1.1", 8443, false},          // 拒绝规则优先
		{"enroll.corp.test", "127.0.0.1", 8443, false},          // 回环
		{"enroll.corp.test", "::1", 8443, false},                // IPv6 回环
		{"enroll.corp.test", "64:ff9b::7f00:1", 8443, false},    // NAT64 内嵌回环
		{"enroll.corp.test", "64:ff9b:1::7f00:1", 8443, false},  // 本地 NAT64 内嵌回环
		{"enroll.corp.test", "::7f00:1", 8443, false},           // IPv4 兼容内嵌回环
		{"enroll.corp.test", "2002:7f00:1::1", 8443, false},     // 6to4 内嵌回环
		{"enroll.corp.test", "64:ff9b::0a00:0001", 8443, true},  // NAT64 内嵌 RFC 1918
		{"enroll.corp.test", "169.254.169.254", 8443, false},    // 元数据
		{"enroll.corp.test", "64:ff9b::a9fe:a9fe", 8443, false}, // NAT64 内嵌元数据
		{"enroll.corp.test", "169.254.10.1", 8443, false},       // 链路本地
		{"enroll.corp.test", "0.0.188.7", 8443, false},          // 0.0.0.0/8
		{"enroll.corp.test", "224.0.0.251", 8443, false},        // 组播
		{"enroll.corp.test", "140.82.112.3", 8443, false},       // 公网地址交给 AddressAllowed
		{"old.corp.test", "10.43.0.10", 8443, false},            // 过期规则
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
		{"64:ff9b::/96", true, false},                           // covers all IPv4 including private
		{"64:ff9b::/64", true, false},                           // broader than NAT64
		{"64:ff9b::0a00:0000/104", true, false},                 // NAT64 10.0.0.0/8 (not covered by platform redLineDeny)
		{"64:ff9b::0808:0808/128", false, false},                // NAT64 8.8.8.8
		{"64:ff9b:1::/48", true, false},                         // local NAT64 covers all IPv4
		{"64:ff9b:1::0a00:0000/104", true, false},               // local NAT64 /96 10.0.0.0/8
		{"64:ff9b:1:0a00:0000:0100:0808:0808/128", true, false}, // local NAT64 /48 10.0.0.1 with public /96 tail
		{"64:ff9b:1:0808:0008:0800::/128", false, false},        // local NAT64 /48 8.8.8.8 with zero suffix
		{"64:ff9b:1::0808:0808/128", false, false},              // local NAT64 /96 8.8.8.8
		{"2002::/16", true, false},                              // 6to4 covers all IPv4
		{"2002:0a00::/24", true, false},                         // 6to4 10.0.0.0/8
		{"2002:0808:0808::/48", false, false},                   // 6to4 8.8.8.8
		{"::/96", true, false},                                  // v4-compatible covers all IPv4
		{"::10.0.0.0/104", true, false},                         // v4-compatible 10.0.0.0/8
		{"::8.8.8.8/128", false, false},                         // v4-compatible 8.8.8.8
		{"::ffff:10.0.0.0/104", true, true},                     // IPv4-mapped 10.0.0.0/8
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
	// Zoned IPv6 address must still honor explicit CIDR deny rules.
	p := Policy{Rules: []Rule{
		{CIDR: netip.MustParsePrefix("2001:db8::/32"), Action: ActionDeny, Ports: []uint16{443}},
	}}
	if p.AddressAllowed(netip.MustParseAddr("2001:db8::1%eth0"), 443, true, now) {
		t.Fatal("zoned IPv6 address bypassed explicit ActionDeny CIDR rule")
	}
}
