package docker

import (
	"net/netip"
	"testing"
)

func TestSubnetCandidates(t *testing.T) {
	pool := netip.MustParsePrefix("10.213.0.0/16")
	a := subnetCandidates(pool, "tnt_a")
	if len(a) != 64 {
		t.Fatalf("candidates: %d", len(a))
	}
	seen := map[netip.Prefix]bool{}
	for _, p := range a {
		if p.Bits() != 24 || !pool.Contains(p.Addr()) || seen[p] {
			t.Fatalf("bad candidate %v", p)
		}
		seen[p] = true
	}
	// 同一租户的起点稳定。
	if b := subnetCandidates(pool, "tnt_a"); b[0] != a[0] {
		t.Fatal("start subnet must be deterministic per tenant")
	}
	// 小地址池环绕且不越界。
	small := subnetCandidates(netip.MustParsePrefix("10.9.4.0/23"), "tnt_x")
	if len(small) != 2 || small[0] == small[1] {
		t.Fatalf("small pool: %v", small)
	}
	if subnetCandidates(netip.Prefix{}, "t") != nil || subnetCandidates(netip.MustParsePrefix("10.0.0.0/25"), "t") != nil {
		t.Fatal("empty or too small pools yield no candidates")
	}
}
