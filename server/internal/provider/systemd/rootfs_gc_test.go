package systemd

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

// 展平 rootfs 的引用计数回收：被实例单元（含保留卷的实例）引用的目录永不删除；不再被引用的目录满 24 小时后删除；中断的
// 拉取留下的临时目录直接删除。
func TestPruneRootfs(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	runtimes := filepath.Join(data, "runtimes")
	mkRootfs := func(name string) string {
		t.Helper()
		rootfs := filepath.Join(runtimes, name, "rootfs")
		if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o750); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"passwd", "group"} {
			if err := os.WriteFile(filepath.Join(rootfs, "etc", f), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// 镜像中的只读目录：回收仍能删除。
		ro := filepath.Join(rootfs, "usr", "share")
		if err := os.MkdirAll(ro, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0o500); err != nil { //nolint:gosec // 只读目录（模拟镜像内容）
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runtimes, name, completeMarker), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		return rootfs
	}
	oldRootfs, newRootfs := mkRootfs("sha256-old"), mkRootfs("sha256-new")
	mkRootfs("sha256-orphan")
	if err := os.MkdirAll(filepath.Join(runtimes, ".pull-123", "rootfs"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "units"), 0o700); err != nil {
		t.Fatal(err)
	}
	images := map[string]string{"old": oldRootfs, "new": newRootfs}
	host := &fakeHost{active: map[string]bool{}}
	p, err := New(Options{
		DataDir: data, UnitDir: filepath.Join(base, "units"), Run: host.run,
		Pull:  func(_ context.Context, image, _ string) (string, error) { return images[image], nil },
		Chown: func(string, int, int) error { return nil }, NetNS: &fakeNetNS{created: map[string]bool{}},
		Egress: &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	kept := docker.Spec{InstanceID: "ins_kept", TenantID: "tnt_test", Image: "old"}
	upgraded := docker.Spec{InstanceID: "ins_upgraded", TenantID: "tnt_test", Image: "old"}
	for _, s := range []docker.Spec{kept, upgraded} {
		if err := p.Ensure(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	// 一个实例换到新镜像，另一个实例删除计算资源但保留卷（仍引用旧 rootfs）。
	upgraded.Image = "new"
	if err := p.Ensure(ctx, upgraded); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, kept.InstanceID, true); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	removed, err := p.PruneImages(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{".pull-123"}) {
		t.Fatalf("first pass removed %v", removed)
	}
	// 未满 24 小时不删除。
	if removed, _ = p.PruneImages(ctx, now.Add(RootfsUnreferencedTTL-time.Minute)); len(removed) != 0 {
		t.Fatalf("removed before the TTL: %v", removed)
	}
	removed, err = p.PruneImages(ctx, now.Add(RootfsUnreferencedTTL))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"sha256-orphan"}) {
		t.Fatalf("after the TTL removed %v", removed)
	}
	for _, dir := range []string{oldRootfs, newRootfs} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("referenced rootfs removed: %s", dir)
		}
	}
	// 保留卷的实例被彻底删除后，旧 rootfs 不再被引用：重新计时，满 24 小时后删除。
	if err := p.Delete(ctx, kept.InstanceID, false); err != nil {
		t.Fatal(err)
	}
	later := now.Add(48 * time.Hour)
	if removed, _ = p.PruneImages(ctx, later); len(removed) != 0 {
		t.Fatalf("removed without a grace period: %v", removed)
	}
	removed, err = p.PruneImages(ctx, later.Add(RootfsUnreferencedTTL))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"sha256-old"}) {
		t.Fatalf("unreferenced old rootfs: removed %v", removed)
	}
	// 控制面下发的保留时间（第 78 项）：改为 2 小时后，新出现的未引用目录满 2 小时即删除；不大于 0 时恢复默认值。
	p.SetRootfsUnreferencedTTL(2 * time.Hour)
	if err := os.MkdirAll(filepath.Join(p.runtimesDir(), "sha256-short", "rootfs"), 0o750); err != nil {
		t.Fatal(err)
	}
	t0 := later.Add(100 * time.Hour)
	if removed, _ = p.PruneImages(ctx, t0); len(removed) != 0 {
		t.Fatalf("first sighting removed %v", removed)
	}
	if removed, _ = p.PruneImages(ctx, t0.Add(time.Hour)); len(removed) != 0 {
		t.Fatalf("removed before the configured TTL: %v", removed)
	}
	if removed, _ = p.PruneImages(ctx, t0.Add(2*time.Hour)); !slices.Equal(removed, []string{"sha256-short"}) {
		t.Fatalf("configured TTL: removed %v", removed)
	}
	p.SetRootfsUnreferencedTTL(0)
	if p.rootfsUnreferencedTTL() != RootfsUnreferencedTTL {
		t.Fatalf("reset TTL = %v", p.rootfsUnreferencedTTL())
	}
	if _, err := os.Stat(newRootfs); err != nil {
		t.Fatal("rootfs of the running instance removed")
	}
}
