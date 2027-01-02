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
	got := renderNftablesPools([]netip.Prefix{pool.Masked()}, pairs, "opengent")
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
	if empty := renderNftablesPools([]netip.Prefix{pool.Masked()}, nil, "opengent"); strings.Contains(empty, "elements") {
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
	if got := scripts[len(scripts)-1]; got != "add table inet opengent\ndelete table inet opengent\n" {
		t.Fatalf("remove script = %q", got)
	}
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

func makeHealthDoc(sets []string, chains []string, forwardRules, inputRules int) []byte {
	capHint := len(sets) + len(chains) + forwardRules + inputRules
	items := make([]any, 0, capHint)
	for _, s := range sets {
		items = append(items, map[string]any{"set": map[string]any{"name": s}})
	}
	for _, c := range chains {
		items = append(items, map[string]any{"chain": map[string]any{"name": c}})
	}
	for range forwardRules {
		items = append(items, map[string]any{"rule": map[string]any{"chain": "forward"}})
	}
	for range inputRules {
		items = append(items, map[string]any{"rule": map[string]any{"chain": "input"}})
	}
	raw, _ := json.Marshal(map[string]any{"nftables": items})
	return raw
}

func TestValidateNftHealthMatrix(t *testing.T) {
	p1 := Pair{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.3"), InstanceID: "ins_1", TenantID: "tnt_1"}
	p2 := Pair{Instance: netip.MustParseAddr("10.213.1.6"), Proxy: netip.MustParseAddr("10.213.1.7"), InstanceID: "ins_2", TenantID: "tnt_1"}
	c1 := counterName(p1.Instance)
	c2 := counterName(p2.Instance)
	oneCounter := map[string]Pair{c1: p1}
	twoCounters := map[string]Pair{c1: p1, c2: p2}

	tests := []struct {
		name     string
		raw      []byte
		counters map[string]Pair
		wantErr  string
	}{
		{
			name:     "valid_empty_counters",
			raw:      makeHealthDoc([]string{"instance_proxy"}, []string{"forward", "input"}, 4, 2),
			counters: nil,
		},
		{
			name:     "valid_two_counters",
			raw:      makeHealthDoc([]string{"instance_proxy", c1, c2}, []string{"forward", "input"}, 8, 6),
			counters: twoCounters,
		},
		{
			name:     "bad_json",
			raw:      []byte(`{"nftables":[`),
			counters: oneCounter,
			wantErr:  "decode nftables health",
		},
		{
			name:     "empty_table",
			raw:      []byte(`{"nftables":[]}`),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "missing_instance_proxy",
			raw:      makeHealthDoc([]string{c1}, []string{"forward", "input"}, 6, 4),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "missing_forward_chain",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"input"}, 6, 4),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "missing_input_chain",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward"}, 6, 4),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "missing_counter_set",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 8, 6),
			counters: twoCounters,
			wantErr:  "missing set " + c2,
		},
		{
			name:     "duplicate_counter_set_cannot_mask_missing_set",
			raw:      makeHealthDoc([]string{"instance_proxy", c1, c1}, []string{"forward", "input"}, 8, 6),
			counters: twoCounters,
			wantErr:  "missing set " + c2,
		},
		{
			name:     "missing_forward_rule",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 5, 4),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "extra_forward_rule",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 7, 4),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "missing_input_rule",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 6, 3),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
		{
			name:     "extra_input_rule",
			raw:      makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 6, 5),
			counters: oneCounter,
			wantErr:  "missing chains, sets, or rules",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNftHealth(tt.raw, tt.counters)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateNftHealth() unexpected err: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateNftHealth() err = %v, want substring %q", err, tt.wantErr)
			}

			var doc nftTableDump
			decodeErr := json.Unmarshal(tt.raw, &doc)
			var tableErr error
			if decodeErr != nil {
				tableErr = fmt.Errorf("decode nftables health: %w", decodeErr)
			} else {
				tableErr = validateNftTableDump(&doc, tt.counters)
			}
			if tt.wantErr == "" {
				if tableErr != nil {
					t.Fatalf("validateNftTableDump() unexpected err: %v", tableErr)
				}
			} else if tableErr == nil || !strings.Contains(tableErr.Error(), tt.wantErr) {
				t.Fatalf("validateNftTableDump() err = %v, want substring %q", tableErr, tt.wantErr)
			}
		})
	}
}

func TestNftConcatAndCounterUnmarshalMatrix(t *testing.T) {
	concatTests := []struct {
		name      string
		raw       string
		wantValid bool
		wantAddr  string
		wantPort  uint16
	}{
		{name: "ipv4_standard", raw: `["10.213.1.1", 8080]`, wantValid: true, wantAddr: "10.213.1.1", wantPort: 8080},
		{name: "ipv4_port_zero", raw: `["1.1.1.1", 0]`, wantValid: true, wantAddr: "1.1.1.1", wantPort: 0},
		{name: "ipv4_port_max", raw: `["198.51.100.255", 65535]`, wantValid: true, wantAddr: "198.51.100.255", wantPort: 65535},
		{name: "ipv6_standard", raw: `["2001:db8::1", 443]`, wantValid: true, wantAddr: "2001:db8::1", wantPort: 443},
		{name: "ipv6_loopback", raw: `["::1", 53]`, wantValid: true, wantAddr: "::1", wantPort: 53},
		{name: "whitespace_heavy", raw: " [ \n\t \"10.0.0.1\" \t , \n 443 \r\n ] ", wantValid: true, wantAddr: "10.0.0.1", wantPort: 443},
		{name: "escaped_ipv4", raw: `["\u00310.0.0.1", 80]`, wantValid: true, wantAddr: "10.0.0.1", wantPort: 80},
		{name: "port_overflow_65536", raw: `["10.0.0.1", 65536]`, wantValid: false},
		{name: "port_overflow_huge", raw: `["10.0.0.1", 99999999999999999999]`, wantValid: false},
		{name: "port_negative", raw: `["10.0.0.1", -1]`, wantValid: false},
		{name: "port_float", raw: `["10.0.0.1", 443.0]`, wantValid: false},
		{name: "port_exponent", raw: `["10.0.0.1", 1e2]`, wantValid: false},
		{name: "port_string", raw: `["10.0.0.1", "443"]`, wantValid: false},
		{name: "port_null", raw: `["10.0.0.1", null]`, wantValid: false},
		{name: "invalid_ip_text", raw: `["not-an-ip", 80]`, wantValid: false},
		{name: "invalid_ip_octet", raw: `["256.1.1.1", 80]`, wantValid: false},
		{name: "invalid_ip_leading_zero", raw: `["01.0.0.1", 80]`, wantValid: false},
		{name: "invalid_ip_short", raw: `["10.0.0", 80]`, wantValid: false},
		{name: "empty_ip", raw: `["", 80]`, wantValid: false},
		{name: "arity_0", raw: `[]`, wantValid: false},
		{name: "arity_1", raw: `["10.0.0.1"]`, wantValid: false},
		{name: "arity_3", raw: `["10.0.0.1", 80, 90]`, wantValid: false},
		{name: "non_array_null", raw: `null`, wantValid: false},
		{name: "non_array_obj", raw: `{}`, wantValid: false},
		{name: "non_string_first", raw: `[123, 80]`, wantValid: false},
	}
	for _, tt := range concatTests {
		t.Run("concat/"+tt.name, func(t *testing.T) {
			var got nftConcatAddrPort
			if err := json.Unmarshal([]byte(tt.raw), &got); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.valid != tt.wantValid {
				t.Fatalf("valid=%v, want %v (got=%+v)", got.valid, tt.wantValid, got)
			}
			if tt.wantValid && (got.addr.String() != tt.wantAddr || got.port != tt.wantPort) {
				t.Fatalf("got (%s, %d), want (%s, %d)", got.addr, got.port, tt.wantAddr, tt.wantPort)
			}
		})
	}

	counterTests := []struct {
		name        string
		raw         string
		wantPresent bool
		wantPackets uint64
		wantErr     bool
	}{
		{name: "packets_and_bytes", raw: `{"packets":42,"bytes":2688}`, wantPresent: true, wantPackets: 42},
		{name: "bytes_before_packets", raw: `{"bytes":640,"packets":10}`, wantPresent: true, wantPackets: 10},
		{name: "zero_packets", raw: `{"packets":0,"bytes":0}`, wantPresent: true, wantPackets: 0},
		{name: "max_uint64", raw: `{"packets":18446744073709551615}`, wantPresent: true, wantPackets: ^uint64(0)},
		{name: "empty_obj", raw: `{}`, wantPresent: true, wantPackets: 0},
		{name: "null", raw: `null`, wantPresent: false, wantPackets: 0},
		{name: "case_fold_fallback", raw: `{"Packets":7}`, wantPresent: true, wantPackets: 7},
		{name: "duplicate_key_last_wins", raw: `{"packets":1,"packets":9}`, wantPresent: true, wantPackets: 9},
		{name: "string_sibling_field", raw: `{"comment":"ok","packets":5}`, wantPresent: true, wantPackets: 5},
		{name: "negative_packets_error", raw: `{"packets":-1}`, wantErr: true},
		{name: "string_packets_error", raw: `{"packets":"bad"}`, wantErr: true},
		{name: "overflow_packets_error", raw: `{"packets":99999999999999999999999}`, wantErr: true},
	}
	for _, tt := range counterTests {
		t.Run("counter/"+tt.name, func(t *testing.T) {
			var got nftCounterVal
			err := json.Unmarshal([]byte(tt.raw), &got)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got %+v", tt.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.present != tt.wantPresent || got.packets != tt.wantPackets {
				t.Fatalf("got (%v, %d), want (%v, %d)", got.present, got.packets, tt.wantPresent, tt.wantPackets)
			}
		})
	}
}

func TestHostFirewallHealthAndSingleReadApplyAndIPv6Counters(t *testing.T) {
	p1 := Pair{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.3"), InstanceID: "ins_1", TenantID: "tnt_1"}
	p2 := Pair{Instance: netip.MustParseAddr("10.213.1.6"), Proxy: netip.MustParseAddr("10.213.1.7"), InstanceID: "ins_2", TenantID: "tnt_2"}
	c1 := counterName(p1.Instance)
	c2 := counterName(p2.Instance)

	var (
		runCalls     int
		healthCalls  int
		counterCalls int
		healthRaw    []byte
		counterRaw   []byte
	)
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			runCalls++
			return nil
		},
		ReadHealth: func(context.Context) ([]byte, error) {
			healthCalls++
			return healthRaw, nil
		},
		ReadCounters: func(context.Context) ([]byte, error) {
			counterCalls++
			return counterRaw, nil
		},
	}

	ctx := context.Background()
	if err := f.Apply(ctx, []Pair{p1, p2}); err != nil {
		t.Fatal(err)
	}
	if runCalls != 1 || healthCalls != 0 || counterCalls != 0 {
		t.Fatalf("initial apply: run=%d health=%d counters=%d", runCalls, healthCalls, counterCalls)
	}

	healthRaw = makeHealthDoc([]string{"instance_proxy", c1, c2}, []string{"forward", "input"}, 8, 6)
	if err := f.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if healthCalls != 1 || counterCalls != 0 {
		t.Fatalf("Ensure must use ReadHealth: health=%d counters=%d", healthCalls, counterCalls)
	}

	reordered := []Pair{p2, p1, {Instance: netip.MustParseAddr("fd00::1"), Proxy: netip.MustParseAddr("fd00::2")}}
	if err := f.Apply(ctx, reordered); err != nil {
		t.Fatal(err)
	}
	if runCalls != 1 || healthCalls != 2 || counterCalls != 0 {
		t.Fatalf("unchanged reordered Apply must skip nft apply and use ReadHealth: run=%d health=%d counters=%d", runCalls, healthCalls, counterCalls)
	}

	buildCounterDoc := func(elems []any) []byte {
		items := []any{
			map[string]any{"set": map[string]any{"name": "instance_proxy"}},
			map[string]any{"set": map[string]any{"name": c1, "elem": elems}},
			map[string]any{"set": map[string]any{"name": c2}},
			map[string]any{"chain": map[string]any{"name": "forward"}},
			map[string]any{"chain": map[string]any{"name": "input"}},
		}
		for range 8 {
			items = append(items, map[string]any{"rule": map[string]any{"chain": "forward"}})
		}
		for range 6 {
			items = append(items, map[string]any{"rule": map[string]any{"chain": "input"}})
		}
		raw, _ := json.Marshal(map[string]any{"nftables": items})
		return raw
	}
	elem := func(addr string, port uint32, pkts uint64) map[string]any {
		return map[string]any{"elem": map[string]any{
			"val":     map[string]any{"concat": []any{addr, port}},
			"counter": map[string]any{"packets": pkts, "bytes": pkts * 64},
		}}
	}

	counterRaw = buildCounterDoc([]any{elem("1.1.1.1", 443, 5), elem("2001:db8::1", 53, 3)})
	lines, err := f.blocked(ctx)
	if err != nil || len(lines) != 2 || counterCalls != 1 {
		t.Fatalf("blocked ipv4+ipv6: lines=%+v err=%v counterCalls=%d", lines, err, counterCalls)
	}
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 0 {
		t.Fatalf("unchanged blocked must emit 0 lines: %+v %v", lines, err)
	}
	counterRaw = buildCounterDoc([]any{elem("1.1.1.1", 443, 2)})
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].Addr != "1.1.1.1" || lines[0].Count != 2 {
		t.Fatalf("wrapped counter delta: %+v %v", lines, err)
	}
	counterRaw = buildCounterDoc([]any{elem("1.1.1.1", 443, 2), elem("2001:db8::1", 53, 1)})
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].Addr != "2001:db8::1" || lines[0].Count != 1 {
		t.Fatalf("re-added expired counter: %+v %v", lines, err)
	}

	counterCalls = 0
	healthCalls = 0
	counterRaw = buildCounterDoc([]any{elem("1.1.1.1", 443, 9), elem("2001:db8::1", 53, 1)})
	if err := f.Apply(ctx, []Pair{p1}); err != nil {
		t.Fatal(err)
	}
	if runCalls != 2 || healthCalls != 0 || counterCalls != 1 {
		t.Fatalf("changed Apply must read counters exactly once: run=%d health=%d counters=%d", runCalls, healthCalls, counterCalls)
	}

	counterRaw = makeHealthDoc([]string{"instance_proxy", c1}, []string{"forward", "input"}, 6, 4)
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].Addr != "1.1.1.1" || lines[0].Count != 7 {
		t.Fatalf("pending delta collected during changed Apply: %+v %v", lines, err)
	}
}

func TestHostFirewallMalformedCounterInHealthyTableDoesNotRestore(t *testing.T) {
	p1 := Pair{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.3"), InstanceID: "ins_1", TenantID: "tnt_1"}
	p2 := Pair{Instance: netip.MustParseAddr("10.213.1.6"), Proxy: netip.MustParseAddr("10.213.1.7"), InstanceID: "ins_2", TenantID: "tnt_2"}
	c1 := counterName(p1.Instance)

	var (
		runCalls   int
		counterRaw []byte
	)
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			runCalls++
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) {
			return counterRaw, nil
		},
	}

	ctx := context.Background()
	if err := f.Apply(ctx, []Pair{p1}); err != nil {
		t.Fatal(err)
	}
	counterRaw = healthyNftJSON(c1, &nftTestElement{Addr: "1.1.1.1", Port: 443, Packets: 4})
	if err := f.Apply(ctx, []Pair{p1, p2}); err != nil {
		t.Fatal(err)
	}
	if runCalls != 2 {
		t.Fatalf("setup runs = %d, want 2", runCalls)
	}

	c2 := counterName(p2.Instance)
	buildMalformed := func(includeInputChain bool) []byte {
		items := []any{
			map[string]any{"set": map[string]any{"name": "instance_proxy"}},
			map[string]any{"set": map[string]any{"name": c1, "elem": []any{
				map[string]any{"elem": map[string]any{
					"val":     map[string]any{"concat": []any{"1.1.1.1", 443}},
					"counter": map[string]any{"packets": "not-a-number"},
				}},
			}}},
			map[string]any{"set": map[string]any{"name": c2}},
			map[string]any{"chain": map[string]any{"name": "forward"}},
		}
		if includeInputChain {
			items = append(items, map[string]any{"chain": map[string]any{"name": "input"}})
		}
		for range 8 {
			items = append(items, map[string]any{"rule": map[string]any{"chain": "forward"}})
		}
		for range 6 {
			items = append(items, map[string]any{"rule": map[string]any{"chain": "input"}})
		}
		raw, _ := json.Marshal(map[string]any{"nftables": items})
		return raw
	}

	counterRaw = buildMalformed(true)
	lines, err := f.blocked(ctx)
	if err == nil || !strings.Contains(err.Error(), "decode nftables counters") {
		t.Fatalf("healthy table with malformed counter err = %v, want decode nftables counters", err)
	}
	if lines != nil {
		t.Fatalf("expected nil lines on decode error, got %+v", lines)
	}
	if runCalls != 2 {
		t.Fatalf("healthy table with malformed counter must not trigger restoreLocked: runCalls=%d, want 2", runCalls)
	}

	counterRaw = makeHealthDoc([]string{"instance_proxy", c1, c2}, []string{"forward", "input"}, 8, 6)
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 1 || lines[0].Addr != "1.1.1.1" || lines[0].Count != 4 {
		t.Fatalf("pending counts must be retained after counter decode error: lines=%+v err=%v", lines, err)
	}

	counterRaw = buildMalformed(false)
	lines, err = f.blocked(ctx)
	if err != nil || len(lines) != 0 {
		t.Fatalf("unhealthy table with malformed counter must trigger restore: lines=%+v err=%v", lines, err)
	}
	if runCalls != 3 {
		t.Fatalf("unhealthy table must invoke restoreLocked once: runCalls=%d, want 3", runCalls)
	}
}

func TestHostFirewallTableTransitionReadsLastTableAndHandlesFailure(t *testing.T) {
	p1 := Pair{Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.3"), InstanceID: "ins_1", TenantID: "tnt_1"}
	c1 := counterName(p1.Instance)

	type readCall struct {
		table string
		terse bool
	}
	var (
		scripts   []string
		reads     []readCall
		failRun   bool
		tableJSON = map[string][]byte{}
	)
	f := &HostFirewall{
		Pool:  netip.MustParsePrefix("10.213.0.0/16"),
		Table: "og_old",
		Run: func(_ context.Context, script string) error {
			scripts = append(scripts, script)
			if failRun {
				return errors.New("nft transaction failed")
			}
			return nil
		},
		readNftTable: func(_ context.Context, table string, terse bool) ([]byte, error) {
			reads = append(reads, readCall{table: table, terse: terse})
			raw, ok := tableJSON[table]
			if !ok {
				return nil, fmt.Errorf("table %s does not exist", table)
			}
			return raw, nil
		},
	}

	ctx := context.Background()
	if err := f.Apply(ctx, []Pair{p1}); err != nil {
		t.Fatal(err)
	}
	tableJSON["og_old"] = healthyNftJSON(c1, &nftTestElement{Addr: "1.1.1.1", Port: 443, Packets: 5})

	f.Table = "og_new"
	failRun = true
	if err := f.Apply(ctx, []Pair{p1}); err == nil {
		t.Fatal("expected transition Apply failure")
	}
	if len(reads) != 1 || reads[0] != (readCall{table: "og_old", terse: false}) {
		t.Fatalf("transition must read counters from lastTable og_old, got %+v", reads)
	}
	transitionScript := scripts[len(scripts)-1]
	if !strings.Contains(transitionScript, "add table inet og_old\ndelete table inet og_old\n") ||
		!strings.Contains(transitionScript, "table inet og_new {") {
		t.Fatalf("transition script missing atomic old-table delete or new table:\n%s", transitionScript)
	}

	reads = nil
	if err := f.Ensure(ctx); err != nil {
		t.Fatalf("Ensure after failed transition must still check og_old: %v", err)
	}
	if len(reads) != 1 || reads[0] != (readCall{table: "og_old", terse: true}) {
		t.Fatalf("Ensure after failed transition reads = %+v, want og_old terse", reads)
	}

	reads = nil
	tableJSON["og_old"] = healthyNftJSON(c1, &nftTestElement{Addr: "1.1.1.1", Port: 443, Packets: 8})
	failRun = false
	if err := f.Apply(ctx, []Pair{p1}); err != nil {
		t.Fatalf("retry transition Apply: %v", err)
	}
	if len(reads) != 1 || reads[0] != (readCall{table: "og_old", terse: false}) {
		t.Fatalf("retry transition reads = %+v, want og_old full", reads)
	}
	if strings.Contains(f.last, "og_old") {
		t.Fatalf("f.last must only keep new table script after transition:\n%s", f.last)
	}

	delete(tableJSON, "og_old")
	tableJSON["og_new"] = healthyNftJSON(c1, &nftTestElement{Addr: "8.8.8.8", Port: 53, Packets: 2})
	reads = nil
	lines, err := f.blocked(ctx)
	if err != nil {
		t.Fatalf("blocked after transition: %v", err)
	}
	if len(reads) != 1 || reads[0] != (readCall{table: "og_new", terse: false}) {
		t.Fatalf("blocked after transition reads = %+v, want og_new full", reads)
	}
	var totalOld uint32
	var totalNew uint32
	for _, l := range lines {
		switch l.Addr {
		case "1.1.1.1":
			totalOld += l.Count
		case "8.8.8.8":
			totalNew += l.Count
		}
	}
	if totalOld != 8 || totalNew != 2 {
		t.Fatalf("pending + new deltas after transition = old:%d new:%d (lines=%+v), want old:8 new:2", totalOld, totalNew, lines)
	}

	f.Table = "og_third"
	if err := f.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	removeScript := scripts[len(scripts)-1]
	if !strings.Contains(removeScript, "delete table inet og_new\n") || !strings.Contains(removeScript, "delete table inet og_third\n") {
		t.Fatalf("Remove after table change must clean up both old and configured table:\n%s", removeScript)
	}
}
