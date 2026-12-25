//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func newFakeE2BWireServer(dialect string) *e2bwiretest.Server {
	f := e2bwiretest.New(dialect)
	f.APIKey = "e2bwire-test-key"
	f.Domain = "fake.e2b.test"
	f.ImmediateTemplateReady = true
	f.EnableFileOps = true
	return f
}

type fakeE2BWireRuntime struct {
	t       *testing.T
	enroll  string
	hub     string
	runtime string
	mu      sync.Mutex
	dirs    map[string]string
	cancels map[string]context.CancelFunc
}

func startFakeE2BWireRuntime(t *testing.T, lp *lifecyclePlatform, f *e2bwiretest.Server) *fakeE2BWireRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Version: f.Dialect + "-fake", Identity: true})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rt := &fakeE2BWireRuntime{
		t: t, enroll: lp.enrollAddr, hub: lp.hubAddr, runtime: srv.Listener.Addr().String(),
		dirs: map[string]string{}, cancels: map[string]context.CancelFunc{},
	}
	f.OnInit = func(sb *e2bwiretest.Sandbox, env map[string]string) {
		rt.start(sb.Instance, env)
	}
	f.OnToken = func(sb *e2bwiretest.Sandbox, token string) {
		rt.deliver(sb.Instance, token)
	}
	f.OnStop = func(sb *e2bwiretest.Sandbox) {
		rt.stop(sb.Instance)
	}
	t.Cleanup(func() {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		for _, c := range rt.cancels {
			c()
		}
	})
	return rt
}

func (rt *fakeE2BWireRuntime) deliver(instanceID, token string) {
	rt.mu.Lock()
	dir := rt.dirs[instanceID]
	rt.mu.Unlock()
	if dir == "" || token == "" {
		rt.t.Errorf("one-shot token delivery missing for %s", instanceID)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, runtimeagent.BootstrapTokenFile), []byte(token), 0o600); err != nil {
		rt.t.Errorf("write fake bootstrap token for %s: %v", instanceID, err)
	}
}

func (rt *fakeE2BWireRuntime) start(instanceID string, env map[string]string) {
	ctx, cancel := context.WithCancel(context.Background())
	rt.mu.Lock()
	if old, ok := rt.cancels[instanceID]; ok {
		old()
	}
	rt.cancels[instanceID] = cancel
	dir, ok := rt.dirs[instanceID]
	if !ok {
		dir = rt.t.TempDir()
		rt.dirs[instanceID] = dir
	}
	rt.mu.Unlock()

	go rt.enrollAndRun(ctx, instanceID, dir, env)
}

func (rt *fakeE2BWireRuntime) enrollAndRun(ctx context.Context, instanceID, dir string, env map[string]string) {
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instanceID, EnrollAddr: rt.enroll, ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken],
		Dir: dir, Version: "e2bwire-fake", Logger: discard,
	})
	if err != nil {
		rt.t.Logf("fake e2bwire runtime %s enroll: %v", instanceID, err)
		return
	}
	_ = runtimeagent.RunInstanceTunnel(ctx, runtimeagent.TunnelConfig{
		InstanceID: instanceID, HubAddr: rt.hub, ServerName: env[service.EnvTunnelServerName],
		Identity: identity, Version: "e2bwire-fake",
		Targets: map[uint32]string{runtimeagent.ControlPort: rt.runtime}, Logger: discard,
	})
}

func (rt *fakeE2BWireRuntime) stop(instanceID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c, ok := rt.cancels[instanceID]; ok {
		c()
		delete(rt.cancels, instanceID)
	}
}

type fakeE2BWireHarness struct {
	p          lifecycle.Provider
	driverName string
	driver     sandbox.Driver
	target     sandbox.Target
	cert       tls.Certificate
	image      string
	tenantID   string
	newEnv     func(t *testing.T, instanceID string) map[string]string
	hostRoute  bool
}

var _ providertest.SandboxDriverHarness = (*fakeE2BWireHarness)(nil)

func (h *fakeE2BWireHarness) Provider() lifecycle.Provider  { return h.p }
func (h *fakeE2BWireHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *fakeE2BWireHarness) Timeout() time.Duration        { return time.Minute }
func (h *fakeE2BWireHarness) SandboxDriver() (string, sandbox.Driver, sandbox.Target) {
	return h.driverName, h.driver, h.target
}

func (h *fakeE2BWireHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	id := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance:        provider.Instance{ID: id, TenantID: h.tenantID, TargetID: h.target.ID},
		Image:           h.image,
		Resources:       provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 4 << 30},
		Env:             h.newEnv(t, id),
		AllowCreateData: true,
	}
}

func (h *fakeE2BWireHarness) delegate() *e2bHarness {
	return &e2bHarness{p: h.p, driverName: h.driverName, driver: h.driver, target: h.target, hostRoute: h.hostRoute}
}

func (h *fakeE2BWireHarness) Observe(ctx context.Context, inst provider.Instance) (providertest.Observation, error) {
	return h.delegate().Observe(ctx, inst)
}

func (h *fakeE2BWireHarness) WriteFile(ctx context.Context, inst provider.Instance, path, content string) error {
	return h.delegate().WriteFile(ctx, inst, path, content)
}

func (h *fakeE2BWireHarness) ReadFile(ctx context.Context, inst provider.Instance, path string) (string, error) {
	return h.delegate().ReadFile(ctx, inst, path)
}

func TestProviderConformanceE2BWire(t *testing.T) {
	lp := startLifecyclePlatform(t)
	cert, err := lp.built.CA.IssuePlatformClient("conformance-e2bwire", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: "platform.opengent.test:8443", HubAddr: "platform.opengent.test:8444", ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	image := fakeDigestImage()
	createEnv, _ := daytonaEnv(lp, install, image)
	resolve := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.50")}, nil
	}

	dialects := []struct {
		name      string
		hostRoute bool
		makeDrv   func(client *http.Client) sandbox.Driver
	}{
		{
			name:      "e2b",
			hostRoute: false,
			makeDrv: func(client *http.Client) sandbox.Driver {
				return &e2b.Driver{HTTP: client, SaaSHTTP: client, PollInterval: 10 * time.Millisecond, TTL: 20 * time.Minute, Resolve: resolve}
			},
		},
		{
			name:      "cubesandbox",
			hostRoute: true,
			makeDrv: func(client *http.Client) sandbox.Driver {
				return &cubesandbox.Driver{HTTP: client, PollInterval: 10 * time.Millisecond, TTL: 20 * time.Minute, Resolve: resolve}
			},
		},
		{
			name:      "space",
			hostRoute: true,
			makeDrv: func(client *http.Client) sandbox.Driver {
				return &space.Driver{HTTP: client, PollInterval: 10 * time.Millisecond, TTL: 20 * time.Minute, Resolve: resolve}
			},
		},
	}

	for _, dc := range dialects {
		t.Run(dc.name, func(t *testing.T) {
			f := newFakeE2BWireServer(dc.name)
			srv := httptest.NewServer(f)
			t.Cleanup(srv.Close)
			startFakeE2BWireRuntime(t, lp, f)

			drv := dc.makeDrv(srv.Client())
			if sf, ok := drv.(sandbox.StopGenerationFencer); !ok || sf.StopGenerationFenced() {
				t.Fatalf("%s must implement StopGenerationFencer returning false", dc.name)
			}
			tgt := sandbox.Target{
				ID: ids.New(ids.Target), TenantID: lp.w.tenantA, Driver: dc.name, Hosting: "self-hosted",
				Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "e2bwire-test-key",
			}
			if c := drv.Check(context.Background(), tgt); !c.OK() {
				t.Fatalf("check %s: %+v", dc.name, c)
			}
			errCh := make(chan error, 8)
			router := &sandbox.Router{
				Drivers:                map[string]sandbox.Driver{dc.name: drv},
				Lookup:                 func(context.Context, string, string) (sandbox.Target, error) { return tgt, nil },
				Report:                 func(_ context.Context, _ string, err error) error { errCh <- err; return nil },
				Dialer:                 instancetunnel.Dialer{Nodes: lp.hub},
				Timeout:                time.Minute,
				EphemeralVerifyTimeout: 5 * time.Second,
				Logger:                 discard,
			}
			if err := router.ValidateDrivers(); err != nil {
				t.Fatalf("ValidateDrivers(%s): %v", dc.name, err)
			}

			h := &fakeE2BWireHarness{
				p: router, driverName: dc.name, driver: drv, target: tgt, cert: cert, image: image,
				tenantID: lp.w.tenantA, newEnv: createEnv, hostRoute: dc.hostRoute,
			}
			providertest.Run(t, h)

			f.Mu.Lock()
			if len(f.Created) != 1 || len(f.Starts) == 0 {
				f.Mu.Unlock()
				t.Fatalf("%s: expected creates and starts", dc.name)
			}
			rawCreate, _ := json.Marshal(f.Created[0])
			if strings.Contains(string(rawCreate), sandbox.TokenEnv) {
				f.Mu.Unlock()
				t.Fatalf("%s: CreateBody leaked %s: %s", dc.name, sandbox.TokenEnv, rawCreate)
			}
			var deliveries int
			for _, start := range f.Starts {
				if start.Sandbox != f.Starts[0].Sandbox || start.Env[sandbox.TokenEnv] != "" {
					f.Mu.Unlock()
					t.Fatal("unexpected sandbox or inline bootstrap credential")
				}
				if start.Env[e2bwire.TokenDeliveryEnv] != "" {
					if len(start.Args) < 2 || start.Args[1] != e2bwire.DeliverBootstrapTokenScript {
						f.Mu.Unlock()
						t.Fatal("bootstrap credential sent outside the delivery script")
					}
					deliveries++
				}
			}
			if deliveries != 3 {
				f.Mu.Unlock()
				t.Fatalf("bootstrap deliveries for initial ensure, retry and resume = %d, want 3", deliveries)
			}
			startScript := f.Starts[0].Args[1]
			for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
				if !strings.Contains(startScript, dir) {
					f.Mu.Unlock()
					t.Fatalf("%s: start script missing tmpfs dir %s", dc.name, dir)
				}
			}
			if dc.name == "space" && !strings.Contains(startScript, "kill -HUP") {
				f.Mu.Unlock()
				t.Fatal("space start script missing SIGHUP resume kick")
			}
			f.Mu.Unlock()

			ephReq := h.NewInstance(t)
			ephReq.Instance.DataClass = "ephemeral"
			ephReq.AttemptID = "op_eph_create.1"
			if err := drv.Ensure(context.Background(), tgt, ephReq); err != nil {
				t.Fatalf("%s ephemeral ensure: %v", dc.name, err)
			}
			f.Mu.Lock()
			lastCreate := f.Created[len(f.Created)-1]
			f.Mu.Unlock()
			if autoPause, _ := lastCreate["autoPause"].(bool); autoPause {
				t.Fatalf("%s ephemeral CreateBody set autoPause=true", dc.name)
			}

			f.Mu.Lock()
			f.LingerAfterDel = true
			f.Mu.Unlock()
			for len(errCh) > 0 {
				<-errCh
			}
			if err := router.Delete(context.Background(), provider.DeleteRequest{AttemptID: "op_eph_del.1", Instance: ephReq.Instance}); err != nil {
				t.Fatalf("%s router.Delete dispatch: %v", dc.name, err)
			}
			if delErr := <-errCh; delErr == nil || !strings.Contains(delErr.Error(), "still present") {
				t.Fatalf("%s lingering ephemeral delete must fail closed, got %v", dc.name, delErr)
			}

			f.Mu.Lock()
			f.LingerAfterDel = false
			f.Mu.Unlock()
			if err := router.Delete(context.Background(), provider.DeleteRequest{AttemptID: "op_eph_del.2", Instance: ephReq.Instance}); err != nil {
				t.Fatalf("%s router.Delete clean dispatch: %v", dc.name, err)
			}
			if delErr := <-errCh; delErr != nil {
				t.Fatalf("%s clean ephemeral delete failed: %v", dc.name, delErr)
			}

			if dc.name == "space" {
				remover, ok := drv.(sandbox.TemplateRemover)
				if !ok {
					t.Fatal("space must implement sandbox.TemplateRemover")
				}
				tplName, cpus, memMB := space.TemplateName(image, ephReq.Resources)
				f.Mu.Lock()
				created := f.Templates[tplName]
				f.Mu.Unlock()
				if created == nil || created.ID == "" {
					t.Fatal("missing SPACE template identity after Ensure")
				}
				tpl := sandbox.Template{Name: tplName, ResourceID: created.ID, Image: image, CPUCount: cpus, MemoryMB: memMB}
				busyReq := h.NewInstance(t)
				if err := drv.Ensure(context.Background(), tgt, busyReq); err != nil {
					t.Fatalf("space busy ensure: %v", err)
				}
				if err := remover.RemoveTemplate(context.Background(), tgt, tpl); !errors.Is(err, sandbox.ErrTemplateInUse) {
					t.Fatalf("space RemoveTemplate while in use = %v, want ErrTemplateInUse", err)
				}
				if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: busyReq.Instance}); err != nil {
					t.Fatalf("space busy delete: %v", err)
				}
				if err := remover.RemoveTemplate(context.Background(), tgt, tpl); err != nil {
					t.Fatalf("space RemoveTemplate after delete: %v", err)
				}
				f.Mu.Lock()
				deletedCount := len(f.Deleted)
				f.Mu.Unlock()
				if deletedCount != 1 {
					t.Fatalf("space deleted templates = %d, want 1", deletedCount)
				}
			}

			if dc.name == "e2b" {
				e2bDrv := drv.(*e2b.Driver)
				saasTgt := tgt
				saasTgt.Hosting = provider.HostingSaaS
				reapplyReq := h.NewInstance(t)
				if err := e2bDrv.Ensure(context.Background(), saasTgt, reapplyReq); err != nil {
					t.Fatalf("e2b reapply ensure: %v", err)
				}
				t.Cleanup(func() {
					_ = e2bDrv.Delete(context.Background(), saasTgt, provider.DeleteRequest{Instance: reapplyReq.Instance})
				})
				if err := e2bDrv.ReapplyTunnelEgress(context.Background(), saasTgt, reapplyReq.Instance, []string{"198.51.100.4:8446"}); err != nil {
					t.Fatalf("e2b ReapplyTunnelEgress empty pins: %v", err)
				}
				f.Mu.Lock()
				lastStart := f.Starts[len(f.Starts)-1]
				f.Mu.Unlock()
				if !slices.Equal(lastStart.Args, []string{"-c", e2bwire.PinScript, "og-start"}) {
					t.Fatalf("e2b ReapplyTunnelEgress empty pins args = %v, want PinScript with no pin args", lastStart.Args)
				}
			}
		})
	}

	t.Run("shell scripts enforce stale hosts cleanup and 3-dir tmpfs fail-closed", func(t *testing.T) {
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("no sh")
		}
		dir := t.TempDir()
		hosts := filepath.Join(dir, "hosts")
		if err := os.WriteFile(hosts, []byte("127.0.0.1 localhost\n198.51.100.1 old.platform # opengent-platform\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		pinScript := strings.ReplaceAll(e2bwire.PinScript, "/etc/hosts", hosts)
		if out, err := exec.Command(sh, "-c", pinScript, "og-start", "203.0.113.9 new.platform").CombinedOutput(); err != nil { //nolint:gosec // controlled test script
			t.Fatalf("rotate pin: %v: %s", err, out)
		}
		got, _ := os.ReadFile(hosts) //nolint:gosec // temp file
		if string(got) != "127.0.0.1 localhost\n203.0.113.9 new.platform # opengent-platform\n" {
			t.Fatalf("rotated hosts = %q", string(got))
		}
		if out, err := exec.Command(sh, "-c", pinScript, "og-start").CombinedOutput(); err != nil { //nolint:gosec // controlled test script
			t.Fatalf("clear pins: %v: %s", err, out)
		}
		got, _ = os.ReadFile(hosts) //nolint:gosec // temp file
		if string(got) != "127.0.0.1 localhost\n" {
			t.Fatalf("cleared hosts = %q", string(got))
		}

		mounts := filepath.Join(dir, "mounts")
		if err := os.WriteFile(mounts, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		failMountScript := "mount() { return 1; }\n" +
			strings.ReplaceAll(
				strings.ReplaceAll(
					strings.ReplaceAll(e2bwire.MountTmpfsScript, "/proc/mounts", mounts),
					"/var/lib/opengent-runtime", filepath.Join(dir, "rt"),
				),
				"/run/opengent/", filepath.Join(dir, "run")+"/",
			)
		if err := exec.Command(sh, "-c", failMountScript).Run(); err == nil { //nolint:gosec // controlled test script
			t.Fatal("MountTmpfsScript must exit non-zero on mount failure")
		}
	})
}
