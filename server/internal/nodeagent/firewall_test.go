package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func TestRenderNftables(t *testing.T) {
	pool := netip.MustParsePrefix("10.213.0.0/16")
	pairs := []Pair{
		{Instance: netip.MustParseAddr("10.213.4.2"), Proxy: netip.MustParseAddr("10.213.4.14"), InstanceID: "ins_4", TenantID: "tnt_1"},
		{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14"), InstanceID: "ins_1", TenantID: "tnt_1"},
		{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14"), InstanceID: "ins_1", TenantID: "tnt_1"},
		{Instance: netip.MustParseAddr("fd00::2"), Proxy: netip.MustParseAddr("fd00::14")},
	}
	got := RenderNftables(pool, pairs)
	for _, want := range []string{
		"table inet opengent\ndelete table inet opengent\ntable inet opengent {",
		"elements = { 10.213.1.2 . 10.213.1.14, 10.213.4.2 . 10.213.4.14 }",
		"ip saddr . ip daddr @instance_proxy accept",
		"set blocked_0ad50102 {",
		"type ipv4_addr . inet_service",
		"flags dynamic,timeout",
		"meta l4proto { tcp, udp } ip saddr 10.213.1.2 update @blocked_0ad50102 { ip daddr . th dport timeout 1h counter } drop",
		"ip saddr 10.213.1.2 update @blocked_0ad50102 { ip daddr . 0 timeout 1h counter } drop",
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

func TestHostFirewallProtectsConfiguredAndExistingPools(t *testing.T) {
	var script string
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Pools: []netip.Prefix{
			netip.MustParsePrefix("10.214.0.0/28"),
			netip.MustParsePrefix("10.213.0.0/16"),
		},
		Run: func(_ context.Context, got string) error {
			script = got
			return nil
		},
	}
	if err := f.Apply(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ip saddr { 10.213.0.0/16, 10.214.0.0/28 } counter drop",
		"ip daddr { 10.213.0.0/16, 10.214.0.0/28 } counter drop",
		"ip saddr { 10.213.0.0/16, 10.214.0.0/28 } ct state established,related accept",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("missing %q in:\n%s", want, script)
		}
	}
}

func TestFirewallPoolsCollapseNestedPrefixes(t *testing.T) {
	prefixes := func(ss ...string) []netip.Prefix {
		out := make([]netip.Prefix, len(ss))
		for i, s := range ss {
			out[i] = netip.MustParsePrefix(s)
		}
		return out
	}
	tests := []struct {
		name     string
		primary  string
		existing []string
		want     []string
	}{
		{
			name: "primary covers old subnets", primary: "10.213.0.0/16",
			existing: []string{"10.213.4.0/28", "10.213.0.0/16", "10.214.0.0/28"},
			want:     []string{"10.213.0.0/16", "10.214.0.0/28"},
		},
		{
			name: "old pool covers narrowed primary", primary: "10.213.0.0/20",
			existing: []string{"10.213.0.0/16", "10.213.0.16/28"},
			want:     []string{"10.213.0.0/16"},
		},
		{
			name: "same address different size", primary: "10.213.0.0/28",
			existing: []string{"10.213.0.0/24"},
			want:     []string{"10.213.0.0/24"},
		},
		{
			name: "unmasked input", primary: "10.213.1.5/16",
			existing: []string{"10.213.9.9/28"},
			want:     []string{"10.213.0.0/16"},
		},
		{
			name: "disjoint kept", primary: "10.213.0.0/24",
			existing: []string{"10.213.1.0/28", "10.212.255.240/28"},
			want:     []string{"10.212.255.240/28", "10.213.0.0/24", "10.213.1.0/28"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := firewallPools(netip.MustParsePrefix(tt.primary), prefixes(tt.existing...))
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(got) != fmt.Sprint(prefixes(tt.want...)) {
				t.Fatalf("firewallPools() = %v, want %v", got, tt.want)
			}
		})
	}
	if _, err := firewallPools(netip.Prefix{}, nil); err == nil {
		t.Fatal("empty pools accepted")
	}
	if _, err := firewallPools(netip.MustParsePrefix("fd00::/64"), nil); err == nil {
		t.Fatal("IPv6 pool accepted")
	}
}

func TestHostFirewallBlocked(t *testing.T) {
	packets := uint64(3)
	f := &HostFirewall{
		Pool:  netip.MustParsePrefix("10.213.0.0/16"),
		Run:   func(context.Context, string) error { return nil },
		Check: func(context.Context) error { return nil },
		ReadCounters: func(context.Context) ([]byte, error) {
			return []byte(`{"nftables":[{"set":{"family":"inet","name":"blocked_0ad50102","table":"opengent",` +
				`"elem":[{"elem":{"val":{"concat":["10.213.1.1",8080]},"counter":{"packets":` + fmt.Sprint(packets) +
				`,"bytes":180}}}]}}]}`), nil
		},
	}
	pair := Pair{
		Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14"),
		InstanceID: "ins_1", TenantID: "tnt_1",
	}
	if err := f.Apply(context.Background(), []Pair{pair}); err != nil {
		t.Fatal(err)
	}
	lines, err := f.blocked(context.Background())
	if err != nil || len(lines) != 1 || lines[0].InstanceID != "ins_1" || lines[0].Addr != "10.213.1.1" ||
		lines[0].Port != 8080 || lines[0].Count != 3 {
		t.Fatalf("first read: %+v %v", lines, err)
	}
	packets = 5
	lines, err = f.blocked(context.Background())
	if err != nil || len(lines) != 1 || lines[0].Count != 2 {
		t.Fatalf("delta read: %+v %v", lines, err)
	}
}

func TestHostFirewallApplyOnlyOnChange(t *testing.T) {
	var runs int
	fail := false
	f := &HostFirewall{Pool: netip.MustParsePrefix("10.213.0.0/16"), Check: func(context.Context) error { return nil }, Run: func(context.Context, string) error {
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

func TestHostFirewallRestoresFlushedRules(t *testing.T) {
	pair := Pair{
		Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14"),
		InstanceID: "ins_1", TenantID: "tnt_1",
	}
	var (
		runs int
		raw  []byte
	)
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			runs++
			raw = healthyNftJSON(counterName(pair.Instance), nil)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) { return raw, nil },
	}
	ctx := context.Background()
	if err := f.Apply(ctx, []Pair{pair}); err != nil {
		t.Fatal(err)
	}
	raw = []byte(`{"nftables":[{"table":{"family":"inet","name":"opengent"}}]}`)
	if err := f.Apply(ctx, []Pair{pair}); err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Fatalf("same-policy Apply after flush ran nft %d times, want 2", runs)
	}
	raw = []byte(`{"nftables":[{"table":{"family":"inet","name":"opengent"}}]}`)
	if _, err := f.blocked(ctx); err != nil {
		t.Fatal(err)
	}
	if runs != 3 {
		t.Fatalf("collector health check after flush ran nft %d times, want 3", runs)
	}
}

func TestHostFirewallEnsureReturnsRestoreFailure(t *testing.T) {
	var (
		runs int
		raw  []byte
		fail bool
	)
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			runs++
			if fail {
				return errors.New("nft permission denied")
			}
			raw = healthyNftJSON("", nil)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) { return raw, nil },
	}
	ctx := context.Background()
	if err := f.Apply(ctx, nil); err != nil {
		t.Fatal(err)
	}
	raw = []byte(`{"nftables":[]}`)
	fail = true
	err := f.Ensure(ctx)
	if err == nil || !strings.Contains(err.Error(), "restore nftables rules") || runs != 2 {
		t.Fatalf("Ensure after rule loss = %v, runs=%d", err, runs)
	}
}

func TestHostFirewallIPReuseUpdatesOwnership(t *testing.T) {
	addr := netip.MustParseAddr("10.213.1.2")
	proxy := netip.MustParseAddr("10.213.1.14")
	oldPair := Pair{Instance: addr, Proxy: proxy, InstanceID: "ins_old", TenantID: "tnt_old"}
	newPair := Pair{Instance: addr, Proxy: proxy, InstanceID: "ins_new", TenantID: "tnt_new"}
	name := counterName(addr)
	var (
		runs int
		raw  []byte
	)
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			runs++
			raw = healthyNftJSON(name, nil)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) { return raw, nil },
	}
	ctx := context.Background()
	if err := f.Apply(ctx, []Pair{oldPair}); err != nil {
		t.Fatal(err)
	}
	raw = healthyNftJSON(name, &nftTestElement{Addr: "1.1.1.1", Port: 443, Packets: 2})
	if err := f.Apply(ctx, []Pair{newPair}); err != nil {
		t.Fatal(err)
	}
	if runs != 2 || f.counters[name].InstanceID != "ins_new" || f.counters[name].TenantID != "tnt_new" {
		t.Fatalf("ownership was not reapplied: runs=%d pair=%+v", runs, f.counters[name])
	}
	lines, err := f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].InstanceID != "ins_old" || lines[0].TenantID != "tnt_old" || lines[0].Count != 2 {
		t.Fatalf("old counter was attributed after IP reuse: lines=%+v err=%v", lines, err)
	}
	raw = healthyNftJSON(name, &nftTestElement{Addr: "8.8.8.8", Port: 53, Packets: 1})
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].InstanceID != "ins_new" || lines[0].TenantID != "tnt_new" {
		t.Fatalf("new counter ownership: lines=%+v err=%v", lines, err)
	}
}

type nftTestElement struct {
	Addr    string
	Port    uint32
	Packets uint64
}

func healthyNftJSON(counter string, elem *nftTestElement) []byte {
	items := []any{
		map[string]any{"set": map[string]any{"name": "instance_proxy"}},
		map[string]any{"set": map[string]any{"name": counter}},
		map[string]any{"chain": map[string]any{"name": "forward"}},
		map[string]any{"chain": map[string]any{"name": "input"}},
	}
	if elem != nil {
		element := map[string]any{"elem": map[string]any{
			"val": map[string]any{"concat": []any{elem.Addr, elem.Port}}, "counter": map[string]any{"packets": elem.Packets},
		}}
		items[1] = map[string]any{"set": map[string]any{"name": counter, "elem": []any{element}}}
	}
	for range 6 {
		items = append(items, map[string]any{"rule": map[string]any{"chain": "forward"}})
	}
	for range 4 {
		items = append(items, map[string]any{"rule": map[string]any{"chain": "input"}})
	}
	raw, _ := json.Marshal(map[string]any{"nftables": items})
	return raw
}

func TestHostFirewallRemoveIsIdempotentAndResetsState(t *testing.T) {
	var scripts []string
	f := &HostFirewall{Pool: netip.MustParsePrefix("10.213.0.0/16"), Check: func(context.Context) error { return nil }, Run: func(_ context.Context, script string) error {
		scripts = append(scripts, script)
		return nil
	}}
	ctx := context.Background()
	if err := f.Apply(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	// 先声明再删除：表不存在时同样成功。
	if got := scripts[len(scripts)-1]; got != "add table inet opengent\ndelete table inet opengent\n" {
		t.Fatalf("remove script = %q", got)
	}
	// 删除后不再视为已初始化；之后的 Apply 会重新安装规则。
	if err := f.Ensure(ctx); err == nil {
		t.Fatal("Ensure after Remove must report an uninitialized firewall")
	}
	if err := f.Apply(ctx, nil); err != nil || len(scripts) != 3 {
		t.Fatalf("apply after remove: err=%v runs=%d", err, len(scripts))
	}
	if err := (&HostFirewall{Table: "bad name"}).Remove(ctx); err == nil {
		t.Fatal("invalid table names must be rejected")
	}
}
