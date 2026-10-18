package opensandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	// failPause 模拟 Kubernetes 后端提交镜像失败：暂停后报告一次 Pausing，随后回到 Running。
	failPause bool
	// uploads 是经服务端代理写入 execd 的文件（metadata 与内容）。
	uploads []string
}

type fakeSandbox struct {
	id, instance, state string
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
		return map[string]any{"id": s.id, "status": map[string]any{"state": s.state}, "metadata": map[string]string{metaInstance: s.instance}}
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
		f.seq++
		s := &fakeSandbox{id: fmt.Sprintf("sb-%d", f.seq), instance: body["metadata"].(map[string]any)[metaInstance].(string), state: "Running"}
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
			delete(f.sandboxes, id)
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

	if c := d.Check(ctx, srv.URL, "key"); !c.OK() {
		t.Fatalf("check with the right key: %+v", c)
	}
	if c := d.Check(ctx, srv.URL, "wrong"); c.OK() || !c.Reachable || c.Authorized {
		t.Fatalf("check with a wrong key: %+v", c)
	}
	if c := d.Check(ctx, "http://127.0.0.1:1", "key"); c.Reachable {
		t.Fatalf("unreachable endpoint: %+v", c)
	}

	req := provider.EnsureRequest{
		Instance: provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1"}, Image: "registry.test/runtime@sha256:abc",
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
	// 失败的沙箱：删除后重建（命名卷保留）。
	for _, s := range f.sandboxes {
		s.state = "Failed"
	}
	if err := d.Ensure(ctx, tgt, req); err != nil || len(f.created) != 2 || len(f.sandboxes) != 1 {
		t.Fatalf("failed sandbox must be replaced: %v, created %d, sandboxes %d", err, len(f.created), len(f.sandboxes))
	}
	if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}); err != nil || len(f.sandboxes) != 0 {
		t.Fatalf("delete: %v, left %d", err, len(f.sandboxes))
	}
	if err := d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}); err != nil {
		t.Fatalf("delete of a missing sandbox: %v", err)
	}
	if err := d.Stop(ctx, tgt, provider.StopRequest{Instance: req.Instance}); err != nil {
		t.Fatalf("stop of a missing sandbox: %v", err)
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
	if err := d.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, Image: "runtime"}); err != nil {
		t.Fatal(err)
	}
	err := d.Stop(ctx, tgt, provider.StopRequest{Instance: inst})
	if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "pausing") {
		t.Fatalf("stop after a failed pause: %v (ctx %v)", err, ctx.Err())
	}
}
