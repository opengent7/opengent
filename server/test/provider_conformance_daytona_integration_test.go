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
	"path/filepath"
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

type daytonaHarness struct {
	p          lifecycle.Provider
	driver     *daytona.Driver
	target     sandbox.Target
	http       *http.Client
	cert       tls.Certificate
	image      string
	tenantID   string
	timeout    time.Duration
	newEnv     func(t *testing.T, instanceID string) map[string]string
	refreshEnv func(t *testing.T, instanceID string) map[string]string
}

var (
	_ providertest.EnvRefresher         = (*daytonaHarness)(nil)
	_ providertest.SandboxDriverHarness = (*daytonaHarness)(nil)
)

func (h *daytonaHarness) SandboxDriver() (string, sandbox.Driver, sandbox.Target) {
	return "daytona", h.driver, h.target
}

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
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, fmt.Errorf("invalid Daytona %s URL", method)
	}
	req.Header.Set("Authorization", "Bearer "+h.target.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *h.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("Daytona %s request failed", method)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("Daytona %s: HTTP %d", method, resp.StatusCode)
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

func (h *daytonaHarness) runAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	s, err := h.sandboxOf(ctx, inst)
	if err != nil || s == nil || s.State != "started" {
		return "", fmt.Errorf("no running sandbox for %s: %v", inst.ID, err)
	}
	base, err := h.driver.ToolboxBaseURL(ctx, h.target, s.ID, s.ToolboxProxyURL)
	if err != nil {
		return "", err
	}
	var res struct {
		ExitCode int    `json:"exitCode"`
		Result   string `json:"result"`
	}
	body := map[string]any{"command": daytonatest.AgentCommand, "envs": map[string]string{daytonatest.AgentScriptEnv: script}, "timeout": 60}
	if _, err := h.api(ctx, http.MethodPost, base+"/process/execute", body, &res); err != nil {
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

type daytonaEgressHarness struct {
	*daytonaHarness
	allowed string
}

var _ providertest.EgressHarness = (*daytonaEgressHarness)(nil)

func (h *daytonaEgressHarness) AllowedAddr() string { return h.allowed }

func (h *daytonaEgressHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	return h.runAsAgent(ctx, inst, script)
}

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
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, runtimeagent.BootstrapTokenFile)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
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

func fakeDaytonaResolve(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("203.0.113.50")}, nil
}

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
		p: daytonaRouter(t, lp, driver, target), driver: driver, target: target, http: f.Client(), cert: cert, image: image, tenantID: lp.w.tenantA,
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
		t.Fatalf("unexpected Daytona create parameters or count (%d)", len(f.Creates))
	}
	for _, ex := range f.Execs {
		if strings.Contains(ex.Command, "og-init") && ex.Env[sandbox.TokenEnv] != "" {
			t.Fatalf("og-init start env leaked %s", sandbox.TokenEnv)
		}
	}
}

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
		p: daytonaRouter(t, lp, driver, target), driver: driver, target: target, http: http.DefaultClient, cert: cert, image: image, tenantID: lp.w.tenantA,
		timeout: 15 * time.Minute, newEnv: create, refreshEnv: refresh,
	}
	eh := &daytonaEgressHarness{daytonaHarness: h, allowed: hubPublic}
	providertest.Run(t, eh)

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
