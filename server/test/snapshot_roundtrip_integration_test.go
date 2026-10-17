//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

// snapshotS3Image 与 objectstore 包的本地 S3 服务一致（PGSTY Silo，D-049）。
const snapshotS3Image = "docker.io/pgsty/silo:RELEASE.2026-10-15T00-00-00Z@sha256:aaac6bce13eb99316b3c88bd20143fc3c38ab607585256a411a095c44ee57f62"

// TestSnapshotRoundTripInInstance 覆盖实例侧打包与加密（M2 S3）：真实的 og-init 与 Runtime Agent 在加固容器中以 agent 身份
// 打包家目录与工作区，Runtime Agent 分块加密后用预签名 URL 直接上传到 S3 兼容存储；换一套新卷后恢复，文件、权限、
// 符号链接与 T3 home 一致，对象存储中只有密文。
func TestSnapshotRoundTripInInstance(t *testing.T) {
	ctx := context.Background()
	prov, err := docker.New(docker.Options{ReadOnlyRootfs: true, StopGrace: 5 * time.Second, SubnetPool: testSubnetPool})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()
	cli, err := dockerclient.New(dockerclient.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	buildRuntimeTestImage(t, cli, goarchOfDocker(t, cli))

	// 对象存储与实例在同一个 Docker 网络中（开放模式下 Provider 沿用已有的租户网络）：实例按 S3 容器在该网络中的地址
	// 访问，预签名地址按这个地址签名（签名绑定 Host）；测试进程经发布的端口访问。
	tenantID := ids.New(ids.Tenant)
	netName := "og-" + tenantID
	if _, err := cli.NetworkCreate(ctx, netName, dockerclient.NetworkCreateOptions{Driver: "bridge"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = cli.NetworkRemove(context.Background(), netName, dockerclient.NetworkRemoveOptions{}) })
	s3, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: snapshotS3Image, Cmd: []string{"server", "/data"}, Networks: []string{netName},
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
	s3IP, err := s3.ContainerIP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	storeFor := func(ep string) *objectstore.Store {
		s, err := objectstore.New(objectstore.Config{
			Endpoint: ep, Bucket: "opengent-snapshots", AccessKey: "opengent", SecretKey: "opengent-secret",
			Region: "us-east-1", AddressingStyle: objectstore.AddressingPath, PresignTTL: 10 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	store := storeFor(endpoint)
	if err := store.EnsureBucket(ctx); err != nil {
		t.Fatal(err)
	}

	ca, _, _, err := pki.GenerateCA("Test Platform CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Certificate().Raw})
	platform, err := ca.IssuePlatformClient("control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// start 启动一个实例（新卷），返回访问其 Runtime Agent 控制端口的客户端。
	start := func(id string) *http.Client {
		t.Helper()
		spec := docker.Spec{
			InstanceID: id, TenantID: tenantID, Image: runtimeTestImage, CPUMillis: 500, MemoryBytes: 256 << 20,
			Env: map[string]string{"OPENGENT_PLATFORM_CA": string(caPEM), "OPENGENT_INSTANCE_ID": id},
		}
		t.Cleanup(func() {
			if t.Failed() {
				out, _ := exec.Command("docker", "logs", "og-"+id).CombinedOutput() //nolint:gosec // test-owned name
				t.Logf("container logs (%s):\n%s", id, out)
			}
			_ = prov.Delete(context.Background(), id, false)
		})
		if err := prov.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		api := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			DisableKeepAlives: true,
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				raw, err := prov.Dial(dctx, id, 7444)
				if err != nil {
					return nil, err
				}
				c := tls.Client(raw, &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, Certificates: []tls.Certificate{platform}}) //nolint:gosec // D-020
				return c, c.HandshakeContext(ctx)
			},
		}}
		eventually(t, "runtime agent answering", func() bool { return statusOK(api) })
		return api
	}
	post := func(api *http.Client, path string, body any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		resp, err := api.Post("https://instance"+path, "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		msg, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("POST %s: %d %s", path, resp.StatusCode, msg)
		}
	}
	waitJob := func(api *http.Client, path string) runtimeagent.JobStatus {
		t.Helper()
		var st runtimeagent.JobStatus
		deadline := time.Now().Add(2 * time.Minute)
		for time.Now().Before(deadline) {
			resp, err := api.Get("https://instance" + path)
			if err == nil {
				_ = json.NewDecoder(resp.Body).Decode(&st)
				_ = resp.Body.Close()
				if st.State != runtimeagent.JobRunning && st.State != "" {
					return st
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
		t.Fatalf("%s did not finish: %+v", path, st)
		return st
	}

	// 原实例：写入各种文件（以 agent 身份），包括 T3 home 与跨块的大文件。
	src := ids.New(ids.Instance)
	api := start(src)
	name := "og-" + src
	dockerExec(t, "10001", name, "sh", "-c", strings.Join([]string{
		"mkdir -p /home/agent/.t3/userdata /workspace/project/bin /workspace/readonly",
		"printf 'sqlite-marker' > /home/agent/.t3/userdata/statev2.sqlite",
		"printf 'export SNAPSHOT_MARKER=1\\n' > /home/agent/.bashrc",
		"dd if=/dev/urandom of=/workspace/project/blob.bin bs=1024 count=5000 2>/dev/null",
		"printf '#!/bin/sh\\necho hi\\n' > /workspace/project/bin/run.sh && chmod 0755 /workspace/project/bin/run.sh",
		"ln -s ../workspace/project /home/agent/project-link",
		"printf ro > /workspace/readonly/keep.txt && chmod 0444 /workspace/readonly/keep.txt && chmod 0555 /workspace/readonly",
	}, " && "))
	before := dockerExec(t, "10001", name, "sh", "-c", treeListing)

	// 预签名地址：签名绑定实例所见的对象存储地址。
	presigner := storeFor(net.JoinHostPort(s3IP, "9000"))
	scope, _ := objectstore.TenantScope(tenantID)
	snapID := ids.New(ids.Snapshot)
	key, _ := snapshot.NewKey()
	const segment = 2 << 20 // 小段：5 MB 的随机文件跨多段
	segKey := func(i int) string {
		k, err := scope.Key("instances", src, "snapshots", snapID, fmt.Sprintf("%05d", i))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	var putURLs []string
	for i := range 16 {
		u, err := presigner.PresignPut(ctx, scope, segKey(i))
		if err != nil {
			t.Fatal(err)
		}
		putURLs = append(putURLs, u.String())
	}
	post(api, "/v1/snapshot", runtimeagent.SnapshotRequest{SnapshotID: snapID, Key: key, SegmentSize: segment, URLs: putURLs})
	st := waitJob(api, "/v1/snapshot")
	if st.State != runtimeagent.JobSucceeded || st.Segments < 3 {
		t.Fatalf("snapshot: %+v", st)
	}
	if strings.Contains(st.Error, "X-Amz-Signature") {
		t.Fatal("presigned URL leaked into the job status")
	}

	// 对象存储中只有密文。
	prefix, _ := scope.Key("instances", src, "snapshots", snapID)
	objects, err := store.List(ctx, scope, prefix+"/")
	if err != nil || len(objects) != st.Segments {
		t.Fatalf("objects: %d (want %d) %v", len(objects), st.Segments, err)
	}
	for _, o := range objects {
		rc, _, err := store.Get(ctx, scope, o.Key)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if bytes.Contains(b, []byte("sqlite-marker")) || bytes.Contains(b, []byte("SNAPSHOT_MARKER")) {
			t.Fatalf("plaintext in object %s", o.Key)
		}
	}

	// 新实例（新卷）：恢复后内容一致。
	dst := ids.New(ids.Instance)
	api2 := start(dst)
	var getURLs []string
	for i := range st.Segments {
		u, err := presigner.PresignGet(ctx, scope, segKey(i))
		if err != nil {
			t.Fatal(err)
		}
		getURLs = append(getURLs, u.String())
	}
	// 错误的密钥恢复失败。
	wrong, _ := snapshot.NewKey()
	post(api2, "/v1/restore", runtimeagent.RestoreRequest{SnapshotID: snapID, Key: wrong, URLs: getURLs})
	if st := waitJob(api2, "/v1/restore"); st.State != runtimeagent.JobFailed {
		t.Fatalf("restore with a wrong key: %+v", st)
	}
	dst2 := ids.New(ids.Instance)
	api3 := start(dst2)
	post(api3, "/v1/restore", runtimeagent.RestoreRequest{SnapshotID: snapID, Key: key, URLs: getURLs})
	if st := waitJob(api3, "/v1/restore"); st.State != runtimeagent.JobSucceeded {
		t.Fatalf("restore: %+v", st)
	}
	after := dockerExec(t, "10001", "og-"+dst2, "sh", "-c", treeListing)
	if before != after {
		t.Fatalf("restored tree differs:\n--- before\n%s\n--- after\n%s", before, after)
	}
	if out := dockerExec(t, "10001", "og-"+dst2, "readlink", "/home/agent/project-link"); strings.TrimSpace(out) != "../workspace/project" {
		t.Fatalf("symlink target: %q", out)
	}
}

// treeListing 列出家目录与工作区中每一项的类型、权限、属主、大小与内容摘要（符号链接列出目标）。
const treeListing = `cd / && find home/agent workspace | sort | while read p; do
  if [ -L "$p" ]; then echo "$p link $(readlink "$p")";
  elif [ -d "$p" ]; then echo "$p dir $(stat -c '%a %u' "$p")";
  else echo "$p file $(stat -c '%a %u %s' "$p") $(md5sum < "$p" | cut -c1-32)"; fi
done`
