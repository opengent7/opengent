package egress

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
		{Domain: "enroll.corp.test", Action: ActionAllow, Ports: []uint16{8443}, Platform: true},
	}}
}

func TestTableLookup(t *testing.T) {
	ip := netip.MustParseAddr("172.30.0.5")
	tbl, err := NewTable(PolicyFile{
		Instances: []Client{{IP: ip, InstanceID: "ins_1", TenantID: "tnt_1", ProjectID: "prj_1", Policy: "prj_1"}},
		Policies:  map[string]Policy{"prj_1": testPolicy()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, _, ok := tbl.Lookup(ip); !ok || c.InstanceID != "ins_1" {
		t.Fatalf("lookup: %+v %v", c, ok)
	}
	if _, _, ok := tbl.Lookup(netip.MustParseAddr("172.30.0.6")); ok {
		t.Fatal("unknown client must not be found")
	}
	if _, err := NewTable(PolicyFile{Instances: []Client{{IP: ip, Policy: "missing"}}}); err == nil {
		t.Fatal("unknown policy must be rejected")
	}
	bad := PolicyFile{Policies: map[string]Policy{"p": {Rules: []Rule{{CIDR: netip.MustParsePrefix("169.254.169.254/32"), Action: ActionAllow}}}}}
	if _, err := NewTable(bad); err == nil {
		t.Fatal("a policy allowing the metadata address must be rejected")
	}
}

func TestLocalAddrFor(t *testing.T) {
	addrs := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("10.213.4.254/24"),
		netip.MustParsePrefix("10.213.9.254/24"), netip.MustParsePrefix("fd00::1/64"),
	}
	if got := LocalAddrFor(netip.MustParseAddr("10.213.9.7"), addrs); got != netip.MustParseAddr("10.213.9.254") {
		t.Fatalf("got %v", got)
	}
	if got := LocalAddrFor(netip.MustParseAddr("192.0.2.1"), addrs); got.IsValid() {
		t.Fatalf("unknown network must not answer: %v", got)
	}
}
