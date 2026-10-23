package docker

import (
	"encoding/base64"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// gVisor 实例看不到 Docker 内嵌 DNS 的转发规则：挂载直接指向出站代理的 resolv.conf；runc 实例不挂载。
func TestResolvConfForGVisorInstances(t *testing.T) {
	dir := t.TempDir()
	proxy := netip.MustParseAddr("10.213.0.2")
	p := &Provider{opts: Options{Egress: &EgressOptions{PolicyDir: dir}}}
	spec := withEgress(Spec{InstanceID: "ins_a", SandboxRuntime: "runsc"}, proxy)
	if err := p.writeResolvConf(spec, proxy); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "resolv", "ins_a.conf")) //nolint:gosec // 测试临时目录
	if err != nil || string(b) != "nameserver 10.213.0.2\noptions ndots:0\n" {
		t.Fatalf("resolv.conf = %q, %v", b, err)
	}
	m := p.resolvMounts(spec)
	if len(m) != 1 || m[0].Target != "/etc/resolv.conf" || !m[0].ReadOnly || m[0].Source != filepath.Join(dir, "resolv", "ins_a.conf") {
		t.Fatalf("unexpected host mount: %+v", m)
	}
	p.opts.Egress.PolicyVolume = "og-egress"
	m = p.resolvMounts(spec)
	if len(m) != 1 || m[0].Source != "og-egress" || m[0].VolumeOptions == nil || m[0].VolumeOptions.Subpath != "resolv/ins_a.conf" {
		t.Fatalf("unexpected volume mount: %+v", m)
	}
	runc := withEgress(Spec{InstanceID: "ins_b"}, proxy)
	if err := p.writeResolvConf(runc, proxy); err != nil || len(p.resolvMounts(runc)) != 0 {
		t.Fatal("runc instances keep Docker's embedded DNS")
	}
	if _, err := os.Stat(filepath.Join(dir, "resolv", "ins_b.conf")); !os.IsNotExist(err) {
		t.Fatal("no resolv.conf is written for runc instances")
	}
}

// X-Registry-Auth 是 base64url 编码的 {"registrytoken": …}：Docker 以 Bearer 直接发送该令牌。
func TestRegistryAuthHeader(t *testing.T) {
	h, err := RegistryAuthHeader("tok-123")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.URLEncoding.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"registrytoken":"tok-123"}` {
		t.Fatalf("auth config = %s", raw)
	}
}
