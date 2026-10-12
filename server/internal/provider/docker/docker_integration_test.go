//go:build integration

package docker

import (
	"bytes"
	"context"
	"io"
	"net/netip"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// echoCmd 在 7443 端口回显，模拟 Runtime Agent 的转发端口。
var echoCmd = []string{"sh", "-c", "while true; do nc -l -p 7443 -e cat; done"}

func newProvider(t *testing.T) *Provider {
	t.Helper()
	// 固定地址池：Docker 默认池在部分开发机上分配到宿主机无法路由的网段。
	p, err := New(Options{ReadOnlyRootfs: true, StopGrace: 2 * time.Second, SubnetPool: netip.MustParsePrefix("10.214.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestInstanceLifecycle(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t)
	spec := Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: "busybox:1.36",
		CPUMillis: 500, MemoryBytes: 128 << 20, Env: map[string]string{"OPENGENT_INSTANCE_ID": "x"}, Cmd: echoCmd,
	}
	t.Cleanup(func() {
		_ = p.Delete(ctx, spec.InstanceID, false)
		_, _ = p.cli.NetworkRemove(ctx, p.instanceNetwork(spec.InstanceID, spec.TenantID), client.NetworkRemoveOptions{})
	})

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := insp.Container
	if !c.State.Running || c.Config.Labels[LabelInstance] != spec.InstanceID || c.Config.Labels[LabelTenant] != spec.TenantID {
		t.Fatalf("container: running=%v labels=%v", c.State.Running, c.Config.Labels)
	}
	// 安全设置（需求文档 §8.4.2）。
	h := c.HostConfig
	if !h.ReadonlyRootfs || len(h.CapDrop) != 1 || h.CapDrop[0] != "ALL" || h.NanoCPUs != 500_000_000 || h.Memory != 128<<20 ||
		len(h.SecurityOpt) != 1 || h.RestartPolicy.Name != "unless-stopped" || len(h.PortBindings) != 0 {
		t.Fatalf("host config: %+v", h)
	}
	firstID := c.ID

	// 幂等：规格不变时不重建。
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, _ = p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if insp.Container.ID != firstID {
		t.Fatal("unchanged spec must not recreate the container")
	}

	// 经租户网络访问实例端口。
	echo(t, p, spec.InstanceID)

	// 停止 / 启动。
	if err := p.Stop(ctx, spec.InstanceID, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateStopped {
		t.Fatalf("after stop: %+v", st)
	}
	if _, err := p.Dial(ctx, spec.InstanceID, 7443); err == nil {
		t.Fatal("dialing a stopped instance must fail")
	}
	// Ensure 会把已停止的实例重新启动。
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateRunning {
		t.Fatalf("after ensure: %+v", st)
	}

	// 规格变化：重建容器，卷保留。
	spec.CPUMillis = 1000
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	insp, _ = p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if insp.Container.ID == firstID || insp.Container.HostConfig.NanoCPUs != 1_000_000_000 {
		t.Fatal("changed spec must recreate the container")
	}

	// 模拟 Node Agent 重启：新的 Provider 对账时仍看到运行中的实例。
	p2 := newProvider(t)
	list, err := p2.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range list {
		if s.InstanceID == spec.InstanceID {
			found = s.State == StateRunning
		}
	}
	if !found {
		t.Fatalf("reconcile must report the running instance: %+v", list)
	}
	echo(t, p2, spec.InstanceID)

	// 删除容器但保留卷；再删除卷。
	if err := p.Delete(ctx, spec.InstanceID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.Status(ctx, spec.InstanceID); st.State != StateMissing {
		t.Fatalf("after delete: %+v", st)
	}
	if _, err := p.cli.VolumeInspect(ctx, homeVolume(spec.InstanceID), client.VolumeInspectOptions{}); err != nil {
		t.Fatalf("volume must be kept: %v", err)
	}
	if err := p.Delete(ctx, spec.InstanceID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.cli.VolumeInspect(ctx, homeVolume(spec.InstanceID), client.VolumeInspectOptions{}); !errdefs.IsNotFound(err) {
		t.Fatalf("volume must be removed: %v", err)
	}
	// 删除是幂等的。
	if err := p.Delete(ctx, spec.InstanceID, false); err != nil {
		t.Fatal(err)
	}
}

// echo 经实例端口验证回显。新建网络后宿主机到该网段的路由可能稍后才生效，被丢弃的 SYN 会让单次连接
// 一直挂起，因此每次尝试使用短超时并在总时限内反复重试。
func echo(t *testing.T, p *Provider, instanceID string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := p.Dial(ctx, instanceID, 7443)
		cancel()
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			_, _ = conn.Write([]byte("ping\n"))
			buf := make([]byte, 5)
			_, err = io.ReadFull(conn, buf)
			_ = conn.Close()
			if err == nil && bytes.Equal(buf, []byte("ping\n")) {
				return
			}
		}
		lastErr = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("echo through instance port failed: %v", lastErr)
}

func TestInfo(t *testing.T) {
	c, err := newProvider(t).Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.CPUMillis <= 0 || c.MemoryBytes <= 0 || len(c.SandboxRuntimes) == 0 {
		t.Fatalf("capacity: %+v", c)
	}
}
