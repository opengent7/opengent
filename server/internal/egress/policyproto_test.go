package egress

import (
	"net/netip"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestBuildPolicyFile(t *testing.T) {
	p := &tunnelv1.EgressPolicy{
		Version: "v1",
		Instances: []*tunnelv1.EgressInstance{
			{InstanceId: "ins_a", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "prj_1"},
			{InstanceId: "ins_stopped", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "prj_1"},
		},
		Policies: map[string]*tunnelv1.EgressRules{"prj_1": {Rules: []*tunnelv1.EgressRule{
			{Domain: "api.openai.com", Ports: []uint32{443}, Action: "allow", ExpiresAtUnix: 4102444800, Platform: true},
			{Cidr: "203.0.113.0/24", Action: "allow"},
		}}},
	}
	addrs := map[string]netip.Addr{"ins_a": netip.MustParseAddr("10.42.0.17")}
	lookup := func(in *tunnelv1.EgressInstance) (netip.Addr, bool, error) {
		a, ok := addrs[in.GetInstanceId()]
		return a, ok, nil
	}
	f, err := BuildPolicyFile(p, lookup)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Instances) != 1 || f.Instances[0].IP != addrs["ins_a"] || f.Instances[0].Policy != "prj_1" {
		t.Fatalf("instances: %+v (instances without an address are skipped)", f.Instances)
	}
	rules := f.Policies["prj_1"].Rules
	if len(rules) != 2 || rules[0].Ports[0] != 443 || rules[0].ExpiresAt.IsZero() || !rules[0].Platform || rules[1].CIDR.String() != "203.0.113.0/24" {
		t.Fatalf("rules: %+v", rules)
	}
	tbl, err := NewTable(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := tbl.Lookup(addrs["ins_a"]); !ok {
		t.Fatal("instance address not in the table")
	}

	// 代理会拒绝加载的策略（例如放行云元数据地址）不能写出。
	bad := &tunnelv1.EgressPolicy{
		Instances: []*tunnelv1.EgressInstance{{InstanceId: "ins_a", Policy: "x"}},
		Policies:  map[string]*tunnelv1.EgressRules{"x": {Rules: []*tunnelv1.EgressRule{{Cidr: "169.254.169.254/32", Action: "allow"}}}},
	}
	if _, err := BuildPolicyFile(bad, lookup); err == nil {
		t.Fatal("a policy allowing the metadata address was accepted")
	}
	if _, err := BuildPolicyFile(&tunnelv1.EgressPolicy{Policies: map[string]*tunnelv1.EgressRules{"x": {Rules: []*tunnelv1.EgressRule{{Domain: "a.example", Ports: []uint32{70000}}}}}}, lookup); err == nil {
		t.Fatal("an invalid port was accepted")
	}
}
