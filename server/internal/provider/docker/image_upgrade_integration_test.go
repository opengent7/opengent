//go:build integration

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 换镜像（自定义镜像 CI5 的 :upgrade / Runtime 升级）：容器按新镜像重建，家目录与工作区的持久卷保持；之后旧镜像不再被
// 使用，按 LRU 回收（只回收本测试创建的镜像）。
func TestCustomImageUpgradeKeepsVolumes(t *testing.T) {
	ctx := context.Background()
	p := newProvider(t)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	repo := "localhost/opengent/t-" + strings.ToLower(ids.New(ids.Tenant)[4:]) + "/ci5-upgrade"
	v1, v2 := repo+":v1-"+suffix, repo+":v2-"+suffix
	spec := Spec{
		InstanceID: ids.New(ids.Instance), TenantID: ids.New(ids.Tenant), Image: v1,
		CPUMillis: 500, MemoryBytes: 128 << 20, Cmd: []string{"sleep", "300"},
	}
	t.Cleanup(func() {
		_ = p.Delete(context.Background(), spec.InstanceID, false)
		_, _ = p.cli.NetworkRemove(context.Background(), p.instanceNetwork(spec.InstanceID, spec.TenantID), client.NetworkRemoveOptions{})
		for _, ref := range []string{v1, v2} {
			_, _ = p.cli.ImageRemove(context.Background(), ref, client.ImageRemoveOptions{Force: true})
		}
	})
	for i, ref := range []string{v1, v2} {
		buildVersionImage(t, p, ref, "v"+strconv.Itoa(i+1))
	}
	if !IsTenantImageRef(v1) {
		t.Fatalf("%s must look like a tenant image", v1)
	}

	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	first, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if code := execExitCode(t, p, first.Container.ID, []string{
		"sh", "-c",
		"grep -q v1 /image-version && echo keep > /home/agent/data && echo ws > /workspace/data",
	}); code != 0 {
		t.Fatalf("write data on v1: exit %d", code)
	}

	spec.Image = v2
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	second, err := p.cli.ContainerInspect(ctx, containerName(spec.InstanceID), client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Container.ID == first.Container.ID || second.Container.Config.Image != v2 {
		t.Fatalf("the image change must recreate the container: %s -> %s (%s)", first.Container.ID, second.Container.ID, second.Container.Config.Image)
	}
	if code := execExitCode(t, p, second.Container.ID, []string{
		"sh", "-c",
		"grep -q v2 /image-version && grep -q keep /home/agent/data && grep -q ws /workspace/data",
	}); code != 0 {
		t.Fatalf("persistent volumes must survive the image change: exit %d", code)
	}

	// v1 不再被任何容器使用：回收；v2 正在使用：保留。
	p.imageFilter = func(refs []string) bool {
		return slices.ContainsFunc(refs, func(r string) bool { return strings.HasPrefix(r, repo+":") })
	}
	p.SetImageCachePolicy(ImageCachePolicy{MaxBytes: 1, MinIdle: time.Nanosecond, MaxIdle: 365 * 24 * time.Hour})
	removed, err := p.PruneImages(ctx, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("removed %v, want only the old image", removed)
	}
	if _, err := p.cli.ImageInspect(ctx, v1); !errdefs.IsNotFound(err) {
		t.Fatalf("old image must be removed: %v", err)
	}
	if _, err := p.cli.ImageInspect(ctx, v2); err != nil {
		t.Fatalf("image in use must be kept: %v", err)
	}
}

// buildVersionImage 构建一个带版本文件的小镜像（FROM busybox）。
func buildVersionImage(t *testing.T, p *Provider, tag, version string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dockerfile := []byte("FROM busybox:1.36\nLABEL opengent.test=ci5-upgrade\nRUN echo " + version + " > /image-version\n")
	if err := tw.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o644, Size: int64(len(dockerfile))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(dockerfile); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := p.cli.ImageBuild(context.Background(), &buf, client.ImageBuildOptions{Tags: []string{tag}, Remove: true})
	if err != nil {
		t.Fatalf("build %s: %v", tag, err)
	}
	out, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if bytes.Contains(out, []byte(`"error"`)) {
		t.Fatalf("build %s: %s", tag, out)
	}
}
