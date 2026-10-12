package nodeagent

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestRenderNftables(t *testing.T) {
	pool := netip.MustParsePrefix("10.213.0.0/16")
	pairs := []Pair{
		{Instance: netip.MustParseAddr("10.213.4.2"), Proxy: netip.MustParseAddr("10.213.4.14")},
		{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14")},
		{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14")},
		{Instance: netip.MustParseAddr("fd00::2"), Proxy: netip.MustParseAddr("fd00::14")},
	}
	got := RenderNftables(pool, pairs)
	for _, want := range []string{
		"table inet opengent\ndelete table inet opengent\ntable inet opengent {",
		"elements = { 10.213.1.2 . 10.213.1.14, 10.213.4.2 . 10.213.4.14 }",
		"ip saddr . ip daddr @instance_proxy accept",
		"ip saddr 10.213.0.0/16 counter drop",
		"ip daddr 10.213.0.0/16 counter drop",
		"ip saddr 10.213.0.0/16 ct state established,related accept",
		"priority filter - 10",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "fd00") {
		t.Fatal("IPv6 pairs must be skipped")
	}
	// 没有放行对时不能出现空的 elements（nft 语法错误）。
	if empty := RenderNftables(pool, nil); strings.Contains(empty, "elements") {
		t.Fatalf("empty set rendered elements:\n%s", empty)
	}
}

func TestHostFirewallApplyOnlyOnChange(t *testing.T) {
	var runs int
	fail := false
	f := &HostFirewall{Pool: netip.MustParsePrefix("10.213.0.0/16"), Run: func(context.Context, string) error {
		runs++
		if fail {
			return errors.New("nft failed")
		}
		return nil
	}}
	pairs := []Pair{{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14")}}
	ctx := context.Background()
	for range 2 {
		if err := f.Apply(ctx, pairs); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 1 {
		t.Fatalf("unchanged rules applied %d times", runs)
	}
	// 失败后不记为已应用，下次重试。
	fail = true
	if err := f.Apply(ctx, nil); err == nil {
		t.Fatal("expected error")
	}
	fail = false
	if err := f.Apply(ctx, nil); err != nil || runs != 3 {
		t.Fatalf("retry after failure: err=%v runs=%d", err, runs)
	}
}
