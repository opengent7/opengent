//go:build integration

package docker

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
)

var legacyIdentityImage = flag.String("docker-legacy-runtime", "", "locally cached legacy runtime image for the Python identity compatibility test")

func TestProtectedDockerLifecycle(t *testing.T) {
	ctx := t.Context()
	p := newProvider(t)
	p.opts.Scope = "test-" + rand.Text()
	spec := Spec{InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36", Cmd: []string{"sleep", "300"}}
	t.Cleanup(func() {
		if err := p.Delete(context.Background(), spec.InstanceID, false); err != nil {
			t.Error(err)
		}
		_, _ = p.cli.NetworkRemove(context.Background(), p.instanceNetwork(spec.InstanceID, spec.TenantID), client.NetworkRemoveOptions{})
	})
	owner := ids.New(ids.Operation)
	ensure := func(create bool) string {
		t.Helper()
		id, verified, err := p.EnsureWithDataProtection(ctx, spec, 0, owner, create)
		if err != nil || !verified || id == "" {
			t.Fatalf("protected ensure verified=%t err=%v", verified, err)
		}
		return id
	}
	first := ensure(true)
	if ensure(false) != first {
		t.Fatal("replayed ensure recreated container")
	}
	for _, tc := range []struct {
		generation int32
		owner      string
	}{{1, owner}, {0, "op_other"}} {
		if _, ok, err := p.EnsureWithDataProtection(ctx, spec, tc.generation, tc.owner, false); ok || !errors.Is(err, provider.ErrDataAuthorization) {
			t.Fatal("foreign grant accepted")
		}
	}
	if err := p.Ensure(ctx, spec); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatal("legacy request bypassed protection")
	}
	spec.CPUMillis = 250
	if ensure(false) == first {
		t.Fatal("spec change did not recreate container")
	}
	if err := p.Delete(ctx, spec.InstanceID, true); err != nil {
		t.Fatal(err)
	}
	if absent, err := p.VerifyStorageAbsent(ctx, spec.InstanceID); err != nil || absent {
		t.Fatal("retained pair reported absent")
	}
	ensure(false)
	if err := p.Delete(ctx, spec.InstanceID, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workVolume(spec.InstanceID), homeVolume(spec.InstanceID)} {
		if _, err := p.cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := p.EnsureWithDataProtection(ctx, spec, 0, owner, false); ok || !errors.Is(err, provider.ErrDataAuthorization) {
			t.Fatal("missing volume silently recreated")
		}
		if _, err := p.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); !errdefs.IsNotFound(err) {
			t.Fatal("missing volume reappeared")
		}
	}
	if _, ok, err := p.EnsureWithDataProtection(ctx, spec, 1, ids.New(ids.Operation), true); err != nil || !ok {
		t.Fatalf("authorized new generation failed: %v", err)
	}
}

func TestDockerIdentityExec(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	p := newProvider(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "og-identity")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../../../cmd/og-init") //nolint:gosec // fixed package and test path
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build og-identity: %v %s", err, out)
	}
	type imageCase struct {
		name, image         string
		native, unsupported bool
	}
	cases := []imageCase{{"fixed helper without shell", "busybox:1.36", true, false}, {"no helper or python", "busybox:1.36", false, true}}
	if *legacyIdentityImage != "" {
		cases = append(cases, imageCase{"pre-helper runtime", *legacyIdentityImage, false, false})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			instance, tenant := ids.New(ids.Instance), ids.New(ids.Tenant)
			name := containerName(instance)
			owner := ids.New(ids.Operation)
			grant := &dataGrant{generation: 0, owner: owner, create: true}
			spec := Spec{TenantID: tenant, InstanceID: instance, Image: tc.image, data: grant}
			t.Cleanup(func() {
				if err := p.Delete(context.Background(), instance, false); err != nil {
					t.Error(err)
				}
			})
			if err := p.ensureDataVolumes(ctx, spec, nil); err != nil {
				t.Fatal(err)
			}
			args := []string{
				"run", "-d", "--pull=never", "--network=none", "--name", name,
				"--cap-drop=ALL", "--security-opt=no-new-privileges",
				"--label", LabelManaged + "=true", "--label", LabelInstance + "=" + instance,
				"--label", LabelTenant + "=" + tenant, "--env", "OPENGENT_INSTANCE_ID=" + instance,
				"--tmpfs", "/var/lib/opengent-runtime:rw,nosuid,nodev,noexec,size=16m,uid=10002,gid=10002,mode=0700",
				"--entrypoint", "/bin/sh",
			}
			labels := map[string]string{}
			grant.label(labels)
			for k, v := range labels {
				args = append(args, "--label", k+"="+v)
			}
			args = append(args, "--mount", "type=volume,src="+homeVolume(instance)+",dst=/home/agent", "--mount", "type=volume,src="+workVolume(instance)+",dst=/workspace")
			cmd := "exec sleep 300"
			if tc.native {
				args = append(args, "--mount", "type=bind,src="+binary+",dst=/fixture,readonly")
				cmd = "mkdir -p /opt/opengent/runtime && cp /fixture /opt/opengent/runtime/og-identity && rm /bin/sh && exec sleep 300"
			} else {
				args = append(args, "--read-only")
			}
			args = append(args, tc.image, "-c", cmd)
			out, err := exec.CommandContext(ctx, "docker", args...).Output() //nolint:gosec // test-owned isolated container, no registry pulls
			if err != nil {
				t.Fatal(err)
			}
			id := strings.TrimSpace(string(out))

			run := func(cmd ...string) {
				t.Helper()
				if tc.native {
					cmd = append([]string{"/bin/busybox"}, cmd...)
				}
				args := append([]string{"exec", "-u", "10002:10002", id}, cmd...)
				if err := exec.CommandContext(ctx, "docker", args...).Run(); err != nil { //nolint:gosec // fixed fixture commands
					t.Fatalf("runtime fixture command failed: %v", err)
				}
			}
			if tc.native {
				run("test", "!", "-e", "/bin/sh")
			}
			run("mkdir", "-m", "700", runtimeIdentityDir)
			run("sh", "-c", "umask 077 && echo 1 > /var/lib/opengent-runtime/identity/.needs-token")
			input := rand.Text()
			spec.InPlaceIdentityRepair = true
			spec.Env = map[string]string{envTunnelToken: input}
			st, err := p.Status(ctx, instance)
			if err != nil {
				t.Fatal(err)
			}
			got, verified, err := p.EnsureWithDataProtection(ctx, spec, 0, owner, false)
			if tc.unsupported {
				if !errors.Is(err, errIdentityUnavailable) {
					t.Fatalf("unsupported runtime: %v", err)
				}
				return
			}
			if err != nil || st.Detail != DetailIdentityMissing || !verified || got != id {
				t.Fatalf("marker=%s delivery=%v", st.Detail, err)
			}
			run("sh", "-c", `cd /var/lib/opengent-runtime/identity && test "$(stat -c %u:%g:%a bootstrap-token)" = 10002:10002:600 && test -s .needs-token && mv bootstrap-token bootstrap-token.pending`)
			if got, verified, err := p.EnsureWithDataProtection(ctx, spec, 0, owner, false); err != nil || !verified || got != id {
				t.Fatalf("repeated identity repair: %v", err)
			}
			run("sh", "-c", "cd /var/lib/opengent-runtime/identity && test ! -e bootstrap-token && test -s bootstrap-token.pending")
			p.identityWaitTimeout = 400 * time.Millisecond
			defer func() { p.identityWaitTimeout = 0 }()
			if err := p.deliverBootstrapTokenIfNeeded(ctx, spec, id, rand.Text()); err == nil {
				t.Fatal("conflicting reservation replaced")
			}
			p.identityWaitTimeout = defaultIdentityWaitTimeout
			run("sh", "-c", "cd /var/lib/opengent-runtime/identity && test ! -e bootstrap-token && rm bootstrap-token.pending && chmod 0755 .")
			if err := p.deliverBootstrapTokenIfNeeded(ctx, spec, id, input); !errors.Is(err, errIdentityRefused) {
				t.Fatalf("unsafe mode: %v", err)
			}
			run("sh", "-c", "cd /var/lib/opengent-runtime/identity && chmod 0700 . && ln -s .needs-token bootstrap-token")
			if err := p.deliverBootstrapTokenIfNeeded(ctx, spec, id, input); !errors.Is(err, errIdentityRefused) {
				t.Fatalf("symlink check: %v", err)
			}
		})
	}
}
