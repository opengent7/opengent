//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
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
	p        lifecycle.Provider
	driver   *opensandbox.Driver
	target   sandbox.Target
	cert     tls.Certificate
	image    string
	tenantID string
	newEnv   func(t *testing.T, instanceID string) map[string]string
}

func (h *openSandboxHarness) Provider() lifecycle.Provider  { return h.p }
func (h *openSandboxHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *openSandboxHarness) Timeout() time.Duration        { return 3 * time.Minute }

func (h *openSandboxHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance:  provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID},
		Image:     h.image,
		Resources: provider.Resources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Env:       h.newEnv(t, id),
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
	vol := "og-" + strings.ToLower(strings.TrimPrefix(inst.ID, "ins_")) + "-home"
	if out, err := exec.Command("docker", "volume", "ls", "-q", "--filter", "name="+vol).Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		o.Exists = true
	}
	return o, nil
}

func (h *openSandboxHarness) exec(ctx context.Context, inst provider.Instance, args ...string) (string, error) {
	id, _, err := h.sandboxOf(ctx, inst)
	if err != nil || id == "" {
		return "", fmt.Errorf("no sandbox for %s: %v", inst.ID, err)
	}
	out, err := dockerOutput(append([]string{"exec", "-u", "10001", "sandbox-" + id}, args...)...)
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return string(out), nil
}

func (h *openSandboxHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	_, err := h.exec(ctx, inst, "sh", "-c", fmt.Sprintf("printf %%s %q > %q", content, path))
	return err
}

func (h *openSandboxHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.exec(ctx, inst, "cat", path)
}

// TestOpenSandboxConformance 对本机 Docker 后端的 OpenSandbox 运行 Provider 一致性测试（M2 U6）：以测试用 Runtime 镜像
// 创建沙箱，实例中的 Runtime Agent 以实例证书经实例主动隧道连入，Dial 经隧道到达其控制端口；暂停后数据保留、恢复后
// 家目录与 Workspace 完整；删除后沙箱与命名卷都不存在。需要拉取 OpenSandbox 镜像，设置 OPENGENT_TEST_OPENSANDBOX=1 时运行。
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
	enrollListen, enrollPublic := reachableFromContainers(t)
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Tunnel.EnrollListenAddr = enrollListen })
	hubListen, hubPublic := reachableFromContainers(t)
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
				ID: instanceID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "conformance", InstanceClass: "standard-2c4g",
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
	if c := driver.Check(ctx, endpoint, openSandboxAPIKey); !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	if c := driver.Check(ctx, endpoint, "wrong-key"); c.OK() || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"opensandbox": driver},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return target, nil },
		Report: func(_ context.Context, attemptID string, err error) error {
			if err != nil {
				t.Logf("attempt %s failed: %v", attemptID, err)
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
	// 失败时输出沙箱容器的日志（删除前定期收集）。
	logs := map[string]string{}
	var logsMu sync.Mutex
	lctx, stopLogs := context.WithCancel(ctx)
	go func() {
		for lctx.Err() == nil {
			out, _ := exec.Command("docker", "ps", "-a", "--filter", "name=sandbox-", "--format", "{{.Names}}").Output()
			for _, name := range strings.Fields(string(out)) {
				if l, err := exec.Command("docker", "logs", name).CombinedOutput(); err == nil {
					logsMu.Lock()
					logs[name] = string(l)
					logsMu.Unlock()
				}
			}
			time.Sleep(3 * time.Second)
		}
	}()
	t.Cleanup(func() {
		stopLogs()
		if t.Failed() {
			logsMu.Lock()
			defer logsMu.Unlock()
			for name, l := range logs {
				if lines := strings.Split(l, "\n"); len(lines) > 30 {
					l = strings.Join(lines[:30], "\n")
				}
				t.Logf("--- %s (first lines)\n%s", name, l)
			}
		}
	})
	providertest.Run(t, &openSandboxHarness{
		p: router, driver: driver, target: target, cert: cert, image: image, tenantID: w.tenantA, newEnv: newEnv,
	})
}

// serveHubOn 让同一个 Hub 再监听一个容器可达的地址（测试平台默认只监听回环）。
func serveHubOn(t *testing.T, lp *lifecyclePlatform, addr string) {
	t.Helper()
	cert, err := lp.built.CA.IssueServer([]string{"localhost"}, time.Hour)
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
