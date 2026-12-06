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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// fakeE2B 是最小的 E2B API 与 envd：模板别名、构建与状态、沙箱的创建 / 列出 / connect / 暂停 / 续期 / 删除，以及
// envd 的进程启动流。
type fakeE2B struct {
	mu         sync.Mutex
	templates  map[string]*fakeTemplate // 按名称
	sandboxes  map[string]*fakeSandbox
	created    []map[string]any
	starts     []fakeStart
	renewed    []string
	seq        int
	buildPolls int // 构建在第几次查询状态时完成
	buildFails bool
	exitCode   int
	// cube 模拟 CubeSandbox 的方言：没有 /v3/templates，用 POST /templates 构建，模板详情只有 status。
	cube      bool
	cubeBuild map[string]any
	// space 模拟 Perplexity SPACE 的 ECW：没有模板详情、模板删除与网络更新接口（501），别名只在模板就绪后可查；
	// 数据面只按 Host <端口>-<沙箱>.<域名> 路由，只有请求头时返回 404。
	space bool
	// networks 是 PUT /sandboxes/{id}/network 的请求（M7-6）；networkFails 让它返回 500。events 记录网络更新与进程启动的顺序。
	networks     []fakeNetwork
	networkFails bool
	events       []string
	// now 是替身的时钟（startedAt）；为空时用系统时钟。
	now func() time.Time
	// buildStarts 是模板构建的启动请求（M7-8：fromImageRegistry）；deleted 是删除的模板 ID。
	buildStarts []map[string]any
	deleted     []string
	// lists 是列表接口（GET /v2/sandboxes）的调用次数。
	lists int
	// pauseBusy 让 pause 在暂停后返回 503（SPACE：暂停已提交、旧 Pod 还在回收）；hiddenLists 是之后列表中暂时
	// 看不到该沙箱的次数。
	pauseBusy   bool
	hiddenLists int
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
	id, instance, state, template string
	// started 是这次运行的开始时间（创建或恢复时设为 now）。
	started time.Time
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
	if r.Header.Get(apiKeyHeader) != "key" {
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
		res := map[string]any{"sandboxID": s.id, "templateID": "t", "clientID": "c", "envdVersion": "0.5.0", "envdAccessToken": "tok-" + s.id}
		if f.cube {
			res["domain"] = "cube.app"
		}
		if f.space {
			res["domain"] = "local.e2b.test"
		}
		return res
	}
	switch {
	case p == "/v2/sandboxes" && r.Method == http.MethodGet:
		f.lists++
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), metaInstance+"=")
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
		s := &fakeSandbox{id: fmt.Sprintf("sb%d", f.seq), instance: body["metadata"].(map[string]any)[metaInstance].(string), state: "running", started: f.clock(), template: f.templates[tpl].id}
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
	case len(parts) == 3 && parts[0] == "sandboxes" && parts[2] == "network" && r.Method == http.MethodPut:
		if _, ok := f.sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		if f.space {
			writeJSON(http.StatusNotImplemented, map[string]any{"code": 501, "message": "This E2B API endpoint is not supported by SPACE ECW"})
			return
		}
		if f.networkFails {
			writeJSON(http.StatusInternalServerError, map[string]any{"code": 500, "message": "network update failed"})
			return
		}
		f.networks = append(f.networks, fakeNetwork{sandbox: parts[1], body: body})
		f.events = append(f.events, "network:"+parts[1])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		if _, ok := f.sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		delete(f.sandboxes, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case f.space && len(parts) == 2 && parts[0] == "templates":
		writeJSON(http.StatusNotImplemented, map[string]any{"code": 501, "message": "This E2B API endpoint is not supported by SPACE ECW"})
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases":
		t, ok := f.templates[parts[2]]
		if !ok || f.space && t.status != "ready" {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "public": false})
	case f.cube && p == "/v3/templates":
		notFound()
	case f.cube && p == "/templates" && r.Method == http.MethodPost:
		name := body["name"].(string)
		f.cubeBuild = body
		f.seq++
		t := &fakeTemplate{id: fmt.Sprintf("tpl-%d", f.seq), build: fmt.Sprintf("job%d", f.seq), status: "building", created: time.Now()}
		f.templates[name] = t
		writeJSON(http.StatusAccepted, map[string]any{"jobID": t.build, "templateID": t.id, "status": "PENDING"})
	case f.cube && len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodGet:
		t := f.byID(parts[1])
		if t == nil {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.id, "status": strings.ToUpper(t.status)})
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
	if f.cube {
		// CubeProxy：请求头路由返回 400，只认 Host <端口>-<沙箱>.<域名>。
		host, _, _ := strings.Cut(r.Host, ".")
		port, sid, ok := strings.Cut(host, "-")
		if !ok || port != "49983" {
			writeErr := func() { w.WriteHeader(http.StatusBadRequest); _, _ = w.Write([]byte(`{"error":"bad request"}`)) }
			writeErr()
			return
		}
		id = sid
	}
	if f.space {
		// SPACE 数据面：只认 Host 路由；请求头与 Host 不一致时 400。
		host, _, _ := strings.Cut(r.Host, ".")
		port, sid, ok := strings.Cut(host, "-")
		if !ok || port != "49983" || !strings.HasSuffix(r.Host, ".local.e2b.test") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"Endpoint not found"}`))
			return
		}
		if h := r.Header.Get("E2b-Sandbox-Id"); h != "" && h != sid {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id = sid
	}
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
	return f, d, sandbox.Target{Driver: "e2b", Endpoint: srv.URL, APIKey: "key", SandboxURL: srv.URL}, rec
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
	assert.Equal(t, name, c["templateID"])
	assert.Equal(t, true, c["autoPause"])
	assert.EqualValues(t, 1800, c["timeout"])
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"127.0.0.1", "10.0.0.5"}}, c["network"],
		"host names are allowed by their addresses only")
	assert.Equal(t, "ins_a", c["metadata"].(map[string]any)[metaInstance])
	assert.NotContains(t, c, "envVars", "bootstrap variables go to og-init only")

	require.Len(t, f.starts, 1)
	s := f.starts[0]
	assert.Equal(t, "Basic cm9vdDo=", s.auth, "og-init starts as root")
	assert.Equal(t, "tok-sb2", s.token)
	assert.Contains(t, s.script, "og-init")
	assert.Equal(t, []string{"-c", startScript, "og-start", "127.0.0.1 localhost"}, s.args, "the platform host name is pinned in /etc/hosts")
	assert.Equal(t, "b", s.env["OPENGENT_BOOTSTRAP"])

	require.NotEmpty(t, rec.recs)
	assert.Equal(t, "building", rec.recs[0].Status)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	// 同一镜像与规格的第二个实例复用就绪的模板。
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

// TestSessionDeadline 覆盖 M7-5 的会话上限：运行中的沙箱为 startedAt + 目标的上限，恢复后从恢复时间重新计算；暂停、
// 不存在或没有上限时不报告。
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

	// 同一沙箱：目标选项覆盖部署默认值；自托管目标默认不限，也不访问平台。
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

// TestMaxRunFor 覆盖第 136 项：单次运行上限只默认用于 E2B 云（部署配置 sandbox.e2b_session_cap）；自托管（E2B Embed、
// CubeSandbox）默认不限；目标的 session_cap 选项覆盖两者（0 为不限）。机器详情的能力与驱动的默认能力随之计算。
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

	// 最近一次构建失败时重新构建。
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
	for _, tc := range []struct {
		name string
		tgt  sandbox.Target
		sess session
		want string
	}{
		{"configured", sandbox.Target{Endpoint: "http://10.0.0.5:3000", SandboxURL: "http://10.0.0.5:3002/"}, session{SandboxID: "s1"}, "http://10.0.0.5:3002"},
		{"cloud domain", sandbox.Target{Endpoint: "https://api.e2b.app"}, session{SandboxID: "s1", Domain: dom("e2b.app")}, "https://sandbox.e2b.app"},
		{"cloud from endpoint", sandbox.Target{Endpoint: "https://api.e2b.app"}, session{SandboxID: "s1"}, "https://sandbox.e2b.app"},
		{"other domain", sandbox.Target{Endpoint: "https://api.cube.example.com"}, session{SandboxID: "s1", Domain: dom("cube.example.com")}, "https://49983-s1.cube.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := envdURL(tc.tgt, tc.sess)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCubeSandboxDialectBuildsTemplatesThroughItsOwnAPI(t *testing.T) {
	f, d, tgt, rec := setup(t)
	f.cube = true
	req := ensureReq("ins_a")
	req.Image = "localhost:5000/opengent/runtime@sha256:abc"
	req.Resources.DiskBytes = 10 << 30
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	b := f.cubeBuild
	require.NotNil(t, b, "the template is built with POST /templates")
	assert.Equal(t, "http://localhost:5000/opengent/runtime@sha256:abc", b["image"], "loopback plain registries get http://")
	assert.EqualValues(t, 2000, b["cpu"])
	assert.EqualValues(t, 2048, b["memory"])
	assert.Equal(t, "10G", b["writableLayerSize"])
	assert.Equal(t, []any{"/usr/bin/envd"}, b["command"])
	assert.EqualValues(t, 49983, b["probePort"])
	assert.Len(t, f.created, 1)
	assert.Len(t, f.starts, 1)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	// 已就绪的模板（详情只有 status）直接复用。
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_b")))
	assert.Len(t, f.templates, 2, "ins_b has a different image, so a second template")
	req.Instance.ID = "ins_c"
	f.cubeBuild = nil
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	assert.Nil(t, f.cubeBuild, "the ready template is reused")
}

func TestSpaceDialect(t *testing.T) {
	f, d, tgt, rec := setup(t)
	f.space = true
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")))
	require.Len(t, f.starts, 1, "og-init is started through Host routing after the header-routed 404")
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	// 别名可查即已发布：没有模板详情接口（501）时直接复用，不再构建。
	n := len(f.templates)
	builds := len(f.buildStarts)
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_b")))
	assert.Len(t, f.templates, n)
	assert.Len(t, f.buildStarts, builds, "the published template is reused")
	assert.Len(t, f.starts, 2)

	// pause 返回 503 而暂停随后完成：等待进入 paused，不算失败；恢复后数据仍在。
	f.pauseBusy = true
	require.NoError(t, d.Stop(context.Background(), tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}))
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")))
	assert.Len(t, f.starts, 3)
	assert.Zero(t, f.hiddenLists)
	assert.Len(t, f.created, 2, "the paused sandbox is resumed, not recreated")

	// 容忍次数用完仍看不到沙箱时报错。
	f.hiddenLists = missingPolls + 5
	require.ErrorContains(t, d.waitState(context.Background(), tgt, "ins_a", "paused", missingPolls), "disappeared")
	f.hiddenLists = 1
	require.ErrorContains(t, d.waitState(context.Background(), tgt, "ins_a", "paused", 0), "disappeared")
	f.pauseBusy, f.hiddenLists = false, 0

	// 没有网络更新接口：platform 出站的下发失败（启动失败），不会静默成功。
	err := d.ApplyEgress(context.Background(), tgt, provider.Instance{ID: "ins_b"}, *platformPolicy())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "501")
}

func TestCubeImageRef(t *testing.T) {
	assert.Equal(t, "http://127.0.0.1:5000/a/b:1", cubeImageRef("127.0.0.1:5000/a/b:1"))
	assert.Equal(t, "registry.example.com/a/b@sha256:1", cubeImageRef("registry.example.com/a/b@sha256:1"))
}

// TestEnsureAllowsInjectedPlatformAddrs：放行的是本次注入实例的平台地址（按目标的平台入口选择，D-080），驱动配置的地址只是
// 回退；已有沙箱恢复时不重新下发出站规则。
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

// fakeResolve 是测试用的解析器：localhost 与 relay.example.com 有 IPv4 地址，v6only.example.com 只有 IPv6。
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

// TestPlatformEgressNeverListsDomains 覆盖 M7-1 的 E2B DNS 外传修复：E2B 的 allowOut 只要列出域名，平台就自动放行
// 8.8.8.8 的全部流量（DNS 与 DoH），denyOut 去不掉；所以创建请求只放行 IP，主机名在控制面解析后固定到 /etc/hosts，
// 解析不出 IPv4 时不创建沙箱。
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
			eg, err := d.platformEgress(context.Background(), tc.addrs)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAllow, eg.allow)
			assert.Equal(t, tc.wantPins, eg.pins)
			for _, a := range eg.allow {
				_, perr := netip.ParseAddr(a)
				assert.NoError(t, perr, "allowOut must only contain addresses, got %q", a)
			}
			net := d.createRequest("tpl", ensureReq("ins_x"), eg.allow, nil)["network"].(map[string]any)
			assert.Equal(t, []string{"0.0.0.0/0"}, net["denyOut"])
			assert.NotContains(t, net, "dnsServers", "no domain is listed, so E2B opens no DNS server")
			assert.NotContains(t, net["allowOut"], "8.8.8.8")
		})
	}
}

// TestEnsureFailsWithoutPlatformAddress：主机名解析不出 IPv4 时不创建沙箱（不能退回到放行域名）。
func TestEnsureFailsWithoutPlatformAddress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_nodns")
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv] = "missing.example.com:8443", "missing.example.com:8444"
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, req), "has no IPv4 address")
	assert.Empty(t, f.created)
}

// TestResumeKeepsPinsBestEffort：恢复已有沙箱时解析失败不阻止恢复（出站规则与 /etc/hosts 在创建时已确定）。
func TestResumeKeepsPinsBestEffort(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	d.Resolve = func(context.Context, string) ([]netip.Addr, error) { return nil, fmt.Errorf("resolver down") }
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.Len(t, f.starts, 2)
	assert.Equal(t, []string{"-c", startScript, "og-start"}, f.starts[1].args)
}

// TestEgressSpecGuaranteesRedLine：E2B 声明固定拒绝私有段（红线由平台保证），放行优先于拒绝（不能挖洞），列出域名时放行
// 8.8.8.8（M7-6）。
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

// TestEnsureCreatesWithPlatformPolicy：platform 方式创建时就带上原生策略（域名放行 + 平台地址的 IP），没有先放开再收紧的窗口。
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
	assert.Equal(t, []string{"-c", startScript, "og-start", "203.0.113.7 relay.example.com"}, f.starts[0].args)
}

// TestResumeAppliesPolicyBeforeInit：恢复暂停的沙箱后先整体替换出站规则再启动 og-init；替换失败时启动失败（fail closed）。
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

	// tunnel 方式（没有策略）的恢复不调用网络更新（兼容实现可能不支持）。
	f.networkFails = false
	f.networks = nil
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_r")))
	assert.Empty(t, f.networks)
}

// TestApplyEgress：运行中的沙箱整体替换出站规则；暂停或不存在时返回 ErrNoRunningSandbox；平台主机名解析失败时不下发。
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

// TestAccountScript 在临时目录中运行账号补齐脚本（/etc 换成临时目录，getent 换成按文件查找的替身）：缺少时追加，已存在或
// UID 被占用时不改动，重复执行不重复追加。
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

	// SPACE：基础系统的账号替换了镜像的账号。
	p, g := run("root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n", "root:x:0:\nuser:x:2000:\n")
	assert.Equal(t, "root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n"+
		"agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n", p)
	assert.Equal(t, "root:x:0:\nuser:x:2000:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	// E2B / CubeSandbox：镜像的账号都在，不改动。
	full := "root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"
	p, g = run(full, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n")
	assert.Equal(t, full, p)
	assert.Equal(t, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	// UID 已被其他名称占用：不追加同 UID 的第二个条目。
	p, _ = run("root:x:0:0:root:/root:/bin/bash\nother:x:10001:10001::/home/other:/bin/sh\n", "root:x:0:\nother:x:10001:\n")
	assert.NotContains(t, p, "agent:")
	assert.Contains(t, p, "og-runtime:x:10002:")
}

// TestIsStoppedTransientEmptyListingIsUnknown 验证 E2B / SPACE 暂停过渡期间沙箱短暂从 running,paused 列表消失时，
// IsStopped 必须返回 known=false（未知）而非 stopped=true，防止误判已停止后触发 Ensure 重复创建第二个沙箱（D-126）。
func TestIsStoppedTransientEmptyListingIsUnknown(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond, Allow: []string{"198.51.100.1:8444"}}
	tgt := sandbox.Target{ID: "tgt_1", Driver: "e2b", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}
	inst := provider.Instance{ID: "ins_transient", TenantID: "tnt_1", TargetID: "tgt_1"}

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq(inst.ID)))
	require.Len(t, f.sandboxes, 1)

	stopped, known, err := d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, stopped)
	assert.True(t, known)

	// 模拟暂停过渡期连续三次从 running,paused 列表暂时消失：每次都必须返回 known=false，绝不能当作已停止确认。
	f.mu.Lock()
	f.hiddenLists = 3
	f.mu.Unlock()
	for i := range 3 {
		stopped, known, err = d.IsStopped(ctx, tgt, inst)
		require.NoError(t, err)
		assert.False(t, stopped, "empty listing %d must not confirm stopped", i+1)
		assert.False(t, known, "empty listing %d must report unknown", i+1)
	}

	// 列表恢复并明确呈现 paused 终态后，IsStopped 才返回 stopped=true, known=true。
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	stopped, known, err = d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.True(t, stopped)
	assert.True(t, known)
	assert.Len(t, f.sandboxes, 1, "must not duplicate sandbox")

	// v27 P1-3 回归：真实 Stop -> Ensure(AllowCreateData=false) 路径中连续两次隐藏同一实例，
	// Stop 必须复查直至沙箱重新可见并真正暂停它，且 Ensure 在 AllowCreateData=false 时绝不创建第二个沙箱。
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

	// 即使 Ensure 遇到暂态空列表（hiddenLists=1），AllowCreateData=false 必须返回 ErrSandboxMissing 而绝不新建第二个沙箱。
	f.mu.Lock()
	f.hiddenLists = 1
	f.mu.Unlock()
	err = d.Ensure(ctx, tgt, resumeReq)
	require.ErrorIs(t, err, ErrSandboxMissing)
	assert.Len(t, f.sandboxes, 1, "Ensure with AllowCreateData=false must never create a duplicate sandbox")

	// 列表恢复后再次 Ensure 正常恢复原沙箱，全程保持唯一沙箱。
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	assert.Len(t, f.sandboxes, 1)

	// v28 P1-4 回归：同一 AttemptID 的重复 Stop 在执行边界必须被 stopGate 抑制，
	// 即使中间 Ensure 已恢复运行，迟到的同 AttemptID Stop 绝不再次暂停沙箱。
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

	// v28 P1-5 回归：运行中沙箱连续隐藏 4 次时，Stop（AllowAbsent=false）必须持续复查直至可见并真正暂停它；
	// 若连续隐藏超过 missingPolls 次，则必须返回 ErrSandboxMissing 而绝不返回虚假的 nil 成功。
	f.mu.Lock()
	f.hiddenLists = 4
	f.mu.Unlock()
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_hidden4.1", Instance: inst}))
	for _, s := range f.sandboxes {
		assert.Equal(t, "paused", s.state, "Stop must wait out 4 empty listings and actually pause the running sandbox")
	}
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	f.mu.Lock()
	f.hiddenLists = missingPolls + 5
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

	// v29 P2 回归：空列表复查期间上下文取消也未发出 /pause，必须携带 ErrStopNotDispatched 且保留 context.Canceled。
	f.mu.Lock()
	f.hiddenLists = missingPolls + 5
	f.mu.Unlock()
	cctx, ccancel := context.WithTimeout(ctx, 2*d.interval())
	err = d.Stop(cctx, tgt, provider.StopRequest{AttemptID: "op_hidden_cancel.1", Instance: inst})
	ccancel()
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "ctx cancellation during pre-pause re-poll must carry ErrStopNotDispatched")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	f.mu.Lock()
	f.hiddenLists = 0
	f.mu.Unlock()

	// v29 P1-4 回归：两个独立 E2B Driver 对象连接同一后端，Driver A 完成 Stop + Ensure（startedAt 推进）后，
	// Driver B 携带原轮次 ExpectedRunID 的迟到 Stop 必须返回 ErrStaleStop，绝不能暂停已恢复的沙箱。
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
	// 同时验证跨副本 AllowStop 围栏返回 false 时同样拒绝暂停（即使无 ExpectedRunID）。
	err = drvB.Stop(ctx, tgt, provider.StopRequest{
		AttemptID: "op_cross_fence.1",
		Instance:  inst,
		AllowStop: func(context.Context) (bool, error) { return false, nil },
	})
	require.ErrorIs(t, err, provider.ErrStaleStop)
	for _, s := range f.sandboxes {
		assert.Equal(t, "running", s.state, "AllowStop=false must prevent pausing resumed sandbox")
	}

	// v31 P1-4 回归：即使旧 /pause 在通过前置检查后被延迟、等新运行恢复后才命中并暂停了新运行，
	// waitStateSince 读到 s.StartedAt > targetStartedAt 时绝不可返回 nil、ErrStaleStop 或 ErrStopNotDispatched，
	// 必须返回独立错误 ErrPauseSupersededRun，保留已派发语义交由控制面通过停机对账收敛。
	f.mu.Lock()
	tOld := now.Add(10 * time.Second)
	for _, s := range f.sandboxes {
		s.started = tOld
		s.state = "paused"
	}
	f.mu.Unlock()
	err = d.waitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "pausing a newer run generation must return ErrPauseSupersededRun")
	require.False(t, errors.Is(err, provider.ErrStaleStop), "post-pause supersession must NOT return pre-mutation ErrStaleStop")
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched), "post-pause supersession must NOT return ErrStopNotDispatched")

	// 线程 2 B2 回归：即使新运行代次（startedAt > stopStartedAt）处于 running（例如 OpStop/RequestStop 期间被旧 Ensure 恢复），
	// waitStateSince 也绝不能返回 nil 误报停机成功，必须返回 ErrPauseSupersededRun。
	f.mu.Lock()
	for _, s := range f.sandboxes {
		s.started = tOld
		s.state = "running"
	}
	f.mu.Unlock()
	err = d.waitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "running newer generation must NOT be reported as nil Stop success")
	require.False(t, errors.Is(err, provider.ErrStaleStop))
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched))

	// v31 P1-2b 回归：当列表响应缺少 startedAt（sandboxRunID 返回空串）且请求携带 ExpectedRunID 时，
	// 必须拒绝派发 /pause 并返回 ErrStopNotDispatched，避免跳过代次核验。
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
