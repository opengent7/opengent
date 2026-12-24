//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type fakeE2BWireServer struct {
	mu              sync.Mutex
	dialect         string
	sandboxes       map[string]*fakeE2BWireSandbox
	templates       map[string]*fakeE2BWireTemplate
	created         []map[string]any
	starts          []fakeE2BWireStart
	deletedTpls     []string
	lingerAfterDel  bool
	seq             int
	onInit          func(sb *fakeE2BWireSandbox, env map[string]string)
	onToken         func(sb *fakeE2BWireSandbox, token string)
	onStop          func(sb *fakeE2BWireSandbox)
	writeFileRegexp *regexp.Regexp
	readFileRegexp  *regexp.Regexp
}

type fakeE2BWireTemplate struct {
	id, build, status string
}

type fakeE2BWireSandbox struct {
	metadata                      map[string]any
	id, instance, state, template string
	started                       time.Time
	files                         map[string]string
}

type fakeE2BWireStart struct {
	sandbox string
	args    []string
	env     map[string]string
}

func newFakeE2BWireServer(dialect string) *fakeE2BWireServer {
	return &fakeE2BWireServer{
		dialect:         dialect,
		sandboxes:       map[string]*fakeE2BWireSandbox{},
		templates:       map[string]*fakeE2BWireTemplate{},
		writeFileRegexp: regexp.MustCompile(`printf %s "([^"]*)" > "([^"]+)"`),
		readFileRegexp:  regexp.MustCompile(`^cat (.+)$`),
	}
}

func (f *fakeE2BWireServer) byTemplateID(id string) *fakeE2BWireTemplate {
	for _, tpl := range f.templates {
		if tpl.id == id {
			return tpl
		}
	}
	return nil
}

func (f *fakeE2BWireServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/process.Process/Start" {
		f.serveStart(w, r)
		return
	}
	if r.Header.Get(e2bwire.APIKeyHeader) != "e2bwire-test-key" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":401,"message":"Invalid API key"}`))
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	p := r.URL.Path
	parts := strings.Split(strings.Trim(p, "/"), "/")
	writeJSON := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() { writeJSON(http.StatusNotFound, map[string]any{"code": 404, "message": "not found"}) }
	session := func(s *fakeE2BWireSandbox) map[string]any {
		return map[string]any{"sandboxID": s.id, "templateID": s.template, "envdAccessToken": "tok-" + s.id, "domain": "fake.e2b.test"}
	}
	switch {
	case p == "/v2/sandboxes" && r.Method == http.MethodGet:
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), e2bwire.MetaInstance+"=")
		var states []string
		for _, v := range r.URL.Query()["state"] {
			states = append(states, strings.Split(v, ",")...)
		}
		items := []any{}
		for _, s := range f.sandboxes {
			if (want == "" || s.instance == want) && (len(states) == 0 || slices.Contains(states, s.state)) {
				items = append(items, map[string]any{"sandboxID": s.id, "state": s.state, "startedAt": s.started.Format(time.RFC3339Nano), "templateID": s.template, "metadata": s.metadata})
			}
		}
		writeJSON(http.StatusOK, items)
	case p == "/sandboxes" && r.Method == http.MethodPost:
		templateID, _ := body["templateID"].(string)
		tpl := f.byTemplateID(templateID)
		if tpl == nil || tpl.status != "ready" {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "template not ready"})
			return
		}
		f.created = append(f.created, body)
		f.seq++
		meta, _ := body["metadata"].(map[string]any)
		instID, _ := meta[e2bwire.MetaInstance].(string)
		s := &fakeE2BWireSandbox{
			metadata: meta,
			id:       fmt.Sprintf("sb%d", f.seq), instance: instID, state: "running",
			template: tpl.id, started: time.Now().UTC(), files: map[string]string{},
		}
		f.sandboxes[s.id] = s
		writeJSON(http.StatusCreated, session(s))
	case len(parts) == 3 && parts[0] == "sandboxes" && r.Method == http.MethodPost:
		s, ok := f.sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		switch parts[2] {
		case "connect":
			if s.state == "paused" {
				s.state = "running"
				s.started = time.Now().UTC()
			}
			writeJSON(http.StatusOK, session(s))
		case "pause":
			s.state = "paused"
			if f.onStop != nil {
				f.onStop(s)
			}
			w.WriteHeader(http.StatusNoContent)
		case "timeout":
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound()
		}
	case len(parts) == 3 && parts[0] == "sandboxes" && parts[2] == "network" && r.Method == http.MethodPut:
		if _, ok := f.sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodGet:
		s, ok := f.sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{
			"sandboxID": s.id, "state": s.state, "startedAt": s.started.Format(time.RFC3339Nano),
			"templateID": s.template, "metadata": s.metadata,
		})
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		if s, ok := f.sandboxes[parts[1]]; ok {
			if f.onStop != nil {
				f.onStop(s)
			}
			if !f.lingerAfterDel {
				delete(f.sandboxes, parts[1])
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases" && r.Method == http.MethodGet:
		tpl, ok := f.templates[parts[2]]
		if !ok || (f.dialect == "space" && tpl.status != "ready") {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": tpl.id})
	case p == "/v3/templates" && r.Method == http.MethodPost && f.dialect != "cubesandbox":
		name, _ := body["name"].(string)
		f.seq++
		tpl := &fakeE2BWireTemplate{id: fmt.Sprintf("tpl%d", f.seq), build: fmt.Sprintf("b%d", f.seq), status: "waiting"}
		f.templates[name] = tpl
		writeJSON(http.StatusAccepted, map[string]any{"templateID": tpl.id, "buildID": tpl.build})
	case p == "/templates" && r.Method == http.MethodPost && f.dialect == "cubesandbox":
		name, _ := body["name"].(string)
		f.seq++
		tpl := &fakeE2BWireTemplate{id: fmt.Sprintf("tpl%d", f.seq), build: fmt.Sprintf("job%d", f.seq), status: "ready"}
		f.templates[name] = tpl
		writeJSON(http.StatusAccepted, map[string]any{"templateID": tpl.id, "jobID": tpl.build})
	case len(parts) == 5 && parts[0] == "v2" && parts[1] == "templates" && parts[3] == "builds" && r.Method == http.MethodPost:
		tpl := f.byTemplateID(parts[2])
		if tpl == nil || tpl.build != parts[4] {
			notFound()
			return
		}
		tpl.status = "ready"
		w.WriteHeader(http.StatusAccepted)
	case len(parts) == 5 && parts[0] == "templates" && parts[2] == "builds" && parts[4] == "status" && r.Method == http.MethodGet:
		tpl := f.byTemplateID(parts[1])
		if tpl == nil {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": tpl.id, "buildID": tpl.build, "status": tpl.status})
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodGet:
		if f.dialect == "space" {
			writeJSON(http.StatusNotImplemented, map[string]any{"code": 501, "message": "not supported"})
			return
		}
		tpl := f.byTemplateID(parts[1])
		if tpl == nil {
			notFound()
			return
		}
		if f.dialect == "cubesandbox" {
			writeJSON(http.StatusOK, map[string]any{"templateID": tpl.id, "status": strings.ToUpper(tpl.status)})
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": tpl.id, "builds": []any{
			map[string]any{"buildID": tpl.build, "status": tpl.status, "createdAt": time.Now().UTC().Format(time.RFC3339Nano)},
		}})
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodDelete:
		for name, tpl := range f.templates {
			if tpl.id == parts[1] {
				delete(f.templates, name)
				f.deletedTpls = append(f.deletedTpls, tpl.id)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		notFound()
	default:
		notFound()
	}
}

func (f *fakeE2BWireServer) serveStart(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if len(raw) < 5 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sid := r.Header.Get("E2b-Sandbox-Id")
	if f.dialect != "e2b" && r.Host != "49983-"+sid+".fake.e2b.test" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	sb, ok := f.sandboxes[sid]
	if !ok || sb.state != "running" || r.Header.Get("X-Access-Token") != "tok-"+sid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Process struct {
			Args []string          `json:"args"`
			Envs map[string]string `json:"envs"`
		} `json:"process"`
	}
	_ = json.Unmarshal(raw[5:], &req)
	f.starts = append(f.starts, fakeE2BWireStart{sandbox: sid, args: slices.Clone(req.Process.Args), env: req.Process.Envs})

	stdout := ""
	exitCode := 0
	script := ""
	if len(req.Process.Args) >= 2 && req.Process.Args[0] == "-c" {
		script = req.Process.Args[1]
	}
	switch {
	case strings.Contains(script, "bootstrap-token"):
		if f.onToken != nil {
			f.onToken(sb, req.Process.Envs[e2bwire.TokenDeliveryEnv])
		}
	case strings.Contains(script, "/opt/opengent/runtime/og-init"):
		if f.onInit != nil {
			f.onInit(sb, req.Process.Envs)
		}
	case f.writeFileRegexp.MatchString(script):
		m := f.writeFileRegexp.FindStringSubmatch(script)
		sb.files[m[2]] = m[1]
	case f.readFileRegexp.MatchString(script):
		m := f.readFileRegexp.FindStringSubmatch(script)
		if val, exists := sb.files[m[1]]; exists {
			stdout = val
		} else {
			exitCode = 1
		}
	}

	w.Header().Set("Content-Type", "application/connect+json")
	w.WriteHeader(http.StatusOK)
	frame := func(flags byte, v any) {
		b, _ := json.Marshal(v)
		var buf bytes.Buffer
		buf.WriteByte(flags)
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(b))) //nolint:gosec // small test frame
		buf.Write(b)
		_, _ = w.Write(buf.Bytes())
	}
	if stdout != "" {
		frame(0, map[string]any{"event": map[string]any{"data": map[string]any{"stdout": base64.StdEncoding.EncodeToString([]byte(stdout))}}})
	}
	frame(0, map[string]any{"event": map[string]any{"end": map[string]any{"exitCode": exitCode, "status": fmt.Sprintf("exit status %d", exitCode)}}})
	frame(2, map[string]any{})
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

func startFakeE2BWireRuntime(t *testing.T, lp *lifecyclePlatform, f *fakeE2BWireServer) *fakeE2BWireRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Version: f.dialect + "-fake", Identity: true})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	rt := &fakeE2BWireRuntime{
		t: t, enroll: lp.enrollAddr, hub: lp.hubAddr, runtime: srv.Listener.Addr().String(),
		dirs: map[string]string{}, cancels: map[string]context.CancelFunc{},
	}
	f.onInit = func(sb *fakeE2BWireSandbox, env map[string]string) {
		rt.start(sb.instance, env)
	}
	f.onToken = func(sb *fakeE2BWireSandbox, token string) {
		rt.deliver(sb.instance, token)
	}
	f.onStop = func(sb *fakeE2BWireSandbox) {
		rt.stop(sb.instance)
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

			f.mu.Lock()
			if len(f.created) != 1 || len(f.starts) == 0 {
				f.mu.Unlock()
				t.Fatalf("%s: expected creates and starts", dc.name)
			}
			rawCreate, _ := json.Marshal(f.created[0])
			if strings.Contains(string(rawCreate), sandbox.TokenEnv) {
				f.mu.Unlock()
				t.Fatalf("%s: CreateBody leaked %s: %s", dc.name, sandbox.TokenEnv, rawCreate)
			}
			var deliveries int
			for _, start := range f.starts {
				if start.sandbox != f.starts[0].sandbox || start.env[sandbox.TokenEnv] != "" {
					f.mu.Unlock()
					t.Fatal("unexpected sandbox or inline bootstrap credential")
				}
				if start.env[e2bwire.TokenDeliveryEnv] != "" {
					if len(start.args) < 2 || start.args[1] != e2bwire.DeliverBootstrapTokenScript {
						f.mu.Unlock()
						t.Fatal("bootstrap credential sent outside the delivery script")
					}
					deliveries++
				}
			}
			if deliveries != 3 {
				f.mu.Unlock()
				t.Fatalf("bootstrap deliveries for initial ensure, retry and resume = %d, want 3", deliveries)
			}
			startScript := f.starts[0].args[1]
			for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
				if !strings.Contains(startScript, dir) {
					f.mu.Unlock()
					t.Fatalf("%s: start script missing tmpfs dir %s", dc.name, dir)
				}
			}
			if dc.name == "space" && !strings.Contains(startScript, "kill -HUP") {
				f.mu.Unlock()
				t.Fatal("space start script missing SIGHUP resume kick")
			}
			f.mu.Unlock()

			ephReq := h.NewInstance(t)
			ephReq.Instance.DataClass = "ephemeral"
			ephReq.AttemptID = "op_eph_create.1"
			if err := drv.Ensure(context.Background(), tgt, ephReq); err != nil {
				t.Fatalf("%s ephemeral ensure: %v", dc.name, err)
			}
			f.mu.Lock()
			lastCreate := f.created[len(f.created)-1]
			f.mu.Unlock()
			if autoPause, _ := lastCreate["autoPause"].(bool); autoPause {
				t.Fatalf("%s ephemeral CreateBody set autoPause=true", dc.name)
			}

			f.mu.Lock()
			f.lingerAfterDel = true
			f.mu.Unlock()
			for len(errCh) > 0 {
				<-errCh
			}
			if err := router.Delete(context.Background(), provider.DeleteRequest{AttemptID: "op_eph_del.1", Instance: ephReq.Instance}); err != nil {
				t.Fatalf("%s router.Delete dispatch: %v", dc.name, err)
			}
			if delErr := <-errCh; delErr == nil || !strings.Contains(delErr.Error(), "still present") {
				t.Fatalf("%s lingering ephemeral delete must fail closed, got %v", dc.name, delErr)
			}

			f.mu.Lock()
			f.lingerAfterDel = false
			f.mu.Unlock()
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
				f.mu.Lock()
				created := f.templates[tplName]
				f.mu.Unlock()
				if created == nil || created.id == "" {
					t.Fatal("missing SPACE template identity after Ensure")
				}
				tpl := sandbox.Template{Name: tplName, ResourceID: created.id, Image: image, CPUCount: cpus, MemoryMB: memMB}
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
				f.mu.Lock()
				deletedCount := len(f.deletedTpls)
				f.mu.Unlock()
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
				f.mu.Lock()
				lastStart := f.starts[len(f.starts)-1]
				f.mu.Unlock()
				if !slices.Equal(lastStart.args, []string{"-c", e2bwire.PinScript, "og-start"}) {
					t.Fatalf("e2b ReapplyTunnelEgress empty pins args = %v, want PinScript with no pin args", lastStart.args)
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
