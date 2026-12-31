package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

func projectionServer(t *testing.T) (*Server, Request) {
	t.Helper()
	dir := t.TempDir()
	s := &Server{
		Agent: &fakeAgent{}, Runtime: &fakeRuntime{}, Logger: quiet,
		ManagedPolicyPath: filepath.Join(dir, "policy.json"), ManagedProjectionPath: filepath.Join(dir, "projection.json"),
	}
	raw, err := domain.MarshalManagedPolicy(domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{}))
	if err != nil {
		t.Fatal(err)
	}
	return s, Request{Op: OpStartRuntime, RunOpID: "run-1", ConfigSeq: 4, ManagedProjection: testProjection(t, "run-1", 4), ManagedPolicy: raw}
}

func TestManagedProjectionCannotAcknowledgeStartWithoutRuntimeReadback(t *testing.T) {
	t.Parallel()
	s, req := projectionServer(t)
	res := s.Handle(context.Background(), req)
	if res.OK || res.PolicyReceipt == nil || res.PolicyReceipt.Loaded || !res.PolicyReceipt.Retryable || s.Runtime.Status().RuntimeRunning {
		t.Fatalf("unconfirmed start: ok=%v receipt=%+v running=%v", res.OK, res.PolicyReceipt, s.Runtime.Status().RuntimeRunning)
	}
}

type observingProjectionAgent struct {
	*fakeAgent
	path   string
	reject bool
	reads  int
	onSync func()
}

func (a *observingProjectionAgent) SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	if a.onSync != nil {
		a.onSync()
	}
	return a.fakeAgent.SyncCapabilities(ctx, plan)
}

func TestManagedProjectionCommitsOnlyForObservedProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, req := projectionServer(t)
	a := &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath, reject: true}
	s.Agent = a
	s.RuntimeReady = func(context.Context) bool { return true }
	req.Capabilities = json.RawMessage(`{"revision":7}`)
	req.ManagedProjection.CapabilityRevision = 7
	req.ManagedProjection.NormalizedDigest, _ = domain.ManagedProjectionDigest(req.ManagedProjection)
	if r := s.Handle(ctx, req); r.OK || s.latestRevision != 0 {
		t.Errorf("failed readback advanced capability revision to %d", s.latestRevision)
	}
	a.reject = false
	a.onSync = func() { s.Runtime.(*fakeRuntime).restarts++ }
	if r := s.Handle(ctx, req); r.OK || s.latestRevision != 0 || s.lastConfigSeq.Load() != 0 || r.PolicyReceipt == nil || r.PolicyReceipt.Loaded {
		t.Errorf("accepted receipt after restart during ledger cleanup, ok=%v rev=%d", r.OK, s.latestRevision)
	}
	a.onSync = nil
	if r := s.Handle(ctx, req); !r.OK || s.latestRevision != 7 || !projectionMatches(r.PolicyReceipt, req.ManagedProjection) {
		t.Fatal("same generation retry did not commit")
	}
	if len(a.reloads) != 1 || a.reloads[0] != 7 {
		t.Fatalf("expected post-boot capability sync to signal reload revision 7 once, got %v", a.reloads)
	}
}

func (a *observingProjectionAgent) readManagedProjection(_ context.Context, p *domain.ManagedProjection) (*domain.PolicyReceipt, error) {
	a.reads++
	file, err := loadManagedProjectionFile(a.path)
	if err != nil || file.NormalizedDigest != p.NormalizedDigest || a.reject {
		return nil, errProjectionUnconfirmed
	}
	return t3Receipt(file), nil
}

func t3Receipt(p *domain.ManagedProjection) *domain.PolicyReceipt {
	return &domain.PolicyReceipt{ProjectionVersion: p.Version, RunOpID: p.RunOpID, ConfigSeq: p.ConfigSeq, PolicyGeneration: p.PolicyGeneration, CapabilityRevision: p.CapabilityRevision, NormalizedDigest: p.NormalizedDigest, Loaded: true, MCPLimitations: slices.Clone(p.MCPLimitations)}
}

func TestManagedProjectionReadbackAndFailureFences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, req := projectionServer(t)
	a := &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath, reject: true}
	s.Agent = a
	s.RuntimeReady = func(context.Context) bool { return true }
	req.Capabilities = json.RawMessage(`{"revision":0,"mcp":[]}`)
	if r := s.Handle(ctx, req); r.OK || r.PolicyReceipt == nil || r.PolicyReceipt.Loaded || len(a.plans) != 0 || s.lastConfigSeq.Load() != 0 {
		t.Fatal("failed readback advanced applied state or removed CLI entries")
	}
	a.reject = false
	a.syncErr = &CapabilityApplyError{Failures: []string{"install failed"}}
	if r := s.Handle(ctx, req); r.OK || r.PolicyReceipt == nil || r.PolicyReceipt.Loaded || s.Runtime.Status().RuntimeRunning || s.lastConfigSeq.Load() != 0 {
		t.Fatal("capability failure advanced state")
	}
	a.syncErr = nil
	verify := func(req Request) Response {
		t.Helper()
		r := s.Handle(ctx, req)
		if !r.OK || !projectionMatches(r.PolicyReceipt, req.ManagedProjection) || r.PolicyReceipt.BootEpoch == "" || r.PolicyReceipt.BootEpoch != r.OgInitBootEpoch || r.ObservedConfigSeq != req.ConfigSeq {
			t.Fatalf("unconfirmed %s: %s, receipt %+v", req.Op, r.Error, r.PolicyReceipt)
		}
		st := s.Handle(ctx, Request{Op: OpStatus}).Status
		if !projectionMatches(st.PolicyReceipt, req.ManagedProjection) || st.OgInitBootEpoch != r.OgInitBootEpoch {
			t.Fatalf("unexpected status receipt: %+v", st.PolicyReceipt)
		}
		return r
	}
	verify(req)
	req.AllowWarm = true
	if !verify(req).Warm || a.reads != 4 {
		t.Fatal("warm adoption omitted live confirmation")
	}
	for _, mutate := range []func(*Request){
		func(r *Request) { r.ManagedProjection = nil },
		func(r *Request) { r.ManagedProjection.NormalizedDigest = "bad" },
		func(r *Request) { r.RunOpID = "other" },
		func(r *Request) { r.ConfigSeq++ },
		func(r *Request) { r.Capabilities = json.RawMessage(`{"mcp":[{}]}`) },
	} {
		bad := req
		bad.ManagedProjection = testProjection(t, req.RunOpID, req.ConfigSeq)
		mutate(&bad)
		if r := s.Handle(ctx, bad); r.OK || !s.Runtime.Status().RuntimeRunning || a.reads != 4 {
			t.Fatal("invalid request mutated active projection")
		}
	}
	syncReq := Request{Op: OpSyncModels, RunOpID: req.RunOpID, ManagedPolicy: req.ManagedPolicy, ConfigSeq: 5, ManagedProjection: testProjection(t, req.RunOpID, 5)}
	a.reject = true
	r := s.Handle(ctx, syncReq)
	if r.OK || r.PolicyReceipt == nil || r.PolicyReceipt.Loaded || !r.PolicyReceipt.Retryable || s.lastConfigSeq.Load() != 4 {
		t.Fatal("failed reload advanced state")
	}
	if current, err := loadManagedProjectionFile(a.path); err != nil || current.ConfigSeq != 4 {
		t.Fatal("failed reload did not roll back")
	}
	a.reject = false
	verify(syncReq)
	if r = s.Handle(ctx, Request{Op: OpSyncCapabilities, RunOpID: req.RunOpID, ConfigSeq: 5, Capabilities: req.Capabilities}); !r.OK || !projectionMatches(r.PolicyReceipt, syncReq.ManagedProjection) {
		t.Fatal("capability sync missing confirmed receipt")
	}
	if r = s.Handle(ctx, req); !r.Stale {
		t.Fatal("late start accepted")
	}
	s.Runtime.(*fakeRuntime).restarts++
	if st := s.Handle(ctx, Request{Op: OpStatus}).Status; st.PolicyReceipt == nil || st.PolicyReceipt.Loaded {
		t.Fatal("returned previous process receipt")
	}
}

func TestManagedProjectionHelperHTTP(t *testing.T) {
	p := testProjection(t, "run-1", 4)
	p.MCP.Rules = []domain.ProjectedMCPRule{{Name: "tools", Source: "blocked"}}
	p.MCPLimitations = []domain.MCPLimitation{{Name: "tools", Reason: "tool_filter_unsupported"}}
	p.NormalizedDigest, _ = domain.ManagedProjectionDigest(p)
	for _, tc := range []struct {
		name   string
		status int
		change func(*domain.ManagedProjection, *domain.PolicyReceipt)
	}{
		{"matching", 200, nil},
		{"legacy", 404, nil},
		{"pending", 503, nil},
		{"unauthorized", 401, nil},
		{"redirect", 307, nil},
		{"wrong content", 200, func(g *domain.ManagedProjection, _ *domain.PolicyReceipt) { g.MCP.ManagedOnly = true }},
		{"missing limitations", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.MCPLimitations = nil }},
		{"wrong limitations", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) {
			r.MCPLimitations[0].Reason = "policy_disabled"
		}},
		{"wrong projected limits", 200, func(g *domain.ManagedProjection, _ *domain.PolicyReceipt) { g.MCPLimitations = nil }},
		{"foreign epoch", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.BootEpoch = "foreign" }},
		{"wrong sequence", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.ConfigSeq++ }},
		{"partial failure", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.Failures = []string{"failed"} }},
		{"retryable", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.Retryable = true }},
		{"not loaded", 200, func(_ *domain.ManagedProjection, r *domain.PolicyReceipt) { r.Loaded = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != managedProjectionEndpoint || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("wrong helper request")
					w.WriteHeader(403)
					return
				}
				if tc.status == 307 {
					w.Header().Set("Location", "/other")
				}
				w.WriteHeader(tc.status)
				g := *p
				receipt := t3Receipt(p)
				if tc.change != nil {
					tc.change(&g, receipt)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"projection": g, "receipt": receipt})
			}))
			defer server.Close()
			got, _, err := fetchManagedProjectionWithClient(context.Background(), NewT3LoopbackClient(10*time.Second), server.Listener.Addr().(*net.TCPAddr).Port, "fixture", p)
			if (err == nil && got != nil) != (tc.name == "matching") {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}

func testProjection(t *testing.T, runOpID string, seq int64) *domain.ManagedProjection {
	t.Helper()
	p := &domain.ManagedProjection{Version: domain.ManagedProjectionVersion, RunOpID: runOpID, ConfigSeq: seq, PolicyGeneration: 3, Providers: []domain.ProjectedProvider{}, MCP: domain.ProjectedMCP{Rules: []domain.ProjectedMCPRule{}}}
	digest, err := domain.ManagedProjectionDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	p.NormalizedDigest = digest
	return p
}

func TestManagedProjectionAtomicWriteAndLoadRejectsSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "projection.json")
	p := testProjection(t, "run-1", 1)
	if err := writeManagedProjectionFile(path, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadManagedProjectionFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NormalizedDigest != p.NormalizedDigest || loaded.RunOpID != p.RunOpID {
		t.Fatalf("loaded projection mismatch: %+v", loaded)
	}
	if mode := mustFileMode(t, path); mode.Perm() != 0o644 {
		t.Fatalf("projection mode = %o, want 644", mode.Perm())
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeManagedProjectionFile(link, p); err == nil {
		t.Fatal("expected symlink target to be rejected")
	}
}

func TestManagedProjectionStageRejectsSameSequenceConflict(t *testing.T) {
	t.Parallel()
	s, req := projectionServer(t)
	s.markProjectionPending(req.ManagedProjection, "failed")
	req.RunOpID = "run-2"
	req.ManagedProjection = testProjection(t, "run-2", 4)
	if err := s.validateProjectionRequest(req); err == nil {
		t.Fatal("expected same-sequence conflict")
	}
}

func TestManagedProjectionRejectsHotPrivilegeAndIdentityChanges(t *testing.T) {
	t.Parallel()
	s, req := projectionServer(t)
	s.Agent = &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath}
	s.RuntimeReady = func(context.Context) bool { return true }
	makeProvider := func(port string) domain.ProjectedProvider {
		return domain.ProjectedProvider{ProviderBinding: domain.ProviderBinding{InstanceID: "codex", Driver: "codex"}, Models: []domain.ProjectedModel{{Slug: "m1"}}, Environment: []domain.ManagedProviderEnvVar{{Name: "OPENAI_BASE_URL", Value: "http://127.0.0.1:" + port + "/m/responses/v1"}}}
	}
	req.ManagedProjection.Providers = []domain.ProjectedProvider{makeProvider("7447")}
	req.ManagedProjection.NormalizedDigest, _ = domain.ManagedProjectionDigest(req.ManagedProjection)
	if r := s.Handle(context.Background(), req); !r.OK {
		t.Fatal(r.Error)
	}
	for _, tc := range []struct {
		name   string
		seq    int64
		change func(*domain.ManagedProjection)
	}{
		{"same_sequence_different_proxy", 4, func(p *domain.ManagedProjection) { p.Providers[0] = makeProvider("7448") }},
		{"provider_removed", 5, func(p *domain.ManagedProjection) { p.Providers = nil }},
		{"model_removed", 5, func(p *domain.ManagedProjection) { p.Providers[0].Models = []domain.ProjectedModel{} }},
		{"managed_only", 5, func(p *domain.ManagedProjection) { p.MCP.ManagedOnly = true }},
		{"mcp_override", 5, func(p *domain.ManagedProjection) {
			p.MCP.Rules = []domain.ProjectedMCPRule{{Name: "tools", Source: "t3"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := req
			r.Op = OpSyncModels
			r.ConfigSeq = tc.seq
			r.ManagedProjection = testProjection(t, req.RunOpID, r.ConfigSeq)
			r.ManagedProjection.Providers = []domain.ProjectedProvider{makeProvider("7447")}
			tc.change(r.ManagedProjection)
			r.ManagedProjection.NormalizedDigest, _ = domain.ManagedProjectionDigest(r.ManagedProjection)
			if err := s.validateProjectionRequest(r); err == nil {
				t.Error("accepted change without a drain/restart")
			}
		})
	}
}

func mustFileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func TestManagedProjectionLimitationLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, req := projectionServer(t)
	a := &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: s.ManagedProjectionPath, reject: true}
	s.Agent = a
	s.RuntimeReady = func(context.Context) bool { return true }
	p := req.ManagedProjection
	p.MCP.Rules = []domain.ProjectedMCPRule{{Name: "tools", Source: "blocked"}}
	p.MCPLimitations = []domain.MCPLimitation{{Name: "tools", Reason: "tool_filter_unsupported"}}
	p.NormalizedDigest, _ = domain.ManagedProjectionDigest(p)
	if res := s.Handle(ctx, req); res.OK || res.PolicyReceipt == nil || res.PolicyReceipt.Loaded || !slices.Equal(res.PolicyReceipt.MCPLimitations, p.MCPLimitations) {
		t.Fatal("failed start lost limitation or acknowledged it")
	}
	a.reject = false
	for _, op := range []string{OpStartRuntime, OpStartRuntime, OpSyncModels} {
		req.Op = op
		if op == OpSyncModels {
			p.ConfigSeq++
			req.ConfigSeq = p.ConfigSeq
			p.NormalizedDigest, _ = domain.ManagedProjectionDigest(p)
		}
		res := s.Handle(ctx, req)
		if !res.OK || res.Warm != (req.AllowWarm && op == OpStartRuntime) || !projectionMatches(res.PolicyReceipt, p) {
			t.Fatalf("lost limitation on %s, warm=%t, error=%s", op, res.Warm, res.Error)
		}
		res.PolicyReceipt.MCPLimitations[0].Reason = "policy_disabled"
		if !projectionMatches(s.managedProjectionReceipt(), p) {
			t.Fatal("response mutation changed trusted receipt")
		}
		req.AllowWarm = true
	}
	changed := cloneManagedProjection(p)
	changed.MCPLimitations[0].Reason = "agent_unavailable"
	if !ManagedProjectionRequiresRestart(changed, p) {
		t.Fatal("limitation change skipped restart")
	}
}

func TestMergeSortedUniqueSortsAndDeduplicates(t *testing.T) {
	t.Parallel()
	if got := mergeSortedUnique(nil, nil); got != nil {
		t.Fatalf("empty merge = %v, want nil", got)
	}
	got := mergeSortedUnique(
		[]string{".codex/auth.json", "z", "b"},
		[]string{".claude/.credentials.json", "b", "a"},
	)
	want := []string{".claude/.credentials.json", ".codex/auth.json", "a", "b", "z"}
	if !slices.Equal(got, want) {
		t.Fatalf("mergeSortedUnique = %v, want %v", got, want)
	}
}

type failingProjectionAgent struct {
	*fakeAgent
	scrubErr   error
	filesErr   error
	secretsErr error
	syncErr    error
}

func (a *failingProjectionAgent) ScrubSubscriptions(ctx context.Context, dryRun bool, allowDrivers []string) ([]string, error) {
	if a.scrubErr != nil {
		return nil, a.scrubErr
	}
	return a.fakeAgent.ScrubSubscriptions(ctx, dryRun, allowDrivers)
}

func (a *failingProjectionAgent) WriteFiles(ctx context.Context, files []File) error {
	if a.filesErr != nil {
		return a.filesErr
	}
	return a.fakeAgent.WriteFiles(ctx, files)
}

func (a *failingProjectionAgent) WriteSecrets(ctx context.Context, files []SecretFile) error {
	if a.secretsErr != nil {
		return a.secretsErr
	}
	return a.fakeAgent.WriteSecrets(ctx, files)
}

func (a *failingProjectionAgent) SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	if a.syncErr != nil {
		return CapabilityReport{}, a.syncErr
	}
	return a.fakeAgent.SyncCapabilities(ctx, plan)
}

func TestOpStartRuntimeEarlyFailuresReturnPendingPolicyReceipt(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("boom")
	cases := []struct {
		name  string
		setup func(*Server, *Request, *failingProjectionAgent)
	}{
		{
			name:  "migrateSubscriptionState",
			setup: func(_ *Server, _ *Request, a *failingProjectionAgent) { a.scrubErr = sentinel },
		},
		{
			name:  "WriteFiles",
			setup: func(_ *Server, _ *Request, a *failingProjectionAgent) { a.filesErr = sentinel },
		},
		{
			name: "verifyDir secrets",
			setup: func(s *Server, req *Request, _ *failingProjectionAgent) {
				s.SecretsDir = t.TempDir()
				s.VerifyDir = func(string, uint32, uint32) error { return sentinel }
				req.Secrets = []SecretFile{{Name: "token", Content: "secret"}}
			},
		},
		{
			name:  "WriteSecrets",
			setup: func(_ *Server, _ *Request, a *failingProjectionAgent) { a.secretsErr = sentinel },
		},
		{
			name: "stageManagedPolicy",
			setup: func(s *Server, _ *Request, _ *failingProjectionAgent) {
				s.ManagedPolicyPath = t.TempDir()
			},
		},
		{
			name: "syncCapabilities non-apply error",
			setup: func(_ *Server, req *Request, a *failingProjectionAgent) {
				req.ManagedProjection = nil
				req.Capabilities = json.RawMessage(`{"revision":1}`)
				a.syncErr = sentinel
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, req := projectionServer(t)
			agent := &failingProjectionAgent{fakeAgent: &fakeAgent{}}
			s.Agent = agent
			tc.setup(s, &req, agent)
			res := s.Handle(context.Background(), req)
			if res.OK {
				t.Fatalf("expected failure for %s", tc.name)
			}
			if res.Timings == nil || res.Timings.TotalMS == nil {
				t.Fatalf("expected timings on failure response: %+v", res)
			}
			if tc.name == "syncCapabilities non-apply error" {
				if res.Error != "sync capabilities: "+sentinel.Error() {
					t.Fatalf("expected error %q, got %q", "sync capabilities: "+sentinel.Error(), res.Error)
				}
				return
			}
			if res.PolicyReceipt == nil || res.PolicyReceipt.Loaded || !res.PolicyReceipt.Retryable || !slices.Contains(res.PolicyReceipt.Failures, "start_failed") {
				t.Fatalf("expected pending start_failed PolicyReceipt, got %+v", res.PolicyReceipt)
			}
		})
	}
}
