package opensandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type fakeServer struct {
	mu                 sync.Mutex
	sandboxes          map[string]*fakeSandbox
	created            []map[string]any
	seq                int
	volumes            map[string]*fakeVolume
	deleted            []string
	loseDeleteResponse bool
	failPause          bool
	uploads            []string
	commands           []string
	commandExitCode    int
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
		metaFilter := r.URL.Query().Get("metadata")
		fk, fv, hasFilter := strings.Cut(metaFilter, "=")
		items := []any{}
		for _, s := range f.sandboxes {
			match := !hasFilter || s.metadata[fk] == fv || (fk == metaInstance && s.instance == fv)
			if match {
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
		case action == "proxy/44772/command" && r.Method == http.MethodPost:
			var cmdReq struct {
				Command string `json:"command"`
			}
			_ = json.NewDecoder(r.Body).Decode(&cmdReq)
			f.commands = append(f.commands, cmdReq.Command)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"execution_complete\",\"exit_code\":%d}\n\n", f.commandExitCode)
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
		`"entrypoint":["sh","-c",`, `/var/lib/opengent-runtime`, `/run/opengent/secrets`, `/run/opengent/t3-ephemeral`,
		`exec tini -- /opt/opengent/runtime/og-init`, `"cpu":"2000m"`, `"memory":"4096Mi"`,
		`"claimName":"og-01abc-home"`, `"claimName":"og-01abc-workspace"`, `"defaultAction":"deny"`,
		`{"action":"allow","ports":[8443],"target":"gw.example.com"}`, `"opengent.instance":"ins_01ABC"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("create request lacks %s: %s", want, body)
		}
	}
	for _, wantDir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
		if !strings.Contains(verifyTokenMountScript, wantDir) {
			t.Errorf("verifyTokenMountScript must verify tmpfs dir %s", wantDir)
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
	if len(f.uploads) != 1 || !strings.Contains(f.uploads[0], `"path":"`+sandbox.TokenFile+`"`) ||
		!strings.Contains(f.uploads[0], `"owner":"og-runtime"`) || !strings.HasSuffix(f.uploads[0], "|ogit_fresh") {
		t.Fatalf("token delivery after resume: %q", f.uploads)
	}
	for _, s := range f.sandboxes {
		if s.state != "Running" {
			t.Fatalf("ensure must resume: %s", s.state)
		}
	}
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
	for _, s := range f.sandboxes {
		if s.state != "Paused" {
			t.Fatalf("final purge must stop running compute before reporting retained volumes, got state=%s", s.state)
		}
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
			probes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes/current/proxy/44772/command" {
					probes++
					_, _ = io.WriteString(w, `data: {"type":"execution_complete","exit_code":0}`)
					return
				}
				if r.Method != http.MethodGet {
					mutated = true
					w.WriteHeader(500)
					return
				}
				state := "Terminated"
				if duplicate {
					state = "Running"
				}
				if r.URL.Path == "/v1/sandboxes/current" {
					_, _ = io.WriteString(w, `{"id":"current","metadata":{"opengent.instance":"ins_1","opengent.storage":"retained-v1"},"status":{"state":"Running"}}`)
				} else if r.URL.Query().Get("page") == "1" {
					_, _ = fmt.Fprintf(w, `{"items":[{"id":"old","metadata":{"opengent.instance":"ins_1"},"status":{"state":%q}}],"pagination":{"totalPages":2,"hasNextPage":true}}`, state)
				} else {
					_, _ = w.Write([]byte(`{"items":[{"id":"current","metadata":{"opengent.instance":"ins_1","opengent.storage":"retained-v1"},"status":{"state":"Running"}}],"pagination":{"totalPages":2}}`))
				}
			}))
			defer srv.Close()
			err := (&Driver{}).Ensure(context.Background(), sandbox.Target{Endpoint: srv.URL}, provider.EnsureRequest{Instance: provider.Instance{ID: "ins_1"}})
			if duplicate != (err != nil) || mutated || duplicate && probes != 0 || !duplicate && probes != 1 {
				t.Fatalf("duplicate=%v, error=%v, mutated=%v, probes=%d", duplicate, err, mutated, probes)
			}
		})
	}
}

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
			sandboxes: map[string]*fakeSandbox{"legacy": {id: "legacy", instance: "ins_01ABC", state: "Failed", metadata: map[string]string{metaInstance: "ins_01ABC"}}},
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
				f.sandboxes["sb1"] = &fakeSandbox{id: "sb1", instance: inst.ID, state: tc.state, metadata: map[string]string{metaInstance: inst.ID}}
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
			_, _ = w.Write([]byte(`{"items":[{"id":"sb_pausing","metadata":{"opengent.instance":"ins_01ABC","opengent.tenant":"tnt_1","opengent.target":"tgt_os"},"status":{"state":"Pausing"}}],"pagination":{"totalPages":1}}`))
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

func TestEphemeralStoragePolicyAndPositiveAbsence(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: 5 * time.Millisecond}
	tgt := sandbox.Target{ID: "tgt_os", Driver: "opensandbox", Endpoint: srv.URL, APIKey: "key"}
	ctx := context.Background()

	inst := provider.Instance{ID: "ins_ephemeral1", TenantID: "tnt_1", DataClass: "ephemeral"}
	if err := d.Ensure(ctx, tgt, provider.EnsureRequest{
		Instance: inst, Image: "runtime:test", AllowCreateData: true,
	}); err != nil {
		t.Fatalf("ephemeral ensure: %v", err)
	}
	f.mu.Lock()
	if len(f.created) != 1 {
		f.mu.Unlock()
		t.Fatalf("expected 1 created sandbox, got %d", len(f.created))
	}
	meta := f.created[0]["metadata"].(map[string]any)
	if meta[metaStorage] != ephemeralStorage {
		f.mu.Unlock()
		t.Fatalf("metadata[%s] = %v, want %q", metaStorage, meta[metaStorage], ephemeralStorage)
	}
	for _, v := range f.created[0]["volumes"].([]any) {
		pvc := v.(map[string]any)["pvc"].(map[string]any)
		if del, _ := pvc["deleteOnSandboxTermination"].(bool); !del {
			f.mu.Unlock()
			t.Fatalf("ephemeral pvc must set deleteOnSandboxTermination=true: %v", pvc)
		}
	}
	var handle string
	for id := range f.sandboxes {
		handle = id
	}
	f.mu.Unlock()

	if absent, err := d.VerifyEphemeralAbsent(ctx, tgt, inst, handle); err != nil || absent {
		t.Fatalf("before delete: absent=%v err=%v, want false, nil", absent, err)
	}

	if err := d.Delete(ctx, tgt, provider.DeleteRequest{AttemptID: "op_del.1", Instance: inst}); err != nil {
		t.Fatalf("ephemeral delete: %v", err)
	}
	if absent, err := d.VerifyEphemeralAbsent(ctx, tgt, inst, handle); err != nil || !absent {
		t.Fatalf("after delete: absent=%v err=%v, want true, nil", absent, err)
	}
	f.mu.Lock()
	volCount := len(f.volumes)
	f.mu.Unlock()
	if volCount != 0 {
		t.Fatalf("ephemeral delete left %d volumes behind", volCount)
	}

	f.mu.Lock()
	f.sandboxes["sb-retained"] = &fakeSandbox{
		id: "sb-retained", instance: inst.ID, state: "Running",
		metadata: map[string]string{metaInstance: inst.ID, metaTenant: inst.TenantID, metaStorage: retainedStorage},
	}
	f.mu.Unlock()
	err := d.Delete(ctx, tgt, provider.DeleteRequest{AttemptID: "op_del.2", Instance: inst})
	if !errors.Is(err, ErrDataCleanupRequired) {
		t.Fatalf("mismatched storage tag delete err = %v, want ErrDataCleanupRequired", err)
	}
}

func TestCheckRejectsNonOpenSandbox200Responses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "html spa", body: "<!doctype html><html><body>ok</body></html>"},
		{name: "empty body", body: ""},
		{name: "json without items", body: `{"status":"ok"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
			res := d.Check(context.Background(), sandbox.Target{Endpoint: srv.URL, APIKey: "probe"})
			if res.OK() || res.Authorized || res.Reachable {
				t.Fatalf("non-opensandbox 200 (%s) must not report reachable/authorized: %+v", tc.name, res)
			}
		})
	}
}

func TestTokenDeliveryAcrossAllFourEnsurePathsAndNoContainerEnvLeak(t *testing.T) {
	ctx := context.Background()
	t.Run("all four ensure paths deliver token via file after tmpfs check and never leak in create env", func(t *testing.T) {
		f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
		srv := httptest.NewServer(f)
		defer srv.Close()
		d := &Driver{HTTP: srv.Client(), PollInterval: 5 * time.Millisecond}
		tgt := sandbox.Target{ID: "tgt_os", Driver: "opensandbox", Endpoint: srv.URL, APIKey: "key"}
		inst := provider.Instance{ID: "ins_tok", TenantID: "tnt_1"}

		if d.Capabilities().Ephemeral {
			t.Fatal("opensandbox Capabilities().Ephemeral must be false per D-144")
		}
		if desc := d.Descriptor(); desc.Driver != "opensandbox" || desc.SupportsEphemeral {
			t.Fatalf("unexpected descriptor: %+v", desc)
		}

		req := provider.EnsureRequest{
			Instance: inst, Image: "runtime:test", AllowCreateData: true,
			Env: map[string]string{"OPENGENT_INSTANCE_ID": inst.ID, sandbox.TokenEnv: "ogi_create"},
		}
		if err := d.Ensure(ctx, tgt, req); err != nil {
			t.Fatalf("create path: %v", err)
		}
		rawCreate, _ := json.Marshal(f.created[0])
		if strings.Contains(string(rawCreate), "ogi_create") || strings.Contains(string(rawCreate), sandbox.TokenEnv) {
			t.Fatalf("token leaked into create body: %s", rawCreate)
		}

		req.Env = map[string]string{"OPENGENT_INSTANCE_ID": inst.ID, sandbox.TokenEnv: "ogi_running"}
		if err := d.Ensure(ctx, tgt, req); err != nil {
			t.Fatalf("running path: %v", err)
		}

		for _, s := range f.sandboxes {
			s.state = "Paused"
		}
		req.Env = map[string]string{"OPENGENT_INSTANCE_ID": inst.ID, sandbox.TokenEnv: "ogi_resumed"}
		if err := d.Ensure(ctx, tgt, req); err != nil {
			t.Fatalf("paused path: %v", err)
		}

		for _, s := range f.sandboxes {
			s.state = "Pending"
			go func(sb *fakeSandbox) {
				time.Sleep(10 * time.Millisecond)
				f.mu.Lock()
				sb.state = "Running"
				f.mu.Unlock()
			}(s)
		}
		req.Env = map[string]string{"OPENGENT_INSTANCE_ID": inst.ID, sandbox.TokenEnv: "ogi_pending"}
		if err := d.Ensure(ctx, tgt, req); err != nil {
			t.Fatalf("pending path: %v", err)
		}

		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.commands) != 4 {
			t.Fatalf("expected 4 tmpfs/no-symlink verify commands, got %d", len(f.commands))
		}
		if len(f.uploads) != 4 {
			t.Fatalf("expected 4 token file uploads, got %d", len(f.uploads))
		}
		for i, want := range []string{"|ogi_create", "|ogi_running", "|ogi_resumed", "|ogi_pending"} {
			if !strings.HasSuffix(f.uploads[i], want) {
				t.Fatalf("upload %d = %q, want suffix %q", i, f.uploads[i], want)
			}
		}
	})

	t.Run("symlink or non-tmpfs verification failure blocks upload", func(t *testing.T) {
		for _, code := range []int{2, 3} {
			f := &fakeServer{
				sandboxes:       map[string]*fakeSandbox{"sb1": {id: "sb1", instance: "ins_bad", state: "Running", metadata: map[string]string{metaInstance: "ins_bad", metaStorage: retainedStorage}}},
				commandExitCode: code,
			}
			srv := httptest.NewServer(f)
			d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
			tgt := sandbox.Target{ID: "tgt_os", Driver: "opensandbox", Endpoint: srv.URL, APIKey: "key"}
			err := d.DeliverToken(ctx, tgt, provider.Instance{ID: "ins_bad"}, "ogi_secret")
			srv.Close()
			if err == nil {
				t.Fatalf("exit code %d must abort token delivery", code)
			}
			if len(f.commands) != 1 || len(f.uploads) != 0 {
				t.Fatalf("exit code %d: commands=%d uploads=%d", code, len(f.commands), len(f.uploads))
			}
		}
	})
}

func TestOpenSandboxCheckTmpfsMountShellMatrix(t *testing.T) {
	cases := []struct {
		name   string
		dir    string
		mounts string
		wantOK bool
	}{
		{
			name:   "valid 16m mount with all three flags",
			dir:    "/run/opengent/secrets",
			mounts: "og-tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,noexec,relatime,size=16384k,mode=750 0 0\n",
			wantOK: true,
		},
		{
			name:   "valid 16m suffix mount",
			dir:    "/var/lib/opengent-runtime",
			mounts: "og-tmpfs /var/lib/opengent-runtime tmpfs rw,nosuid,nodev,noexec,size=16m 0 0\n",
			wantOK: true,
		},
		{
			name:   "rejects oversized 256m pre-existing tmpfs",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,noexec,size=256m 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects oversized 1g pre-existing tmpfs",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,noexec,size=1g 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects unbounded tmpfs without size option",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,noexec 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects missing noexec flag",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,size=16m 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects read-only tmpfs",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs ro,nosuid,nodev,noexec,size=16m 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects missing nosuid flag",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nodev,noexec,size=16m 0 0\n",
			wantOK: false,
		},
		{
			name:   "rejects missing nodev flag",
			dir:    "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,noexec,size=16m 0 0\n",
			wantOK: false,
		},
		{
			name: "rejects non-tmpfs overmount on same dir",
			dir:  "/run/opengent/secrets",
			mounts: "tmpfs /run/opengent/secrets tmpfs rw,nosuid,nodev,noexec,size=16m 0 0\n" +
				"/dev/sda1 /run/opengent/secrets ext4 rw,relatime 0 0\n",
			wantOK: false,
		},
		{
			name: "rejects non-tmpfs submount beneath dir",
			dir:  "/var/lib/opengent-runtime",
			mounts: "tmpfs /var/lib/opengent-runtime tmpfs rw,nosuid,nodev,noexec,size=16m 0 0\n" +
				"/dev/sda1 /var/lib/opengent-runtime/identity ext4 rw,relatime 0 0\n",
			wantOK: false,
		},
		{
			name: "rejects nested oversized 256m tmpfs submount without security flags",
			dir:  "/var/lib/opengent-runtime",
			mounts: "tmpfs /var/lib/opengent-runtime tmpfs rw,nosuid,nodev,noexec,size=16m 0 0\n" +
				"tmpfs /var/lib/opengent-runtime/identity tmpfs rw,size=256m 0 0\n",
			wantOK: false,
		},
		{
			name: "rejects nested oversized 256m tmpfs submount even with all security flags",
			dir:  "/var/lib/opengent-runtime",
			mounts: "tmpfs /var/lib/opengent-runtime tmpfs rw,nosuid,nodev,noexec,size=16m 0 0\n" +
				"tmpfs /var/lib/opengent-runtime/identity tmpfs rw,nosuid,nodev,noexec,size=256m 0 0\n",
			wantOK: false,
		},
	}

	tmp := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mountsPath := filepath.Join(tmp, strings.ReplaceAll(tc.name, " ", "_")+".mounts")
			if err := os.WriteFile(mountsPath, []byte(tc.mounts), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sh", "-c", strings.ReplaceAll(checkTmpfsMountShellFn, "/proc/self/mounts", `"$OPENGENT_PROC_MOUNTS"`)+"\ncheck_tmpfs_mount \"$1\"", "--", tc.dir)
			cmd.Env = append(os.Environ(), "OPENGENT_PROC_MOUNTS="+mountsPath)
			err := cmd.Run()
			if tc.wantOK && err != nil {
				t.Fatalf("expected check_tmpfs_mount to pass, got %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("expected check_tmpfs_mount to reject %q", tc.mounts)
			}
		})
	}
}

func TestOpenSandboxLinuxNewOldScriptMatrix(t *testing.T) {
	image := os.Getenv("OPENGENT_OPENSANDBOX_MATRIX_IMAGE")
	if image == "" {
		t.Skip("set OPENGENT_OPENSANDBOX_MATRIX_IMAGE on an isolated Linux VM")
	}
	newStart := strings.TrimSuffix(openSandboxBootstrapScript, "exec tini -- /opt/opengent/runtime/og-init") + "true"
	old := `set -eu
for d in /run/opengent/secrets /run/opengent/t3-ephemeral; do
  chown 10002:10001 "$d"
  chmod 0750 "$d"
done`
	cases := []struct {
		name string
		body string
		want bool
	}{
		{name: "new-start-new-delivery", body: newStart + "\n" + verifyTokenMountScript, want: true},
		{name: "new-start-old-delivery", body: newStart + "\n" + old, want: false},
		{name: "old-start-new-delivery", body: old + "\n" + verifyTokenMountScript, want: true},
		{name: "new-start-repeat-delivery", body: newStart + "\n" + verifyTokenMountScript + "\n" + verifyTokenMountScript, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{
				"run", "--rm", "--pull=never", "--read-only", "--network=none",
				"--security-opt=no-new-privileges", "--cap-drop=ALL", "--cap-add=CHOWN",
				"--cap-add=DAC_OVERRIDE", "--cap-add=FOWNER", "--pids-limit=48",
				"--tmpfs", "/var/lib/opengent-runtime:size=16m,nosuid,nodev,noexec,mode=0700,uid=10002,gid=10002",
				"--tmpfs", "/run/opengent/secrets:size=16m,nosuid,nodev,noexec,mode=0700,uid=10001,gid=10001",
				"--tmpfs", "/run/opengent/t3-ephemeral:size=16m,nosuid,nodev,noexec,mode=0700,uid=10001,gid=10001",
				"--entrypoint=/bin/sh", image, "-eu", "-c", tc.body + `
test "$(stat -c '%a:%u:%g' /var/lib/opengent-runtime)" = 700:10002:10002
test "$(stat -c '%a:%u:%g' /run/opengent/secrets)" = 700:10001:10001
test "$(stat -c '%a:%u:%g' /run/opengent/t3-ephemeral)" = 700:10001:10001`,
			}
			cmd := exec.Command("docker", args...)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.want {
				t.Fatalf("matrix case %s returned %v, want pass=%t, output=%s", tc.name, err, tc.want, out)
			}
		})
	}
}

func TestEnsureWithTokenRechecksDispatchAndOwnership(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	inst := provider.Instance{ID: "ins_dispatch", TenantID: "tnt_dispatch", ProjectID: "prj_dispatch", TargetID: "tgt_dispatch"}
	tgt := sandbox.Target{ID: inst.TargetID, Endpoint: srv.URL, APIKey: "key"}
	checks := 0
	d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond, VerifyDispatch: func(context.Context, sandbox.Target, provider.Instance, uint64) error {
		checks++
		return nil
	}}
	if err := d.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
		Instance: inst, Image: "runtime:test", AllowCreateData: true, FenceSeq: 7,
	}, "dispatch-token"); err != nil {
		t.Fatal(err)
	}
	if checks < 3 {
		t.Fatalf("dispatch was checked %d times, want checks before discovery, create and token write", checks)
	}
	if len(f.uploads) != 1 {
		t.Fatalf("uploads = %d, want one", len(f.uploads))
	}

	f.mu.Lock()
	f.sandboxes["sb-1"].metadata[metaTenant] = "other-tenant"
	f.mu.Unlock()
	if err := d.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst, Image: "runtime:test"}); err == nil || !strings.Contains(err.Error(), "ownership mismatch") {
		t.Fatalf("foreign ownership was accepted: %v", err)
	}
}

func TestEnsureWithTokenHoldsVerifiedDispatchForExternalMutation(t *testing.T) {
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	inst := provider.Instance{ID: "ins_fenced", TenantID: "tnt_fenced", ProjectID: "prj_fenced", TargetID: "tgt_fenced"}
	tgt := sandbox.Target{ID: inst.TargetID, TenantID: inst.TenantID, Endpoint: srv.URL, APIKey: "key"}
	var attempt string
	var sequence uint64
	d := &Driver{HTTP: srv.Client(), WithDispatch: func(ctx context.Context, target sandbox.Target, got provider.Instance, gotAttempt string, gotSequence uint64, action func(context.Context) error) error {
		if target.ID != tgt.ID || got != inst {
			t.Fatalf("dispatch identity mismatch: target=%#v instance=%#v", target, got)
		}
		attempt, sequence = gotAttempt, gotSequence
		return action(ctx)
	}}
	err := d.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
		Instance: inst, AttemptID: "op_fenced.3", Image: "runtime:test", FenceSeq: 19, AllowCreateData: true,
	}, "fenced-token")
	if err != nil {
		t.Fatal(err)
	}
	if attempt != "op_fenced.3" || sequence != 19 {
		t.Fatalf("dispatch = (%q, %d), want (op_fenced.3, 19)", attempt, sequence)
	}
	if len(f.created) != 1 || len(f.uploads) != 1 {
		t.Fatalf("created=%d uploads=%d, want one each", len(f.created), len(f.uploads))
	}

	f.mu.Lock()
	f.created = nil
	f.mu.Unlock()
	d.WithDispatch = func(context.Context, sandbox.Target, provider.Instance, string, uint64, func(context.Context) error) error {
		return errors.New("stale dispatch")
	}
	err = d.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
		Instance:  provider.Instance{ID: "ins_stale", TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID},
		AttemptID: "op_fenced.2", Image: "runtime:test", FenceSeq: 18,
	}, "stale-token")
	if err == nil || !strings.Contains(err.Error(), "stale dispatch") {
		t.Fatalf("stale dispatch error = %v", err)
	}
	f.mu.Lock()
	created := len(f.created)
	f.mu.Unlock()
	if created != 0 {
		t.Fatalf("stale dispatch created %d sandboxes", created)
	}
}

func TestDeleteByHandleEnforcesDataProtectionAndStateGuards(t *testing.T) {
	ctx := context.Background()
	tgt := sandbox.Target{ID: "tgt_os", TenantID: "tnt_1", Driver: "opensandbox", APIKey: "key"}

	t.Run("matrix of storage ownership, keepData, rebuild, and states", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			dataClass   string
			storageTag  string
			state       string
			rebuild     bool
			keepData    bool
			missing     bool
			wantErr     error
			wantErrSub  string
			wantDeletes int
			wantPaused  bool
		}{
			{
				name:       "keepData rejects legacy sandbox without retained storage tag",
				storageTag: "",
				state:      "Running",
				rebuild:    true,
				keepData:   true,
				wantErr:    provider.ErrDataNotProtected,
			},
			{
				name:       "keepData rejects ephemeral sandbox",
				storageTag: ephemeralStorage,
				state:      "Running",
				rebuild:    true,
				keepData:   true,
				wantErr:    provider.ErrDataNotProtected,
			},
			{
				name:        "keepData allows retained sandbox in Running state",
				storageTag:  retainedStorage,
				state:       "Running",
				rebuild:     true,
				keepData:    true,
				wantDeletes: 1,
			},
			{
				name:       "rebuild rejects storage ownership mismatch for retained instance",
				storageTag: ephemeralStorage,
				state:      "Running",
				rebuild:    true,
				wantErr:    ErrDataCleanupRequired,
			},
			{
				name:       "rebuild rejects storage ownership mismatch for ephemeral instance",
				dataClass:  "ephemeral",
				storageTag: retainedStorage,
				state:      "Running",
				rebuild:    true,
				wantErr:    ErrDataCleanupRequired,
			},
			{
				name:       "non-rebuild retained sandbox pauses and returns ErrDataCleanupRequired",
				storageTag: retainedStorage,
				state:      "Running",
				rebuild:    false,
				wantErr:    ErrDataCleanupRequired,
				wantPaused: true,
			},
			{
				name:       "non-rebuild missing retained sandbox returns ErrDataCleanupRequired",
				storageTag: retainedStorage,
				missing:    true,
				rebuild:    false,
				wantErr:    ErrDataCleanupRequired,
			},
			{
				name:       "unsafe Pending state refused before delete",
				storageTag: retainedStorage,
				state:      "Pending",
				rebuild:    true,
				wantErrSub: "cannot delete sandbox in state Pending",
			},
			{
				name:       "unsafe Pausing state refused before delete",
				storageTag: retainedStorage,
				state:      "Pausing",
				rebuild:    true,
				wantErrSub: "cannot delete sandbox in state Pausing",
			},
			{
				name:       "unsafe Resuming state refused before delete",
				storageTag: retainedStorage,
				state:      "Resuming",
				rebuild:    true,
				wantErrSub: "cannot delete sandbox in state Resuming",
			},
			{
				name:        "non-rebuild ephemeral deletes compute and verifies absence",
				dataClass:   "ephemeral",
				storageTag:  ephemeralStorage,
				state:       "Running",
				rebuild:     false,
				wantDeletes: 1,
			},
			{
				name:       "non-rebuild ephemeral while Deleting returns ErrDataCleanupRequired",
				dataClass:  "ephemeral",
				storageTag: ephemeralStorage,
				state:      "Deleting",
				rebuild:    false,
				wantErr:    ErrDataCleanupRequired,
			},
			{
				name:        "rebuild while Deleting returns nil without re-sending delete",
				storageTag:  retainedStorage,
				state:       "Deleting",
				rebuild:     true,
				wantDeletes: 0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inst := provider.Instance{ID: "ins_h1", TenantID: "tnt_1", TargetID: "tgt_os", DataClass: tc.dataClass}
				f := &fakeServer{sandboxes: map[string]*fakeSandbox{}}
				if !tc.missing {
					meta := map[string]string{metaInstance: inst.ID, metaTenant: inst.TenantID, metaTarget: inst.TargetID}
					if tc.storageTag != "" {
						meta[metaStorage] = tc.storageTag
					}
					f.sandboxes["sb_h1"] = &fakeSandbox{id: "sb_h1", instance: inst.ID, state: tc.state, metadata: meta}
				}
				srv := httptest.NewServer(f)
				defer srv.Close()
				localTgt := tgt
				localTgt.Endpoint = srv.URL
				d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
				err := d.Delete(ctx, localTgt, provider.DeleteRequest{
					Instance:       inst,
					ProviderHandle: "sb_h1",
					Rebuild:        tc.rebuild,
					KeepData:       tc.keepData,
				})
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantErr)
					}
				} else if tc.wantErrSub != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
						t.Fatalf("err = %v, want substring %q", err, tc.wantErrSub)
					}
				} else if err != nil {
					t.Fatalf("unexpected err = %v", err)
				}
				f.mu.Lock()
				gotDeletes := len(f.deleted)
				gotState := ""
				if s := f.sandboxes["sb_h1"]; s != nil {
					gotState = s.state
				}
				f.mu.Unlock()
				if gotDeletes != tc.wantDeletes {
					t.Fatalf("deletes = %d, want %d", gotDeletes, tc.wantDeletes)
				}
				if tc.wantPaused && gotState != "Paused" {
					t.Fatalf("sandbox state = %q, want Paused", gotState)
				}
			})
		}
	})

	t.Run("non-rebuild ephemeral handle 404 still detects stray sandbox via VerifyEphemeralAbsent", func(t *testing.T) {
		inst := provider.Instance{ID: "ins_h2", TenantID: "tnt_1", TargetID: "tgt_os", DataClass: "ephemeral"}
		f := &fakeServer{sandboxes: map[string]*fakeSandbox{
			"sb_stray": {
				id:       "sb_stray",
				instance: inst.ID,
				state:    "Running",
				metadata: map[string]string{metaInstance: inst.ID, metaTenant: inst.TenantID, metaTarget: inst.TargetID, metaStorage: ephemeralStorage},
			},
		}}
		srv := httptest.NewServer(f)
		defer srv.Close()
		localTgt := tgt
		localTgt.Endpoint = srv.URL
		d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
		err := d.Delete(ctx, localTgt, provider.DeleteRequest{
			Instance:       inst,
			ProviderHandle: "sb_gone",
			Rebuild:        false,
		})
		if !errors.Is(err, ErrDataCleanupRequired) {
			t.Fatalf("err = %v, want ErrDataCleanupRequired", err)
		}
	})
}
