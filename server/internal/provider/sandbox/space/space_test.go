package space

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
	"os"
	"os/exec"
	"path/filepath"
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

type fakeSpace struct {
	mu                sync.Mutex
	templates         map[string]*fakeTemplate
	sandboxes         map[string]*fakeSandbox
	created           []map[string]any
	buildStarts       []map[string]any
	starts            []fakeStart
	renewed           []string
	deleted           []string
	seq               int
	buildPolls        int
	pauseBusy         bool
	hiddenLists       int
	templateDetailHit bool
}

type fakeTemplate struct {
	id, build, status string
	polls             int
}

type fakeSandbox struct {
	id, instance, state, template string
	started                       time.Time
}

type fakeStart struct {
	sandbox, host string
	args          []string
}

func newFakeSpace() *fakeSpace {
	return &fakeSpace{templates: map[string]*fakeTemplate{}, sandboxes: map[string]*fakeSandbox{}, buildPolls: 2}
}

func (f *fakeSpace) byID(id string) *fakeTemplate {
	for _, t := range f.templates {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (f *fakeSpace) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		return map[string]any{"sandboxID": s.id, "envdAccessToken": "tok-" + s.id, "domain": "local.e2b.test"}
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
			if f.hiddenLists > 0 && want != "" && s.instance == want {
				f.hiddenLists--
				continue
			}
			if (want == "" || s.instance == want) && (len(states) == 0 || slices.Contains(states, s.state)) {
				items = append(items, map[string]any{"sandboxID": s.id, "state": s.state, "startedAt": s.started.Format(time.RFC3339Nano), "templateID": s.template})
			}
		}
		writeJSON(http.StatusOK, items)
	case p == "/sandboxes" && r.Method == http.MethodPost:
		tpl := body["templateID"].(string)
		if t, ok := f.templates[tpl]; !ok || t.status != "ready" {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "template not ready"})
			return
		}
		f.created = append(f.created, body)
		f.seq++
		s := &fakeSandbox{id: fmt.Sprintf("sb%d", f.seq), instance: body["metadata"].(map[string]any)[e2bwire.MetaInstance].(string), state: "running", started: time.Now().UTC(), template: f.templates[tpl].id}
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
				s.state, s.started = "running", time.Now().UTC()
			}
			writeJSON(http.StatusOK, session(s))
		case "pause":
			s.state = "paused"
			if f.pauseBusy {
				f.hiddenLists = 2
				writeJSON(http.StatusServiceUnavailable, map[string]any{"code": 503, "message": "sandbox changed before suspended pod retirement"})
				return
			}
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
		writeJSON(http.StatusOK, map[string]any{"sandboxID": s.id, "state": s.state})
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		delete(f.sandboxes, parts[1])
		w.WriteHeader(http.StatusNoContent)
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
	case len(parts) == 2 && parts[0] == "templates":
		f.templateDetailHit = true
		writeJSON(http.StatusNotImplemented, map[string]any{"code": 501, "message": "not supported by SPACE ECW"})
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases":
		t, ok := f.templates[parts[2]]
		if !ok || t.status != "ready" {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id})
	case p == "/v3/templates" && r.Method == http.MethodPost:
		name := body["name"].(string)
		f.seq++
		t := &fakeTemplate{id: fmt.Sprintf("tpl%d", f.seq), build: fmt.Sprintf("b%d", f.seq), status: "waiting"}
		f.templates[name] = t
		writeJSON(http.StatusAccepted, map[string]any{"templateID": t.id, "buildID": t.build})
	case len(parts) == 5 && parts[0] == "v2" && parts[1] == "templates" && parts[3] == "builds" && r.Method == http.MethodPost:
		t := f.byID(parts[2])
		if t == nil || t.build != parts[4] || body["fromImage"] == "" {
			notFound()
			return
		}
		if _, hasCreds := body["fromImageRegistry"]; hasCreds {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "fromImageRegistry not supported"})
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
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "buildID": t.build, "status": t.status})
	default:
		notFound()
	}
}

func (f *fakeSpace) serveStart(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if len(raw) < 5 || r.Header.Get("Content-Type") != "application/connect+json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	host, _, _ := strings.Cut(r.Host, ".")
	port, sid, ok := strings.Cut(host, "-")
	if !ok || port != "49983" || !strings.HasSuffix(r.Host, ".local.e2b.test") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":404,"message":"Endpoint not found"}`))
		return
	}
	if s, ok := f.sandboxes[sid]; !ok || s.state != "running" || r.Header.Get("X-Access-Token") != "tok-"+sid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Process struct {
			Args []string `json:"args"`
		} `json:"process"`
	}
	_ = json.Unmarshal(raw[5:], &req)
	f.starts = append(f.starts, fakeStart{sandbox: sid, host: r.Host, args: req.Process.Args})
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

func setup(t *testing.T) (*fakeSpace, *Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := newFakeSpace()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"198.18.0.1:8443", "198.18.0.1:8444"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.1")}, nil
		},
	}
	return f, d, sandbox.Target{Driver: "space", Hosting: "self-hosted", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "docker.io/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": id}, AllowCreateData: true,
	}
}

func TestSpaceLifecycleHostRoutingAndPause503(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()

	assert.True(t, d.Check(ctx, tgt).OK())

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.Len(t, f.starts, 1)
	assert.Equal(t, "49983-sb2.local.e2b.test", f.starts[0].host)
	assert.Contains(t, f.starts[0].args[1], "og_account agent 10001")
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	builds := len(f.buildStarts)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_b")))
	assert.False(t, f.templateDetailHit, "space driver must not call unsupported GET /templates/{id}")
	assert.Len(t, f.buildStarts, builds)
	assert.Len(t, f.starts, 2)

	f.pauseBusy = true
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}))
	assert.Zero(t, f.hiddenLists)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.created, 2, "paused sandbox is resumed rather than recreated")

	f.hiddenLists = e2bwire.MissingPolls + 5
	require.ErrorContains(t, d.wire().WaitState(ctx, tgt, "ins_a", "paused", e2bwire.MissingPolls), "disappeared")
	f.hiddenLists = 1
	require.ErrorContains(t, d.wire().WaitState(ctx, tgt, "ins_a", "paused", 0), "disappeared")
	f.pauseBusy, f.hiddenLists = false, 0

	require.NoError(t, d.Renew(ctx, tgt, provider.Instance{ID: "ins_a"}))
	assert.Equal(t, []string{"sb2"}, f.renewed)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
}

func TestSpaceRejectsPrivateRegistryAuthAndCapabilities(t *testing.T) {
	_, d, tgt, _ := setup(t)
	caps := sandbox.CapabilitiesFor(d, tgt)
	assert.False(t, caps.CustomImage, "SPACE does not support private custom images")
	assert.Equal(t, provider.EgressTunnel, caps.Egress)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(d))
	assert.Zero(t, caps.MaxRun)

	capped := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "space", Hosting: "self-hosted", Options: map[string]string{"session_cap": "4h"}})
	assert.Equal(t, 4*time.Hour, capped.MaxRun)

	_, isApplier := any(d).(sandbox.EgressApplier)
	assert.False(t, isApplier)
	_, isReapplier := any(d).(sandbox.TunnelEgressReapplier)
	assert.False(t, isReapplier)
	_, isRemover := any(d).(sandbox.TemplateRemover)
	assert.True(t, isRemover)
	assert.False(t, d.StopGenerationFenced())
	assert.Equal(t, "space", d.Descriptor().Driver)
	assert.Contains(t, startScript, "kill -HUP")
	for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
		assert.Contains(t, startScript, dir)
	}

	req := ensureReq("ins_priv")
	req.RegistryAuth = &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_secret_password"}
	err := d.Ensure(context.Background(), tgt, req)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"))
}

func TestAccountScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	stub := `getent() { f="` + dir + `/$1"; grep -q "^$2:" "$f" || cut -d: -f3 "$f" | grep -qx "$2"; }
`
	script := stub + strings.ReplaceAll(accountScript, "/etc/", dir+"/")
	run := func(passwd, group string) (string, string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "passwd"), []byte(passwd), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "group"), []byte(group), 0o600))
		for range 2 {
			out, err := exec.Command(sh, "-c", script).CombinedOutput() //nolint:gosec // 测试自己组装的脚本
			require.NoError(t, err, string(out))
		}
		p, _ := os.ReadFile(filepath.Join(dir, "passwd")) //nolint:gosec // 测试的临时目录
		g, _ := os.ReadFile(filepath.Join(dir, "group"))  //nolint:gosec // 测试的临时目录
		return string(p), string(g)
	}

	p, g := run("root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n", "root:x:0:\nuser:x:2000:\n")
	assert.Equal(t, "root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n"+
		"agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n", p)
	assert.Equal(t, "root:x:0:\nuser:x:2000:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	full := "root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"
	p, g = run(full, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n")
	assert.Equal(t, full, p)
	assert.Equal(t, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	p, _ = run("root:x:0:0:root:/root:/bin/bash\nother:x:10001:10001::/home/other:/bin/sh\n", "root:x:0:\nother:x:10001:\n")
	assert.NotContains(t, p, "agent:")
	assert.Contains(t, p, "og-runtime:x:10002:")
}

func TestSpaceTemplateRemoverAndEphemeral(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.created, 1)
	assert.Equal(t, false, f.created[0]["autoPause"])

	tpl := rec.recs[len(rec.recs)-1]
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, "sb2")
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, "sb2")
	require.NoError(t, err)
	assert.True(t, absent)

	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	assert.Len(t, f.deleted, 1)
}
