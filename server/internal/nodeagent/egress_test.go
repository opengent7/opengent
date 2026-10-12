package nodeagent

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeAddrs map[string]netip.Addr

func (f fakeAddrs) InstanceAddr(_ context.Context, id, _ string) (netip.Addr, error) {
	if a, ok := f[id]; ok {
		return a, nil
	}
	return netip.Addr{}, docker.ErrNotFound
}

func TestEgressWriterRender(t *testing.T) {
	dir := t.TempDir()
	w := &EgressWriter{Dir: dir, Addr: fakeAddrs{"ins_1": netip.MustParseAddr("10.213.4.2")}}
	policy := &tunnelv1.EgressPolicy{
		Version: "v1",
		Instances: []*tunnelv1.EgressInstance{
			{InstanceId: "ins_1", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "tnt_1/prj_1"},
			{InstanceId: "ins_2", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "tnt_1/prj_1"}, // 容器尚未创建
		},
		Policies: map[string]*tunnelv1.EgressRules{"tnt_1/prj_1": {Rules: []*tunnelv1.EgressRule{
			{Domain: "github.com", Action: "allow", Ports: []uint32{443}},
			{Cidr: "10.20.0.0/16", Action: "allow", Ports: []uint32{5432}, ExpiresAtUnix: 4102444800},
		}}},
	}
	n, err := w.Render(context.Background(), policy)
	if err != nil || n != 1 {
		t.Fatalf("render: %d %v", n, err)
	}
	tbl, err := egress.LoadFile(filepath.Join(dir, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, pol, ok := tbl.Lookup(netip.MustParseAddr("10.213.4.2"))
	if !ok || c.InstanceID != "ins_1" || len(pol.Rules) != 2 {
		t.Fatalf("lookup: %+v %+v %v", c, pol, ok)
	}
	info, _ := os.Stat(filepath.Join(dir, "policy.json"))
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("policy file must be readable by the non-root proxy: %v", info.Mode())
	}
	// 代理会拒绝的策略（放行元数据地址）不会写出，原文件保持不变。
	bad := &tunnelv1.EgressPolicy{Policies: map[string]*tunnelv1.EgressRules{"p": {Rules: []*tunnelv1.EgressRule{
		{Cidr: "169.254.169.254/32", Action: "allow"},
	}}}}
	if _, err := w.Render(context.Background(), bad); err == nil {
		t.Fatal("an invalid policy must not be written")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "policy.json")) //nolint:gosec // 测试临时目录
	var f egress.PolicyFile
	if json.Unmarshal(raw, &f) != nil || len(f.Instances) != 1 {
		t.Fatal("the previous policy file must be kept")
	}
}
