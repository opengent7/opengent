package systemd

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func TestAgentPackageBinds(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600)
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("agent:x:10001:\nog-runtime:x:10002:\n"), 0o600)
	cache := filepath.Join(base, "data", "runtimes", ".agent-packages")
	o := Options{
		DataDir: filepath.Join(base, "data"), UnitDir: filepath.Join(base, "units"), Run: (&fakeHost{active: map[string]bool{}}).run,
		Pull:  func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown: func(string, int, int) error { return nil }, NetNS: &fakeNetNS{created: map[string]bool{}},
		Egress: &fakeEgress{started: map[string]netip.Addr{}}, AgentPackageDir: cache,
	}
	_ = os.MkdirAll(o.UnitDir, 0o700)
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("ab", 32)
	spec := docker.Spec{
		InstanceID: "ins_01PKG", TenantID: "tnt_1", Image: "reg/runtime@sha256:x",
		AgentPackages: []docker.AgentPackageMount{
			{Agent: "claude-code", Version: "2.1.300", SHA256: sha},
			{Agent: "../etc", Version: "1", SHA256: sha},
		},
	}
	if err := p.Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(o.UnitDir, UnitName(spec.InstanceID)))
	if err != nil {
		t.Fatal(err)
	}
	want := "BindReadOnlyPaths=" + filepath.Join(cache, sha) + ":/opt/opengent/agents/claude-code/2.1.300\n"
	if !strings.Contains(string(unit), want) || strings.Count(string(unit), "/opt/opengent/agents/") != 1 {
		t.Fatalf("unit lacks %q:\n%s", want, unit)
	}
	if st, err := os.Stat(filepath.Join(rootfs, "opt/opengent/agents/claude-code/2.1.300")); err != nil || !st.IsDir() {
		t.Fatalf("mount point: %v", err)
	}
	inUse, err := p.AgentPackagesInUse(context.Background())
	if err != nil || len(inUse) != 1 || !inUse[sha] {
		t.Fatalf("in use: %v %v", inUse, err)
	}
	spec.AgentPackages = nil
	if err := p.Stop(context.Background(), spec.InstanceID, 0); err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	unit, _ = os.ReadFile(filepath.Join(o.UnitDir, UnitName(spec.InstanceID)))
	if strings.Contains(string(unit), "/opt/opengent/agents/") {
		t.Fatalf("stale package bind:\n%s", unit)
	}
	if inUse, _ := p.AgentPackagesInUse(context.Background()); len(inUse) != 0 {
		t.Fatalf("in use after removal: %v", inUse)
	}
}

func TestAgentPackageBindsStayInRootfs(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	outside := filepath.Join(base, "host-etc")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rootfs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rootfs, "opt")); err != nil {
		t.Fatal(err)
	}
	p := &Provider{o: Options{AgentPackageDir: filepath.Join(base, "cache")}}
	sha := strings.Repeat("cd", 32)
	mounts := []docker.AgentPackageMount{{Agent: "claude-code", Version: "2.1.300", SHA256: sha}}
	binds, err := p.agentPackageBinds(rootfs, mounts, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(binds) != 0 {
		t.Fatalf("package mounted through an escaping link: %+v", binds)
	}
	if _, err := os.Stat(filepath.Join(outside, "opengent")); !os.IsNotExist(err) {
		t.Fatalf("mount point created outside the rootfs: %v", err)
	}
	if _, err := p.agentPackageBinds(rootfs, mounts, true); !errors.Is(err, ErrNoncompliantImage) {
		t.Fatalf("strict mode: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "opengent")); !os.IsNotExist(err) {
		t.Fatalf("mount point created outside the rootfs in strict mode: %v", err)
	}
	good := filepath.Join(base, "good-rootfs")
	if err := os.MkdirAll(good, 0o700); err != nil {
		t.Fatal(err)
	}
	if binds, err := p.agentPackageBinds(good, mounts, true); err != nil || len(binds) != 1 {
		t.Fatalf("compliant image in strict mode: %+v %v", binds, err)
	}
}
