package systemd

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func TestBootstrapEnvIsolationAndDeleteVerification(t *testing.T) {
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	for _, d := range []string{filepath.Join(rootfs, "etc"), filepath.Join(base, "units")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600)
	_ = os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("agent:x:10001:\nog-runtime:x:10002:\n"), 0o600)

	host := &fakeHost{active: map[string]bool{}}
	runDir := filepath.Join(base, "run-node")
	p, err := New(Options{
		DataDir: filepath.Join(base, "data"),
		RunDir:  runDir,
		UnitDir: filepath.Join(base, "units"),
		Run:     host.run,
		Pull:    func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown:   func(string, int, int) error { return nil },
		NetNS:   &fakeNetNS{created: map[string]bool{}},
		Egress:  &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	spec := docker.Spec{
		InstanceID: "ins_iso",
		TenantID:   "tnt_1",
		Image:      "runtime:v1",
		Env: map[string]string{
			"OPENGENT_INSTANCE_ID":  "ins_iso",
			"OPENGENT_TUNNEL_TOKEN": "one-time-secret-token",
		},
	}
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	persistedEnv, err := os.ReadFile(filepath.Join(p.instanceDir("ins_iso"), "env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(persistedEnv), "one-time-secret-token") || strings.Contains(string(persistedEnv), "OPENGENT_TUNNEL_TOKEN") {
		t.Fatalf("bootstrap token leaked into persistent DataDir env: %s", persistedEnv)
	}

	bsPath := filepath.Join(runDir, "instances", "ins_iso", "bootstrap.env")
	bsInfo, err := os.Stat(bsPath)
	if err != nil {
		t.Fatalf("expected bootstrap.env under RunDir: %v", err)
	}
	if bsInfo.Mode().Perm() != 0o600 {
		t.Fatalf("bootstrap.env mode = %#o, want 0600", bsInfo.Mode().Perm())
	}
	bsRaw, err := os.ReadFile(bsPath)
	if err != nil || !strings.Contains(string(bsRaw), `OPENGENT_TUNNEL_TOKEN="one-time-secret-token"`) {
		t.Fatalf("bootstrap.env content = %q, err=%v", bsRaw, err)
	}

	if err := p.Stop(ctx, "ins_iso", 0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatalf("bootstrap.env must be wiped on Stop, err=%v", err)
	}

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatalf("re-Ensure: %v", err)
	}
	if _, err := os.Stat(bsPath); err != nil {
		t.Fatalf("bootstrap.env missing after re-Ensure: %v", err)
	}
	if err := p.WipeBootstrapEnv("ins_iso"); err != nil {
		t.Fatalf("WipeBootstrapEnv: %v", err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatalf("bootstrap.env must be wiped after exchange, err=%v", err)
	}

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatalf("Ensure before Delete: %v", err)
	}
	absentBefore, err := p.VerifyStorageAbsent(ctx, "ins_iso")
	if err != nil || absentBefore {
		t.Fatalf("VerifyStorageAbsent while active = (%v, %v), want (false, nil)", absentBefore, err)
	}

	if err := p.Delete(ctx, "ins_iso", false); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	absentAfter, err := p.VerifyStorageAbsent(ctx, "ins_iso")
	if err != nil || !absentAfter {
		t.Fatalf("VerifyStorageAbsent after Delete = (%v, %v), want (true, nil)", absentAfter, err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatalf("bootstrap.env must be wiped on Delete, err=%v", err)
	}

	host.active[UnitName("ins_stuck")] = true
	absentStuck, err := p.VerifyStorageAbsent(ctx, "ins_stuck")
	if err != nil || absentStuck {
		t.Fatalf("VerifyStorageAbsent must reject active unit: (%v, %v)", absentStuck, err)
	}
}
