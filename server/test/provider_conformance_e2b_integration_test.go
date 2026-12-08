//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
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
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type e2bHarness struct {
	p         lifecycle.Provider
	target    sandbox.Target
	cert      tls.Certificate
	image     string
	tenantID  string
	newEnv    func(t *testing.T, instanceID string) map[string]string
	allowed   string
	hostRoute bool
}

var _ providertest.EgressHarness = (*e2bHarness)(nil)

func (h *e2bHarness) Provider() lifecycle.Provider { return h.p }
func (h *e2bHarness) AllowedAddr() string          { return h.allowed }

func (h *e2bHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	return h.run(ctx, inst, script)
}
func (h *e2bHarness) PlatformCert() tls.Certificate { return h.cert }

type e2bPlatformHarness struct {
	*e2bHarness
	driver  *e2b.Driver
	targets providertest.PlatformEgressTargets
}

var _ providertest.PlatformEgressHarness = (*e2bPlatformHarness)(nil)

func (h *e2bPlatformHarness) ApplyPlatformEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error {
	return h.driver.ApplyEgress(ctx, h.target, inst, policy)
}

func (h *e2bPlatformHarness) PlatformEgress() providertest.PlatformEgressTargets { return h.targets }

// 包含首次由 Runtime 镜像构建模板的耗时。
func (h *e2bHarness) Timeout() time.Duration { return 12 * time.Minute }

func (h *e2bHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance:        provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID},
		Image:           h.image,
		Resources:       provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30},
		Env:             h.newEnv(t, id),
		AllowCreateData: true,
	}
}

func (h *e2bHarness) api(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.target.Endpoint, "/")+path, rd)
	req.Header.Set("X-API-KEY", h.target.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (h *e2bHarness) sandboxOf(ctx context.Context, inst provider.Instance) (id, state string, err error) {
	q := url.Values{"metadata": {"opengent.instance=" + inst.ID}, "state": {"running,paused"}}
	var items []struct {
		SandboxID string `json:"sandboxID"`
		State     string `json:"state"`
	}
	if err := h.api(ctx, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items); err != nil || len(items) == 0 {
		return "", "", err
	}
	return items[0].SandboxID, items[0].State, nil
}

func (h *e2bHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	id, state, err := h.sandboxOf(ctx, inst)
	return providertest.Observation{Exists: id != "", Running: state == "running"}, err
}

func (h *e2bHarness) run(ctx context.Context, inst provider.Instance, cmd string) (string, error) {
	id, state, err := h.sandboxOf(ctx, inst)
	if err != nil || id == "" || state != "running" {
		return "", fmt.Errorf("no running sandbox for %s (%s): %v", inst.ID, state, err)
	}
	var sess struct {
		EnvdAccessToken string `json:"envdAccessToken"`
		Domain          string `json:"domain"`
	}
	if err := h.api(ctx, http.MethodPost, "/sandboxes/"+id+"/connect", map[string]any{"timeout": 600}, &sess); err != nil {
		return "", err
	}
	base := h.target.SandboxURL
	if base == "" {
		domain := sess.Domain
		if domain == "" {
			u, _ := url.Parse(h.target.Endpoint)
			domain = strings.TrimPrefix(u.Hostname(), "api.")
		}
		base = "https://sandbox." + domain
	}
	host := ""
	if h.hostRoute && sess.Domain != "" {
		host = "49983-" + id + "." + sess.Domain
	}
	out, _, err := h.runOnce(ctx, base, id, host, sess.EnvdAccessToken, cmd)
	return out, err
}

func (h *e2bHarness) runOnce(ctx context.Context, base, id, host, token, cmd string) (string, int, error) {
	msg, _ := json.Marshal(map[string]any{"process": map[string]any{"cmd": "/bin/sh", "args": []string{"-c", cmd}}})
	var body bytes.Buffer
	body.WriteByte(0)
	_ = binary.Write(&body, binary.BigEndian, uint32(len(msg))) //nolint:gosec // 测试消息只有几十字节
	body.Write(msg)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+"/process.Process/Start", &body)
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("E2b-Sandbox-Id", id)
	req.Header.Set("E2b-Sandbox-Port", "49983")
	if token != "" {
		req.Header.Set("X-Access-Token", token)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("agent:")))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return "", resp.StatusCode, fmt.Errorf("envd: HTTP %d %s", resp.StatusCode, raw)
	}
	var out strings.Builder
	for {
		var head [5]byte
		if _, err := io.ReadFull(resp.Body, head[:]); err != nil {
			return out.String(), http.StatusOK, fmt.Errorf("stream ended: %w", err)
		}
		raw := make([]byte, binary.BigEndian.Uint32(head[1:]))
		if _, err := io.ReadFull(resp.Body, raw); err != nil {
			return out.String(), http.StatusOK, err
		}
		if head[0]&2 != 0 {
			return out.String(), http.StatusOK, fmt.Errorf("stream ended before exit: %s", raw)
		}
		var ev struct {
			Event struct {
				Data *struct {
					Stdout string `json:"stdout"`
				} `json:"data"`
				End *struct {
					ExitCode int    `json:"exitCode"`
					Status   string `json:"status"`
				} `json:"end"`
			} `json:"event"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			return out.String(), http.StatusOK, err
		}
		if d := ev.Event.Data; d != nil && d.Stdout != "" {
			b, _ := base64.StdEncoding.DecodeString(d.Stdout)
			out.Write(b)
		}
		if e := ev.Event.End; e != nil {
			if e.ExitCode != 0 {
				return out.String(), http.StatusOK, fmt.Errorf("%s", e.Status)
			}
			return out.String(), http.StatusOK, nil
		}
	}
}

func (h *e2bHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	_, err := h.run(ctx, inst, fmt.Sprintf("printf %%s %q > %q", content, path))
	return err
}

func (h *e2bHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.run(ctx, inst, "cat "+path)
}

// 真实 E2B 平台（E2B 云 / E2B Embed）一致性测试：设 OPENGENT_TEST_E2B_{ENDPOINT,SANDBOX_URL,API_KEY,IMAGE,PLATFORM_HOST}；
// egress=platform 检查另设 OPENGENT_TEST_EGRESS_{ALLOWED,METADATA,PRIVATE}_DOMAIN。
func TestE2BConformance(t *testing.T) {
	runE2BFamilyConformance(t, "e2b", "OPENGENT_TEST_E2B_", false, func(allow []string) (sandbox.Driver, sandbox.Renewer, *e2b.Driver) {
		d := &e2b.Driver{Allow: allow, TTL: 20 * time.Minute, PlatformEgress: os.Getenv("OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN") != ""}
		return d, d, d
	})
}

// 真实 CubeSandbox 一致性测试：设 OPENGENT_TEST_CUBESANDBOX_{ENDPOINT,SANDBOX_URL,API_KEY,IMAGE,PLATFORM_HOST}。
func TestCubeSandboxConformance(t *testing.T) {
	runE2BFamilyConformance(t, "cubesandbox", "OPENGENT_TEST_CUBESANDBOX_", true, func(allow []string) (sandbox.Driver, sandbox.Renewer, *e2b.Driver) {
		d := &cubesandbox.Driver{Allow: allow, TTL: 20 * time.Minute}
		return d, d, nil
	})
}

// 真实 Perplexity SPACE 一致性测试：设 OPENGENT_TEST_SPACE_{ENDPOINT,SANDBOX_URL,API_KEY,IMAGE,PLATFORM_HOST}。
func TestSpaceConformance(t *testing.T) {
	runE2BFamilyConformance(t, "space", "OPENGENT_TEST_SPACE_", true, func(allow []string) (sandbox.Driver, sandbox.Renewer, *e2b.Driver) {
		d := &space.Driver{Allow: allow, TTL: 20 * time.Minute}
		return d, d, nil
	})
}

func runE2BFamilyConformance(t *testing.T, driverName, envPrefix string, hostRoute bool, makeDriver func(allow []string) (sandbox.Driver, sandbox.Renewer, *e2b.Driver)) {
	t.Helper()
	endpoint, sandboxURL, apiKey, image, platformHost := os.Getenv(envPrefix+"ENDPOINT"), os.Getenv(envPrefix+"SANDBOX_URL"),
		os.Getenv(envPrefix+"API_KEY"), os.Getenv(envPrefix+"IMAGE"), os.Getenv(envPrefix+"PLATFORM_HOST")
	if endpoint == "" || apiKey == "" || image == "" || platformHost == "" {
		t.Skipf("set %s{ENDPOINT,SANDBOX_URL,API_KEY,IMAGE,PLATFORM_HOST} to run %s conformance", envPrefix, driverName)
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
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: instanceID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "conformance-" + strings.ToLower(instanceID[len(instanceID)-6:]), InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30, RuntimeVersionID: rv, Image: image, SandboxLevel: "standard",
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

	driver, renewer, e2bDrv := makeDriver([]string{enrollPublic, hubPublic})
	target := sandbox.Target{ID: ids.New(ids.Target), TenantID: w.tenantA, Driver: driverName, Endpoint: endpoint, APIKey: apiKey, SandboxURL: sandboxURL}
	if c := driver.Check(ctx, target); !c.OK() {
		t.Fatalf("check: %+v", c)
	}
	wrong := target
	wrong.APIKey = "wrong-key"
	if c := driver.Check(ctx, wrong); c.OK() || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{driverName: driver},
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
	cert, err := lp.built.CA.IssuePlatformClient("conformance", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h := &e2bHarness{p: router, target: target, cert: cert, image: image, tenantID: w.tenantA, newEnv: newEnv, allowed: hubPublic, hostRoute: hostRoute}
	if domain := os.Getenv("OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN"); domain != "" && e2bDrv != nil {
		providertest.Run(t, &e2bPlatformHarness{e2bHarness: h, driver: e2bDrv, targets: providertest.PlatformEgressTargets{
			Platform: []string{enrollPublic, hubPublic}, Allowed: domain,
			MetadataDomain: os.Getenv("OPENGENT_TEST_EGRESS_METADATA_DOMAIN"), PrivateDomain: os.Getenv("OPENGENT_TEST_EGRESS_PRIVATE_DOMAIN"),
		}})
	} else {
		if e2bDrv != nil {
			t.Log("egress=platform checks skipped: set OPENGENT_TEST_EGRESS_ALLOWED_DOMAIN (and the metadata / private test domains)")
		}
		providertest.Run(t, h)
	}

	req := h.NewInstance(t)
	req.AttemptID = "op_conformance.renew"
	if err := driver.Ensure(ctx, target, req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: req.Instance})
	})
	if err := renewer.Renew(ctx, target, req.Instance); err != nil {
		t.Fatalf("renew: %v", err)
	}
}
