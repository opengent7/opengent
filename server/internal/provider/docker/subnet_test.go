package docker

import (
	"net/netip"
	"testing"
)

func TestSubnetCandidates(t *testing.T) {
	pool := netip.MustParsePrefix("10.213.0.0/16")
	for _, bits := range []int{tenantSubnetBits, instanceSubnetBits} {
		a := subnetCandidates(pool, "tnt_a", bits)
		if len(a) != 256 {
			t.Fatalf("/%d candidates: %d", bits, len(a))
		}
		seen := map[netip.Prefix]bool{}
		for _, p := range a {
			if p.Bits() != bits || p.Masked() != p || !pool.Contains(p.Addr()) || seen[p] {
				t.Fatalf("bad candidate %v", p)
			}
			seen[p] = true
		}
		// 同一 key 的起点稳定。
		if b := subnetCandidates(pool, "tnt_a", bits); b[0] != a[0] {
			t.Fatal("start subnet must be deterministic per key")
		}
	}
	// 小地址池环绕且不越界。
	small := subnetCandidates(netip.MustParsePrefix("10.9.4.0/23"), "tnt_x", 24)
	if len(small) != 2 || small[0] == small[1] {
		t.Fatalf("small pool: %v", small)
	}
	if subnetCandidates(netip.Prefix{}, "t", 24) != nil || subnetCandidates(netip.MustParsePrefix("10.0.0.0/25"), "t", 24) != nil {
		t.Fatal("empty or too small pools yield no candidates")
	}
}

func TestHostAddr(t *testing.T) {
	subnet := netip.MustParsePrefix("10.213.7.32/28")
	if got := hostAddr(subnet, egressHost); got != netip.MustParseAddr("10.213.7.46") {
		t.Fatalf("proxy address: %v", got)
	}
	if got := hostAddr(subnet, 1); got != netip.MustParseAddr("10.213.7.33") {
		t.Fatalf("gateway: %v", got)
	}
}
