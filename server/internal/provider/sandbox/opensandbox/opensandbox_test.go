package opensandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// fakeServer 是最小的 OpenSandbox 生命周期 API：创建、按元数据列出、查询、暂停、恢复、删除。
type fakeServer struct {
	mu        sync.Mutex
	sandboxes map[string]*fakeSandbox
	created   []map[string]any
	seq       int
	volumes   map[string]*fakeVolume
	deleted   []string
	// loseDeleteResponse models a successful backend mutation whose response is lost.
	loseDeleteResponse bool
	// failPause 模拟 Kubernetes 后端提交镜像失败：暂停后报告一次 Pausing，随后回到 Running。
	failPause bool
	// uploads 是经服务端代理写入 execd 的文件（metadata 与内容）。
	uploads []string
}

type fakeSandbox struct {
	id, instance, state string
	metadata            map[string]string
}

type fakeVolume struct {
	content    string
	deleteWith string
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(apiKeyHeader) != "key" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"bad key"}`))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes")
	info := func(s *fakeSandbox) map[string]any {
		return map[string]any{"id": s.id, "status": map[string]any{"state": s.state}, "metadata": s.metadata}
	}
	switch {
	case path == "" && r.Method == http.MethodGet:
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), metaInstance+"=")
		items := []any{}
		for _, s := range f.sandboxes {
			if want == "" || s.instance == want {
				items = append(items, info(s))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case path == "" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.created = append(f.created, body)
		if f.volumes == nil {
			f.volumes = map[string]*fakeVolume{}
		}
		for _, v := range body["volumes"].([]any) {
			pvc := v.(map[string]any)["pvc"].(map[string]any)
			if f.volumes[pvc["claimName"].(string)] == nil && !pvc["createIfNotExists"].(bool) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"PVC_VOLUME_NOT_FOUND","message":"original volume is missing"}`))
				return
			}
		}
		f.seq++
		s := &fakeSandbox{id: fmt.Sprintf("sb-%d", f.seq), instance: body["metadata"].(map[string]any)[metaInstance].(string), state: "Running"}
		s.metadata = map[string]string{}
		for k, v := range body["metadata"].(map[string]any) {
			s.metadata[k] = v.(string)
		}
		for _, v := range body["volumes"].([]any) {
			pvc := v.(map[string]any)["pvc"].(map[string]any)
			name := pvc["claimName"].(string)
			if f.volumes[name] == nil {
				f.volumes[name] = &fakeVolume{}
				if pvc["deleteOnSandboxTermination"].(bool) {
					f.volumes[name].deleteWith = s.id
				}
			}
		}
		f.sandboxes[s.id] = s
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(info(s))
	default:
		id, action, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		s, ok := f.sandboxes[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch {
		case action == "proxy/44772/files/upload" && r.Method == http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if err := r.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // 测试替身，请求体已由 MaxBytesReader 限制
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta, _, _ := r.FormFile("metadata")
			file, _, _ := r.FormFile("file")
			if meta == nil || file == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m, _ := io.ReadAll(meta)
			c, _ := io.ReadAll(file)
			f.uploads = append(f.uploads, string(m)+"|"+string(c))
		case action == "pause":
			s.state = "Paused"
			if f.failPause {
				s.state = "Pausing"
			}
			w.WriteHeader(http.StatusAccepted)
		case action == "resume":
			s.state = "Running"
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodDelete:
			f.deleted = append(f.deleted, id)
			for name, v := range f.volumes {
				if v.deleteWith == id {
					delete(f.volumes, name)
				}
			}
			delete(f.sandboxes, id)
			if f.loseDeleteResponse {
				f.loseDeleteResponse = false
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			_ = json.NewEncoder(w).Encode(info(s))
			if f.failPause && s.state == "Pausing" {
				s.state = "Running"
			}
		}
	}
}

func TestDriverLifecycle(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &Driver{Allow: []string{"gw.example.com:8443", "10.0.0.1:8444"}, PollInterval: 10 * time.Millisecond}
	tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "key"}
	ctx := context.Background()

	if c := d.Check(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "key"}); !c.OK() {
		t.Fatalf("check with the right key: %+v", c)
	}
	if c := d.Check(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "wrong"}); c.OK() || !c.Reachable || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	if c := d.Check(ctx, sandbox.Target{Endpoint: "http://127.0.0.1:1", APIKey: "key"}); c.Reachable {
		t.Fatalf("unreachable endpoint: %+v", c)
	}

	req := provider.EnsureRequest{
		AllowCreateData: true,
		Instance:        provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}, Image: "registry.test/runtime@sha256:abc",
		Resources: provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30}, Env: map[string]string{"OPENGENT_INSTANCE_ID": "ins_01ABC"},
	}
	if err := d.Ensure(ctx, tgt, req); err != nil {
		t.Fatal(err)
	}
	if err := d.Ensure(ctx, tgt, req); err != nil || len(f.created) != 1 {
		t.Fatalf("ensure must be idempotent: %v, created %d", err, len(f.created))
	}
	body, _ := json.Marshal(f.created[0])
	for _, want := range []string{
		`"entrypoint":["tini","--","/opt/opengent/runtime/og-init"]`, `"cpu":"2000m"`, `"memory":"4096Mi"`,
		`"claimName":"og-01abc-home"`, `"claimName":"og-01abc-workspace"`, `"defaultAction":"deny"`,
		`{"action":"allow","ports":[8443],"target":"gw.example.com"}`, `"opengent.instance":"ins_01ABC"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("create request lacks %s: %s", want, body)
		}
	}
	if strings.Contains(string(body), `"timeout"`) {
		t.Error("sandboxes must not expire on their own")
	}
	if !strings.Contains(string(body), `"deleteOnSandboxTermination":false`) {
		t.Fatal("persistent volumes must outlive compute")
	}
	req.AllowCreateData = false
	f.volumes["og-01abc-home"].content = "home-session"
	f.volumes["og-01abc-workspace"].content = "uncommitted-work"

	if err := d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance}); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.sandboxes {
		if s.state != "Paused" {
			t.Fatalf("stop must pause: %s", s.state)
		}
	}
	resumed := req
	resumed.Env = map[string]string{sandbox.TokenEnv: "ogit_fresh"}
	if err := d.Ensure(ctx, tgt, resumed); err != nil || len(f.created) != 1 {
		t.Fatalf("ensure after pause must resume, not recreate: %v, created %d", err, len(f.created))
	}
	// 恢复后补发这次启动的引导令牌（Kubernetes 后端重新创建容器）。
	if len(f.uploads) != 1 || !strings.Contains(f.uploads[0], `"path":"`+sandbox.TokenFile+`"`) ||
		!strings.Contains(f.uploads[0], `"owner":"og-runtime"`) || !strings.HasSuffix(f.uploads[0], "|ogit_fresh") {
		t.Fatalf("token delivery after resume: %q", f.uploads)
	}
	for _, s := range f.sandboxes {
		if s.state != "Running" {
			t.Fatalf("ensure must resume: %s", s.state)
		}
	}
	// Repeated compute failures must retain the same volumes and their latest data.
	for round := range 10 {
		for _, s := range f.sandboxes {
			s.state = "Failed"
		}
		if err := d.Ensure(ctx, tgt, req); err != nil || len(f.sandboxes) != 1 {
			t.Fatalf("recovery %d: %v, sandboxes %d", round, err, len(f.sandboxes))
		}
		if f.volumes["og-01abc-home"].content != "home-session" || f.volumes["og-01abc-workspace"].content != "uncommitted-work" {
			t.Fatalf("recovery %d damaged persistent data", round)
		}
	}
	if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}); !errors.Is(err, ErrDataCleanupRequired) || len(f.sandboxes) != 1 {
		t.Fatalf("final purge must not claim retained volumes are gone: %v", err)
	}
	if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance, Rebuild: true}); err != nil || len(f.sandboxes) != 0 {
		t.Fatalf("delete: %v, left %d", err, len(f.sandboxes))
	}
	if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance, Rebuild: true}); err != nil {
		t.Fatalf("delete of a missing sandbox: %v", err)
	}
	if err := d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance}); !errors.Is(err, ErrSandboxMissing) || !errors.Is(err, provider.ErrStopNotDispatched) {
		t.Fatalf("restart Stop (AllowAbsent=false) of missing sandbox = %v, want ErrSandboxMissing + ErrStopNotDispatched", err)
	}
	if err := d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance, AllowAbsent: true}); err != nil {
		t.Fatalf("stop of a missing sandbox with AllowAbsent=true: %v", err)
	}
}

// TestClusterEgressOmitsNetworkPolicy：目标选择由集群限制出站时不下发网络策略（OpenSandbox 的 gVisor 运行时拒绝它）。
func TestClusterEgressOmitsNetworkPolicy(t *testing.T) {
	d := &Driver{Allow: []string{"10.0.0.1:8444"}}
	req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}, Image: "runtime"}
	if _, ok := d.createRequest(sandbox.Target{}, req)["networkPolicy"]; !ok {
		t.Fatal("the default target must send the network policy")
	}
	if p, ok := d.createRequest(sandbox.Target{ClusterEgress: true}, req)["networkPolicy"]; ok {
		t.Fatalf("cluster egress must not send a network policy: %v", p)
	}
}

// TestStopReportsFailedPause：暂停失败后平台恢复运行时，Stop 立即返回错误，而不是等到操作超时。
func TestStopReportsFailedPause(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}, failPause: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &Driver{PollInterval: 10 * time.Millisecond}
	tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "key"}
	inst := provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, Image: "runtime", AllowCreateData: true}); err != nil {
		t.Fatal(err)
	}
	err := d.Stop(ctx, tgt, provider.StopRequest{Instance: inst})
	if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "pausing") {
		t.Fatalf("stop after a failed pause: %v (ctx %v)", err, ctx.Err())
	}
}

func TestRecoveryNeverRecreatesMissingData(t *testing.T) {
	for _, missing := range []string{"home", "workspace"} {
		t.Run(missing, func(t *testing.T) {
			f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := &Driver{}
			tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "key"}
			req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC"}, AllowCreateData: true}
			ctx := context.Background()
			if err := d.Ensure(ctx, tgt, req); err != nil {
				t.Fatal(err)
			}
			for _, v := range f.volumes {
				v.content = "last-saved-data"
			}
			delete(f.volumes, "og-01abc-"+missing)
			for _, s := range f.sandboxes {
				s.state = "Failed"
			}
			req.AllowCreateData = false
			for range 3 {
				if err := d.Ensure(ctx, tgt, req); err == nil {
					t.Fatal("missing original volume must fail recovery")
				}
				if f.volumes["og-01abc-"+missing] != nil {
					t.Fatal("recovery created an empty replacement volume")
				}
				for _, v := range f.volumes {
					if v.content != "last-saved-data" {
						t.Fatal("surviving volume was damaged")
					}
				}
			}
		})
	}
}

func TestRecoveryAfterLostComputeDeletionResponse(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	d := &Driver{}
	tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "key"}
	req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC"}, AllowCreateData: true}
	ctx := context.Background()
	if err := d.Ensure(ctx, tgt, req); err != nil {
		t.Fatal(err)
	}
	for _, v := range f.volumes {
		v.content = "saved-before-network-failure"
	}
	for _, s := range f.sandboxes {
		s.state = "Failed"
	}
	f.loseDeleteResponse = true
	req.AllowCreateData = false
	if err := d.Ensure(ctx, tgt, req); err == nil {
		t.Fatal("expected lost deletion response")
	}
	if len(f.sandboxes) != 0 || len(f.volumes) != 2 {
		t.Fatal("compute deletion removed original data")
	}
	if err := d.Ensure(ctx, tgt, req); err != nil {
		t.Fatal(err)
	}
	for _, v := range f.volumes {
		if v.content != "saved-before-network-failure" {
			t.Fatal("retry damaged original data")
		}
	}
}

func TestUnsafeSandboxStatesPreserveOriginalData(t *testing.T) {
	for _, state := range []string{"Failed", "Stopping", "Unknown"} {
		t.Run(state, func(t *testing.T) {
			f := &fakeServer{
				sandboxes: map[string]*fakeSandbox{"legacy": {id: "legacy", instance: "ins_01ABC", state: state}},
				volumes:   map[string]*fakeVolume{"og-01abc-home": {content: "session", deleteWith: "legacy"}, "og-01abc-workspace": {content: "work", deleteWith: "legacy"}},
			}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := &Driver{}
			for range 3 {
				err := d.Ensure(context.Background(), sandbox.Target{Endpoint: srv.URL, APIKey: "key"}, provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC"}})
				if err == nil {
					t.Fatal("unsafe state must block replacement")
				}
			}
			if len(f.deleted) != 0 || len(f.created) != 0 || len(f.volumes) != 2 || f.volumes["og-01abc-workspace"].content != "work" {
				t.Fatal("unsafe recovery changed original compute or data")
			}
		})
	}
}

func TestFindDoesNotTreatFirstPageAsMissing(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint(duplicate), func(t *testing.T) {
			mutated := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutated = true
					w.WriteHeader(500)
					return
				}
				state := "Terminated"
				if duplicate {
					state = "Running"
				}
				if r.URL.Query().Get("page") == "1" {
					_, _ = fmt.Fprintf(w, `{"items":[{"id":"old","status":{"state":%q}}],"pagination":{"totalPages":2,"hasNextPage":true}}`, state)
				} else {
					_, _ = w.Write([]byte(`{"items":[{"id":"current","status":{"state":"Running"}}],"pagination":{"totalPages":2}}`))
				}
			}))
			defer srv.Close()
			err := (&Driver{}).Ensure(context.Background(), sandbox.Target{Endpoint: srv.URL}, provider.EnsureRequest{Instance: provider.Instance{ID: "ins_1"}})
			if duplicate != (err != nil) || mutated {
				t.Fatalf("duplicate=%v, error=%v, mutated=%v", duplicate, err, mutated)
			}
		})
	}
}

// TestRebuildWithoutCaptureKeepsData 覆盖 D-079：当前数据未保全的重建只删除计算资源。保留卷的沙箱删除计算资源后旧卷
// 不动，新的一组卷按 DataGeneration 命名；旧版（卷随沙箱删除）的沙箱一律拒绝，不发出任何删除。
func TestRebuildWithoutCaptureKeepsData(t *testing.T) {
	ctx := context.Background()
	t.Run("retained volumes survive and a fresh generation is created", func(t *testing.T) {
		f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
		srv := httptest.NewServer(f)
		defer srv.Close()
		d := &Driver{PollInterval: time.Millisecond}
		tgt := sandbox.Target{Endpoint: srv.URL, APIKey: "key"}
		inst := provider.Instance{ID: "ins_01ABC"}
		if err := d.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err != nil {
			t.Fatal(err)
		}
		for _, v := range f.volumes {
			v.content = "uncaptured-writes"
		}
		for _, s := range f.sandboxes {
			s.state = "Failed"
		}
		if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, Rebuild: true, KeepData: true}); err != nil {
			t.Fatal(err)
		}
		if len(f.sandboxes) != 0 || len(f.volumes) != 2 {
			t.Fatalf("compute-only deletion: sandboxes %d volumes %d", len(f.sandboxes), len(f.volumes))
		}
		// 没有沙箱时重复删除是幂等的。
		if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, Rebuild: true, KeepData: true}); err != nil {
			t.Fatal(err)
		}
		if err := d.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true, DataGeneration: 1}); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"og-01abc-home", "og-01abc-workspace"} {
			if v := f.volumes[name]; v == nil || v.content != "uncaptured-writes" {
				t.Fatalf("original volume %s changed: %+v", name, v)
			}
		}
		for _, name := range []string{"og-01abc-g1-home", "og-01abc-g1-workspace"} {
			if v := f.volumes[name]; v == nil || v.content != "" {
				t.Fatalf("fresh volume %s: %+v", name, v)
			}
		}
		last := f.created[len(f.created)-1]["volumes"].([]any)
		for _, v := range last {
			pvc := v.(map[string]any)["pvc"].(map[string]any)
			if !strings.Contains(pvc["claimName"].(string), "-g1-") || pvc["deleteOnSandboxTermination"].(bool) {
				t.Fatalf("fresh volume request: %v", pvc)
			}
		}
	})
	t.Run("legacy sandbox is refused untouched", func(t *testing.T) {
		f := &fakeServer{
			sandboxes: map[string]*fakeSandbox{"legacy": {id: "legacy", instance: "ins_01ABC", state: "Failed"}},
			volumes:   map[string]*fakeVolume{"og-01abc-home": {content: "session", deleteWith: "legacy"}, "og-01abc-workspace": {content: "work", deleteWith: "legacy"}},
		}
		srv := httptest.NewServer(f)
		defer srv.Close()
		d := &Driver{}
		err := d.Delete(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "key"}, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_01ABC"}, Rebuild: true, KeepData: true})
		if !errors.Is(err, provider.ErrDataNotProtected) || !strings.HasPrefix(err.Error(), provider.CodeDataNotProtected+":") {
			t.Fatalf("legacy sandbox: %v", err)
		}
		if len(f.deleted) != 0 || len(f.volumes) != 2 || len(f.sandboxes) != 1 {
			t.Fatal("refused deletion changed the legacy sandbox or its data")
		}
	})
}

func TestVolumeName(t *testing.T) {
	for _, tc := range []struct {
		gen  int32
		want string
	}{{0, "og-01abc-home"}, {1, "og-01abc-g1-home"}, {12, "og-01abc-g12-home"}} {
		if got := VolumeName("ins_01ABC", tc.gen, "home"); got != tc.want {
			t.Fatalf("VolumeName(%d) = %s, want %s", tc.gen, got, tc.want)
		}
	}
}

func TestIsStoppedStates(t *testing.T) {
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_01STATE"}
	for _, tc := range []struct {
		name        string
		state       string
		absent      bool
		wantStopped bool
		wantKnown   bool
	}{
		{name: "paused", state: "Paused", wantStopped: true, wantKnown: true},
		{name: "running", state: "Running", wantStopped: false, wantKnown: true},
		{name: "pending transitional", state: "Pending", wantStopped: false, wantKnown: false},
		{name: "pausing transitional", state: "Pausing", wantStopped: false, wantKnown: false},
		{name: "resuming transitional", state: "Resuming", wantStopped: false, wantKnown: false},
		{name: "failed", state: "Failed", wantStopped: false, wantKnown: false},
		{name: "absent", absent: true, wantStopped: false, wantKnown: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
			if !tc.absent {
				f.sandboxes["sb1"] = &fakeSandbox{id: "sb1", instance: inst.ID, state: tc.state}
			}
			srv := httptest.NewServer(f)
			defer srv.Close()
			d := &Driver{}
			stopped, known, err := d.IsStopped(ctx, sandbox.Target{Endpoint: srv.URL, APIKey: "key"}, inst)
			if err != nil {
				t.Fatalf("IsStopped error: %v", err)
			}
			if stopped != tc.wantStopped || known != tc.wantKnown {
				t.Fatalf("IsStopped(%s) = (stopped=%v, known=%v), want (%v, %v)", tc.name, stopped, known, tc.wantStopped, tc.wantKnown)
			}
		})
	}
}

// TestNetworkPolicyAllowsInjectedPlatformAddrs：网络策略放行本次注入实例的平台地址（按目标的平台入口选择，D-080）。
func TestNetworkPolicyAllowsInjectedPlatformAddrs(t *testing.T) {
	d := &Driver{Allow: []string{"10.0.0.1:8444"}}
	req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}, Image: "runtime", Env: map[string]string{
		sandbox.EnrollEnv: "relay.example.com:8443", sandbox.HubEnv: "relay.example.com:8444", sandbox.CredentialEnv: "relay.example.com:8446",
	}}
	p := d.createRequest(sandbox.Target{}, req)["networkPolicy"].(map[string]any)
	want := []map[string]any{
		{"action": "allow", "target": "relay.example.com", "ports": []int{8443}},
		{"action": "allow", "target": "relay.example.com", "ports": []int{8444}},
		{"action": "allow", "target": "relay.example.com", "ports": []int{8446}},
	}
	if !reflect.DeepEqual(p["egress"], want) {
		t.Fatalf("egress = %v, want %v", p["egress"], want)
	}
	req.Env = nil
	p = d.createRequest(sandbox.Target{}, req)["networkPolicy"].(map[string]any)
	if fallback := p["egress"].([]map[string]any); len(fallback) != 1 || fallback[0]["target"] != "10.0.0.1" {
		t.Fatalf("without injected addresses the configured ones are used: %v", fallback)
	}
}

// TestCustomImageUsesImageAuth（M7-8）：平台仓库的机器人凭据放在 image.auth（OpenSandbox ImageSpec.auth）；短期令牌
// （节点用）与没有凭据时不带 auth。
func TestCustomImageUsesImageAuth(t *testing.T) {
	d := &Driver{Allow: []string{"10.0.0.1:8444"}}
	req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}, Image: "registry.example/opengent/t-tnt1/img@sha256:abc"}
	if img := d.createRequest(sandbox.Target{}, req)["image"].(map[string]any); img["auth"] != nil {
		t.Fatalf("no credential, no auth: %v", img)
	}
	req.RegistryAuth = &provider.RegistryAuth{Server: "registry.example", Token: "short-lived"}
	if img := d.createRequest(sandbox.Target{}, req)["image"].(map[string]any); img["auth"] != nil {
		t.Fatalf("a short-lived token is not a registry login: %v", img)
	}
	req.RegistryAuth = &provider.RegistryAuth{Server: "registry.example", Username: "tnt_1.rrc_a", Password: "ogr_a"}
	img := d.createRequest(sandbox.Target{}, req)["image"].(map[string]any)
	want := map[string]any{"username": "tnt_1.rrc_a", "password": "ogr_a"}
	if img["uri"] != req.Image || !reflect.DeepEqual(img["auth"], want) {
		t.Fatalf("image spec: %v", img)
	}
	if !sandbox.CapabilitiesFor(d, sandbox.Target{}).CustomImage {
		t.Fatal("opensandbox targets run custom images")
	}
}

// TestStopPausingReadOnlyWaitErrorCarriesErrStopNotDispatched 覆盖 v30 P2：
// 沙箱已处于 Pausing 态时，Stop 发出 0 个 POST，若后续只读 GET 轮询返回 503，
// 必须携带 provider.ErrStopNotDispatched 且保留底层错误。
func TestStopPausingReadOnlyWaitErrorCarriesErrStopNotDispatched(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sandboxes") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":"sb_pausing","metadata":{"opengent.instance":"ins_01ABC"},"status":{"state":"Pausing"}}],"pagination":{"totalPages":1}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sandboxes/sb_pausing") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"UNAVAILABLE","message":"backend busy"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: 2 * time.Millisecond}
	tgt := sandbox.Target{ID: "tgt_os", Driver: "opensandbox", Endpoint: srv.URL, APIKey: "key"}
	err := d.Stop(context.Background(), tgt, provider.StopRequest{
		AttemptID: "op_pausing.1",
		Instance:  provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1", TargetID: "tgt_os"},
	})
	if posts != 0 {
		t.Fatalf("Pausing stop sent %d POSTs, want 0", posts)
	}
	if !errors.Is(err, provider.ErrStopNotDispatched) {
		t.Fatalf("read-only Pausing wait failure = %v, want ErrStopNotDispatched", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != http.StatusServiceUnavailable {
		t.Fatalf("underlying 503 apiError lost: %v", err)
	}
}
