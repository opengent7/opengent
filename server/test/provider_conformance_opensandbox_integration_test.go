//go:build integration

package test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	dockerclient "github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/grpc"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// openSandboxImage 是测试用的 OpenSandbox 服务端（Docker 后端，release-1.1.1）；execd 与出站 sidecar 镜像在配置中。
const (
	openSandboxImage  = "opensandbox/server:release-1.1.1"
	openSandboxAPIKey = "osb-conformance-key"
	openSandboxConfig = `[server]
host = "0.0.0.0"
port = 8090
api_key = "` + openSandboxAPIKey + `"

[runtime]
type = "docker"
execd_image = "sandbox-registry.cn-zhangjiakou.cr.aliyuncs.com/opensandbox/execd:v1.1.0"

[egress]
image = "opensandbox/egress:v1.1.7"
readiness_timeout_seconds = 60.0
# 默认 mode = "dns" 只按 DNS 过滤，直连 IP 不受限制（M7-1 出站负向检查发现）；必须用 dns+nft。
mode = "dns+nft"

[docker]
network_mode = "bridge"
host_ip = "%s"
no_new_privileges = true
pids_limit = 4096

[ingress]
mode = "direct"
`
)

type openSandboxHarness struct {
	p               lifecycle.Provider
	driver          *opensandbox.Driver
	target          sandbox.Target
	cert            tls.Certificate
	image           string
	tenantID        string
	newEnv          func(t *testing.T, instanceID string) map[string]string
	operationErrors <-chan error
	// allowed 是实例必须能连上的平台地址（Tunnel Hub），出站隔离检查的正向对照。
	allowed string
}

var _ providertest.EgressHarness = (*openSandboxHarness)(nil)

func (h *openSandboxHarness) AllowedAddr() string { return h.allowed }

// ExecAsAgent 实现 providertest.EgressHarness：以 agent（10001）在沙箱容器内执行；测试镜像带 og-egress-probe（M7-1）。
func (h *openSandboxHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	return h.exec(ctx, inst, "sh", "-c", script)
}

func (h *openSandboxHarness) Provider() lifecycle.Provider  { return h.p }
func (h *openSandboxHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *openSandboxHarness) Timeout() time.Duration        { return 3 * time.Minute }

func (h *openSandboxHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	inst := provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID}
	t.Cleanup(func() { h.cleanup(t, inst) })
	return provider.EnsureRequest{
		Instance:        inst,
		AllowCreateData: true,
		Image:           h.image,
		Resources:       provider.Resources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Env:             h.newEnv(t, id),
	}
}

// sandboxOf 按元数据找到实例当前的沙箱（经平台 API，不经 Provider）。
func (h *openSandboxHarness) sandboxOf(ctx context.Context, inst provider.Instance) (id, state string, err error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.target.Endpoint+"/v1/sandboxes?"+url.Values{"metadata": {"opengent.instance=" + inst.ID}}.Encode(), nil)
	req.Header.Set("OPEN-SANDBOX-API-KEY", h.target.APIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("list sandboxes: HTTP %d", resp.StatusCode)
	}
	var page struct {
		Items []struct {
			ID     string `json:"id"`
			Status struct {
				State string `json:"state"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return "", "", err
	}
	for _, s := range page.Items {
		if s.Status.State != "Terminated" {
			return s.ID, s.Status.State, nil
		}
	}
	return "", "", nil
}

func (h *openSandboxHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	id, state, err := h.sandboxOf(ctx, inst)
	if err != nil {
		return providertest.Observation{}, err
	}
	o := providertest.Observation{Exists: id != "", Running: state == "Running"}
	for _, volume := range openSandboxVolumes(inst) {
		if err := exec.CommandContext(ctx, "docker", "volume", "inspect", volume).Run(); err == nil {
			o.Exists = true
		}
	}
	return o, nil
}

func (h *openSandboxHarness) exec(ctx context.Context, inst provider.Instance, args ...string) (string, error) {
	id, _, err := h.sandboxOf(ctx, inst)
	if err != nil || id == "" {
		return "", fmt.Errorf("no sandbox for %s: %v", inst.ID, err)
	}
	out, err := exec.CommandContext(ctx, "docker", append([]string{"exec", "-u", "10001", "sandbox-" + id}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return string(out), nil
}

func (h *openSandboxHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	_, err := h.exec(ctx, inst, "sh", "-c", "printf '%s' \"$1\" > \"$2\"", "write-file", content, path)
	return err
}

func (h *openSandboxHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.exec(ctx, inst, "cat", path)
}

func openSandboxVolumes(inst provider.Instance) []string {
	prefix := "og-" + strings.ToLower(strings.TrimPrefix(inst.ID, "ins_"))
	return []string{prefix + "-home", prefix + "-workspace"}
}

// openSandboxPlatformAddress supports Docker VM hosts whose bridge gateway does
// not route back to the Go test process (for example Docker Desktop and OrbStack).
func openSandboxPlatformAddress(t *testing.T) (listen, public string) {
	t.Helper()
	listen, public = reachableFromContainers(t)
	if host := os.Getenv("OPENGENT_TEST_PLATFORM_HOST"); host != "" {
		_, port, err := net.SplitHostPort(public)
		if err != nil {
			t.Fatal(err)
		}
		public = net.JoinHostPort(host, port)
	}
	return listen, public
}

func (h *openSandboxHarness) deleteCompute(ctx context.Context, inst provider.Instance) error {
	id, _, err := h.sandboxOf(ctx, inst)
	if err != nil || id == "" {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.target.Endpoint+"/v1/sandboxes/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	req.Header.Set("OPEN-SANDBOX-API-KEY", h.target.APIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete sandbox %s: HTTP %d", id, resp.StatusCode)
	}
	return nil
}

// cleanup only deletes exact names derived from this test's newly allocated ID.
// Production purge intentionally remains incomplete until upstream supports volumes.
func (h *openSandboxHarness) cleanup(t *testing.T, inst provider.Instance) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := h.driver.Delete(ctx, h.target, provider.DeleteRequest{Instance: inst, Rebuild: true}); err != nil {
		t.Errorf("cleanup sandbox %s: %v", inst.ID, err)
		return
	}
	for _, volume := range openSandboxVolumes(inst) {
		if err := exec.CommandContext(ctx, "docker", "volume", "inspect", volume).Run(); err != nil {
			continue
		}
		if out, err := exec.CommandContext(ctx, "docker", "volume", "rm", volume).CombinedOutput(); err != nil {
			t.Errorf("cleanup volume %s: %v: %s", volume, err, out)
		}
	}
}

func (h *openSandboxHarness) VerifyRetainedDelete(ctx context.Context, inst provider.Instance, deleteErr error) error {
	// The sandbox router reports driver completion asynchronously.
	if deleteErr == nil {
		select {
		case deleteErr = <-h.operationErrors:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.Timeout()):
			return fmt.Errorf("purge did not report its incomplete persistent cleanup")
		}
	}
	if !errors.Is(deleteErr, opensandbox.ErrDataCleanupRequired) {
		return fmt.Errorf("purge must report unsupported persistent cleanup, got %v", deleteErr)
	}
	for _, volume := range openSandboxVolumes(inst) {
		if err := exec.CommandContext(ctx, "docker", "volume", "inspect", volume).Run(); err != nil {
			return fmt.Errorf("purge lost volume %s: %w", volume, err)
		}
		out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none", "--entrypoint", "cat",
			"--mount", "type=volume,src="+volume+",dst=/data,readonly", h.image, "/data/.og-conformance").CombinedOutput()
		if err != nil || string(out) != inst.ID {
			return fmt.Errorf("purge changed data in %s: %q, %v", volume, out, err)
		}
	}
	return nil
}

// TestOpenSandboxConformance 对本机 Docker 后端的 OpenSandbox 运行 Provider 一致性测试（M2 U6）：以测试用 Runtime 镜像
// 创建沙箱，实例中的 Runtime Agent 以实例证书经实例主动隧道连入，Dial 经隧道到达其控制端口；暂停后数据保留、恢复后
// 家目录与 Workspace 完整；实例内直连元数据、私有地址、未放行的地址与外部 DNS 都被拦截（M7-1 EgressHarness）；不支持的
// 最终清理明确报错并保留命名卷。需要拉取 OpenSandbox 镜像，设置 OPENGENT_TEST_OPENSANDBOX=1 时运行。
func TestOpenSandboxConformance(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_OPENSANDBOX") != "1" {
		t.Skip("set OPENGENT_TEST_OPENSANDBOX=1 to run against a local OpenSandbox (Docker backend)")
	}
	ctx := context.Background()
	// 服务端经宿主机在默认网桥上的地址访问沙箱发布的端口（出站 sidecar 的就绪检查等）。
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
	endpoint, err := osb.PortEndpoint(ctx, "8090/tcp", "http")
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

	// 沙箱只能访问 Gateway：注册服务与 Hub 监听所有地址，以 Docker 默认网桥上的宿主机地址公布。
	enrollListen, enrollPublic := openSandboxPlatformAddress(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Tunnel.EnrollListenAddr = enrollListen })
	hubListen, hubPublic := openSandboxPlatformAddress(t)
	serveHubOn(t, lp, hubListen)

	w := lp.w
	rv := useDefaultRuntime(t, lp.c, w.super, image)
	install := service.InstallInfo{
		EnrollAddr: enrollPublic, HubAddr: hubPublic, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	issuer := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	memberID := mustUserID(t, lp.c, w.memberA)
	newEnv := func(t *testing.T, instanceID string) map[string]string {
		t.Helper()
		// 引导令牌属于一个已存在的实例。
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: instanceID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "conformance-" + instanceID, InstanceClass: "standard-2c4g",
				CpuMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30, RuntimeVersionID: rv, Image: image, SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instanceID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		boot, err := issuer.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instanceID, TenantID: w.tenantA}, true)
		if err != nil {
			t.Fatal(err)
		}
		caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw}))
		env := map[string]string{"OPENGENT_PLATFORM_CA": caPEM, "OPENGENT_INSTANCE_ID": instanceID}
		for k, v := range boot {
			env[k] = v
		}
		return env
	}

	// 测试用 Runtime 镜像没有 tini，直接以 og-init 为入口。
	driver := &opensandbox.Driver{Allow: []string{enrollPublic, hubPublic}, Entrypoint: []string{"/opt/opengent/runtime/og-init"}}
	target := sandbox.Target{ID: ids.New(ids.Target), TenantID: w.tenantA, Driver: "opensandbox", Endpoint: endpoint, APIKey: openSandboxAPIKey}
	if c := driver.Check(ctx, target); !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	wrong := target
	wrong.APIKey = "wrong-key"
	if c := driver.Check(ctx, wrong); c.OK() || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	operationErrors := make(chan error, 16)
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"opensandbox": driver},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return target, nil },
		Report: func(_ context.Context, attemptID string, err error) error {
			if err != nil {
				t.Logf("attempt %s failed: %v", attemptID, err)
				operationErrors <- err
			}
			return nil
		},
		Dialer: instancetunnel.Dialer{Nodes: lp.hub},
		Logger: discard,
	}
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	harness := &openSandboxHarness{
		p: router, driver: driver, target: target, cert: cert, image: image, tenantID: w.tenantA, newEnv: newEnv, operationErrors: operationErrors,
		allowed: hubPublic,
	}
	t.Run("provider conformance", func(t *testing.T) { providertest.Run(t, harness) })
	t.Run("repeated compute replacement preserves both volumes", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		req := harness.NewInstance(t)
		if err := driver.Ensure(ctx, target, req); err != nil {
			t.Fatal(err)
		}
		req.AllowCreateData = false
		paths := []string{"/home/agent/.og-recovery", "/workspace/.og-recovery"}
		payloads := []string{strings.Repeat("home recovery data\n", 4096), strings.Repeat("workspace recovery data\n", 4096)}
		for i, path := range paths {
			if err := harness.WriteFile(ctx, req.Instance, path, payloads[i]); err != nil {
				t.Fatal(err)
			}
		}
		for round := 0; round < 3; round++ {
			if err := harness.deleteCompute(ctx, req.Instance); err != nil {
				t.Fatal(err)
			}
			for _, volume := range openSandboxVolumes(req.Instance) {
				if err := exec.CommandContext(ctx, "docker", "volume", "inspect", volume).Run(); err != nil {
					t.Fatalf("round %d lost volume %s: %v", round, volume, err)
				}
			}
			if err := driver.Ensure(ctx, target, req); err != nil {
				t.Fatalf("round %d recover: %v", round, err)
			}
			if err := driver.Ensure(ctx, target, req); err != nil {
				t.Fatalf("round %d repeated ensure: %v", round, err)
			}
			for i, path := range paths {
				got, err := harness.ReadFile(ctx, req.Instance, path)
				if err != nil || sha256.Sum256([]byte(got)) != sha256.Sum256([]byte(payloads[i])) {
					t.Fatalf("round %d data hash changed in %s: %v", round, path, err)
				}
			}
		}
	})
	t.Run("missing volume never becomes empty replacement", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		req := harness.NewInstance(t)
		if err := driver.Ensure(ctx, target, req); err != nil {
			t.Fatal(err)
		}
		if err := harness.WriteFile(ctx, req.Instance, "/home/agent/.og-conformance", req.Instance.ID); err != nil {
			t.Fatal(err)
		}
		if err := harness.deleteCompute(ctx, req.Instance); err != nil {
			t.Fatal(err)
		}
		missing := openSandboxVolumes(req.Instance)[1]
		if out, err := exec.CommandContext(ctx, "docker", "volume", "rm", missing).CombinedOutput(); err != nil {
			t.Fatalf("remove only disposable test workspace: %v: %s", err, out)
		}
		req.AllowCreateData = false
		for round := 0; round < 3; round++ {
			if err := driver.Ensure(ctx, target, req); err == nil {
				t.Fatalf("round %d: missing volume must fail recovery", round)
			}
			if err := exec.CommandContext(ctx, "docker", "volume", "inspect", missing).Run(); err == nil {
				t.Fatalf("round %d recreated missing volume", round)
			}
		}
		// The unaffected original home must survive every failed recovery too.
		volume := openSandboxVolumes(req.Instance)[0]
		out, err := exec.CommandContext(ctx, "docker", "run", "--rm", "--network", "none", "--entrypoint", "cat",
			"--mount", "type=volume,src="+volume+",dst=/data,readonly", image, "/data/.og-conformance").CombinedOutput()
		if err != nil || string(out) != req.Instance.ID {
			t.Fatalf("failed recovery damaged home: %q, %v", out, err)
		}
	})
}

// serveHubOn 让同一个 Hub 再监听一个容器可达的地址（测试平台默认只监听回环）。
// testServerNames 是测试平台注册服务与 Hub 证书中的主机名：localhost，另加 OPENGENT_TEST_TUNNEL_SERVER_NAME（真实沙箱平台
// 按 SNI 放行平台地址、且核对 SNI 解析到的地址时，实例须以能解析到平台的公网主机名作为 tunnel.server_name，例如 Vercel）。
func testServerNames() []string {
	if n := os.Getenv("OPENGENT_TEST_TUNNEL_SERVER_NAME"); n != "" {
		return []string{"localhost", n}
	}
	return []string{"localhost"}
}

func serveHubOn(t *testing.T, lp *lifecyclePlatform, addr string) {
	t.Helper()
	cert, err := lp.built.CA.IssueServer(testServerNames(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer(tunnel.ServerOptions(tunnel.ServerTLSConfig(cert, lp.built.CA))...)
	lp.hub.Register(gs)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
}
