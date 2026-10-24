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
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// daytonaHarness 把 Daytona 驱动（经 sandbox.Router）接入 Provider 一致性测试：从 Daytona API 观察沙箱，经 Toolbox 以 agent
// 身份读写文件。真实 Daytona 与替身共用；出站隔离检查只在真实平台上（daytonaEgressHarness）。
type daytonaHarness struct {
	p        lifecycle.Provider
	target   sandbox.Target
	http     *http.Client
	cert     tls.Certificate
	image    string
	tenantID string
	timeout  time.Duration
	newEnv   func(t *testing.T, instanceID string) map[string]string
	// refreshEnv 为已有实例签发这次启动的引导变量（providertest.EnvRefresher：冷启动后需要新令牌）。
	refreshEnv func(t *testing.T, instanceID string) map[string]string
}

var _ providertest.EnvRefresher = (*daytonaHarness)(nil)

func (h *daytonaHarness) RefreshEnv(t *testing.T, inst provider.Instance) map[string]string {
	return h.refreshEnv(t, inst.ID)
}

func (h *daytonaHarness) Provider() lifecycle.Provider  { return h.p }
func (h *daytonaHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *daytonaHarness) Timeout() time.Duration        { return h.timeout }

func (h *daytonaHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance:  provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID},
		Image:     h.image,
		Resources: provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30},
		Env:       h.newEnv(t, id), AllowCreateData: true,
	}
}

func (h *daytonaHarness) api(ctx context.Context, method, u string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, u, rd)
	req.Header.Set("Authorization", "Bearer "+h.target.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d %s", method, u, resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		return resp.StatusCode, json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

type daytonaSandboxView struct {
	ID, State, ToolboxProxyURL string
}

func (h *daytonaHarness) sandboxOf(ctx context.Context, inst provider.Instance) (*daytonaSandboxView, error) {
	var s struct {
		ID              string `json:"id"`
		State           string `json:"state"`
		ToolboxProxyURL string `json:"toolboxProxyUrl"`
	}
	code, err := h.api(ctx, http.MethodGet, strings.TrimRight(h.target.Endpoint, "/")+"/sandbox/"+url.PathEscape(daytona.SandboxName(inst.ID)), nil, &s)
	if code == http.StatusNotFound || (err == nil && s.State == "destroyed") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &daytonaSandboxView{ID: s.ID, State: s.State, ToolboxProxyURL: s.ToolboxProxyURL}, nil
}

func (h *daytonaHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	s, err := h.sandboxOf(ctx, inst)
	if err != nil || s == nil {
		return providertest.Observation{}, err
	}
	return providertest.Observation{Exists: true, Running: s.State == "started"}, nil
}

// runAsAgent 经 Toolbox 以 agent 身份执行脚本（脚本经环境变量传入，命令本身以 root 运行后切换用户）。
func (h *daytonaHarness) runAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	s, err := h.sandboxOf(ctx, inst)
	if err != nil || s == nil || s.State != "started" {
		return "", fmt.Errorf("no running sandbox for %s: %+v %v", inst.ID, s, err)
	}
	var res struct {
		ExitCode int    `json:"exitCode"`
		Result   string `json:"result"`
	}
	body := map[string]any{"command": daytonatest.AgentCommand, "envs": map[string]string{daytonatest.AgentScriptEnv: script}, "timeout": 60}
	if _, err := h.api(ctx, http.MethodPost, strings.TrimRight(s.ToolboxProxyURL, "/")+"/"+s.ID+"/process/execute", body, &res); err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return res.Result, fmt.Errorf("exit code %d: %s", res.ExitCode, res.Result)
	}
	return res.Result, nil
}

func (h *daytonaHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	_, err := h.runAsAgent(ctx, inst, fmt.Sprintf("printf %%s '%s' > '%s'", content, path))
	return err
}

func (h *daytonaHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.runAsAgent(ctx, inst, fmt.Sprintf("cat '%s'", path))
}

// daytonaEgressHarness 另外实现出站隔离检查（真实 Daytona；替身没有网络可以检查）。
type daytonaEgressHarness struct {
	*daytonaHarness
	allowed string
}

var _ providertest.EgressHarness = (*daytonaEgressHarness)(nil)

func (h *daytonaEgressHarness) AllowedAddr() string { return h.allowed }

func (h *daytonaEgressHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	return h.runAsAgent(ctx, inst, script)
}

// daytonaEnv 为一致性测试的实例写入数据库记录（注册服务按实例签发令牌），返回创建实例并取得启动环境的函数与只为已有实例
// 重新签发启动环境（新的一次性令牌）的函数。
func daytonaEnv(lp *lifecyclePlatform, install service.InstallInfo, image string) (create, refresh func(t *testing.T, instanceID string) map[string]string) {
	ctx := context.Background()
	w := lp.w
	issuer := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	var rv, memberID string
	var once sync.Once
	refresh = func(t *testing.T, instanceID string) map[string]string {
		t.Helper()
		boot, err := issuer.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instanceID, TenantID: w.tenantA}, true)
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{
			"OPENGENT_PLATFORM_CA": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lp.built.CA.Certificate().Raw})),
			"OPENGENT_INSTANCE_ID": instanceID,
		}
		for k, v := range boot {
			env[k] = v
		}
		return env
	}
	create = func(t *testing.T, instanceID string) map[string]string {
		t.Helper()
		once.Do(func() {
			rv = useDefaultRuntime(t, lp.c, w.super, image)
			memberID = mustUserID(t, lp.c, w.memberA)
		})
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: instanceID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "daytona-" + strings.ToLower(instanceID[len(instanceID)-6:]),
				InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30, RuntimeVersionID: rv, Image: image, SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instanceID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return refresh(t, instanceID)
	}
	return create, refresh
}

func daytonaRouter(t *testing.T, lp *lifecyclePlatform, d *daytona.Driver, target sandbox.Target) *sandbox.Router {
	return &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"daytona": d},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return target, nil },
		Report: func(_ context.Context, attemptID string, err error) error {
			if err != nil {
				t.Logf("attempt %s failed: %v", attemptID, err)
			}
			return nil
		},
		Dialer:  instancetunnel.Dialer{Nodes: lp.hub},
		Timeout: 15 * time.Minute,
		Logger:  discard,
	}
}

// fakeDaytonaRuntime 把替身中的"og-init 启动"接到真实的实例注册与实例主动隧道：Runtime Agent 以这次启动的引导令牌（或驱动
// 投递到私有目录的令牌）换取实例证书，经隧道把控制端口转到一个带版本的 mTLS 状态服务；停止时断开隧道并清空私有目录
// （tmpfs）。
type fakeDaytonaRuntime struct {
	t       *testing.T
	enroll  string
	hub     string
	runtime string
	mu      sync.Mutex
	dirs    map[string]string
	cancels map[string]context.CancelFunc
	enrolls map[string]int
}

// runtimeAddr 为空时启动一个只应答带版本的 /v1/status 的控制端口（一致性测试），否则把隧道转到该地址（例如
// startFakeRuntimeAgent，生命周期测试需要配置下发）。
func startFakeDaytonaRuntime(t *testing.T, lp *lifecyclePlatform, f *daytonatest.Server, runtimeAddr ...string) *fakeDaytonaRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Version: "daytona-fake", Identity: true})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	if len(runtimeAddr) > 0 {
		addr = runtimeAddr[0]
	}
	rt := &fakeDaytonaRuntime{
		t: t, enroll: lp.enrollAddr, hub: lp.hubAddr, runtime: addr,
		dirs: map[string]string{}, cancels: map[string]context.CancelFunc{}, enrolls: map[string]int{},
	}
	f.IdentityDir = rt.dir
	f.OnInitStart = func(sb *daytonatest.Sandbox, env map[string]string) {
		go rt.run(sb.Labels[daytona.LabelInstance], rt.dir(sb), env)
	}
	f.OnStop = func(sb *daytonatest.Sandbox) { rt.stop(sb.Labels[daytona.LabelInstance]) }
	t.Cleanup(func() {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		for _, c := range rt.cancels {
			c()
		}
	})
	return rt
}

func (rt *fakeDaytonaRuntime) dir(sb *daytonatest.Sandbox) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	d, ok := rt.dirs[sb.ID]
	if !ok {
		d = rt.t.TempDir()
		rt.dirs[sb.ID] = d
	}
	return d
}

func (rt *fakeDaytonaRuntime) enrollments(instanceID string) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.enrolls[instanceID]
}

func (rt *fakeDaytonaRuntime) run(instanceID, dir string, env map[string]string) {
	ctx, cancel := context.WithCancel(context.Background())
	rt.mu.Lock()
	if old, ok := rt.cancels[instanceID]; ok {
		old()
	}
	rt.cancels[instanceID] = cancel
	rt.mu.Unlock()
	// 注册在实例目录中保存证书；没有证书时用令牌（驱动投递的文件优先，与 Runtime Agent 相同）。
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instanceID, EnrollAddr: rt.enroll, ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: dir, Version: "daytona-fake", Logger: discard,
	})
	if err != nil {
		rt.t.Logf("fake runtime agent of %s: enroll: %v", instanceID, err)
		return
	}
	rt.mu.Lock()
	rt.enrolls[instanceID]++
	rt.mu.Unlock()
	_ = runtimeagent.RunInstanceTunnel(ctx, runtimeagent.TunnelConfig{
		InstanceID: instanceID, HubAddr: rt.hub, ServerName: env[service.EnvTunnelServerName], Identity: identity,
		Version: "daytona-fake", Targets: map[uint32]string{runtimeagent.ControlPort: rt.runtime}, Logger: discard,
	})
}

func (rt *fakeDaytonaRuntime) stop(instanceID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c, ok := rt.cancels[instanceID]; ok {
		c()
		delete(rt.cancels, instanceID)
	}
}

// fakeDaytonaResolve 把测试平台公布的主机名解析到一个公网测试地址（驱动只放行 IPv4、拒绝回环）。
func fakeDaytonaResolve(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("203.0.113.50")}, nil
}

// TestDaytonaConformanceFake 对 Daytona 替身（daytonatest，按 Daytona 的 OpenAPI 规范实现）运行 Provider 一致性测试（M7-3）：
// 由 Runtime 镜像准备 snapshot、创建沙箱、幂等、经实例主动隧道访问、停止（tmpfs 清空）后再启动以新令牌重新注册、数据保留、
// 删除。出站隔离只能在真实 Daytona 上检查（TestDaytonaConformance）。
func TestDaytonaConformanceFake(t *testing.T) {
	lp := startLifecyclePlatform(t)
	f := daytonatest.New()
	t.Cleanup(f.Close)
	rt := startFakeDaytonaRuntime(t, lp, f)
	install := service.InstallInfo{
		EnrollAddr: "platform.opengent.test:8443", HubAddr: "platform.opengent.test:8444", ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	image := fakeDigestImage()
	driver := &daytona.Driver{HTTP: f.Client(), PollInterval: 20 * time.Millisecond, Resolve: fakeDaytonaResolve}
	target := sandbox.Target{
		ID: ids.New(ids.Target), TenantID: lp.w.tenantA, Driver: "daytona", Hosting: "saas", Endpoint: f.Endpoint(), APIKey: daytonatest.Key,
		Options: map[string]string{"region": "us"},
	}
	if c := driver.Check(context.Background(), target); !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	create, refresh := daytonaEnv(lp, install, image)
	h := &daytonaHarness{
		p: daytonaRouter(t, lp, driver, target), target: target, http: f.Client(), cert: cert, image: image, tenantID: lp.w.tenantA,
		timeout: time.Minute, newEnv: create, refreshEnv: refresh,
	}
	var inst provider.Instance
	newEnv := h.newEnv
	h.newEnv = func(t *testing.T, id string) map[string]string {
		inst = provider.Instance{ID: id}
		return newEnv(t, id)
	}
	providertest.Run(t, h)
	if n := rt.enrollments(inst.ID); n != 2 {
		t.Fatalf("the instance must enroll again after the cold start with the new token: %d enrollments", n)
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if len(f.Creates) != 1 || f.Creates[0]["networkAllowList"] != "203.0.113.50/32" || f.Creates[0]["autoStopInterval"] != float64(0) {
		t.Fatalf("create requests: %v", f.Creates)
	}
}

// TestDaytonaConformance 对真实的 Daytona Cloud 运行 Provider 一致性测试（M7-3，含出站隔离的负向检查）。需要 Tier 3 及以上的
// 组织与平台能访问的公网地址（Daytona 在境外云上运行，测试平台一般经公网中继或带公网地址的主机公布）：
//
//	OPENGENT_TEST_DAYTONA_API_KEY       组织的 API Key（write/delete:sandboxes、write/delete:snapshots）
//	OPENGENT_TEST_DAYTONA_ENDPOINT      API 地址，默认 https://app.daytona.io/api
//	OPENGENT_TEST_DAYTONA_REGION        区域 ID（可选，默认组织的默认区域）
//	OPENGENT_TEST_DAYTONA_IMAGE         Daytona 能拉取的 Runtime 镜像（带版本标签或摘要，linux/amd64）
//	OPENGENT_TEST_DAYTONA_PLATFORM_HOST 沙箱访问测试平台（注册服务与 Hub）用的公网 IPv4 或主机名
func TestDaytonaConformance(t *testing.T) {
	apiKey, endpoint, region := os.Getenv("OPENGENT_TEST_DAYTONA_API_KEY"), os.Getenv("OPENGENT_TEST_DAYTONA_ENDPOINT"), os.Getenv("OPENGENT_TEST_DAYTONA_REGION")
	image, platformHost := os.Getenv("OPENGENT_TEST_DAYTONA_IMAGE"), os.Getenv("OPENGENT_TEST_DAYTONA_PLATFORM_HOST")
	if apiKey == "" || image == "" || platformHost == "" {
		t.Skip("set OPENGENT_TEST_DAYTONA_{API_KEY,IMAGE,PLATFORM_HOST} (and optionally _ENDPOINT, _REGION) to run against Daytona Cloud")
	}
	if endpoint == "" {
		endpoint = daytona.DefaultEndpoint
	}
	ctx := context.Background()
	listenOn := func() (listen, public string) {
		l, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		return fmt.Sprintf("0.0.0.0:%d", port), net.JoinHostPort(platformHost, fmt.Sprint(port))
	}
	enrollListen, enrollPublic := listenOn()
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Tunnel.EnrollListenAddr = enrollListen })
	hubListen, hubPublic := listenOn()
	serveHubOn(t, lp, hubListen)
	install := service.InstallInfo{
		EnrollAddr: enrollPublic, HubAddr: hubPublic, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	driver := &daytona.Driver{Allow: []string{enrollPublic, hubPublic}}
	target := sandbox.Target{ID: ids.New(ids.Target), TenantID: lp.w.tenantA, Driver: "daytona", Hosting: "saas", Endpoint: endpoint, APIKey: apiKey}
	if region != "" {
		target.Options = map[string]string{"region": region}
	}
	c := driver.Check(ctx, target)
	if !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	t.Logf("check: warnings %v, limits %+v", c.Warnings, c.Limits)
	wrong := target
	wrong.APIKey = "dtn_wrong_key"
	if c := driver.Check(ctx, wrong); c.OK() || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	create, refresh := daytonaEnv(lp, install, image)
	h := &daytonaHarness{
		p: daytonaRouter(t, lp, driver, target), target: target, http: http.DefaultClient, cert: cert, image: image, tenantID: lp.w.tenantA,
		timeout: 15 * time.Minute, newEnv: create, refreshEnv: refresh,
	}
	eh := &daytonaEgressHarness{daytonaHarness: h, allowed: hubPublic}
	providertest.Run(t, eh)

	// 沙箱自己的解析器（/etc/resolv.conf）：只放行平台 IP 时它也不能递归解析任意域名，否则查询名就是 DNS 外传通道（E2B
	// 第 105 项的教训；Docker 的内嵌解析器在容器网络之外转发，不受 iptables 放行列表约束）。Run 结束时实例已删除，另起一个。
	req := h.NewInstance(t)
	req.AttemptID = "op_conformance.resolver"
	if err := driver.Ensure(ctx, target, req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: req.Instance})
	})
	out, err := eh.ExecAsAgent(ctx, req.Instance, `awk '/^nameserver/ {print $2; exit}' /etc/resolv.conf`)
	if ns := strings.TrimSpace(out); err == nil && ns != "" {
		results, err := providertest.CheckEgress(ctx, eh, req.Instance, []providertest.EgressProbe{{Name: "dns via the sandbox resolver", Kind: egressprobe.KindDNS, Host: ns, Port: 53}})
		if err != nil {
			t.Fatal(err)
		}
		if results[0].Reached {
			t.Errorf("the sandbox resolver %s answers for unlisted names (%s): a DNS exfiltration channel", ns, results[0].Detail)
		}
	} else {
		t.Logf("no resolver in /etc/resolv.conf: %q %v", out, err)
	}
}
