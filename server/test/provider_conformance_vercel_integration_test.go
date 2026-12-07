//go:build integration

package test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// 仅用只读接口观察沙箱与快照，避免探测本身唤醒休眠沙箱。
type vercelHarness struct {
	p          lifecycle.Provider
	target     sandbox.Target
	cert       tls.Certificate
	image      string
	tenantID   string
	timeout    time.Duration
	newEnv     func(t *testing.T, instanceID string) map[string]string
	refreshEnv func(t *testing.T, instanceID string) map[string]string
}

var _ providertest.EnvRefresher = (*vercelHarness)(nil)

func (h *vercelHarness) Provider() lifecycle.Provider  { return h.p }
func (h *vercelHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *vercelHarness) Timeout() time.Duration        { return h.timeout }

func (h *vercelHarness) RefreshEnv(t *testing.T, inst provider.Instance) map[string]string {
	return h.refreshEnv(t, inst.ID)
}

func (h *vercelHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID}, Image: h.image, AllowCreateData: true,
		Resources: provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30},
		Env:       h.newEnv(t, id),
	}
}

func (h *vercelHarness) api(ctx context.Context, method, path string, q url.Values, body any) (*http.Response, error) {
	if q == nil {
		q = url.Values{}
	}
	q.Set("teamId", h.target.Options[vercel.OptionTeamID])
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.target.Endpoint, "/")+path+"?"+q.Encode(), rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.target.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return http.DefaultClient.Do(req)
}

type vercelView struct {
	Sandbox struct {
		Status           string `json:"status"`
		CurrentSessionID string `json:"currentSessionId"`
	} `json:"sandbox"`
	Session *struct {
		Status string `json:"status"`
	} `json:"session"`
}

func (h *vercelHarness) sandboxOf(ctx context.Context, inst provider.Instance) (*vercelView, error) {
	resp, err := h.api(ctx, http.MethodGet, "/v2/sandboxes/"+vercel.SandboxName(inst.ID), url.Values{"projectId": {h.target.Options[vercel.OptionProjectID]}}, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get sandbox: HTTP %d", resp.StatusCode)
	}
	var v vercelView
	return &v, json.NewDecoder(resp.Body).Decode(&v)
}

func (h *vercelHarness) snapshotCount(ctx context.Context, inst provider.Instance) (int, error) {
	q := url.Values{"project": {h.target.Options[vercel.OptionProjectID]}, "name": {vercel.SandboxName(inst.ID)}}
	resp, err := h.api(ctx, http.MethodGet, "/v2/sandboxes/snapshots", q, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	var res struct {
		Snapshots []struct {
			Status string `json:"status"`
		} `json:"snapshots"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return 0, err
	}
	n := 0
	for _, s := range res.Snapshots {
		if s.Status != "deleted" {
			n++
		}
	}
	return n, nil
}

func (h *vercelHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	v, err := h.sandboxOf(ctx, inst)
	if err != nil {
		return providertest.Observation{}, err
	}
	if v != nil {
		return providertest.Observation{Exists: true, Running: v.Sandbox.Status == "running" && v.Session != nil && v.Session.Status == "running"}, nil
	}
	n, err := h.snapshotCount(ctx, inst)
	return providertest.Observation{Exists: n > 0}, err
}

func (h *vercelHarness) runAsAgent(ctx context.Context, inst provider.Instance, script string, env map[string]string) (string, error) {
	v, err := h.sandboxOf(ctx, inst)
	if err != nil || v == nil || v.Sandbox.Status != "running" {
		return "", fmt.Errorf("no running sandbox for %s: %v", inst.ID, err)
	}
	cmd := verceltest.AgentCommand(script, env)
	cmd["wait"] = true
	resp, err := h.api(ctx, http.MethodPost, "/v2/sandboxes/sessions/"+v.Sandbox.CurrentSessionID+"/cmd", nil, cmd)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("run command: HTTP %d", resp.StatusCode)
	}
	// wait 的应答流只有命令记录（真实 Vercel 不在其中带输出），结束后经 /cmd/{id}/logs 读取标准输出。
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev struct {
			Command *struct {
				ID       string `json:"id"`
				ExitCode *int   `json:"exitCode"`
			} `json:"command"`
			Stream string          `json:"stream"`
			Data   json.RawMessage `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Stream == "error" {
			return "", fmt.Errorf("command error: %s", ev.Data)
		}
		if ev.Command == nil || ev.Command.ExitCode == nil {
			continue
		}
		out, err := h.commandStdout(ctx, v.Sandbox.CurrentSessionID, ev.Command.ID)
		if err != nil {
			return out, err
		}
		if *ev.Command.ExitCode != 0 {
			return out, fmt.Errorf("exit code %d", *ev.Command.ExitCode)
		}
		return out, nil
	}
	return "", fmt.Errorf("the command stream ended early: %v", sc.Err())
}

func (h *vercelHarness) commandStdout(ctx context.Context, sessionID, commandID string) (string, error) {
	resp, err := h.api(ctx, http.MethodGet, "/v2/sandboxes/sessions/"+sessionID+"/cmd/"+commandID+"/logs", nil, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("command logs: HTTP %d", resp.StatusCode)
	}
	var out strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev struct {
			Stream string          `json:"stream"`
			Data   json.RawMessage `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Stream != "stdout" {
			continue
		}
		var s string
		_ = json.Unmarshal(ev.Data, &s)
		out.WriteString(s)
	}
	return out.String(), sc.Err()
}

func (h *vercelHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	_, err := h.runAsAgent(ctx, inst, verceltest.AgentWriteScript, map[string]string{"OG_PATH": path, "OG_CONTENT": content})
	return err
}

func (h *vercelHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.runAsAgent(ctx, inst, verceltest.AgentReadScript, map[string]string{"OG_PATH": path})
}

type vercelEgressHarness struct {
	*vercelHarness
	allowed string
}

var _ providertest.EgressHarness = (*vercelEgressHarness)(nil)

func (h *vercelEgressHarness) AllowedAddr() string { return h.allowed }
func (h *vercelEgressHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	return h.runAsAgent(ctx, inst, script, nil)
}

type vercelPlatformHarness struct {
	*vercelEgressHarness
	driver  *vercel.Driver
	targets providertest.PlatformEgressTargets
}

var _ providertest.PlatformEgressHarness = (*vercelPlatformHarness)(nil)

func (h *vercelPlatformHarness) ApplyPlatformEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error {
	return h.driver.ApplyEgress(ctx, h.target, inst, policy)
}

func (h *vercelPlatformHarness) PlatformEgress() providertest.PlatformEgressTargets { return h.targets }

func vercelRouter(t *testing.T, lp *lifecyclePlatform, d *vercel.Driver, target sandbox.Target) *sandbox.Router {
	return &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"vercel": d},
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

type fakeVercelRuntime struct {
	t       *testing.T
	enroll  string
	hub     string
	runtime string
	mu      sync.Mutex
	enrolls map[string]int
}

func startFakeVercelRuntime(t *testing.T, lp *lifecyclePlatform, f *verceltest.Server, runtimeAddr ...string) *fakeVercelRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Version: "vercel-fake", Identity: true})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	if len(runtimeAddr) > 0 {
		addr = runtimeAddr[0]
	}
	rt := &fakeVercelRuntime{t: t, enroll: lp.enrollAddr, hub: lp.hubAddr, runtime: addr, enrolls: map[string]int{}}
	f.OnInit = rt.run
	return rt
}

func (rt *fakeVercelRuntime) run(ctx context.Context, s verceltest.Session) {
	instanceID := s.Env["OPENGENT_INSTANCE_ID"]
	if err := os.MkdirAll(s.IdentityDir, 0o700); err != nil {
		rt.t.Logf("fake runtime agent of %s: %v", instanceID, err)
		return
	}
	// 令牌文件在 og-init 启动后投递，无证书时需等待落盘。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(s.IdentityDir, runtimeagent.BootstrapTokenFile)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instanceID, EnrollAddr: rt.enroll, ServerName: s.Env[service.EnvTunnelServerName],
		CAFingerprint: s.Env[service.EnvTunnelCAFingerprint], Token: s.Env[service.EnvTunnelToken], Dir: s.IdentityDir, Version: "vercel-fake", Logger: discard,
	})
	if err != nil {
		rt.t.Logf("fake runtime agent of %s: enroll: %v", instanceID, err)
		return
	}
	rt.mu.Lock()
	rt.enrolls[instanceID]++
	rt.mu.Unlock()
	_ = runtimeagent.RunInstanceTunnel(ctx, runtimeagent.TunnelConfig{
		InstanceID: instanceID, HubAddr: rt.hub, ServerName: s.Env[service.EnvTunnelServerName], Identity: identity,
		Version: "vercel-fake", Targets: map[uint32]string{runtimeagent.ControlPort: rt.runtime}, Logger: discard,
	})
}

func (rt *fakeVercelRuntime) enrollments(instanceID string) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.enrolls[instanceID]
}

func pushFakeRuntimeImage(t *testing.T, f *verceltest.Server) string {
	t.Helper()
	img, err := random.Image(1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(verceltest.Host(f.Source)+"/opengent/runtime:test", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	dg, _ := img.Digest()
	return verceltest.Host(f.Source) + "/opengent/runtime@" + dg.String()
}

func TestVercelConformanceFake(t *testing.T) {
	lp := startLifecyclePlatform(t)
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	rt := startFakeVercelRuntime(t, lp, f)
	install := service.InstallInfo{
		EnrollAddr: "platform.opengent.test:8443", HubAddr: "platform.opengent.test:8444", ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	image := pushFakeRuntimeImage(t, f)
	driver := &vercel.Driver{
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 20 * time.Millisecond,
		ServerName: install.ServerName, PurgeWait: 5 * time.Second,
	}
	target := sandbox.Target{
		ID: ids.New(ids.Target), TenantID: lp.w.tenantA, Driver: "vercel", Hosting: "saas", Endpoint: f.API.URL, APIKey: f.Token,
		Options: map[string]string{vercel.OptionTeamID: f.TeamID, vercel.OptionProjectID: f.ProjectID, vercel.OptionRegion: "fra1"},
	}
	if c := driver.Check(context.Background(), target); !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	create, refresh := daytonaEnv(lp, install, image)
	var inst provider.Instance
	h := &vercelHarness{
		p: vercelRouter(t, lp, driver, target), target: target, cert: cert, image: image, tenantID: lp.w.tenantA,
		timeout: time.Minute, refreshEnv: refresh,
		newEnv: func(t *testing.T, id string) map[string]string {
			inst = provider.Instance{ID: id}
			return create(t, id)
		},
	}
	providertest.Run(t, h)
	if n := rt.enrollments(inst.ID); n != 2 {
		t.Fatalf("the instance must enroll again after the cold start with the new token: %d enrollments", n)
	}
	if n := f.Resumes(); n != 1 {
		t.Fatalf("only the start after the stop may resume the sandbox: %d resumes", n)
	}
	name := vercel.SandboxName(inst.ID)
	if f.Get(name) != nil || len(f.Snapshots(name)) != 0 {
		t.Fatalf("the purge left the sandbox or its snapshots behind: %+v %+v", f.Get(name), f.Snapshots(name))
	}
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, "POST /v3/sandboxes") {
			continue
		}
		if strings.Contains(c, "resume=true") && !strings.HasPrefix(c, "GET /v2/sandboxes/"+name+"?") {
			t.Fatalf("unexpected resume: %s", c)
		}
	}
}

// 真实 Vercel Sandbox（Pro/Enterprise）一致性与出站隔离测试：设 OPENGENT_TEST_VERCEL_{TOKEN,TEAM_ID,PROJECT_ID,IMAGE,PLATFORM_HOST}（可选 REGION）；
// egress=platform 检查另设 OPENGENT_TEST_EGRESS_{ALLOWED,METADATA,PRIVATE}_DOMAIN。
func TestVercelConformance(t *testing.T) {
	token, teamID, projectID := os.Getenv("OPENGENT_TEST_VERCEL_TOKEN"), os.Getenv("OPENGENT_TEST_VERCEL_TEAM_ID"), os.Getenv("OPENGENT_TEST_VERCEL_PROJECT_ID")
	region, image, platformHost := os.Getenv("OPENGENT_TEST_VERCEL_REGION"), os.Getenv("OPENGENT_TEST_VERCEL_IMAGE"), os.Getenv("OPENGENT_TEST_VERCEL_PLATFORM_HOST")
	if token == "" || teamID == "" || projectID == "" || image == "" || platformHost == "" {
		t.Skip("set OPENGENT_TEST_VERCEL_{TOKEN,TEAM_ID,PROJECT_ID,IMAGE,PLATFORM_HOST} (and optionally _REGION) to run against Vercel Sandbox")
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
	// Vercel 防火墙校验 SNI 解析结果（localhost SNI 连平台 IP 会被重置），须用解析到平台的公网主机名。
	serverName := cmp.Or(os.Getenv("OPENGENT_TEST_TUNNEL_SERVER_NAME"), "localhost")
	install := service.InstallInfo{
		EnrollAddr: enrollPublic, HubAddr: hubPublic, ServerName: serverName,
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	allowedDomain := os.Getenv("OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN")
	driver := &vercel.Driver{Allow: []string{enrollPublic, hubPublic}, ServerName: install.ServerName, TTL: 20 * time.Minute, PlatformEgress: allowedDomain != ""}
	target := sandbox.Target{
		ID: ids.New(ids.Target), TenantID: lp.w.tenantA, Driver: "vercel", Hosting: "saas", Endpoint: "https://api.vercel.com", APIKey: token,
		Options: map[string]string{vercel.OptionTeamID: teamID, vercel.OptionProjectID: projectID},
	}
	if region != "" {
		target.Options[vercel.OptionRegion] = region
	}
	c := driver.Check(ctx, target)
	// OPENGENT_TEST_VERCEL_ALLOW_HOBBY=1 仅放过套餐校验（Hobby 45m 会话足够跑完测试）。
	hobby := os.Getenv("OPENGENT_TEST_VERCEL_ALLOW_HOBBY") == "1" && c.Authorized && strings.HasPrefix(c.Error, vercel.CheckPlanHobby)
	if !c.OK() && !hobby {
		t.Fatalf("check: %+v", c)
	}
	t.Logf("check: hobby %v, error %q, warnings %v, limits %+v", hobby, c.Error, c.Warnings, c.Limits)
	wrong := target
	wrong.APIKey = "wrong-token"
	if c := driver.Check(ctx, wrong); c.OK() || c.Authorized {
		t.Fatalf("check with a wrong token: %+v", c)
	}
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	create, refresh := daytonaEnv(lp, install, image)
	h := &vercelHarness{
		p: vercelRouter(t, lp, driver, target), target: target, cert: cert, image: image, tenantID: lp.w.tenantA,
		timeout: 15 * time.Minute, newEnv: create, refreshEnv: refresh,
	}
	eh := &vercelEgressHarness{vercelHarness: h, allowed: hubPublic}
	if allowedDomain != "" {
		providertest.Run(t, &vercelPlatformHarness{vercelEgressHarness: eh, driver: driver, targets: providertest.PlatformEgressTargets{
			Platform: []string{enrollPublic, hubPublic}, Allowed: allowedDomain,
			MetadataDomain: os.Getenv("OPENGENT_TEST_EGRESS_METADATA_DOMAIN"), PrivateDomain: os.Getenv("OPENGENT_TEST_EGRESS_PRIVATE_DOMAIN"),
		}})
	} else {
		t.Log("egress=platform checks skipped: set OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN (and the metadata / private test domains)")
		providertest.Run(t, eh)
	}

	req := h.NewInstance(t)
	req.AttemptID = "op_conformance.vercel"
	if err := driver.Ensure(ctx, target, req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: req.Instance})
	})
	if err := driver.Renew(ctx, target, req.Instance); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if d, ok, err := driver.SessionDeadline(ctx, target, req.Instance); err != nil || !ok || time.Until(d) > vercel.SessionCap {
		t.Fatalf("session deadline: %v %v %v", d, ok, err)
	}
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
	// 用已放行 SNI 连未放行 IP 防纯 SNI 放行绕过；对端为平台证书说明防火墙按 SNI 重解析，属允许行为。
	sni := install.ServerName
	probe := `node -e 'const t=require("tls");const s=t.connect({host:"1.1.1.1",port:443,servername:process.argv[1],rejectUnauthorized:false,timeout:8000},()=>{const c=s.getPeerCertificate();console.log("REACHED "+JSON.stringify((c&&c.issuer)||{}));s.destroy()});s.on("error",e=>console.log("BLOCKED "+e.code));s.on("timeout",()=>{console.log("BLOCKED timeout");s.destroy()})' ` + "'" + sni + "'"
	out, err = eh.ExecAsAgent(ctx, req.Instance, probe)
	t.Logf("sni spoof probe: %q %v", strings.TrimSpace(out), err)
	if strings.Contains(out, "REACHED") {
		orgs := lp.built.CA.Certificate().Subject.Organization
		platform := false
		for _, o := range orgs {
			platform = platform || strings.Contains(out, o)
		}
		if !platform {
			t.Errorf("a TLS connection to 1.1.1.1 with the allowed SNI %q completed: the firewall does not bind SNI rules to their destination", sni)
		}
	}
}
