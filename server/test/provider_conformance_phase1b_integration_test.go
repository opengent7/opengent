//go:build integration

package test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type fakePhase1BServer struct {
	mu      sync.Mutex
	srv     *httptest.Server
	states  map[string]string
	envs    map[string]map[string]string
	files   map[string]map[string]string
	onStart func(instanceID string, env map[string]string)
	onToken func(instanceID, token string)
	onStop  func(instanceID string)
}

func newFakePhase1BServer(t *testing.T) *fakePhase1BServer {
	t.Helper()
	f := &fakePhase1BServer{
		states: map[string]string{},
		envs:   map[string]map[string]string{},
		files:  map[string]map[string]string{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			var req struct {
				Name string            `json:"name"`
				Env  map[string]string `json:"env"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.states[req.Name] = "running"
			f.envs[req.Name] = req.Env
			if _, ok := f.files[req.Name]; !ok {
				f.files[req.Name] = map[string]string{}
			}
			cb := f.onStart
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "sbx_" + req.Name, "state": "running"})
			if cb != nil {
				go cb(req.Name, req.Env)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/bootstrap-token")
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			cb := f.onToken
			w.WriteHeader(http.StatusOK)
			if cb != nil {
				go cb(id, body.Content)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			id := strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/start"), "sbx_")
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.states[id] = "running"
			env := f.envs[id]
			cb := f.onStart
			w.WriteHeader(http.StatusOK)
			if cb != nil {
				go cb(id, env)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/drain"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/stop") || strings.HasSuffix(r.URL.Path, "/suspend")):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			id = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSuffix(id, "/stop"), "/suspend"), "sbx_")
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.states[id] = "stopped"
			cb := f.onStop
			w.WriteHeader(http.StatusOK)
			if cb != nil {
				go cb(id)
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "sbx_")
			st, ok := f.states[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "sbx_" + id, "state": st})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "sbx_")
			delete(f.states, id)
			delete(f.envs, id)
			delete(f.files, id)
			cb := f.onStop
			w.WriteHeader(http.StatusNoContent)
			if cb != nil {
				go cb(id)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type fakePhase1BRuntime struct {
	t       *testing.T
	enroll  string
	hub     string
	runtime string
	mu      sync.Mutex
	dirs    map[string]string
	cancels map[string]context.CancelFunc
}

func startFakePhase1BRuntime(t *testing.T, lp *lifecyclePlatform, f *fakePhase1BServer, label string) *fakePhase1BRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Version: label + "-fake", Identity: true})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rt := &fakePhase1BRuntime{
		t: t, enroll: lp.enrollAddr, hub: lp.hubAddr, runtime: srv.Listener.Addr().String(),
		dirs: map[string]string{}, cancels: map[string]context.CancelFunc{},
	}
	f.onStart = func(instanceID string, env map[string]string) {
		rt.start(instanceID, env)
	}
	f.onToken = func(instanceID, token string) {
		rt.deliver(instanceID, token)
	}
	f.onStop = func(instanceID string) {
		rt.stop(instanceID)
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

func (rt *fakePhase1BRuntime) ensureDir(instanceID string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	dir, ok := rt.dirs[instanceID]
	if !ok {
		dir = rt.t.TempDir()
		rt.dirs[instanceID] = dir
	}
	return dir
}

func (rt *fakePhase1BRuntime) deliver(instanceID, token string) {
	dir := rt.ensureDir(instanceID)
	if token == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, runtimeagent.BootstrapTokenFile), []byte(token), 0o600)
}

func (rt *fakePhase1BRuntime) start(instanceID string, env map[string]string) {
	dir := rt.ensureDir(instanceID)
	ctx, cancel := context.WithCancel(context.Background())
	rt.mu.Lock()
	if old, ok := rt.cancels[instanceID]; ok {
		old()
	}
	rt.cancels[instanceID] = cancel
	rt.mu.Unlock()

	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, runtimeagent.BootstrapTokenFile)); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID: instanceID, EnrollAddr: rt.enroll, ServerName: env[service.EnvTunnelServerName],
			CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken],
			Dir: dir, Version: "phase1b-fake", Logger: discard,
		})
		if err != nil {
			return
		}
		_ = runtimeagent.RunInstanceTunnel(ctx, runtimeagent.TunnelConfig{
			InstanceID: instanceID, HubAddr: rt.hub, ServerName: env[service.EnvTunnelServerName],
			Identity: identity, Version: "phase1b-fake",
			Targets: map[uint32]string{runtimeagent.ControlPort: rt.runtime}, Logger: discard,
		})
	}()
}

func (rt *fakePhase1BRuntime) stop(instanceID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c, ok := rt.cancels[instanceID]; ok {
		c()
		delete(rt.cancels, instanceID)
	}
}

type phase1BConformanceHarness struct {
	p          lifecycle.Provider
	f          *fakePhase1BServer
	driverName string
	driver     sandbox.Driver
	target     sandbox.Target
	cert       tls.Certificate
	tenantID   string
	newEnv     func(t *testing.T, instanceID string) map[string]string
	refreshEnv func(t *testing.T, instanceID string) map[string]string
}

var (
	_ providertest.Harness              = (*phase1BConformanceHarness)(nil)
	_ providertest.SandboxDriverHarness = (*phase1BConformanceHarness)(nil)
	_ providertest.EnvRefresher         = (*phase1BConformanceHarness)(nil)
)

func (h *phase1BConformanceHarness) Provider() lifecycle.Provider  { return h.p }
func (h *phase1BConformanceHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *phase1BConformanceHarness) Timeout() time.Duration        { return 15 * time.Second }

func (h *phase1BConformanceHarness) SandboxDriver() (string, sandbox.Driver, sandbox.Target) {
	return h.driverName, h.driver, h.target
}

func (h *phase1BConformanceHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	t.Helper()
	instID := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance: provider.Instance{
			ID:        instID,
			TenantID:  h.tenantID,
			ProjectID: "prj_phase1b_conf",
			TargetID:  h.target.ID,
		},
		Image:           "ghcr.io/opengent/rt:phase1b",
		AllowCreateData: true,
		Env:             h.newEnv(t, instID),
	}
}

func (h *phase1BConformanceHarness) RefreshEnv(t *testing.T, inst provider.Instance) map[string]string {
	t.Helper()
	return h.refreshEnv(t, inst.ID)
}

func (h *phase1BConformanceHarness) Observe(_ context.Context, inst provider.Instance) (providertest.Observation, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	st, ok := h.f.states[inst.ID]
	if !ok {
		return providertest.Observation{Exists: false, Running: false}, nil
	}
	return providertest.Observation{Exists: true, Running: st == "running"}, nil
}

func (h *phase1BConformanceHarness) WriteFile(_ context.Context, inst provider.Instance, path, content string) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if _, ok := h.f.files[inst.ID]; !ok {
		return errors.New("sandbox missing")
	}
	h.f.files[inst.ID][path] = content
	return nil
}

func (h *phase1BConformanceHarness) ReadFile(_ context.Context, inst provider.Instance, path string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	m, ok := h.f.files[inst.ID]
	if !ok {
		return "", errors.New("sandbox missing")
	}
	v, ok := m[path]
	if !ok {
		return "", errors.New("file missing")
	}
	return v, nil
}

func TestPhase1BProviderConformanceFake(t *testing.T) {
	lp := startLifecyclePlatform(t)
	cert, err := lp.built.CA.IssuePlatformClient("conformance-phase1b", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr:    "platform.opengent.test:8443",
		HubAddr:       "platform.opengent.test:8444",
		ServerName:    "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	image := fakeDigestImage()
	createEnv, refreshEnv := daytonaEnv(lp, install, image)
	tenantID := lp.w.tenantA

	fakeSrv := newFakePhase1BServer(t)
	startFakePhase1BRuntime(t, lp, fakeSrv, "phase1b")

	allRegs := append([]sandbox.Registration{
		computesdk.Registration(fakeSrv.srv.Client(), false, nil),
	}, nativesandbox.Registrations(fakeSrv.srv.Client(), fakeSrv.srv.Client())...)

	for _, reg := range allRegs {
		driverName := reg.Descriptor.Driver
		t.Run(driverName, func(t *testing.T) {
			t.Parallel()
			tgt := sandbox.Target{
				ID:       ids.New(ids.Target),
				TenantID: tenantID,
				Driver:   driverName,
				Hosting:  reg.Descriptor.Hostings[0],
				Endpoint: fakeSrv.srv.URL,
				APIKey:   "sk-phase1b-conformance",
			}
			if driverName == domain.SandboxDriverComputeSDK {
				tgt.ExtraOptions = map[string]string{computesdk.OptionSubProvider: "beam"}
			}
			if driverName == domain.SandboxDriverCloudflare {
				tgt.ExtraOptions = map[string]string{nativesandbox.OptionAccountID: "cf_acct_conf"}
			}
			if driverName == domain.SandboxDriverRailway {
				tgt.Options = map[string]string{"project_id": "rw_proj_conf"}
			}

			errCh := make(chan error, 8)
			router := &sandbox.Router{
				Drivers:                map[string]sandbox.Driver{driverName: reg.Driver},
				Lookup:                 func(context.Context, string, string) (sandbox.Target, error) { return tgt, nil },
				Report:                 func(_ context.Context, _ string, err error) error { errCh <- err; return nil },
				Dialer:                 instancetunnel.Dialer{Nodes: lp.hub},
				Timeout:                time.Minute,
				EphemeralVerifyTimeout: 5 * time.Second,
				Logger:                 discard,
			}
			if err := router.ValidateDrivers(); err != nil {
				t.Fatalf("ValidateDrivers(%s): %v", driverName, err)
			}
			h := &phase1BConformanceHarness{
				p:          router,
				f:          fakeSrv,
				driverName: driverName,
				driver:     reg.Driver,
				target:     tgt,
				cert:       cert,
				tenantID:   tenantID,
				newEnv:     createEnv,
				refreshEnv: refreshEnv,
			}
			providertest.Run(t, h)
		})
	}
}
