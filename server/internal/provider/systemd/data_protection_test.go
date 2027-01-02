package systemd

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func newDataTestProvider(t *testing.T, pull func() error) (*Provider, docker.Spec) {
	t.Helper()
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"passwd", "group"} {
		if err := os.WriteFile(filepath.Join(rootfs, "etc", name), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	units := filepath.Join(base, "units")
	if err := os.MkdirAll(units, 0o700); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{active: map[string]bool{}}
	p, err := New(Options{
		DataDir: filepath.Join(base, "data"), UnitDir: units, Run: host.run,
		Pull: func(context.Context, string, string) (string, error) {
			if pull != nil {
				if err := pull(); err != nil {
					return "", err
				}
			}
			return rootfs, nil
		},
		Chown: func(string, int, int) error { return nil }, NetNS: &fakeNetNS{created: map[string]bool{}},
		Egress: &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.o.UIDBase = os.Geteuid()
	return p, docker.Spec{InstanceID: "ins_data", TenantID: "tnt_data", Image: "runtime:v1"}
}

func protectedEnsure(p *Provider, s docker.Spec, generation int32, owner string, allow bool) error {
	_, _, err := p.EnsureWithDataProtection(context.Background(), s, generation, owner, allow)
	return err
}

func TestProtectedDataInitialRetryAndLoss(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	if err := protectedEnsure(p, s, 0, "op_create", true); err != nil {
		t.Fatal(err)
	}
	owner, ok := p.lookup(s.InstanceID)
	if !ok || owner.Data == nil || owner.Data.Owner != "op_create" || owner.Data.Generation != 0 {
		t.Fatalf("protected allocation missing: %+v", owner)
	}
	if err := protectedEnsure(p, s, 0, "op_create", false); err != nil {
		t.Fatalf("normal retry: %v", err)
	}
	if err := p.Ensure(context.Background(), s); err == nil {
		t.Fatal("old request bypassed protected data ownership")
	}

	for _, name := range []string{"home", "workspace"} {
		dir := filepath.Join(p.instanceDir(s.InstanceID), name)
		if err := os.Rename(dir, dir+".original"); err != nil {
			t.Fatal(err)
		}
		if err := protectedEnsure(p, s, 0, "op_create", false); err == nil {
			t.Fatalf("missing %s was recreated without authorization", name)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing %s was changed: %v", name, err)
		}
		if err := os.Rename(dir+".original", dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := protectedEnsure(p, s, 1, "op_create", false); err == nil {
		t.Fatal("changed generation accepted")
	}
	if err := protectedEnsure(p, s, 0, "op_other", false); err == nil {
		t.Fatal("changed owner accepted")
	}
}

func TestProtectedDataLegacyAdoptionAndMissingEvidence(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	if err := p.Ensure(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p, s, 0, "op_upgrade", false); err != nil {
		t.Fatalf("full old allocation could not be adopted: %v", err)
	}
	if r, _ := p.lookup(s.InstanceID); r.Data == nil || r.Data.Owner != "op_upgrade" {
		t.Fatal("legacy data ownership was not durably bound")
	}

	p2, s2 := newDataTestProvider(t, nil)
	if err := p2.Ensure(context.Background(), s2); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(p2.instanceDir(s2.InstanceID), "workspace")); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p2, s2, 0, "op_upgrade", false); err == nil {
		t.Fatal("incomplete legacy data was accepted")
	}

	p3, s3 := newDataTestProvider(t, nil)
	if err := os.MkdirAll(p3.instanceDir(s3.InstanceID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p3, s3, 0, "op_new", true); err == nil {
		t.Fatal("new authorization claimed untracked data")
	}
}

func TestProtectedDataAuthorizedRetryAfterRuntimeFailure(t *testing.T) {
	t.Parallel()
	fail := true
	p, s := newDataTestProvider(t, func() error {
		if fail {
			return errors.New("injected pull failure")
		}
		return nil
	})
	if err := protectedEnsure(p, s, 0, "op_create", true); err == nil {
		t.Fatal("injected pull failure was not returned")
	}
	if _, err := os.Stat(filepath.Join(p.instanceDir(s.InstanceID), dataOwnerFile)); err != nil {
		t.Fatalf("data owner was not committed before runtime work: %v", err)
	}
	fail = false
	if err := protectedEnsure(p, s, 0, "op_create", true); err != nil {
		t.Fatalf("same owner could not retry: %v", err)
	}
	if err := protectedEnsure(p, s, 0, "op_create", false); err != nil {
		t.Fatalf("post-ack ordinary retry: %v", err)
	}
}

func TestProtectedDataDetectsDirectoryReplacementAndMarkerLoss(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	if err := protectedEnsure(p, s, 2, "op_create", true); err != nil {
		t.Fatal(err)
	}
	dir := p.instanceDir(s.InstanceID)
	marker, err := os.ReadFile(filepath.Join(dir, dataOwnerFile))
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.Rename(home, home+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dataOwnerFile), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p, s, 2, "op_create", false); err == nil {
		t.Fatal("replacement with copied owner marker was accepted")
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(home+".original", home); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, dataOwnerFile)); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p, s, 2, "op_create", false); err == nil {
		t.Fatal("missing owner marker was silently recreated")
	}
}

func TestInPlaceIdentityRepairKeepsUnitRunningAndDoesNotReplaceToken(t *testing.T) {
	t.Parallel()
	p, spec := newDataTestProvider(t, nil)
	owner := "op_identity"
	if err := protectedEnsure(p, spec, 0, owner, true); err != nil {
		t.Fatal(err)
	}
	r, ok := p.lookup(spec.InstanceID)
	if !ok || r.Rootfs == "" {
		t.Fatal("initial ensure did not persist the runtime allocation")
	}

	identityDir := filepath.Join(t.TempDir(), "identity")
	if err := os.Mkdir(identityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(identityDir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("expected private identity directory: %v, %v", info, err)
	}
	p.openIdentity = func(string, string, record, int) (*os.Root, error) { return os.OpenRoot(identityDir) }
	baseRun := p.o.Run
	starts := 0
	p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && len(args) > 1 && args[1] == "--property=ActiveState,MainPID,InvocationID" {
			return []byte("ActiveState=active\nMainPID=1234\nInvocationID=stable\n"), nil
		}
		if name == "systemctl" && len(args) > 0 && args[0] == "start" {
			starts++
		}
		return baseRun(ctx, name, args...)
	}
	startsBefore := starts
	assertDetail := func(want string) {
		t.Helper()
		status, err := p.Status(t.Context(), spec.InstanceID)
		if err != nil || status.State != docker.StateRunning || status.Detail != want {
			t.Fatalf("status=%+v err=%v want running/%s", status, err, want)
		}
		list, err := p.List(t.Context())
		if err != nil || len(list) != 1 || list[0].Detail != want {
			t.Fatalf("list=%+v err=%v want %s", list, err, want)
		}
	}
	assertDetail("active")
	if err := os.WriteFile(filepath.Join(identityDir, ".needs-token"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertDetail(docker.DetailIdentityMissing)

	spec.InPlaceIdentityRepair = true
	spec.BootstrapToken = "one-time-identity-token"
	if err := p.Ensure(context.Background(), spec); err != nil {
		t.Fatalf("in-place identity repair: %v", err)
	}
	assertDetail("active")
	tokenPath := filepath.Join(identityDir, "bootstrap-token")
	info, err := os.Lstat(tokenPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("bootstrap token file = (%v, %v), want regular 0600", info, err)
	}
	original, err := os.ReadFile(tokenPath)
	if err != nil || string(original) != spec.BootstrapToken {
		t.Fatalf("bootstrap token content mismatch: %v", err)
	}
	if starts != startsBefore {
		t.Fatalf("identity repair restarted the systemd unit %d times", starts-startsBefore)
	}

	if err := p.Ensure(context.Background(), spec); err != nil {
		t.Fatalf("same-token repair retry: %v", err)
	}
	spec.BootstrapToken = "different-token"
	if err := p.Ensure(context.Background(), spec); err == nil {
		t.Fatal("different token replaced an unconsumed bootstrap token")
	}
	after, err := os.ReadFile(tokenPath)
	if err != nil || string(after) != string(original) {
		t.Fatalf("bootstrap token changed after conflict: %v", err)
	}
	for _, suffix := range []string{".claimed", ".pending"} {
		dst := filepath.Join(identityDir, "bootstrap-token"+suffix)
		if err := os.Rename(tokenPath, dst); err != nil {
			t.Fatal(err)
		}
		tokenPath = dst
		assertDetail("active")
		if err := protectedEnsure(p, spec, 0, owner, false); err == nil {
			t.Fatal("repair ignored a conflicting existing reservation")
		}
		if _, err := os.Lstat(filepath.Join(identityDir, "bootstrap-token")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("repair created a second token during enrollment")
		}
		if after, err := os.ReadFile(dst); err != nil || string(after) != string(original) {
			t.Fatal("repair changed a claimed or pending token")
		}
	}
	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	stable := p.o.Run
	calls := 0
	p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "--property=ActiveState,MainPID,InvocationID" {
			calls++
			if calls > 1 {
				return []byte("ActiveState=active\nMainPID=1234\nInvocationID=replaced\n"), nil
			}
		}
		return stable(ctx, name, args...)
	}
	if err := protectedEnsure(p, spec, 0, owner, false); err == nil || !strings.Contains(err.Error(), "SSH unit changed during identity delivery") || calls < 2 {
		t.Fatalf("repair did not reject the changed invocation: err=%v calls=%d", err, calls)
	}
	if inv, err := p.runningInvocation(t.Context(), spec.InstanceID); err != nil || inv != (invocation{pid: "1234", id: "replaced"}) {
		t.Fatalf("replaced invocation mock did not parse cleanly: inv=%+v err=%v", inv, err)
	}
	if _, err := os.Lstat(filepath.Join(identityDir, "bootstrap-token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("repair published a token to a replaced invocation")
	}
	if starts != startsBefore {
		t.Fatalf("identity repair retry restarted the systemd unit %d times", starts-startsBefore)
	}
}

func TestLegacyEnsureRejectsMissingOrRedirectedData(t *testing.T) {
	t.Parallel()
	for _, attack := range []string{"missing", "symlink", "orphan marker"} {
		t.Run(attack, func(t *testing.T) {
			p, s := newDataTestProvider(t, nil)
			if err := p.Ensure(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			dir := p.instanceDir(s.InstanceID)
			ws := filepath.Join(dir, "workspace")
			if attack == "orphan marker" {
				if err := os.WriteFile(filepath.Join(dir, dataOwnerFile), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(ws, ws+".original"); err != nil {
					t.Fatal(err)
				}
				if attack == "symlink" {
					if err := os.Symlink("workspace.original", ws); err != nil {
						t.Fatal(err)
					}
				}
			}
			p.o.Chown = func(string, int, int) error {
				t.Fatal("legacy retry attempted to take ownership of existing data")
				return nil
			}
			if err := p.Ensure(t.Context(), s); err == nil {
				t.Fatal("legacy retry accepted unsafe or incomplete data")
			}
			if attack == "missing" {
				if _, err := os.Lstat(ws); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("legacy retry recreated missing workspace")
				}
			}
		})
	}
}

func TestProtectedDataInterruptedPublication(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	if err := protectedEnsure(p, s, 0, "op_create", true); err != nil {
		t.Fatal(err)
	}
	dir := p.instanceDir(s.InstanceID)
	r, _ := p.lookup(s.InstanceID)
	r.Staged = ".new-" + s.InstanceID + "-fixture"
	stage := filepath.Join(filepath.Dir(dir), r.Staged)
	if err := os.Rename(dir, stage); err != nil {
		t.Fatal(err)
	}
	if err := p.withRecords(t.Context(), func() error {
		p.recs[s.InstanceID] = r
		return p.saveLocked()
	}); err != nil {
		t.Fatal(err)
	}
	other, err := New(p.o)
	if err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(other, s, 0, "op_other", false); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatalf("wrong owner on resume: %v", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(other, s, 0, "op_create", false); err == nil {
		t.Fatal("published over an existing directory")
	}
	if err := verifyData(stage, *r.Data); err != nil {
		t.Fatalf("lost original staged data: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(other, s, 0, "op_create", false); err != nil {
		t.Fatal(err)
	}
	if err := verifyData(dir, *r.Data); err != nil {
		t.Fatal(err)
	}
}

func TestProtectedDataRejectsUnsafeMarkerAndWrongLegacyUID(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	if err := p.Ensure(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	p.o.UIDBase++
	if err := protectedEnsure(p, s, 0, "op_upgrade", false); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatalf("accepted mismatched UID: %v", err)
	}
	p.o.UIDBase--
	if err := protectedEnsure(p, s, 0, "op_upgrade", false); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(p.instanceDir(s.InstanceID), dataOwnerFile)
	if err := os.Chmod(marker, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p, s, 0, "op_upgrade", false); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatalf("accepted invalid marker permissions: %v", err)
	}
	if err := os.Chmod(marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(marker, marker+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dataOwnerFile+".original", marker); err != nil {
		t.Fatal(err)
	}
	if err := protectedEnsure(p, s, 0, "op_upgrade", false); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatalf("accepted symlinked marker: %v", err)
	}
}

func TestSSHIdentityCertificateAndTokenPublication(t *testing.T) {
	t.Parallel()
	instance := ids.New(ids.Instance)
	ca, caPEM, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	key, csr, err := pki.NewKeyAndCSR(instance)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	write := func(name string, data []byte) {
		t.Helper()
		if err := dir.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ca.pem", caPEM)
	write("instance-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for _, ttl := range []time.Duration{time.Hour, -time.Second} {
		cert, err := ca.SignInstance(csr, instance, ttl)
		if err != nil {
			t.Fatal(err)
		}
		write("instance.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
		if err := publishToken(dir, instance, "fixture", "", func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		_, err = dir.Lstat("bootstrap-token")
		if ttl > 0 && !errors.Is(err, os.ErrNotExist) {
			t.Fatal("issued token despite valid certificate")
		}
		if ttl < 0 && err != nil {
			t.Fatal("expired certificate prevented token renewal")
		}
	}
}

func TestProtectedRetryReloadsUnitAfterFailedDaemonReload(t *testing.T) {
	t.Parallel()
	p, s := newDataTestProvider(t, nil)
	run := p.o.Run
	reloads := 0
	p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "systemctl" && args[0] == "daemon-reload" {
			reloads++
			if reloads == 1 {
				return nil, errors.New("injected daemon-reload failure")
			}
		}
		if name == "systemctl" && args[0] == "start" && reloads < 2 {
			t.Fatal("started a unit before reloading its definition")
		}
		return run(ctx, name, args...)
	}
	if err := protectedEnsure(p, s, 0, "op_create", true); err == nil {
		t.Fatal("ignored daemon-reload failure")
	}
	if err := protectedEnsure(p, s, 0, "op_create", false); err != nil || reloads != 2 {
		t.Fatalf("reload retry count=%d err=%v", reloads, err)
	}
}
