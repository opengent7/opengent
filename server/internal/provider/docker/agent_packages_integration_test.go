//go:build integration

package docker

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestAgentPackageMountsOnDocker(t *testing.T) {
	ctx := context.Background()
	cache := t.TempDir()
	sha := strings.Repeat("ab", 32)
	if err := os.MkdirAll(filepath.Join(cache, sha), 0o755); err != nil { //nolint:gosec // 容器内非 root 用户读取挂载的制品
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, sha, "hello"), []byte("from-package\n"), 0o644); err != nil { //nolint:gosec // 同上
		t.Fatal(err)
	}
	p, err := New(Options{
		ReadOnlyRootfs: true, StopGrace: 2 * time.Second, SubnetPool: netip.MustParsePrefix("10.214.0.0/16"), AgentPackageDir: cache,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	dir := "/opt/opengent/agents/claude-code/2.1.300"
	spec := Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36", CPUMillis: 500, MemoryBytes: 128 << 20,
		Cmd:           []string{"sh", "-c", "cat " + dir + "/hello; touch " + dir + "/x 2>/dev/null || echo read-only; sleep 300"},
		AgentPackages: []AgentPackageMount{{Agent: "claude-code", Version: "2.1.300", SHA256: sha}},
	}
	t.Cleanup(func() {
		_ = p.Delete(ctx, spec.InstanceID, false)
		_, _ = p.cli.NetworkRemove(ctx, p.instanceNetwork(spec.InstanceID, spec.TenantID), client.NetworkRemoveOptions{})
	})
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	var out string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		rc, err := p.cli.ContainerLogs(ctx, containerName(spec.InstanceID), client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		_, _ = stdcopy.StdCopy(&buf, &buf, rc)
		_ = rc.Close()
		if out = buf.String(); strings.Contains(out, "read-only") {
			break
		}
	}
	if !strings.Contains(out, "from-package") || !strings.Contains(out, "read-only") {
		t.Fatalf("container output: %q", out)
	}
	inUse, err := p.AgentPackagesInUse(ctx)
	if err != nil || !inUse[sha] {
		t.Fatalf("in use: %v %v", inUse, err)
	}
	insp, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := insp.Container.ID

	spec.AgentPackages = nil
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, err = p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if insp.Container.ID == first || insp.Container.Config.Labels[LabelAgentPackages] != "" {
		t.Fatalf("container was not recreated without the package: %s %v", insp.Container.ID, insp.Container.Config.Labels)
	}
}
