//go:build integration

package test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"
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

	// 对象存储：实例在租户网络中按别名 silo 访问（预签名地址按这个地址签名）；测试进程经发布的端口检查对象。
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
	endpoint, err := s3.PortEndpoint(ctx, "9000/tcp", "")
	if err != nil {
		t.Fatal(err)
	}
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
			Endpoint: "silo:9000", Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret", Region: "us-east-1",
			AddressingStyle: config.AddressingPath, PresignTTL: 10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, image)

	// 租户网络先建好并接入对象存储（开放模式下 Provider 沿用已有的租户网络）。
	netName := "og-" + w.tenantA
	if _, err := cli.NetworkCreate(ctx, netName, dockerclient.NetworkCreateOptions{Driver: "bridge"}); err != nil {
		t.Fatal(err)
	}
	s3ID := s3.GetContainerID()
	if _, err := cli.NetworkConnect(ctx, netName, dockerclient.NetworkConnectOptions{
		Container: s3ID, EndpointConfig: &network.EndpointSettings{Aliases: []string{"silo"}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = cli.NetworkDisconnect(context.Background(), netName, dockerclient.NetworkDisconnectOptions{Container: s3ID, Force: true})
		_, _ = cli.NetworkRemove(context.Background(), netName, dockerclient.NetworkRemoveOptions{})
	})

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
		_ = app.RunNode(runCtx, app.NodeOptions{StateDir: stateDir, SubnetPool: testSubnetPool, Egress: app.EgressOpen, Development: true}, discard)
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
	if s.str("status") != "available" || s.body["size_bytes"].(float64) <= 0 || s.str("type") != "manual" {
		t.Fatalf("snapshot after upload: %v", s.body)
	}
	// 对象只有密文：段以加密格式头开始，不含明文标记。
	scope, _ := objectstore.TenantScope(w.tenantA)
	prefix, _ := scope.Key("instances", id, "snapshots", snapV1)
	segs, err := objects.List(ctx, scope, prefix)
	if err != nil || len(segs) == 0 {
		t.Fatalf("snapshot segments: %v %v", segs, err)
	}
	rc, _, err := objects.Get(ctx, scope, segs[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.HasPrefix(raw, []byte("OGSNAP1\n")) || bytes.Contains(raw, []byte("proj/data.txt")) {
		t.Fatal("snapshot objects must be encrypted")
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
	if snapshotOf(snapV2).str("status") != "available" {
		t.Fatalf("snapshot of the stopped instance: %v", snapshotOf(snapV2).body)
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
	if items, _ := list.body["items"].([]any); len(items) != 4 {
		t.Fatalf("snapshots: %v", list.body)
	}
}
