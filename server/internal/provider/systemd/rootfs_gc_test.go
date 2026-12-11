package systemd

import (
	"context"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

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

func TestPruneImagesPreservesInFlightDetachedPull(t *testing.T) {
	blobArrived := make(chan struct{}, 1)
	releaseBlob := make(chan struct{})
	ref, _ := runtimeRegistry(t, func(r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			select {
			case blobArrived <- struct{}{}:
			default:
			}
			<-releaseBlob
		}
	})
	base := t.TempDir()
	p, err := New(Options{
		DataDir: filepath.Join(base, "data"),
		UnitDir: filepath.Join(base, "units"),
		Run:     func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
		Chown:   func(string, int, int) error { return nil },
		NetNS:   &fakeNetNS{created: map[string]bool{}},
	})
	if err != nil {
		t.Fatal(err)
	}

	callerCtx, cancelCaller := context.WithCancel(t.Context())
	firstErr := make(chan error, 1)
	go func() {
		_, err := p.o.Pull(callerCtx, ref, "")
		firstErr <- err
	}()
	<-blobArrived
	// 调用方取消后后台共享拉取继续执行，PruneImages 不得清理在途的 .pull-* 临时目录。
	cancelCaller()
	if err := <-firstErr; err == nil {
		t.Fatal("expected canceled caller error")
	}
	removed, err := p.PruneImages(t.Context(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Fatalf("PruneImages deleted active in-flight pull directory: %v", removed)
	}

	close(releaseBlob)
	root, err := p.o.Pull(t.Context(), ref, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "marker")); err != nil {
		t.Fatalf("background pull did not publish valid rootfs: %v", err)
	}
}
