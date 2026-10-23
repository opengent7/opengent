package relay

import (
	"net/netip"
	"testing"
	"time"
)

func TestAdmissionCIDR(t *testing.T) {
	a := newAdmission([]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, 100, 100, 100, 100)
	now := time.Now()
	if _, r := a.admit(netip.MustParseAddr("198.51.100.1"), now); r != resultCIDRDenied {
		t.Fatalf("outside allow_cidrs: %q", r)
	}
	if _, r := a.admit(netip.Addr{}, now); r != resultCIDRDenied {
		t.Fatalf("unknown source: %q", r)
	}
	release, r := a.admit(netip.MustParseAddr("203.0.113.9"), now)
	if r != "" {
		t.Fatalf("inside allow_cidrs: %q", r)
	}
	release()
	release() // 重复释放是安全的
	if a.total != 0 {
		t.Fatalf("total %d", a.total)
	}
}

func TestAdmissionPerIPRate(t *testing.T) {
	a := newAdmission(nil, 10, 3, 100, 100)
	ip := netip.MustParseAddr("198.51.100.1")
	now := time.Now()
	for i := range 3 {
		release, r := a.admit(ip, now)
		if r != "" {
			t.Fatalf("burst %d: %q", i, r)
		}
		release()
	}
	if _, r := a.admit(ip, now); r != resultRateLimited {
		t.Fatalf("over burst: %q", r)
	}
	// 其他来源不受影响。
	if release, r := a.admit(netip.MustParseAddr("198.51.100.2"), now); r != "" {
		t.Fatalf("other source: %q", r)
	} else {
		release()
	}
	// 令牌按速率回补：10/s，100ms 后可再建一条。
	if release, r := a.admit(ip, now.Add(110*time.Millisecond)); r != "" {
		t.Fatalf("after refill: %q", r)
	} else {
		release()
	}
}

func TestAdmissionConcurrency(t *testing.T) {
	a := newAdmission(nil, 1000, 1000, 2, 3)
	now := time.Now()
	ip1, ip2 := netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("198.51.100.2")
	r1, _ := a.admit(ip1, now)
	_, _ = a.admit(ip1, now)
	if _, r := a.admit(ip1, now); r != resultRateLimited {
		t.Fatalf("per-IP concurrent: %q", r)
	}
	_, _ = a.admit(ip2, now)
	if _, r := a.admit(ip2, now); r != resultRateLimited {
		t.Fatalf("global concurrent: %q", r)
	}
	r1()
	if release, r := a.admit(ip2, now); r != "" {
		t.Fatalf("after release: %q", r)
	} else {
		release()
	}
}

func TestAdmissionIPv6GroupsBy64AndSweeps(t *testing.T) {
	a := newAdmission(nil, 1000, 1000, 1, 100)
	now := time.Now()
	release, r := a.admit(netip.MustParseAddr("2001:db8:1:2::1"), now)
	if r != "" {
		t.Fatal(r)
	}
	if _, r := a.admit(netip.MustParseAddr("2001:db8:1:2::ffff"), now); r != resultRateLimited {
		t.Fatalf("same /64 must share the per-IP limit: %q", r)
	}
	if rel, r := a.admit(netip.MustParseAddr("2001:db8:1:3::1"), now); r != "" {
		t.Fatalf("another /64: %q", r)
	} else {
		rel()
	}
	// IPv4 映射地址按 IPv4 计。
	if sourceKey(netip.MustParseAddr("::ffff:198.51.100.1")) != netip.MustParseAddr("198.51.100.1") {
		t.Fatal("IPv4-mapped addresses must count as IPv4")
	}
	a.sweep(now.Add(2 * sourceIdle))
	if len(a.sources) != 1 {
		t.Fatalf("sweep must keep sources with active connections only: %d", len(a.sources))
	}
	release()
	a.sweep(now.Add(2 * sourceIdle))
	if len(a.sources) != 0 {
		t.Fatalf("idle sources must be swept: %d", len(a.sources))
	}
}
