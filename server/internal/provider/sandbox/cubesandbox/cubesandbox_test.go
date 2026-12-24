package cubesandbox

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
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

type fakeCube struct {
	mu          sync.Mutex
	templates   map[string]*fakeTemplate
	sandboxes   map[string]*fakeSandbox
	created     []map[string]any
	starts      []fakeStart
	renewed     []string
	deleted     []string
	buildBody   map[string]any
	seq         int
	buildPolls  int
	buildFails  bool
	now         func() time.Time
	v3Requested bool
}

type fakeTemplate struct {
	id, job, status string
	polls           int
}

type fakeSandbox struct {
	metadata                      map[string]any
	id, instance, state, template string
	started                       time.Time
}

type fakeStart struct {
	sandbox, host, token string
	args                 []string
	env                  map[string]string
}

func newFakeCube() *fakeCube {
	return &fakeCube{templates: map[string]*fakeTemplate{}, sandboxes: map[string]*fakeSandbox{}, buildPolls: 2}
}

func (f *fakeCube) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now().UTC()
}

func (f *fakeCube) byID(id string) *fakeTemplate {
	for _, t := range f.templates {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (f *fakeCube) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		return map[string]any{"sandboxID": s.id, "templateID": s.template, "envdAccessToken": "tok-" + s.id, "domain": "cube.app"}
	}
	switch {
	case p == "/v3/templates":
		f.v3Requested = true
		notFound()
	case p == "/v2/sandboxes" && r.Method == http.MethodGet:
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), e2bwire.MetaInstance+"=")
		var states []string
		for _, v := range r.URL.Query()["state"] {
			states = append(states, strings.Split(v, ",")...)
		}
		items := []any{}
		for _, s := range f.sandboxes {
			if (want == "" || s.instance == want) && (len(states) == 0 || slices.Contains(states, s.state)) {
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
			if s.state == "paused" {
				s.state, s.started = "running", f.clock()
			}
			writeJSON(http.StatusOK, session(s))
		case "pause":
			s.state = "paused"
			w.WriteHeader(http.StatusNoContent)
		case "timeout":
			f.renewed = append(f.renewed, s.id)
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound()
		}
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodGet:
		s, ok := f.sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"sandboxID": s.id, "state": s.state, "metadata": s.metadata})
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		delete(f.sandboxes, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases":
		t, ok := f.templates[parts[2]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id})
	case p == "/templates" && r.Method == http.MethodPost:
		name := body["name"].(string)
		f.buildBody = body
		f.seq++
		t := &fakeTemplate{id: fmt.Sprintf("tpl-%d", f.seq), job: fmt.Sprintf("job%d", f.seq), status: "building"}
		f.templates[name] = t
		writeJSON(http.StatusAccepted, map[string]any{"jobID": t.job, "templateID": t.id, "status": "PENDING"})
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodGet:
		t := f.byID(parts[1])
		if t == nil {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "status": strings.ToUpper(t.status)})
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
				t.status = "failed"
			}
		}
		res := map[string]any{"templateID": t.id, "buildID": t.job, "status": t.status}
		if t.status == "failed" {
			res["reason"] = map[string]any{"message": "pull failed"}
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
	default:
		notFound()
	}
}

func (f *fakeCube) serveStart(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if len(raw) < 5 || r.Header.Get("Content-Type") != "application/connect+json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	host, _, _ := strings.Cut(r.Host, ".")
	port, sid, ok := strings.Cut(host, "-")
	if !ok || port != "49983" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad request"}`))
		return
	}
	if s, ok := f.sandboxes[sid]; !ok || s.state != "running" || r.Header.Get("X-Access-Token") != "tok-"+sid {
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
	f.starts = append(f.starts, fakeStart{sandbox: sid, host: r.Host, token: r.Header.Get("X-Access-Token"), args: req.Process.Args, env: req.Process.Envs})
	w.Header().Set("Content-Type", "application/connect+json")
	w.WriteHeader(http.StatusOK)
	frame := func(flags byte, v any) {
		b, _ := json.Marshal(v)
		var buf bytes.Buffer
		buf.WriteByte(flags)
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(b))) //nolint:gosec // 测试帧很小
		buf.Write(b)
		_, _ = w.Write(buf.Bytes())
	}
	frame(0, map[string]any{"event": map[string]any{"end": map[string]any{"exitCode": 0, "status": "exit status 0"}}})
	frame(2, map[string]any{})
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

func setup(t *testing.T) (*fakeCube, *Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := newFakeCube()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"10.0.0.5:8443", "10.0.0.5:8444"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		},
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "cubesandbox", Hosting: "self-hosted", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "registry.example.com/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": id}, AllowCreateData: true,
	}
}

func TestCubeSandboxBuildLifecycleAndHostRouting(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()

	assert.True(t, d.Check(ctx, tgt).OK())
	wrong := tgt
	wrong.APIKey = "wrong"
	assert.False(t, d.Check(ctx, wrong).OK())

	req := ensureReq("ins_a")
	req.Image = "localhost:5000/opengent/runtime@sha256:abc"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.False(t, f.v3Requested, "cubesandbox must call POST /templates directly without probing /v3/templates")
	require.NotNil(t, f.buildBody)
	assert.Equal(t, "http://localhost:5000/opengent/runtime@sha256:abc", f.buildBody["image"])
	assert.EqualValues(t, 2000, f.buildBody["cpu"])
	assert.EqualValues(t, 2048, f.buildBody["memory"])
	assert.Equal(t, "10G", f.buildBody["writableLayerSize"])
	assert.Equal(t, []any{"/usr/bin/envd"}, f.buildBody["command"])
	assert.EqualValues(t, 49983, f.buildBody["probePort"])
	require.Len(t, f.starts, 1)
	assert.Equal(t, "49983-sb2.cube.app", f.starts[0].host)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	f.buildBody = nil
	req2 := req
	req2.Instance.ID = "ins_b"
	require.NoError(t, d.Ensure(ctx, tgt, req2))
	assert.Nil(t, f.buildBody, "ready template must be reused")

	require.NoError(t, d.Renew(ctx, tgt, req.Instance))
	assert.Equal(t, []string{"sb2"}, f.renewed)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance}))
	stopped, known, err := d.IsStopped(ctx, tgt, req.Instance)
	require.NoError(t, err)
	assert.True(t, stopped && known)

	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Len(t, f.created, 2, "paused sandbox is resumed rather than recreated")

	tpl := rec.recs[len(rec.recs)-1]
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req2.Instance}))
	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	assert.Len(t, f.deleted, 1)
}

func TestCubeSandboxCustomImageCredentialsAndRedaction(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_cube")
	req.Image = "registry.opengent.example/opengent/t-tnt1/tools@sha256:1111"
	req.RegistryAuth = &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_secret_password"}
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.NotNil(t, f.buildBody)
	assert.Equal(t, "tnt_1.rrc_a", f.buildBody["registryUsername"])
	assert.Equal(t, "ogr_secret_password", f.buildBody["registryPassword"])

	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/sandboxes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			w.WriteHeader(http.StatusNotFound)
		default:
			var body struct {
				RegistryPassword string `json:"registryPassword"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"message":"rejected %s"}`, body.RegistryPassword)
		}
	}))
	defer srv.Close()
	d2 := &Driver{HTTP: srv.Client(), Templates: rec, Allow: []string{"10.0.0.5:8444"}}
	err := d2.Ensure(ctx, sandbox.Target{Driver: "cubesandbox", Endpoint: srv.URL, APIKey: "key"}, req)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ogr_secret_password")
	assert.Contains(t, err.Error(), "[redacted]")
	require.NotEmpty(t, rec.recs)
	assert.NotContains(t, rec.recs[0].Error, "ogr_secret_password")
	assert.Contains(t, rec.recs[0].Error, "[redacted]")
}

func TestCubeSandboxCapabilitiesAndSessionCap(t *testing.T) {
	d := &Driver{}
	caps := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "cubesandbox", Hosting: "self-hosted"})
	assert.True(t, caps.CustomImage)
	assert.Equal(t, provider.EgressTunnel, caps.Egress)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(d))
	assert.Zero(t, caps.MaxRun)

	capped := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "cubesandbox", Hosting: "self-hosted", Options: map[string]string{"session_cap": "6h"}})
	assert.Equal(t, 6*time.Hour, capped.MaxRun)

	_, isApplier := any(d).(sandbox.EgressApplier)
	assert.False(t, isApplier)
	_, isReapplier := any(d).(sandbox.TunnelEgressReapplier)
	assert.False(t, isReapplier)
}

func TestCubeImageRef(t *testing.T) {
	assert.Equal(t, "http://127.0.0.1:5000/a/b:1", cubeImageRef("127.0.0.1:5000/a/b:1"))
	assert.Equal(t, "registry.example.com/a/b@sha256:1", cubeImageRef("registry.example.com/a/b@sha256:1"))
}

func TestCubeSandboxEphemeralDescriptorAndUnfencedStop(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	assert.Equal(t, "cubesandbox", d.Descriptor().Driver)
	assert.True(t, d.Descriptor().SupportsEphemeral)
	assert.False(t, d.StopGenerationFenced())

	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.created, 1)
	assert.Equal(t, false, f.created[0]["autoPause"])

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.starts[0].sandbox)
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.starts[0].sandbox)
	require.NoError(t, err)
	assert.True(t, absent)
}
