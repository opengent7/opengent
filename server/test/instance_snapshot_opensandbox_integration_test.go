//go:build integration

package test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	dockerclient "github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestInstanceSnapshotAndRebuildOnOpenSandbox 覆盖沙箱平台目标上的快照与重建（M2 完成标准第 5 项）：真实控制面把实例调度到
// 本机 Docker 后端的 OpenSandbox，实例经实例主动隧道连入；Runtime Agent 经本地 CONNECT 入口与隧道出站把快照写入对象
// 存储（沙箱的网络策略只放行 Gateway）；重建只替换计算沙箱、保留命名卷，并恢复受保护的快照，数据完整。设置
// OPENGENT_TEST_OPENSANDBOX=1 时运行。
func TestInstanceSnapshotAndRebuildOnOpenSandbox(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_OPENSANDBOX") != "1" {
		t.Skip("set OPENGENT_TEST_OPENSANDBOX=1 to run against a local OpenSandbox (Docker backend)")
	}
	ctx := context.Background()
	_, bridge := reachableFromContainers(t)
	bridgeIP, _, _ := net.SplitHostPort(bridge)
	osb, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        openSandboxImage,
			Env:          map[string]string{"SANDBOX_CONFIG_PATH": "/etc/opensandbox/config.toml"},
			ExposedPorts: []string{"8090/tcp"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(fmt.Sprintf(openSandboxConfig, bridgeIP)), ContainerFilePath: "/etc/opensandbox/config.toml", FileMode: 0o644}},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.Mounts = append(hc.Mounts, mount.Mount{Type: mount.TypeBind, Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"})
			},
			WaitingFor: wait.ForHTTP("/health").WithPort("8090/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = osb.Terminate(context.Background()) })
	osbEndpoint, err := osb.PortEndpoint(ctx, "8090/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}

	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))
	image := pushToLocalRegistry(t, runtimeTestImage)

	// 对象存储：控制面签发的预签名地址经 Gateway 的隧道出站访问（测试进程在宿主机网络中）。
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
	s3Endpoint := net.JoinHostPort(bridgeIP, mapped.Port())
	objects, err := objectstore.New(objectstore.Config{
		Endpoint: s3Endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret",
		Region: "us-east-1", AddressingStyle: objectstore.AddressingPath, PresignTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := objects.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}

	// 沙箱只能访问 Gateway：注册服务与 Hub 监听所有地址，以 Docker 默认网桥上的宿主机地址公布。
	enrollListen, enrollPublic := openSandboxPlatformAddress(t)
	hubListen, hubPublic := openSandboxPlatformAddress(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.EnrollListenAddr, cfg.Tunnel.EnrollPublicAddr, cfg.Tunnel.HubPublicAddr = enrollListen, enrollPublic, hubPublic
		cfg.Lifecycle.EnsureTimeout = 5 * time.Minute
		cfg.Lifecycle.ReadyTimeout = 2 * time.Minute
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: s3Endpoint, Bucket: bucket, AccessKey: "opengent", SecretKey: "opengent-secret", Region: "us-east-1",
			AddressingStyle: config.AddressingPath, PresignTTL: 10 * time.Minute,
		}
	})
	serveHubOn(t, lp, hubListen)
	tunnelEgress := egress.NewTunnelEgress(egress.TunnelEgressConfig{SendBlocks: lp.built.InstanceTunnels.RecordEgressBlocks, Logger: discard})
	ectx, stopEgress := context.WithCancel(ctx)
	egressDone := make(chan struct{})
	go func() { tunnelEgress.Run(ectx); close(egressDone) }()
	t.Cleanup(func() { stopEgress(); <-egressDone })
	lp.hub.SetEgress(tunnelEgress)
	// 与 Gateway 相同：实例隧道连上时下发出站策略（D-061）。
	lp.built.InstanceTunnels.SetEgressSync(lp.built.Lifecycle.Queue.EnqueueEgressSyncNow)

	// 测试用 Runtime 镜像没有 tini，直接以 og-init 为入口。
	driver := &opensandbox.Driver{Allow: []string{enrollPublic, hubPublic}, Entrypoint: []string{"/opt/opengent/runtime/og-init"}}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = driver
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": driver})

	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, image)
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": osbEndpoint, "max_concurrency": 2,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": openSandboxAPIKey}, bearer(w.adminA), h), http.StatusOK, "")
	// 只允许沙箱目标的规格（先读取一次以补齐默认规格）。
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "osb-snap", "project_id": w.p1, "instance_class": "small-1c2g"}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	inst := provider.Instance{ID: id, TenantID: w.tenantA, TargetID: target}
	harness := &openSandboxHarness{driver: driver, target: sandbox.Target{Endpoint: osbEndpoint, APIKey: openSandboxAPIKey}}
	t.Cleanup(func() {
		if t.Failed() {
			if sid, _, _ := harness.sandboxOf(context.Background(), inst); sid != "" {
				out, _ := dockerLogs("sandbox-" + sid)
				t.Logf("sandbox logs:\n%s", out)
			}
		}
		harness.cleanup(t, inst)
	})
	running := lp.waitState(t, id, "running")
	if running.str("target_id") != target || running.str("node_id") != "" {
		t.Fatalf("placement on the sandbox target: %v", running.body)
	}
	run := func(cmd string) string {
		t.Helper()
		out, err := harness.exec(ctx, inst, "sh", "-c", cmd)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return strings.TrimSpace(out)
	}
	waitOp := func(opID string) map[string]any {
		t.Helper()
		var op response
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h)
			if s := op.str("status"); s == "succeeded" || s == "failed" {
				return op.body
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("operation %s did not finish: %v", opID, op.body)
		return nil
	}

	// 运行中的沙箱实例：快照后回到 running。
	run("mkdir -p /workspace/proj /home/agent/.t3 && printf v1 > /workspace/proj/data.txt && printf v1 > /home/agent/.t3/state")
	run("ln -s data.txt /workspace/proj/link && ln -s state /home/agent/.t3/link")
	r = c.do(http.MethodPost, "/instances/"+id+":snapshot", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	snapshotV1, _ := opOf(r)["snapshot_id"].(string)
	if snapshotV1 == "" {
		t.Fatal("snapshot operation without snapshot_id")
	}
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("snapshot of a running sandbox instance: %v", res)
	}
	lp.waitState(t, id, "running")
	oldSandbox, _, _ := harness.sandboxOf(ctx, inst)

	// 重建：重建前快照 → 替换计算沙箱（命名卷保留）→ 恢复，数据完整。
	run("printf v2 > /workspace/proj/data.txt && printf v2 > /home/agent/.t3/state")
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("rebuild of a sandbox instance: %v", res)
	}
	lp.waitState(t, id, "running")
	newSandbox, _, _ := harness.sandboxOf(ctx, inst)
	if newSandbox == "" || newSandbox == oldSandbox {
		t.Fatalf("rebuild must recreate the sandbox: old %s, new %s", oldSandbox, newSandbox)
	}
	if got := run("cat /workspace/proj/data.txt; echo; cat /home/agent/.t3/state"); got != "v2\nv2" {
		t.Fatalf("data after rebuild = %q", got)
	}
	if got := run("cat /workspace/proj/link; echo; cat /home/agent/.t3/link"); got != "v2\nv2" {
		t.Fatalf("symlinks after rebuild = %q", got)
	}

	// Selecting an older snapshot must replace retained trees exactly. Files
	// created after that snapshot cannot leak into restored data, and existing
	// symlinks must not make a second extraction fail with EEXIST.
	run("printf newer > /workspace/proj/newer && printf newer > /home/agent/.t3/newer")
	r = c.do(http.MethodPost, "/instances/"+id+":rebuild", map[string]any{"snapshot_id": snapshotV1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if res := waitOp(opOf(r)["id"].(string)); res["status"] != "succeeded" {
		t.Fatalf("restore selected snapshot onto retained volumes: %v", res)
	}
	lp.waitState(t, id, "running")
	if got := run("cat /workspace/proj/link; echo; cat /home/agent/.t3/link"); got != "v1\nv1" {
		t.Fatalf("selected snapshot symlink contents = %q", got)
	}
	run("test ! -e /workspace/proj/newer && test ! -e /home/agent/.t3/newer")
}
