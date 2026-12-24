package e2b

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

type fakeE2B struct {
	mu           sync.Mutex
	templates    map[string]*fakeTemplate
	sandboxes    map[string]*fakeSandbox
	created      []map[string]any
	starts       []fakeStart
	renewed      []string
	seq          int
	buildPolls   int
	buildFails   bool
	exitCode     int
	networks     []fakeNetwork
	networkFails bool
	events       []string
	now          func() time.Time
	buildStarts  []map[string]any
	deleted      []string
	lists        int
	hiddenLists  int
}

func (f *fakeE2B) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now().UTC()
}

type fakeNetwork struct {
	sandbox string
	body    map[string]any
}

type fakeTemplate struct {
	id, build, status string
	polls             int
	created           time.Time
}

type fakeSandbox struct {
	metadata                      map[string]any
	id, instance, state, template string
	started                       time.Time
}

type fakeStart struct {
	sandbox, token, auth string
	script               string
	args                 []string
	env                  map[string]string
}

func newFake() *fakeE2B {
	return &fakeE2B{templates: map[string]*fakeTemplate{}, sandboxes: map[string]*fakeSandbox{}, buildPolls: 2}
}

func (f *fakeE2B) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/process.Process/Start" {
		f.serveStart(w, r)
		return
	}
	if r.Header.Get(e2bwire.APIKeyHeader) != "key" {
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
	session := func(s *fakeSandbox) map[string]any {
		return map[string]any{"sandboxID": s.id, "templateID": s.template, "clientID": "c", "envdVersion": "0.5.0", "envdAccessToken": "tok-" + s.id}
	}
	switch {
	case p == "/v2/sandboxes" && r.Method == http.MethodGet:
		f.lists++
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), e2bwire.MetaInstance+"=")
		var states []string
		for _, v := range r.URL.Query()["state"] {
			states = append(states, strings.Split(v, ",")...)
		}
		if len(r.URL.Query()["state"]) > 1 {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "parameter 'state' is not exploded, but is specified multiple times"})
			return
		}
		items := []any{}
		for _, s := range f.sandboxes {
			if f.hiddenLists > 0 && want != "" && s.instance == want {
				f.hiddenLists--
				continue
			}
			if (want == "" || s.instance == want) && (len(states) == 0 || contains(states, s.state)) {
				items = append(items, map[string]any{"metadata": s.metadata, "sandboxID": s.id, "state": s.state, "startedAt": s.started.Format(time.RFC3339Nano), "templateID": s.template})
			}
		}
		writeJSON(http.StatusOK, items)
	case p == "/sandboxes" && r.Method == http.MethodPost:
		tpl := body["templateID"].(string)
		if t := f.byID(tpl); t == nil || t.status != "ready" {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "template not ready"})
			return
		}
		f.created = append(f.created, body)
		f.seq++
		s := &fakeSandbox{metadata: body["metadata"].(map[string]any), id: fmt.Sprintf("sb%d", f.seq), instance: body["metadata"].(map[string]any)[e2bwire.MetaInstance].(string), state: "running", started: f.clock(), template: tpl}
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
			code := http.StatusOK
			if s.state == "paused" {
				s.state, code, s.started = "running", http.StatusCreated, f.clock()
			}
			writeJSON(code, session(s))
		case "pause":
			if s.state == "paused" {
				writeJSON(http.StatusConflict, map[string]any{"code": 409, "message": "already paused"})
				return
			}
			s.state = "paused"
			w.WriteHeader(http.StatusNoContent)
		case "timeout":
			f.renewed = append(f.renewed, s.id)
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound()
		}
	case len(parts) == 3 && parts[0] == "sandboxes" && parts[2] == "network" && r.Method == http.MethodPut:
		if _, ok := f.sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		if f.networkFails {
			writeJSON(http.StatusInternalServerError, map[string]any{"code": 500, "message": "network update failed"})
			return
		}
		f.networks = append(f.networks, fakeNetwork{sandbox: parts[1], body: body})
		f.events = append(f.events, "network:"+parts[1])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodGet:
		s, ok := f.sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"sandboxID": s.id, "state": s.state, "metadata": s.metadata})
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		if _, ok := f.sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		delete(f.sandboxes, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases":
		t, ok := f.templates[parts[2]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "public": false})
	case p == "/v3/templates" && r.Method == http.MethodPost:
		name := body["name"].(string)
		f.seq++
		t := &fakeTemplate{id: fmt.Sprintf("tpl%d", f.seq), build: fmt.Sprintf("b%d", f.seq), status: "waiting", created: time.Now()}
		f.templates[name] = t
		writeJSON(http.StatusAccepted, map[string]any{"templateID": t.id, "buildID": t.build, "public": false, "names": []string{name}, "tags": []string{}, "aliases": []string{}})
	case len(parts) == 5 && parts[0] == "v2" && parts[1] == "templates" && parts[3] == "builds" && r.Method == http.MethodPost:
		t := f.byID(parts[2])
		if t == nil || t.build != parts[4] || body["fromImage"] == "" {
			notFound()
			return
		}
		f.buildStarts = append(f.buildStarts, body)
		t.status = "building"
		w.WriteHeader(http.StatusAccepted)
	case len(parts) == 5 && parts[0] == "templates" && parts[2] == "builds" && parts[4] == "status":
		t := f.byID(parts[1])
		if t == nil {
			notFound()
			return
		}
		t.polls++
		if t.status == "building" && t.polls >= f.buildPolls {
			t.status = "ready"
			if f.buildFails {
				t.status = "error"
			}
		}
		res := map[string]any{"templateID": t.id, "buildID": t.build, "status": t.status, "logs": []string{}, "logEntries": []any{}}
		if t.status == "error" {
			res["reason"] = map[string]any{"message": "image pull failed"}
		}
		writeJSON(http.StatusOK, res)
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodDelete:
		for name, t := range f.templates {
			if t.id == parts[1] {
				delete(f.templates, name)
				f.deleted = append(f.deleted, t.id)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		notFound()
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodGet:
		t := f.byID(parts[1])
		if t == nil {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "builds": []any{
			map[string]any{"buildID": t.build, "status": t.status, "createdAt": t.created.Format(time.RFC3339Nano)},
		}})
	default:
		notFound()
	}
}

func (f *fakeE2B) byID(id string) *fakeTemplate {
	for _, t := range f.templates {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (f *fakeE2B) serveStart(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if len(raw) < 5 || r.Header.Get("Content-Type") != "application/connect+json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var req struct {
		Process struct {
			Cmd  string            `json:"cmd"`
			Args []string          `json:"args"`
			Envs map[string]string `json:"envs"`
		} `json:"process"`
	}
	_ = json.Unmarshal(raw[5:], &req)
	id := r.Header.Get("E2b-Sandbox-Id")
	if s, ok := f.sandboxes[id]; !ok || s.state != "running" || r.Header.Get("X-Access-Token") != "tok-"+id {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.events = append(f.events, "start:"+id)
	f.starts = append(f.starts, fakeStart{
		sandbox: id, token: r.Header.Get("X-Access-Token"), auth: r.Header.Get("Authorization"),
		script: strings.Join(req.Process.Args, " "), args: req.Process.Args, env: req.Process.Envs,
	})
	w.Header().Set("Content-Type", "application/connect+json")
	w.WriteHeader(http.StatusOK)
	frame := func(flags byte, v any) {
		b, _ := json.Marshal(v)
		var buf bytes.Buffer
		buf.WriteByte(flags)
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(b))) //nolint:gosec // 测试消息很小
		buf.Write(b)
		_, _ = w.Write(buf.Bytes())
	}
	frame(0, map[string]any{"event": map[string]any{"start": map[string]any{"pid": 7}}})
	frame(0, map[string]any{"event": map[string]any{"end": map[string]any{"exitCode": f.exitCode, "exited": true, "status": fmt.Sprintf("exit status %d", f.exitCode)}}})
	frame(2, map[string]any{})
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

type recorder struct {
	mu   sync.Mutex
	recs []sandbox.Template
}

func (r *recorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, tpl)
	return nil
}

func setup(t *testing.T) (*fakeE2B, *Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := newFake()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"localhost:7443", "localhost:7444", "10.0.0.5:7445"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: fakeResolve,
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "e2b", Endpoint: srv.URL, APIKey: "key", SandboxURL: srv.URL}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "registry.example.com/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30}, Env: map[string]string{"OPENGENT_INSTANCE_ID": id, "OPENGENT_BOOTSTRAP": "b"},
		AllowCreateData: true,
	}
}

func TestEnsureBuildsTemplateCreatesSandboxAndStartsInit(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))

	name, cpus, mem := TemplateName("registry.example.com/opengent/runtime:1.2.3", provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30})
	assert.Equal(t, int64(2), cpus)
	assert.Equal(t, int64(2048), mem)
	require.Contains(t, f.templates, name)
	require.Len(t, f.created, 1)
	c := f.created[0]
	assert.Equal(t, f.templates[name].id, c["templateID"])
	assert.Equal(t, true, c["autoPause"])
	assert.EqualValues(t, 1800, c["timeout"])
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"127.0.0.1", "10.0.0.5"}}, c["network"],
		"host names are allowed by their addresses only")
	assert.Equal(t, "ins_a", c["metadata"].(map[string]any)[e2bwire.MetaInstance])
	assert.NotContains(t, c, "envVars", "bootstrap variables go to og-init only")

	require.Len(t, f.starts, 1)
	s := f.starts[0]
	assert.Equal(t, "Basic cm9vdDo=", s.auth, "og-init starts as root")
	assert.Equal(t, "tok-sb2", s.token)
	assert.Empty(t, s.env[sandbox.TokenEnv], "bootstrap token must stay out of the long-running envd process")
	assert.Equal(t, "file", s.env["OPENGENT_TUNNEL_TOKEN_DELIVERY"])
	assert.Contains(t, s.script, "og-init")
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start", "127.0.0.1 localhost"}, s.args, "the platform host name is pinned in /etc/hosts")
	assert.Equal(t, "b", s.env["OPENGENT_BOOTSTRAP"])

	require.NotEmpty(t, rec.recs)
	assert.Equal(t, "building", rec.recs[0].Status)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	builds := len(f.templates)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_b")))
	assert.Len(t, f.templates, builds)
	assert.Len(t, f.created, 2)
}

func TestEnsureIsIdempotentAndResumesPaused(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.created, 1, "a running sandbox is kept")
	assert.Len(t, f.starts, 2, "og-init is ensured again (the script skips a running one)")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}))
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}), "stopping a paused sandbox is a no-op")
	for _, s := range f.sandboxes {
		assert.Equal(t, "paused", s.state)
	}
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.created, 1)
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state)
	}
}

func TestRenewOnlyRunning(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_a"}
	require.NoError(t, d.Renew(ctx, tgt, inst), "no sandbox: nothing to renew")
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Renew(ctx, tgt, inst))
	assert.Len(t, f.renewed, 1)
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.Renew(ctx, tgt, inst), sandbox.ErrSandboxPaused)
	assert.Len(t, f.renewed, 1, "a paused sandbox is not renewed")
}

func TestSessionDeadline(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }
	inst := provider.Instance{ID: "ins_a"}
	tgt.Hosting = provider.HostingSaaS
	_, ok, err := d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "no cap configured")
	assert.Zero(t, sandbox.CapabilitiesFor(d, tgt).MaxRun)

	d.SessionCap = 24 * time.Hour
	assert.Equal(t, 24*time.Hour, sandbox.CapabilitiesFor(d, tgt).MaxRun)
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "no sandbox")
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	deadline, ok, err := d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(24*time.Hour), deadline)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "a paused sandbox has no running session")
	now = now.Add(3 * time.Hour)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(24*time.Hour), deadline, "resuming starts a new session")
	assert.Len(t, f.created, 1, "reading the deadline never creates or resumes a sandbox")

	tgt.Options = map[string]string{OptionSessionCap: "1h"}
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(time.Hour), deadline, "the target's session_cap overrides the deployment default")
	tgt.Options = nil
	tgt.Hosting = provider.HostingSelfHosted
	f.mu.Lock()
	lists := f.lists
	f.mu.Unlock()
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "self-hosted E2B has no session cap by default")
	f.mu.Lock()
	assert.Equal(t, lists, f.lists, "an uncapped target is not read from the platform")
	f.mu.Unlock()
	tgt.Options = map[string]string{OptionSessionCap: "6h"}
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(6*time.Hour), deadline, "a self-hosted target can set its own cap")
}

func TestMaxRunFor(t *testing.T) {
	d := &Driver{SessionCap: 24 * time.Hour}
	for _, tc := range []struct {
		name    string
		hosting string
		opts    map[string]string
		want    time.Duration
	}{
		{"saas uses the deployment default", provider.HostingSaaS, nil, 24 * time.Hour},
		{"self-hosted has no cap by default", provider.HostingSelfHosted, nil, 0},
		{"no hosting is the driver default (self-hosted)", "", nil, 0},
		{"saas override", provider.HostingSaaS, map[string]string{OptionSessionCap: "1h"}, time.Hour},
		{"saas override to no cap", provider.HostingSaaS, map[string]string{OptionSessionCap: "0"}, 0},
		{"self-hosted override", provider.HostingSelfHosted, map[string]string{OptionSessionCap: "90m"}, 90 * time.Minute},
		{"invalid stored value falls back to the hosting default", provider.HostingSaaS, map[string]string{OptionSessionCap: "x"}, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := sandbox.Target{Driver: "e2b", Hosting: tc.hosting, Options: tc.opts}
			assert.Equal(t, tc.want, sandbox.CapabilitiesFor(d, tgt).MaxRun)
		})
	}
	assert.Zero(t, d.Capabilities().MaxRun, "the driver default hosting is self-hosted")
	assert.Zero(t, sandbox.CapabilitiesFor(&Driver{}, sandbox.Target{Hosting: provider.HostingSaaS}).MaxRun, "e2b_session_cap=0 disables the saas default")
}

func TestDelete(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
	assert.Empty(t, f.sandboxes)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
}

func TestTemplateBuildFailure(t *testing.T) {
	f, d, tgt, rec := setup(t)
	f.buildFails = true
	err := d.Ensure(context.Background(), tgt, ensureReq("ins_a"))
	require.ErrorContains(t, err, "image pull failed")
	assert.Empty(t, f.created)
	assert.Equal(t, "failed", rec.recs[len(rec.recs)-1].Status)

	f.buildFails = false
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")))
	assert.Len(t, f.created, 1)
}

func TestStartInitFailure(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.exitCode = 1
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")), "exit status 1")
}

func TestCheck(t *testing.T) {
	_, d, tgt, _ := setup(t)
	ok := d.Check(context.Background(), tgt)
	assert.True(t, ok.Reachable && ok.Authorized)
	assert.Nil(t, ok.Limits, "E2B reports no account limits")
	wrong := tgt
	wrong.APIKey = "wrong"
	bad := d.Check(context.Background(), wrong)
	assert.True(t, bad.Reachable)
	assert.False(t, bad.Authorized)
	down := d.Check(context.Background(), sandbox.Target{Endpoint: "http://127.0.0.1:1", APIKey: "key"})
	assert.False(t, down.Reachable)
}

func TestEnvdURL(t *testing.T) {
	dom := func(s string) *string { return &s }
	w := (&Driver{}).wire()
	for _, tc := range []struct {
		name string
		tgt  sandbox.Target
		sess e2bwire.Session
		want string
	}{
		{"configured", sandbox.Target{Endpoint: "http://10.0.0.5:3000", SandboxURL: "http://10.0.0.5:3002/"}, e2bwire.Session{SandboxID: "s1"}, "http://10.0.0.5:3002"},
		{"cloud domain", sandbox.Target{Endpoint: "https://api.e2b.app"}, e2bwire.Session{SandboxID: "s1", Domain: dom("e2b.app")}, "https://sandbox.e2b.app"},
		{"cloud from endpoint", sandbox.Target{Endpoint: "https://api.e2b.app"}, e2bwire.Session{SandboxID: "s1"}, "https://sandbox.e2b.app"},
		{"other domain", sandbox.Target{Endpoint: "https://api.self.example.com"}, e2bwire.Session{SandboxID: "s1", Domain: dom("self.example.com")}, "https://49983-s1.self.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := w.EnvdURL(tc.tgt, tc.sess)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestE2BDoesNotFallBackToOtherPlatformDialects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/sandboxes"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/v3/templates":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"not found"}`))
		case r.URL.Path == "/templates":
			t.Errorf("e2b must not fall back to CubeSandbox POST /templates")
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := &Driver{HTTP: srv.Client(), Allow: []string{"198.51.100.1:8444"}, PollInterval: time.Millisecond}
	err := d.Ensure(context.Background(), sandbox.Target{Driver: "e2b", Endpoint: srv.URL, APIKey: "key"}, ensureReq("ins_no_dialect"))
	require.ErrorContains(t, err, "404")
}

func TestEnsureAllowsInjectedPlatformAddrs(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_relay")
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv], req.Env[sandbox.CredentialEnv] = "203.0.113.7:8443", "203.0.113.7:8444", "203.0.113.7:8446"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.created, 1)
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"203.0.113.7"}}, f.created[0]["network"],
		"only the relay addresses are allowed")
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Len(t, f.created, 1, "resuming keeps the sandbox and its egress rules")
}

func fakeResolve(_ context.Context, host string) ([]netip.Addr, error) {
	switch host {
	case "localhost":
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	case "relay.example.com":
		return []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("::ffff:203.0.113.8"), netip.MustParseAddr("2001:db8::1")}, nil
	case "v6only.example.com":
		return []netip.Addr{netip.MustParseAddr("2001:db8::2")}, nil
	}
	return nil, fmt.Errorf("lookup %s: no such host", host)
}

func TestPlatformEgressNeverListsDomains(t *testing.T) {
	for _, tc := range []struct {
		name      string
		addrs     []string
		wantAllow []string
		wantPins  []string
		wantErr   string
	}{
		{"ip literals", []string{"203.0.113.7:8443", "203.0.113.7:8444", "[2001:db8::9]:8446"}, []string{"203.0.113.7", "2001:db8::9"}, nil, ""},
		{
			"host names become addresses and pins",
			[]string{"relay.example.com:8443", "relay.example.com:8444", "198.51.100.4:8446"},
			[]string{"203.0.113.7", "203.0.113.8", "198.51.100.4"},
			[]string{"203.0.113.7 relay.example.com"},
			"",
		},
		{"unresolvable host fails closed", []string{"missing.example.com:8443"}, nil, nil, "has no IPv4 address"},
		{"ipv6-only host fails closed", []string{"v6only.example.com:8443"}, nil, nil, "has no IPv4 address"},
		{"invalid host", []string{"bad host:8443"}, nil, nil, "invalid platform host"},
		{"no addresses", nil, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Driver{Resolve: fakeResolve}
			w := d.wire()
			eg, err := w.PlatformEgress(context.Background(), tc.addrs)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAllow, eg.Allow)
			assert.Equal(t, tc.wantPins, eg.Pins)
			for _, a := range eg.Allow {
				_, perr := netip.ParseAddr(a)
				assert.NoError(t, perr, "allowOut must only contain addresses, got %q", a)
			}
			net := w.CreateBody("tpl", ensureReq("ins_x"), eg.Allow, nil)["network"].(map[string]any)
			assert.Equal(t, []string{"0.0.0.0/0"}, net["denyOut"])
			assert.NotContains(t, net, "dnsServers", "no domain is listed, so E2B opens no DNS server")
			assert.NotContains(t, net["allowOut"], "8.8.8.8")
		})
	}
}

func TestEnsureFailsWithoutPlatformAddress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_nodns")
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv] = "missing.example.com:8443", "missing.example.com:8444"
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, req), "has no IPv4 address")
	assert.Empty(t, f.created)
}

func TestResumeKeepsPinsBestEffort(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	d.Resolve = func(context.Context, string) ([]netip.Addr, error) { return nil, fmt.Errorf("resolver down") }
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.Len(t, f.starts, 2)
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start"}, f.starts[1].args)
}

func TestEgressSpecGuaranteesRedLine(t *testing.T) {
	spec := (&Driver{}).EgressSpec()
	assert.True(t, spec.PrivateDenied)
	assert.False(t, spec.DenyOverridesAllow)
	assert.True(t, spec.OpenResolver)
	assert.Equal(t, []uint16{80, 443}, spec.DomainPorts)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(&Driver{}), "off unless the deployment enables it")
	assert.Equal(t, []string{provider.EgressTunnel, provider.EgressPlatform}, sandbox.EgressModes(&Driver{PlatformEgress: true}))
}

func platformPolicy() *provider.NativeEgress {
	return &provider.NativeEgress{Platform: []string{"relay.example.com:8443", "198.51.100.4:8446"}, AllowDomains: []string{"*.github.com", "registry.npmjs.org"}}
}

func TestEnsureCreatesWithPlatformPolicy(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_p")
	req.Egress = platformPolicy()
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	require.Len(t, f.created, 1)
	net := f.created[0]["network"].(map[string]any)
	assert.Equal(t, []any{"0.0.0.0/0"}, net["denyOut"])
	assert.Equal(t, []any{"203.0.113.7", "203.0.113.8", "198.51.100.4", "*.github.com", "registry.npmjs.org"}, net["allowOut"])
	assert.Empty(t, f.networks, "a new sandbox gets the policy at creation")
	require.Len(t, f.starts, 1)
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start", "203.0.113.7 relay.example.com"}, f.starts[0].args)
}

func TestResumeAppliesPolicyBeforeInit(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_r")))
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_r"}}))
	f.events = nil
	req := ensureReq("ins_r")
	req.Egress = platformPolicy()
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.networks, 1)
	sid := f.starts[0].sandbox
	assert.Equal(t, []string{"network:" + sid, "start:" + sid}, f.events)
	assert.Equal(t, []any{"203.0.113.7", "203.0.113.8", "198.51.100.4", "*.github.com", "registry.npmjs.org"}, f.networks[0].body["allowOut"])
	assert.NotContains(t, f.networks[0].body, "dnsServers")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_r"}}))
	f.networkFails = true
	starts := len(f.starts)
	require.ErrorContains(t, d.Ensure(ctx, tgt, req), "update the network")
	assert.Len(t, f.starts, starts, "og-init must not start with a stale policy")

	f.networkFails = false
	f.networks = nil
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_r")))
	assert.Empty(t, f.networks)
}

func TestApplyEgress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_s"}
	require.ErrorIs(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()), sandbox.ErrNoRunningSandbox)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_s")))
	require.NoError(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()))
	require.Len(t, f.networks, 1)
	assert.Equal(t, f.starts[0].sandbox, f.networks[0].sandbox)
	assert.Equal(t, []any{"0.0.0.0/0"}, f.networks[0].body["denyOut"])

	minimal := provider.NativeEgress{Platform: []string{"198.51.100.4:8446"}, Minimal: true}
	require.NoError(t, d.ApplyEgress(ctx, tgt, inst, minimal))
	assert.Equal(t, []any{"198.51.100.4"}, f.networks[1].body["allowOut"])

	bad := provider.NativeEgress{Platform: []string{"missing.example.com:8443"}}
	require.ErrorContains(t, d.ApplyEgress(ctx, tgt, inst, bad), "has no IPv4 address")
	assert.Len(t, f.networks, 2)

	f.networkFails = true
	require.Error(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()))

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()), sandbox.ErrNoRunningSandbox)
}

func TestIsStoppedTransientEmptyListingIsUnknown(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond, Allow: []string{"198.51.100.1:8444"}}
	tgt := sandbox.Target{TenantID: "tnt_1", ID: "tgt_1", Driver: "e2b", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}
	inst := provider.Instance{ID: "ins_transient", TenantID: "tnt_1", TargetID: "tgt_1"}

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq(inst.ID)))
	require.Len(t, f.sandboxes, 1)

	stopped, known, err := d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, stopped)
	assert.True(t, known)

	f.mu.Lock()
	f.hiddenLists = 3
	f.mu.Unlock()
	for i := range 3 {
		stopped, known, err = d.IsStopped(ctx, tgt, inst)
		require.NoError(t, err)
		assert.False(t, stopped, "empty listing %d must not confirm stopped", i+1)
		assert.False(t, known, "empty listing %d must report unknown", i+1)
	}

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	stopped, known, err = d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.True(t, stopped)
	assert.True(t, known)
	assert.Len(t, f.sandboxes, 1, "must not duplicate sandbox")

	resumeReq := ensureReq(inst.ID)
	resumeReq.AllowCreateData = false
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	require.Len(t, f.sandboxes, 1)

	f.mu.Lock()
	f.hiddenLists = 2
	f.mu.Unlock()
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	for _, s := range f.sandboxes {
		assert.Equal(t, "paused", s.state, "Stop must wait out transient empty listings and actually pause the sandbox")
	}

	f.mu.Lock()
	f.hiddenLists = 1
	f.mu.Unlock()
	err = d.Ensure(ctx, tgt, resumeReq)
	require.ErrorIs(t, err, ErrSandboxMissing)
	assert.Len(t, f.sandboxes, 1, "Ensure with AllowCreateData=false must never create a duplicate sandbox")

	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	assert.Len(t, f.sandboxes, 1)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_dedup.1", Instance: inst}))
	for _, s := range f.sandboxes {
		assert.Equal(t, "paused", s.state)
	}
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state)
	}
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_dedup.1", Instance: inst}))
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state, "delayed duplicate Stop with same AttemptID must NOT pause resumed sandbox")
	}

	f.mu.Lock()
	f.hiddenLists = 4
	f.mu.Unlock()
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_hidden4.1", Instance: inst}))
	for _, s := range f.sandboxes {
		assert.Equal(t, "paused", s.state, "Stop must wait out 4 empty listings and actually pause the running sandbox")
	}
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	f.mu.Lock()
	f.hiddenLists = e2bwire.MissingPolls + 5
	f.mu.Unlock()
	err = d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_hidden_many.1", Instance: inst})
	require.ErrorIs(t, err, ErrSandboxMissing, "persistent empty listing with AllowAbsent=false must NOT return false nil success")
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "pre-pause missing sandbox error must carry ErrStopNotDispatched (v29 P2)")
	f.mu.Lock()
	f.hiddenLists = 0
	f.mu.Unlock()
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state)
	}

	f.mu.Lock()
	f.hiddenLists = e2bwire.MissingPolls + 5
	f.mu.Unlock()
	cctx, ccancel := context.WithTimeout(ctx, 2*d.wire().Interval())
	err = d.Stop(cctx, tgt, provider.StopRequest{AttemptID: "op_hidden_cancel.1", Instance: inst})
	ccancel()
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "ctx cancellation during pre-pause re-poll must carry ErrStopNotDispatched")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	f.mu.Lock()
	f.hiddenLists = 0
	f.mu.Unlock()

	f.mu.Lock()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }
	for _, s := range f.sandboxes {
		s.started = now
	}
	f.mu.Unlock()
	runBeforeStop, ok, err := d.CurrentRunID(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_cross.1", Instance: inst, ExpectedRunID: runBeforeStop}))
	f.mu.Lock()
	now = now.Add(5 * time.Second)
	f.mu.Unlock()
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	drvB := &Driver{HTTP: d.HTTP, PollInterval: d.PollInterval, Resolve: d.Resolve}
	err = drvB.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_cross.1", Instance: inst, ExpectedRunID: runBeforeStop})
	require.ErrorIs(t, err, provider.ErrStaleStop, "second driver carrying prior ExpectedRunID must reject late Stop")
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state, "resumed sandbox must remain running after stale second-driver Stop")
	}
	err = drvB.Stop(ctx, tgt, provider.StopRequest{
		AttemptID: "op_cross_fence.1",
		Instance:  inst,
		AllowStop: func(context.Context) (bool, error) { return false, nil },
	})
	require.ErrorIs(t, err, provider.ErrStaleStop)
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state, "AllowStop=false must prevent pausing resumed sandbox")
	}

	f.mu.Lock()
	tOld := now.Add(10 * time.Second)
	for _, s := range f.sandboxes {
		s.started = tOld
		s.state = "paused"
	}
	f.mu.Unlock()
	err = d.wire().WaitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "pausing a newer run generation must return ErrPauseSupersededRun")
	require.False(t, errors.Is(err, provider.ErrStaleStop), "post-pause supersession must NOT return pre-mutation ErrStaleStop")
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched), "post-pause supersession must NOT return ErrStopNotDispatched")

	f.mu.Lock()
	for _, s := range f.sandboxes {
		s.started = tOld
		s.state = "running"
	}
	f.mu.Unlock()
	err = d.wire().WaitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "running newer generation must NOT be reported as nil Stop success")
	require.False(t, errors.Is(err, provider.ErrStaleStop))
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched))

	f.mu.Lock()
	for _, s := range f.sandboxes {
		s.started = time.Time{}
		s.state = "running"
	}
	f.mu.Unlock()
	drvMissing := &Driver{HTTP: d.HTTP, PollInterval: d.PollInterval, Resolve: d.Resolve}
	err = drvMissing.Stop(ctx, tgt, provider.StopRequest{
		AttemptID:     "op_missing_started.1",
		Instance:      inst,
		ExpectedRunID: runBeforeStop,
	})
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "missing startedAt must refuse pause with ErrStopNotDispatched")
	f.mu.Lock()
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state, "missing startedAt must not pause sandbox")
	}
	f.mu.Unlock()
}

func TestE2BEphemeralDescriptorAndUnfencedStop(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	assert.Equal(t, "e2b", d.Descriptor().Driver)
	assert.True(t, d.Descriptor().SupportsEphemeral)
	assert.False(t, d.StopGenerationFenced())

	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	req.Env[sandbox.TokenEnv] = "ogi_e2b_tok"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.created, 1)
	assert.Equal(t, false, f.created[0]["autoPause"])
	rawCreate, _ := json.Marshal(f.created[0])
	assert.NotContains(t, string(rawCreate), "ogi_e2b_tok")
	assert.Empty(t, f.starts[0].env[sandbox.TokenEnv])
	require.NoError(t, d.DeliverToken(ctx, tgt, req.Instance, "ogi_e2b_tok"))

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.starts[0].sandbox)
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.starts[0].sandbox)
	require.NoError(t, err)
	assert.True(t, absent)
}

type recoveryRegistry struct {
	prior     sandbox.TemplateRegistration
	records   []sandbox.Template
	failWrite bool
}

func (r *recoveryRegistry) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	return r.prior, nil
}

func (r *recoveryRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	return nil
}

func (r *recoveryRegistry) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.records = append(r.records, tpl)
	if r.failWrite {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

func TestTemplateInterruptedFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status, local, newJob string
		rejectWrite                 bool
	}{
		{"error", "error", "building", "", false},
		{"failed", "failed", "building", "", false},
		{"write rejected", "failed", "building", "", true},
		{"retry on owned template", "failed", "failed", "retry", false},
		{"replayed build", "failed", "failed", "job", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := &recoveryRegistry{prior: sandbox.TemplateRegistration{
				ResourceID: "tpl", BuildID: "job", Bound: true, Status: tc.local,
			}, failWrite: tc.rejectWrite}
			var creates, starts int
			d := &Driver{Templates: reg, HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				var raw string
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					raw = `{"templateID":"tpl"}`
				case r.URL.Path == "/templates/tpl":
					raw = fmt.Sprintf(`{"builds":[{"buildID":"job","status":%q}]}`, tc.status)
				case r.URL.Path == "/templates/tpl/builds/job/status":
					raw = fmt.Sprintf(`{"buildID":"job","status":%q,"reason":{"message":"pull failed"}}`, tc.status)
				case r.URL.Path == "/v3/templates":
					creates++
					raw = fmt.Sprintf(`{"templateID":"tpl","buildID":%q}`, tc.newJob)
				case r.URL.Path == "/v2/templates/tpl/builds/retry":
					starts++
				case r.URL.Path == "/templates/tpl/builds/retry/status":
					raw = `{"buildID":"retry","status":"ready"}`
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(raw))}, nil
			})}}
			err := d.Prepare(t.Context(), sandbox.Target{Endpoint: "https://e2b.test"}, "image", provider.Resources{})
			if tc.local == "building" {
				require.Zero(t, creates)
				require.Zero(t, starts)
				require.ErrorContains(t, err, "pull failed")
				if tc.rejectWrite {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				}
				require.Len(t, reg.records, 1)
				require.Equal(t, "failed", reg.records[0].Status)
				require.Equal(t, "tpl", reg.records[0].ResourceID)
				require.Equal(t, "job", reg.records[0].BuildID)
				return
			}
			require.Equal(t, 1, creates)
			if tc.newJob == "job" {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Empty(t, reg.records)
				require.Zero(t, starts)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, starts)
			require.Len(t, reg.records, 2)
			require.Equal(t, "retry", reg.records[0].BuildID)
			require.Equal(t, "ready", reg.records[1].Status)
		})
	}
}
