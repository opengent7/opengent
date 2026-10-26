//go:build integration

package test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestInstanceSnapshotAndRebuildOnDocker 覆盖快照与重建的生命周期操作（M2 S4，完成标准第 2 项）：真实 Docker 节点上的
// 实例经控制面创建手动快照（运行中与已停止各一次，完成后回到原状态），再重建（销毁容器与卷、重新创建并从快照恢复），
// 数据完整；指定较早的快照重建时回到那时的数据。对象存储只有密文。
func TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {
	ctx := context.Background()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	// 对象存储：控制面（测试进程）与实例都经宿主机在 Docker 默认网桥上的地址 + 发布的端口访问（预签名地址按这个地址
	// 签名）。实例使用 reachableSubnetPool，才能访问宿主机地址。
	const bucket = "opengent-snapshots"
	s3, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: snapshotS3Image, Cmd: []string{"server", "/data"},
			Env:          map[string]string{"MINIO_ROOT_USER": "opengent", "MINIO_ROOT_PASSWORD": "opengent-secret"},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/minio/health/live").WithPort("9000/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s3.Terminate(context.Background()) })
	mapped, err := s3.MappedPort(ctx, "9000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	_, hostAddr := reachableFromContainers(t)
	gw, _, _ := net.SplitHostPort(hostAddr)
	endpoint := net.JoinHostPort(gw, mapped.Port())
	objects, err := objectstore.New(objectstore.Config{
		Endpoint: endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret",
		Region: "us-east-1", AddressingStyle: objectstore.AddressingPath, PresignTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := objects.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}

	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret", Region: "us-east-1",
			AddressingStyle: config.AddressingPath, PresignTTL: 10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, image)

	target := c.do(http.MethodPost, "/targets", map[string]any{"name": "local-docker", "type": "docker"}, bearer(w.adminA), h).str("id")
	token := c.do(http.MethodPost, "/targets/"+target+"/registration-tokens", nil, bearer(w.adminA), h).str("token")
	stateDir := t.TempDir()
	if _, err := app.RegisterNode(ctx, app.NodeRegistration{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()), Token: token, StateDir: stateDir,
	}, discard); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		_ = app.RunNode(runCtx, app.NodeOptions{StateDir: stateDir, SubnetPool: reachableSubnetPool, Egress: app.EgressOpen, Development: true}, discard)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	eventually(t, "node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+target+"/nodes", nil, bearer(w.adminA), h).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "snap", "project_id": w.p1, "instance_class": "small-1c2g"}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	name := "og-" + id
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := dockerLogs(name)
			t.Logf("container logs:\n%s", out)
		}
		_, _ = cli.ContainerRemove(ctx, name, dockerclient.ContainerRemoveOptions{Force: true})
		for _, v := range []string{name + "-home", name + "-workspace"} {
			_, _ = cli.VolumeRemove(ctx, v, dockerclient.VolumeRemoveOptions{Force: true})
		}
		// 开放模式下租户网络在实例删除后保留（docker.Provider.removeInstanceNetwork），测试自己删除，避免每次运行在宿主机上
		// 留下一个 og-{租户} 网络并占用地址池中的子网。
		_, _ = cli.NetworkRemove(ctx, "og-"+w.tenantA, dockerclient.NetworkRemoveOptions{})
	})
	lp.waitState(t, id, "running")
	write := func(content string) {
		t.Helper()
		dockerExec(t, "10001", name, "sh", "-c",
			"mkdir -p /workspace/proj /home/agent/.t3 && printf '"+content+"' > /workspace/proj/data.txt && printf '"+content+"' > /home/agent/.t3/state")
	}
	read := func() string {
		t.Helper()
		return strings.TrimSpace(dockerExec(t, "10001", name, "sh", "-c", "cat /workspace/proj/data.txt; echo; cat /home/agent/.t3/state"))
	}
	waitOp := func(opID string) map[string]any {
		t.Helper()
		var op response
		deadline := time.Now().Add(3 * time.Minute)
		for time.Now().Before(deadline) {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h)
			if s := op.str("status"); s == "succeeded" || s == "failed" {
				return op.body
			}
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatalf("operation %s did not finish: %v", opID, op.body)
		return nil
	}
	snapshotOf := func(snapID string) response {
		return c.do(http.MethodGet, "/instances/"+id+"/snapshots/"+snapID, nil, bearer(w.memberA), h)
	}

	// 一个不变的大文件（格式 v2 的去重以块为单位：后续快照不应重复上传它）。
	dockerExec(t, "10001", name, "sh", "-c", "mkdir -p /workspace/big && dd if=/dev/urandom of=/workspace/big/blob.bin bs=1M count=32 2>/dev/null")
	scope, _ := objectstore.TenantScope(w.tenantA)
	packsPrefix, _ := scope.Key("instances", id, "packs")

	// 运行中的实例：排空、停止 T3、打包上传后重新启动 T3，回到 running。
	write("v1")
	r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "snapshotting" {
		t.Fatalf("instance must be snapshotting: %v", instOf(r))
	}
	op := opOf(r)
	snapV1, _ := op["snapshot_id"].(string)
	if snapV1 == "" {
		t.Fatalf("snapshot operation without snapshot_id: %v", op)
	}
	if res := waitOp(op["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("snapshot of a running instance: %v", res)
	}
	lp.waitState(t, id, "running")
	s := snapshotOf(snapV1)
	firstBytes := s.body["size_bytes"].(float64)
	if s.str("status") != "available" || firstBytes < 32<<20 || s.str("type") != "manual" || s.body["format_version"].(float64) != 2 {
		t.Fatalf("snapshot after upload: %v", s.body)
	}
	// 对象只有密文：pack 与索引中都没有明文的路径与内容。
	packs, err := objects.List(ctx, scope, packsPrefix)
	if err != nil || len(packs) == 0 {
		t.Fatalf("snapshot packs: %v %v", packs, err)
	}
	indexKey, _ := scope.Key("instances", id, "snapshots", snapV1, "index")
	for _, k := range []string{packs[0].Key, indexKey} {
		rc, _, err := objects.Get(ctx, scope, k)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if len(raw) == 0 || bytes.Contains(raw, []byte("proj/data.txt")) || bytes.Contains(raw, []byte("blob.bin")) {
			t.Fatalf("snapshot object %s must be encrypted", k)
		}
	}

	// 已停止的实例：只启动容器打包，完成后再停止，回到 stopped。
	write("v2")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	snapV2, _ := opOf(r)["snapshot_id"].(string)
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("snapshot of a stopped instance: %v", res)
	}
	lp.waitState(t, id, "stopped")
	if insp, err := cli.ContainerInspect(ctx, name, dockerclient.ContainerInspectOptions{}); err != nil || insp.Container.State.Running {
		t.Fatalf("the container must be stopped again after the snapshot: %v", err)
	}
	// 第二份快照只上传变化的块：大文件不重复上传，引用总量包括共享的部分。
	s2 := snapshotOf(snapV2)
	if s2.str("status") != "available" || s2.body["size_bytes"].(float64) > firstBytes*0.5 ||
		s2.body["referenced_bytes"].(float64) < 32<<20 {
		t.Fatalf("incremental snapshot: first added %.0f bytes, second %v", firstBytes, s2.body)
	}

	// 重建：重建前快照 → 删除容器与卷 → 重新创建 → 恢复 → running。数据是重建前的最新内容。
	expect(t, c.do(http.MethodPost, "/instances/"+id+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	write("v3")
	oldVolume, err := cli.VolumeInspect(ctx, name+"-workspace", dockerclient.VolumeInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if instOf(r)["state"] != "rebuilding" {
		t.Fatalf("instance must be rebuilding: %v", instOf(r))
	}
	pre, _ := opOf(r)["snapshot_id"].(string)
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("rebuild: %v", res)
	}
	lp.waitState(t, id, "running")
	if s := snapshotOf(pre); s.str("type") != "pre_rebuild" || s.str("status") != "available" {
		t.Fatalf("pre-rebuild snapshot: %v", s.body)
	}
	newVolume, err := cli.VolumeInspect(ctx, name+"-workspace", dockerclient.VolumeInspectOptions{})
	if err != nil || newVolume.Volume.CreatedAt == oldVolume.Volume.CreatedAt {
		t.Fatalf("rebuild must recreate the volumes: %v", err)
	}
	if got := read(); got != "v3\nv3" {
		t.Fatalf("data after rebuild = %q, want v3 in both volumes", got)
	}

	// 从指定的较早快照重建：回到 v1。
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{"snapshot_id": snapV1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if opOf(r)["restore_snapshot_id"] != snapV1 {
		t.Fatalf("rebuild must restore the requested snapshot: %v", opOf(r))
	}
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("rebuild from an older snapshot: %v", res)
	}
	lp.waitState(t, id, "running")
	if got := read(); got != "v1\nv1" {
		t.Fatalf("data after rebuilding from the first snapshot = %q, want v1", got)
	}

	// 快照列表：四份（两份手动、两份重建前），最新的在前。
	list := c.do(http.MethodGet, "/instances/"+id+"/snapshots", nil, bearer(w.memberA), h)
	items, _ := list.body["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("snapshots: %v", list.body)
	}

	// 删除第一份快照（其 pack 仍被后续快照引用）：其他快照照样能恢复。
	expect(t, c.do(http.MethodDelete, "/instances/"+id+"/snapshots/"+snapV1, nil, bearer(w.memberA), h), http.StatusNoContent, "")
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{"snapshot_id": snapV2}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("rebuild after deleting the first snapshot: %v", res)
	}
	lp.waitState(t, id, "running")
	if got := read(); got != "v2\nv2" {
		t.Fatalf("data after rebuilding from the second snapshot = %q, want v2", got)
	}
	// 删除全部快照：不再被引用的 pack 都被回收。
	for _, it := range c.do(http.MethodGet, "/instances/"+id+"/snapshots", nil, bearer(w.memberA), h).body["items"].([]any) {
		expect(t, c.do(http.MethodDelete, "/instances/"+id+"/snapshots/"+it.(map[string]any)["id"].(string), nil, bearer(w.memberA), h), http.StatusNoContent, "")
	}
	if left, err := objects.List(ctx, scope, packsPrefix); err != nil || len(left) != 0 {
		t.Fatalf("unreferenced packs must be collected: %d left, %v", len(left), err)
	}
	snapsPrefix, _ := scope.Key("instances", id, "snapshots")
	if left, _ := objects.List(ctx, scope, snapsPrefix); len(left) != 0 {
		t.Fatalf("snapshot objects left: %v", left)
	}
}
