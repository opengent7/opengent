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
	t.Parallel()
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
	identityDir := t.TempDir()
	p, err := New(Options{
		DataDir: filepath.Join(base, "data"),
		RunDir:  runDir,
		UnitDir: filepath.Join(base, "units"),
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if len(args) > 1 && args[1] == "--property=ActiveState,MainPID,InvocationID" {
				return []byte("ActiveState=active\nMainPID=1234\nInvocationID=test\n"), nil
			}
			return host.run(ctx, name, args...)
		},
		Pull:   func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown:  func(string, int, int) error { return nil },
		NetNS:  &fakeNetNS{created: map[string]bool{}},
		Egress: &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		t.Fatal(err)
	}

	p.openIdentity = func(string, string, record, int) (*os.Root, error) { return os.OpenRoot(identityDir) }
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
	if strings.Contains(string(persistedEnv), "one-time-secret-token") || strings.Contains(string(persistedEnv), "OPENGENT_TUNNEL_TOKEN=") || !strings.Contains(string(persistedEnv), `OPENGENT_TUNNEL_TOKEN_DELIVERY="file"`) {
		t.Fatalf("bootstrap token leaked into persistent DataDir env: %s", persistedEnv)
	}

	bsPath := filepath.Join(runDir, "instances", "ins_iso", "bootstrap.env")
	if _, err := os.Lstat(bsPath); !os.IsNotExist(err) {
		t.Fatal("new unit must not pass the bootstrap token through its environment")
	}
	tokenPath := filepath.Join(identityDir, "bootstrap-token")
	info, err := os.Lstat(tokenPath)
	if err != nil || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		t.Fatal("expected private bootstrap file")
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil || string(raw) != spec.Env[envTunnelToken] {
		t.Fatal("unexpected bootstrap file contents")
	}
	legacyFile := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(bsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bsPath, []byte("legacy"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacyFile()
	if err := p.Stop(ctx, "ins_iso", 0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatalf("bootstrap.env must be wiped on Stop, err=%v", err)
	}

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatalf("re-Ensure: %v", err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatal("re-Ensure restored a bootstrap environment")
	}
	legacyFile()
	if err := p.WipeBootstrapEnv("ins_iso"); err != nil {
		t.Fatalf("WipeBootstrapEnv: %v", err)
	}
	if _, err := os.Stat(bsPath); !os.IsNotExist(err) {
		t.Fatalf("bootstrap.env must be wiped after exchange, err=%v", err)
	}

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatalf("Ensure before Delete: %v", err)
	}
	legacyFile()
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

func TestWipeBootstrapEnvRejectsUnsafePaths(t *testing.T) {
	t.Parallel()
	for _, attack := range []string{"traversal", "parent symlink", "directory symlink", "file symlink", "hard link", "wrong mode"} {
		t.Run(attack, func(t *testing.T) {
			base := t.TempDir()
			p := &Provider{o: Options{RunDir: base}}
			id := "ins_one"
			parent := filepath.Join(base, "instances")
			dir := filepath.Join(parent, id)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(dir, "bootstrap.env")
			if err := os.WriteFile(victim, []byte("preserve"), 0o600); err != nil {
				t.Fatal(err)
			}
			var err error
			switch attack {
			case "traversal":
				id = "../instances/ins_one"
			case "parent symlink", "directory symlink":
				target := dir
				if attack == "parent symlink" {
					target = parent
				}
				if err := os.Rename(target, target+".original"); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(filepath.Base(target)+".original", target)
			case "file symlink":
				if err := os.Rename(victim, victim+".original"); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink("bootstrap.env.original", victim)
			case "hard link":
				err = os.Link(victim, filepath.Join(base, "outside"))
			case "wrong mode":
				err = os.Chmod(victim, 0o400)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := p.WipeBootstrapEnv(id); err == nil {
				t.Error("unsafe bootstrap path accepted")
			}
			if got, err := os.ReadFile(victim); err != nil || string(got) != "preserve" {
				t.Fatalf("bootstrap cleanup altered the protected file: %v", err)
			}
		})
	}
}
