package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeRuntime struct {
	env          map[string]string
	prelaunch    []File
	running      bool
	restarts     int
	runRestarts  int
	lastExitCode *int
	starts       int
	stops        int
}

func (f *fakeRuntime) Start(env map[string]string, prelaunch []File) error {
	f.env, f.prelaunch, f.running = env, prelaunch, true
	f.starts++
	return nil
}

func (f *fakeRuntime) Status() Status {
	var code *int
	if f.lastExitCode != nil {
		v := *f.lastExitCode
		code = &v
	}
	return Status{
		RuntimeRunning: f.running,
		Restarts:       f.restarts,
		RunRestarts:    f.runRestarts,
		LastExitCode:   code,
	}
}

func (f *fakeRuntime) Stop() {
	f.running = false
	f.stops++
}

type fakeAgent struct {
	files           []File
	nextRun         *time.Time
	secrets         []SecretFile
	plan            json.RawMessage
	plans           []json.RawMessage
	scopes          []string
	label           string
	revokedLabel    string
	syncErr         error
	removed         []string
	fileWrites      int
	secretWrites    int
	reloads         []int64
	reloadErr       error
	packed          []byte
	packErr         error
	unpacked        []byte
	subscriptions   []string
	scrubCalls      []bool
	scrubAllowed    [][]string
	scrubErr        error
	partialScrubbed []string
	writeErr        error
}

func (f *fakeAgent) PackVolumes(_ context.Context, w io.Writer, _ int) error {
	if _, err := w.Write(f.packed); err != nil {
		return err
	}
	return f.packErr
}

func (f *fakeAgent) UnpackVolumes(_ context.Context, r io.Reader, _ int) error {
	b, err := io.ReadAll(r)
	f.unpacked = b
	return err
}

func (f *fakeAgent) SignalProviderReload(_ context.Context, revision int64) error {
	f.reloads = append(f.reloads, revision)
	return f.reloadErr
}

func (f *fakeAgent) WriteSecrets(_ context.Context, s []SecretFile) error {
	f.secretWrites++
	f.secrets = s
	return nil
}

func (f *fakeAgent) SyncCapabilities(_ context.Context, plan json.RawMessage) (CapabilityReport, error) {
	f.plan = plan
	f.plans = append(f.plans, append(json.RawMessage(nil), plan...))
	return CapabilityReport{Warnings: []string{"skill x: skipped"}, Removed: f.removed}, f.syncErr
}

func (f *fakeAgent) WriteFiles(_ context.Context, files []File) error {
	f.fileWrites++
	f.files = files
	return f.writeErr
}

func (f *fakeAgent) IssuePairing(_ context.Context, scopes []string, label string) (*Pairing, error) {
	f.scopes, f.label = scopes, label
	return &Pairing{ID: "p1", Credential: "secret-cred", Scopes: scopes}, nil
}

func (f *fakeAgent) RevokeSessions(_ context.Context, label string) (int, error) {
	f.revokedLabel = label
	return 3, nil
}

func (f *fakeAgent) NextScheduledRun(context.Context) (*time.Time, error) { return f.nextRun, nil }

func (f *fakeAgent) ScrubSubscriptions(_ context.Context, dryRun bool, allowDrivers []string) ([]string, error) {
	f.scrubCalls = append(f.scrubCalls, dryRun)
	f.scrubAllowed = append(f.scrubAllowed, slices.Clone(allowDrivers))
	if f.scrubErr != nil && !dryRun {
		return f.partialScrubbed, f.scrubErr
	}
	found := f.subscriptions
	if !dryRun {
		f.subscriptions = nil
	}
	return found, nil
}

func (f *fakeAgent) InstallACP(_ context.Context, in []ACPInstall, _ map[string]string) []ACPInstallResult {
	out := make([]ACPInstallResult, 0, len(in))
	for _, a := range in {
		out = append(out, ACPInstallResult{Key: a.Key, Version: a.Version, OK: true})
	}
	return out
}

func (f *fakeAgent) InstallCLI(_ context.Context, in []ACPInstall, _ bool, _ map[string]string) []ACPInstallResult {
	out := make([]ACPInstallResult, 0, len(in))
	for _, a := range in {
		out = append(out, ACPInstallResult{Key: a.Key, Version: a.Version, OK: true})
	}
	return out
}

func (f *fakeAgent) ListCLIOverrides(_ context.Context) ([]string, error) {
	return nil, nil
}

func (f *fakeAgent) IssueSession(_ context.Context, scopes []string, ttl, label string) (string, error) {
	switch {
	case len(scopes) == 1 && scopes[0] == "orchestration:read":
		return "reader-token", nil
	case len(scopes) == 1 && scopes[0] == "environment:maintain" && ttl == "10m" && label == "opengent-drain":
		return "drain-token", nil
	}
	return "", errors.New("unexpected session scopes")
}

func TestValidateEnv(t *testing.T) {
	if err := ValidateEnv(map[string]string{"OPENAI_API_KEY": "sk", "ANTHROPIC_BASE_URL": "https://x"}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"LD_PRELOAD", "PATH", "HOME", "NODE_OPTIONS", "T3CODE_HOME", "lower", "1BAD", "DYLD_INSERT_LIBRARIES"} {
		if ValidateEnv(map[string]string{k: "x"}) == nil {
			t.Errorf("%s must be rejected", k)
		}
	}
	if ValidateEnv(map[string]string{"OK": "a\x00b"}) == nil {
		t.Error("NUL in value must be rejected")
	}
}

func TestValidateFiles(t *testing.T) {
	ok := []File{{Path: ".codex/config.toml", Content: "x"}, {Path: ".t3/settings.json", Mode: 0o600}}
	if err := ValidateFiles(ok); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/etc/passwd", "../x", "a/../../x", "", ".", ".."} {
		if ValidateFiles([]File{{Path: p}}) == nil {
			t.Errorf("%q must be rejected", p)
		}
	}
	if ValidateFiles([]File{{Path: "x", Mode: 0o4755}}) == nil {
		t.Error("setuid mode must be rejected")
	}
}

func TestStartRuntimeMigratesSubscriptionState(t *testing.T) {
	ctx := context.Background()
	rt, ag := &fakeRuntime{running: true}, &fakeAgent{subscriptions: []string{".t3/userdata/secrets/provider-auth-x.bin"}}
	s := &Server{Runtime: rt, Agent: ag, Logger: quiet}
	if r := s.Handle(ctx, Request{Op: OpStartRuntime, Files: []File{{Path: ".codex/config.toml"}}}); !r.OK {
		t.Fatalf("start: %+v", r)
	}
	if !slices.Equal(ag.scrubCalls, []bool{true, false}) || rt.stops != 1 || rt.starts != 1 || ag.fileWrites != 1 || len(ag.subscriptions) != 0 {
		t.Fatalf("migration: scrub %v stops %d starts %d writes %d", ag.scrubCalls, rt.stops, rt.starts, ag.fileWrites)
	}
	for range 2 {
		if r := s.Handle(ctx, Request{Op: OpStartRuntime}); !r.OK {
			t.Fatalf("restart: %+v", r)
		}
	}
	if rt.stops != 1 || rt.starts != 3 || len(ag.scrubCalls) != 4 {
		t.Fatalf("repeated apply must not stop the runtime: stops %d starts %d scrub %v", rt.stops, rt.starts, ag.scrubCalls)
	}

	rt, ag = &fakeRuntime{running: true}, &fakeAgent{subscriptions: []string{".codex/auth.json"}, scrubErr: errors.New("permission denied")}
	s = &Server{Runtime: rt, Agent: ag, Logger: quiet}
	if r := s.Handle(ctx, Request{Op: OpStartRuntime}); r.OK || !strings.Contains(r.Error, "remove personal subscription credentials") {
		t.Fatalf("failed migration: %+v", r)
	}
	if rt.running || rt.starts != 0 || ag.fileWrites != 0 {
		t.Fatalf("the runtime must stay stopped: running %v starts %d writes %d", rt.running, rt.starts, ag.fileWrites)
	}
}

func TestHandle(t *testing.T) {
	rt, ag := &fakeRuntime{}, &fakeAgent{}
	s := &Server{Runtime: rt, Agent: ag, Logger: quiet}
	ctx := context.Background()

	r := s.Handle(ctx, Request{Op: OpStartRuntime, Env: map[string]string{"OPENAI_API_KEY": "sk"}, Files: []File{{Path: ".codex/config.toml"}}})
	if !r.OK || rt.env["OPENAI_API_KEY"] != "sk" || len(ag.files) != 1 {
		t.Fatalf("start: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: OpStartRuntime, Env: map[string]string{"LD_PRELOAD": "/x.so"}}); r.OK {
		t.Fatal("dangerous env must be rejected")
	}
	if r := s.Handle(ctx, Request{Op: OpStartRuntime, Secrets: []SecretFile{{Name: "gh-token", Content: "x"}}}); !r.OK || len(ag.secrets) != 1 {
		t.Fatalf("secrets: %+v", r)
	}
	starts := rt.starts
	r = s.Handle(ctx, Request{Op: OpStartRuntime, Capabilities: json.RawMessage(`{"skills":[]}`)})
	if !r.OK || len(r.Warnings) != 1 || string(ag.plan) != `{"skills":[]}` {
		t.Fatalf("start with capabilities: %+v", r)
	}
	r = s.Handle(ctx, Request{Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"mcp":[]}`)})
	if !r.OK || string(ag.plan) != `{"mcp":[]}` || rt.starts != starts+1 {
		t.Fatalf("sync must not restart the runtime: %+v starts=%d", r, rt.starts)
	}
	if r := s.Handle(ctx, Request{Op: OpSyncCapabilities}); r.OK {
		t.Fatal("sync without a plan must fail")
	}
	for _, name := range []string{"../escape", "a/b", "", ".hidden"} {
		if r := s.Handle(ctx, Request{Op: OpStartRuntime, Secrets: []SecretFile{{Name: name, Content: "x"}}}); r.OK {
			t.Fatalf("secret file name %q must be rejected", name)
		}
	}
	r = s.Handle(ctx, Request{Op: OpIssuePairing})
	if !r.OK || r.Pairing.Credential != "secret-cred" || len(ag.scopes) != 12 {
		t.Fatalf("pairing: %+v scopes=%v", r, ag.scopes)
	}
	for _, sc := range ag.scopes {
		if strings.HasPrefix(sc, "access:") || strings.HasPrefix(sc, "relay:") {
			t.Fatalf("member scopes must not include %s", sc)
		}
	}
	if ag.label != "opengent" {
		t.Fatalf("member pairing label = %q", ag.label)
	}
	const label = "opengent-break-glass-bkg_01m5abcdefghjkmnpqrstvwxyz"
	r = s.Handle(ctx, Request{Op: OpIssuePairing, Scopes: []string{"orchestration:read", "filesystem:read"}, Label: label})
	if !r.OK || ag.label != label || len(ag.scopes) != 2 || ag.scopes[1] != "filesystem:read" {
		t.Fatalf("break-glass pairing: %+v scopes=%v label=%q", r, ag.scopes, ag.label)
	}
	for _, bad := range []Request{
		{Op: OpIssuePairing, Scopes: []string{"orchestration:operate"}, Label: label},
		{Op: OpIssuePairing, Scopes: []string{"orchestration:read"}, Label: "opengent"},
		{Op: OpIssuePairing, Label: label},
		{Op: OpRevokeSessions, Label: "opengent"},
	} {
		if r := s.Handle(ctx, bad); r.OK {
			t.Fatalf("request %+v must be rejected", bad)
		}
	}
	if r := s.Handle(ctx, Request{Op: OpRevokeSessions, Label: label}); !r.OK || ag.revokedLabel != label {
		t.Fatalf("labeled revoke: %+v %q", r, ag.revokedLabel)
	}
	if r := s.Handle(ctx, Request{Op: OpRevokeSessions}); !r.OK || r.Revoked != 3 {
		t.Fatalf("revoke: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: OpIssueReaderSession}); !r.OK || r.Token != "reader-token" {
		t.Fatalf("reader session: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: OpStatus}); !r.OK || !r.Status.RuntimeRunning || r.Status.RestoreProtocol != RestoreProtocolStagedV1 {
		t.Fatalf("status: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: "exec"}); r.OK {
		t.Fatal("unknown operations must be rejected")
	}
}

type blockingRuntime struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingRuntime) Start(map[string]string, []File) error {
	r.once.Do(func() { close(r.started) })
	<-r.release
	return nil
}

func (*blockingRuntime) Status() Status { return Status{} }

func (*blockingRuntime) Stop() {}

type observingAgent struct {
	fakeAgent
	syncStarted chan struct{}
	once        sync.Once
}

func (a *observingAgent) SyncCapabilities(_ context.Context, plan json.RawMessage) (CapabilityReport, error) {
	a.once.Do(func() { close(a.syncStarted) })
	a.plan = plan
	return CapabilityReport{}, nil
}

func TestHandleSerializesRuntimeConfigurationAndCapabilitySync(t *testing.T) {
	runtime := &blockingRuntime{started: make(chan struct{}), release: make(chan struct{})}
	agent := &observingAgent{syncStarted: make(chan struct{})}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	startDone := make(chan Response, 1)
	go func() {
		startDone <- server.Handle(context.Background(), Request{Op: OpStartRuntime})
	}()
	<-runtime.started

	syncDone := make(chan Response, 1)
	go func() {
		syncDone <- server.Handle(context.Background(), Request{
			Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"skills":[]}`),
		})
	}()
	select {
	case <-agent.syncStarted:
		t.Fatal("capability sync entered while runtime configuration was still in progress")
	case <-time.After(100 * time.Millisecond):
	}

	close(runtime.release)
	if response := <-startDone; !response.OK {
		t.Fatalf("start runtime: %+v", response)
	}
	select {
	case <-agent.syncStarted:
	case <-time.After(time.Second):
		t.Fatal("capability sync did not proceed after runtime configuration completed")
	}
	if response := <-syncDone; !response.OK {
		t.Fatalf("sync capabilities: %+v", response)
	}
}

func TestHandleSkipsStaleCapabilityRevisions(t *testing.T) {
	runtime, agent := &fakeRuntime{}, &fakeAgent{}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	apply := func(op string, plan json.RawMessage) {
		t.Helper()
		response := server.Handle(context.Background(), Request{Op: op, Capabilities: plan})
		if !response.OK {
			t.Fatalf("apply %s %s: %+v", op, plan, response)
		}
	}

	apply(OpSyncCapabilities, json.RawMessage(`{"skills":[]}`))
	apply(OpSyncCapabilities, json.RawMessage(`{"revision":2,"skills":[{"tag":"new"}]}`))
	apply(OpSyncCapabilities, json.RawMessage(`{"revision":1,"skills":[{"tag":"old"}]}`))
	apply(OpSyncCapabilities, json.RawMessage(`{"skills":[{"tag":"legacy"}]}`))
	if got := len(agent.plans); got != 2 {
		t.Fatalf("stale and legacy plans must be skipped after revision 2, sync calls=%d", got)
	}

	apply(OpSyncCapabilities, json.RawMessage(`{"revision":2,"skills":[{"tag":"retry"}]}`))
	if got := len(agent.plans); got != 3 {
		t.Fatalf("the current revision must remain retryable, sync calls=%d", got)
	}
	starts := runtime.starts
	response := server.Handle(context.Background(), Request{
		Op: OpStartRuntime, Capabilities: json.RawMessage(`{"revision":1,"skills":[{"tag":"old-start"}]}`),
	})
	if !response.OK || !response.Stale {
		t.Fatalf("a stale start plan must return a stale response: %+v", response)
	}
	if got := len(agent.plans); got != 3 {
		t.Fatalf("a stale start plan must not overwrite current capabilities, sync calls=%d", got)
	}
	if runtime.starts != starts {
		t.Fatalf("a stale complete config must not restart the runtime, starts=%d", runtime.starts)
	}
}

func TestStaleStartRuntimeDoesNotMutateInstance(t *testing.T) {
	runtime, agent := &fakeRuntime{}, &fakeAgent{}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	initial := Request{
		Op:           OpStartRuntime,
		Env:          map[string]string{"MODEL": "current"},
		Files:        []File{{Path: ".codex/config.toml", Content: "current"}},
		Secrets:      []SecretFile{{Name: "token", Content: "current"}},
		Capabilities: json.RawMessage(`{"revision":10,"skills":[]}`),
	}
	if response := server.Handle(context.Background(), initial); !response.OK || response.Stale {
		t.Fatalf("initial config: %+v", response)
	}
	if response := server.Handle(context.Background(), Request{
		Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"revision":11,"skills":[]}`),
	}); !response.OK || response.Stale {
		t.Fatalf("new capability sync: %+v", response)
	}

	stale := Request{
		Op:           OpStartRuntime,
		Env:          map[string]string{"MODEL": "stale"},
		Files:        []File{{Path: ".codex/config.toml", Content: "stale"}},
		Secrets:      []SecretFile{{Name: "token", Content: "stale"}},
		Capabilities: json.RawMessage(`{"revision":10,"skills":[]}`),
	}
	response := server.Handle(context.Background(), stale)
	if !response.OK || !response.Stale {
		t.Fatalf("stale complete config: %+v", response)
	}
	if agent.fileWrites != 1 || agent.secretWrites != 1 || len(agent.plans) != 2 || runtime.starts != 1 {
		t.Fatalf("stale config mutated the instance: file_writes=%d secret_writes=%d plans=%d starts=%d",
			agent.fileWrites, agent.secretWrites, len(agent.plans), runtime.starts)
	}
	if runtime.env["MODEL"] != "current" || agent.files[0].Content != "current" || agent.secrets[0].Content != "current" {
		t.Fatalf("stale values replaced current state: env=%v files=%v secrets=%v", runtime.env, agent.files, agent.secrets)
	}
}

func TestFailedCapabilityPlanRejectsOlderRevisionsAndAllowsRetry(t *testing.T) {
	runtime := &fakeRuntime{}
	agent := &fakeAgent{syncErr: errors.New("install failed")}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	response := server.Handle(context.Background(), Request{
		Op: OpStartRuntime, Capabilities: json.RawMessage(`{"revision":4,"skills":[]}`),
	})
	if response.OK || runtime.starts != 0 {
		t.Fatalf("an unclassified sync failure must block startup: response=%+v starts=%d", response, runtime.starts)
	}

	agent.syncErr = nil
	response = server.Handle(context.Background(), Request{
		Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"revision":3,"skills":[]}`),
	})
	if !response.OK || len(agent.plans) != 1 {
		t.Fatalf("revision 3 must be skipped after revision 4 was accepted: response=%+v plans=%d", response, len(agent.plans))
	}
	response = server.Handle(context.Background(), Request{
		Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"skills":[]}`),
	})
	if !response.OK || len(agent.plans) != 1 {
		t.Fatalf("a legacy plan must be skipped after revision 4 was accepted: response=%+v plans=%d", response, len(agent.plans))
	}
	response = server.Handle(context.Background(), Request{
		Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"revision":4,"skills":[]}`),
	})
	if !response.OK || len(agent.plans) != 2 {
		t.Fatalf("revision 4 must remain retryable after failure: response=%+v plans=%d", response, len(agent.plans))
	}
}

func TestCapabilityApplyFailureDoesNotBlockRuntimeStartup(t *testing.T) {
	runtime := &fakeRuntime{}
	agent := &fakeAgent{syncErr: &CapabilityApplyError{Failures: []string{"plugin install failed"}}}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	plan := json.RawMessage(`{"revision":4,"plugins":[]}`)

	response := server.Handle(context.Background(), Request{Op: OpStartRuntime, Capabilities: plan})
	if !response.OK || runtime.starts != 1 || len(response.Warnings) != 2 || !strings.Contains(response.Warnings[1], "plugin install failed") {
		t.Fatalf("adapter failure must be visible without blocking runtime startup: response=%+v starts=%d", response, runtime.starts)
	}
	response = server.Handle(context.Background(), Request{Op: OpSyncCapabilities, Capabilities: plan})
	if response.OK || len(agent.plans) != 2 {
		t.Fatalf("hot sync failure must remain retryable: response=%+v plans=%d", response, len(agent.plans))
	}
	agent.syncErr = nil
	response = server.Handle(context.Background(), Request{Op: OpSyncCapabilities, Capabilities: plan})
	if !response.OK || len(agent.plans) != 3 {
		t.Fatalf("the same revision must recover after retry: response=%+v plans=%d", response, len(agent.plans))
	}
}

func TestSyncCapabilitiesSignalsProviderReload(t *testing.T) {
	ctx := context.Background()
	runtime, agent := &fakeRuntime{}, &fakeAgent{}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	sync := func(plan string) Response {
		t.Helper()
		return server.Handle(ctx, Request{Op: OpSyncCapabilities, Capabilities: json.RawMessage(plan)})
	}

	if r := server.Handle(ctx, Request{Op: OpStartRuntime, Capabilities: json.RawMessage(`{"revision":1,"skills":[]}`)}); !r.OK {
		t.Fatalf("start: %+v", r)
	}
	if r := sync(`{"revision":2,"skills":[]}`); !r.OK || len(agent.reloads) != 0 {
		t.Fatalf("an unchanged plan must not signal a reload: %+v reloads=%v", r, agent.reloads)
	}

	r := sync(`{"revision":3,"skills":[{"tag":"a"}]}`)
	if !r.OK || len(r.Warnings) != 1 || !slices.Equal(agent.reloads, []int64{3}) {
		t.Fatalf("a changed plan must signal a reload once: %+v reloads=%v", r, agent.reloads)
	}
	if r := sync(`{"skills":[{"tag":"a"}],"revision":4}`); !r.OK || len(agent.reloads) != 1 {
		t.Fatalf("the same content under a new revision must not signal again: %+v reloads=%v", r, agent.reloads)
	}

	if r := sync(`{"revision":1,"skills":[{"tag":"old"}]}`); !r.OK || !r.Stale || len(agent.reloads) != 1 {
		t.Fatalf("a stale plan must not signal a reload: %+v reloads=%v", r, agent.reloads)
	}

	agent.reloadErr = errors.New("write-files: permission denied")
	r = sync(`{"revision":5,"skills":[{"tag":"b"}]}`)
	if !r.OK || len(r.Warnings) != 2 || !strings.Contains(r.Warnings[1], "reload was not signalled") {
		t.Fatalf("a failed reload signal must be a warning: %+v", r)
	}
	agent.reloadErr = nil
	if r := sync(`{"revision":6,"skills":[{"tag":"b"}]}`); !r.OK || !slices.Equal(agent.reloads, []int64{3, 5, 6}) {
		t.Fatalf("a failed signal must be retried by the next sync: %+v reloads=%v", r, agent.reloads)
	}

	agent.syncErr = &CapabilityApplyError{Failures: []string{"plugin install failed"}}
	if r := sync(`{"revision":7,"plugins":[{"name":"p"}]}`); r.OK {
		t.Fatalf("adapter failure must fail the sync: %+v", r)
	}
	agent.syncErr = nil
	if r := sync(`{"revision":7,"plugins":[{"name":"p"}]}`); !r.OK || !slices.Equal(agent.reloads, []int64{3, 5, 6, 7, 7}) {
		t.Fatalf("partially applied plans must signal before and after the retry: %+v reloads=%v", r, agent.reloads)
	}

	agent.syncErr = errors.New("decode plan")
	if r := sync(`{"revision":8,"skills":[]}`); r.OK || len(agent.reloads) != 5 {
		t.Fatalf("a failed sync must not signal a reload: %+v reloads=%v", r, agent.reloads)
	}
}

func TestPeerUIDIsEnforced(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lis.Close() }()
	s := &Server{
		Runtime: &fakeRuntime{}, Agent: &fakeAgent{}, Logger: quiet, AllowedUID: 10002,
		PeerUID: func(net.Conn) (uint32, error) { return 10001, nil },
	}
	go func() { _ = s.Serve(lis) }()
	conn, err := net.Dial("tcp", lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte(`{"op":"issue_pairing"}` + "\n"))
	b, _ := io.ReadAll(conn)
	if !strings.Contains(string(b), "forbidden") || strings.Contains(string(b), "secret-cred") {
		t.Fatalf("a non-runtime peer must be rejected, got %s", b)
	}
}

func TestDropSecretLine(t *testing.T) {
	if !dropSecretLine("Token: abc") || !dropSecretLine("Pairing URL: http://x/pair#token=y") || dropSecretLine("Listening on 127.0.0.1:3773") {
		t.Fatal("secret filter")
	}
}

func TestWriteSecrets(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "stale"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(files string) error { return writeSecretsVerified(strings.NewReader(files), dir, nil) }
	if err := write(`[{"name":"gh-token","content":"ghp_x"},{"name":"id_ed25519","content":"KEY"}]`); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("stale secret must be removed: %v", entries)
	}
	fi, err := os.Stat(filepath.Join(dir, "gh-token"))
	if err != nil || fi.Mode().Perm() != 0o400 {
		t.Fatalf("secret file mode: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "id_ed25519")); string(b) != "KEY" { //nolint:gosec // 测试临时目录
		t.Fatalf("content: %q", b)
	}
	if err := write(`[{"name":"gh-token","content":"ghp_y"}]`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "gh-token")); string(b) != "ghp_y" { //nolint:gosec // 测试临时目录
		t.Fatalf("rotated content: %q", b)
	}
	missing := filepath.Join(dir, "missing")
	if err := writeSecretsVerified(strings.NewReader(`[]`), missing, nil); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsVerified(strings.NewReader(`[{"name":"a","content":"x"}]`), missing, nil); err == nil {
		t.Fatal("writing secrets without the tmpfs must fail")
	}
}

func TestIssueDrainSession(t *testing.T) {
	s := &Server{Runtime: &fakeRuntime{}, Agent: &fakeAgent{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r := s.Handle(context.Background(), Request{Op: OpIssueDrainSession})
	if !r.OK || r.Token != "drain-token" {
		t.Fatalf("drain session: %+v", r)
	}
}

func TestManagedOnlyCleanupReloadsUnchangedPlan(t *testing.T) {
	agent := &fakeAgent{}
	server := &Server{Runtime: &fakeRuntime{}, Agent: agent, Logger: quiet}
	request := Request{Op: OpSyncCapabilities, Capabilities: json.RawMessage(`{"revision":7,"managed_only":true}`)}
	if response := server.Handle(context.Background(), request); !response.OK {
		t.Fatal(response.Error)
	}
	if response := server.Handle(context.Background(), request); !response.OK || len(agent.reloads) != 1 {
		t.Fatalf("unchanged plan without cleanup must not reload: %+v %v", response, agent.reloads)
	}
	agent.removed = []string{"codex mcp personal"}
	response := server.Handle(context.Background(), request)
	if !response.OK || !slices.Equal(response.Removed, agent.removed) || len(agent.reloads) != 2 {
		t.Fatalf("new personal entry removed under unchanged plan must reload: %+v %v", response, agent.reloads)
	}
	agent.syncErr = &CapabilityApplyError{Failures: []string{"plugin install failed"}}
	response = server.Handle(context.Background(), request)
	if response.OK || !slices.Equal(response.Removed, agent.removed) {
		t.Fatalf("partial failure lost removal report: %+v", response)
	}
}

func (*fakeAgent) SelfCheck(context.Context) ([]Check, error) {
	return []Check{{Name: "t3", Status: "pass", Detail: "1.0.0"}}, nil
}

func TestNextScheduledRun(t *testing.T) {
	at := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	ag := &fakeAgent{nextRun: &at}
	s := &Server{Agent: ag, Runtime: &fakeRuntime{}, Logger: quiet}
	if r := s.Handle(context.Background(), Request{Op: OpNextScheduledRun}); !r.OK || r.NextScheduledRun == nil || !r.NextScheduledRun.Equal(at) {
		t.Fatalf("next scheduled run: %+v", r)
	}
	ag.nextRun = nil
	if r := s.Handle(context.Background(), Request{Op: OpNextScheduledRun}); !r.OK || r.NextScheduledRun != nil {
		t.Fatalf("no scheduled tasks: %+v", r)
	}
	for in, want := range map[string]string{
		"2026-10-21T09:00:00.000Z\n": "2026-10-21T09:00:00Z",
		"2026-10-21T17:00:00+08:00":  "2026-10-21T09:00:00Z",
		"":                           "",
	} {
		got, err := parseNextRun(in)
		if err != nil || (got == nil) != (want == "") || (got != nil && got.Format(time.RFC3339) != want) {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	if _, err := parseNextRun("soon"); err == nil {
		t.Error("garbage must fail")
	}
}

func TestSyncModelsWritesOnlyProviderInstances(t *testing.T) {
	ctx := context.Background()
	rt, ag := &fakeRuntime{running: true}, &fakeAgent{}
	s := &Server{Runtime: rt, Agent: ag, Logger: quiet}
	patch := File{
		Path: T3SettingsFile, MergeJSON: true, Mode: 0o600,
		Content:    `{"providerInstances":{"codex":{"driver":"codex","config":{"customModels":["gw-b"]}}}}`,
		ModelLists: map[string][]string{"codex": {"gw-b"}},
	}
	if r := s.Handle(ctx, Request{Op: OpSyncModels, Files: []File{patch}}); !r.OK || ag.fileWrites != 1 {
		t.Fatalf("sync models: %+v writes=%d", r, ag.fileWrites)
	}
	if rt.starts != 0 || rt.stops != 0 || len(ag.reloads) != 0 {
		t.Fatalf("sync models must not restart T3 or recycle sessions: starts=%d stops=%d reloads=%v", rt.starts, rt.stops, ag.reloads)
	}
	other := patch
	other.Content = `{"providerInstances":{},"defaultModelSelection":{"instanceId":"codex","model":"x"}}`
	notMerged := patch
	notMerged.MergeJSON, notMerged.ModelLists = false, nil
	elsewhere := patch
	elsewhere.Path = ".codex/config.toml"
	for name, files := range map[string][]File{
		"other settings":  {other},
		"whole file":      {notMerged},
		"other file":      {elsewhere},
		"two files":       {patch, patch},
		"no file":         nil,
		"not json object": {{Path: T3SettingsFile, MergeJSON: true, Content: `[]`}},
	} {
		if r := s.Handle(ctx, Request{Op: OpSyncModels, Files: files}); r.OK {
			t.Fatalf("%s must be rejected", name)
		}
	}
	if ag.fileWrites != 1 {
		t.Fatalf("rejected requests must not write: %d", ag.fileWrites)
	}
}

func TestStartRuntimePassesEnvironmentIDAsPrelaunch(t *testing.T) {
	runtime, agent := &fakeRuntime{}, &fakeAgent{}
	server := &Server{Runtime: runtime, Agent: agent, Logger: quiet}
	envFile := File{Path: EnvironmentIDFilePath, Content: "id-2\n", Mode: 0o600}
	response := server.Handle(context.Background(), Request{Op: OpStartRuntime, Files: []File{
		{Path: EnvironmentIDFilePath, Content: "id-1\n", Mode: 0o600},
		{Path: ".t3/userdata/settings.json", Content: "{}", MergeJSON: true},
		envFile,
	}})
	if !response.OK {
		t.Fatalf("start runtime: %+v", response)
	}
	if len(runtime.prelaunch) != 1 || runtime.prelaunch[0].Content != envFile.Content {
		t.Fatalf("prelaunch = %+v", runtime.prelaunch)
	}
	if response := server.Handle(context.Background(), Request{Op: OpStartRuntime}); !response.OK || runtime.prelaunch != nil {
		t.Fatalf("without the file: %+v prelaunch=%+v", response, runtime.prelaunch)
	}
}

func TestPersonalLoginStartLenientAndOpSyncPersonalLogin(t *testing.T) {
	rt, ag := &fakeRuntime{}, &fakeAgent{}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet}

	if drivers, ready := srv.PersonalLoginDrivers(); ready || len(drivers) != 0 {
		t.Fatalf("before start: PersonalLoginDrivers() = (%v, %v), want (nil, false)", drivers, ready)
	}

	resp := srv.Handle(context.Background(), Request{
		Op:                   OpStartRuntime,
		PersonalLoginDrivers: []string{"futureDriver2027", domain.ProviderDriverACPRegistry, domain.ProviderDriverAntigravity, domain.ProviderDriverClaudeAgent},
	})
	if !resp.OK {
		t.Fatalf("OpStartRuntime with unknown future driver should succeed leniently, got %+v", resp)
	}
	wantStart := []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverAntigravity}
	gotDrivers, ready := srv.PersonalLoginDrivers()
	if !ready || !slices.Equal(gotDrivers, wantStart) {
		t.Fatalf("after start: PersonalLoginDrivers() = (%v, %v), want (%v, true)", gotDrivers, ready, wantStart)
	}
	if len(ag.scrubAllowed) == 0 || !slices.Equal(ag.scrubAllowed[len(ag.scrubAllowed)-1], wantStart) {
		t.Fatalf("migrateSubscriptionState allowlist = %v, want %v", ag.scrubAllowed, wantStart)
	}

	ag.subscriptions = []string{".claude/.credentials.json"}
	syncResp := srv.Handle(context.Background(), Request{
		Op:                   OpSyncPersonalLogin,
		PersonalLoginDrivers: []string{domain.ProviderDriverAntigravity},
	})
	if !syncResp.OK {
		t.Fatalf("OpSyncPersonalLogin failed: %+v", syncResp)
	}
	if !slices.Equal(syncResp.ScrubbedSubscriptions, []string{".claude/.credentials.json"}) {
		t.Fatalf("OpSyncPersonalLogin ScrubbedSubscriptions = %v, want [.claude/.credentials.json]", syncResp.ScrubbedSubscriptions)
	}
	gotAfterSync, ready := srv.PersonalLoginDrivers()
	wantTightened := []string{domain.ProviderDriverAntigravity}
	if !ready || !slices.Equal(gotAfterSync, wantTightened) {
		t.Fatalf("after OpSyncPersonalLogin: PersonalLoginDrivers() = (%v, %v), want (%v, true)", gotAfterSync, ready, wantTightened)
	}
	if len(ag.subscriptions) != 0 {
		t.Fatalf("expected revoked credentials to be scrubbed immediately, remaining: %v", ag.subscriptions)
	}
	if rt.stops == 0 {
		t.Fatalf("expected runtime to be stopped when revoked credentials were found during OpSyncPersonalLogin")
	}

	ag.subscriptions = []string{".codex/auth.json"}
	ag.writeErr = errors.New("disk full")
	startFailResp := srv.Handle(context.Background(), Request{
		Op:                   OpStartRuntime,
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		PersonalLoginDrivers: []string{},
	})
	if startFailResp.OK {
		t.Fatalf("expected OpStartRuntime to fail on WriteFiles error")
	}
	if !slices.Equal(startFailResp.ScrubbedSubscriptions, []string{".codex/auth.json"}) {
		t.Fatalf("OpStartRuntime partial failure ScrubbedSubscriptions = %v, want [.codex/auth.json]", startFailResp.ScrubbedSubscriptions)
	}

	ag.writeErr = nil
	ag.subscriptions = []string{".claude/.credentials.json", ".codex/auth.json"}
	ag.partialScrubbed = []string{".claude/.credentials.json", ".t3/userdata/providers/codex/secret-profile/shadow/auth.json", "../bad"}
	ag.scrubErr = errors.New("permission denied")
	wantPartial := []string{".claude/.credentials.json", ".t3/userdata/providers/codex/*/shadow/auth.json"}

	partialStart := srv.Handle(context.Background(), Request{
		Op:                   OpStartRuntime,
		Env:                  map[string]string{"T3CODE_OPENGENT_MODEL_GATEWAY": "1"},
		PersonalLoginDrivers: []string{},
	})
	if partialStart.OK {
		t.Fatal("expected OpStartRuntime to fail on partial scrub error")
	}
	if !slices.Equal(partialStart.ScrubbedSubscriptions, wantPartial) {
		t.Fatalf("OpStartRuntime partial scrub error ScrubbedSubscriptions = %v, want %v", partialStart.ScrubbedSubscriptions, wantPartial)
	}

	partialSync := srv.Handle(context.Background(), Request{
		Op:                   OpSyncPersonalLogin,
		PersonalLoginDrivers: []string{},
	})
	if partialSync.OK {
		t.Fatal("expected OpSyncPersonalLogin to fail on partial scrub error")
	}
	if !slices.Equal(partialSync.ScrubbedSubscriptions, wantPartial) {
		t.Fatalf("OpSyncPersonalLogin partial scrub error ScrubbedSubscriptions = %v, want %v", partialSync.ScrubbedSubscriptions, wantPartial)
	}
}

func TestStartRuntimeWarmResumeAndInvalidation(t *testing.T) {
	rt, ag := &fakeRuntime{}, &fakeAgent{}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet}
	ctx := context.Background()

	baseReq := func(runOpID string, rev int64, nonce string, allowWarm bool) Request {
		return Request{
			Op:                   OpStartRuntime,
			RunOpID:              runOpID,
			AllowWarm:            allowWarm,
			Env:                  map[string]string{"FOO": "bar"},
			Files:                []File{{Path: ".t3/userdata/environment-id", Content: "env-1", Mode: 0o600}},
			Secrets:              []SecretFile{{Name: "API_TOKEN", Content: "s3cr3t"}},
			Capabilities:         json.RawMessage(`{"revision":` + strconv.FormatInt(rev, 10) + `,"skills":[]}`),
			CapabilityBaseline:   json.RawMessage(`{"nonce":"` + nonce + `"}`),
			PersonalLoginDrivers: []string{domain.ProviderDriverClaudeAgent},
		}
	}

	r1 := srv.Handle(ctx, baseReq("op_1", 1, "n1", false))
	if !r1.OK || r1.Warm || rt.starts != 1 {
		t.Fatalf("cold start: resp=%+v starts=%d", r1, rt.starts)
	}

	filesBefore := len(ag.files)
	r2 := srv.Handle(ctx, baseReq("op_2", 2, "n2", true))
	if !r2.OK || !r2.Warm || rt.starts != 1 {
		t.Fatalf("warm resume should skip Runtime.Start: resp=%+v starts=%d", r2, rt.starts)
	}
	if len(ag.files) != filesBefore {
		t.Fatalf("warm resume should skip rewriting unchanged files")
	}
	if st := srv.Handle(ctx, Request{Op: OpStatus}); !st.OK || st.Status.RunOpID != "op_2" {
		t.Fatalf("warm resume did not update drain run_op_id: %+v", st)
	}
	if bl := srv.Handle(ctx, Request{Op: OpCapabilityBaseline}); !bl.OK || string(bl.CapabilityBaseline) != `{"nonce":"n2"}` {
		t.Fatalf("warm resume did not update capability baseline: %+v", bl)
	}

	rotated := baseReq("op_3", 3, "n3", true)
	rotated.Secrets = []SecretFile{{Name: "API_TOKEN", Content: "rotated-s3cr3t"}}
	r3 := srv.Handle(ctx, rotated)
	if !r3.OK || r3.Warm || rt.starts != 2 {
		t.Fatalf("secret rotation must restart runtime: resp=%+v starts=%d", r3, rt.starts)
	}

	r4 := srv.Handle(ctx, rotated)
	if !r4.OK || !r4.Warm || rt.starts != 2 {
		t.Fatalf("matching rotated digest should warm-resume: resp=%+v starts=%d", r4, rt.starts)
	}
	cold := rotated
	cold.RunOpID = "op_5"
	cold.AllowWarm = false
	r5 := srv.Handle(ctx, cold)
	if !r5.OK || r5.Warm || rt.starts != 3 {
		t.Fatalf("AllowWarm=false must restart runtime: resp=%+v starts=%d", r5, rt.starts)
	}
}

func TestStartRuntimeWarmAuditReceiptCacheByRunOpID(t *testing.T) {
	rt := &fakeRuntime{}
	ag := &fakeAgent{
		removed:       []string{"codex mcp personal"},
		subscriptions: []string{".codex/auth.json"},
	}
	srv := &Server{Runtime: rt, Agent: ag, Logger: quiet}
	ctx := context.Background()

	mkReq := func(runOpID string, allowWarm bool) Request {
		return Request{
			Op:           OpStartRuntime,
			RunOpID:      runOpID,
			AllowWarm:    allowWarm,
			Env:          map[string]string{"FOO": "bar"},
			Files:        []File{{Path: EnvironmentIDFilePath, Content: "env-1", Mode: 0o600}},
			Capabilities: json.RawMessage(`{"revision":1,"managed_only":true}`),
		}
	}

	r1 := srv.Handle(ctx, mkReq("op_1", false))
	if !r1.OK || r1.Warm || rt.starts != 1 || r1.Timings == nil {
		t.Fatalf("cold start: resp=%+v starts=%d", r1, rt.starts)
	}
	if !slices.Equal(r1.Removed, []string{"codex mcp personal"}) || !slices.Equal(r1.ScrubbedSubscriptions, []string{".codex/auth.json"}) {
		t.Fatalf("cold start audit receipts: removed=%v scrubbed=%v", r1.Removed, r1.ScrubbedSubscriptions)
	}

	rRetry := srv.Handle(ctx, mkReq("op_1", true))
	if !rRetry.OK || !rRetry.Warm || rt.starts != 1 || rRetry.Timings == nil {
		t.Fatalf("same-RunOpID warm retry: resp=%+v starts=%d", rRetry, rt.starts)
	}
	if !slices.Equal(rRetry.Removed, []string{"codex mcp personal"}) || !slices.Equal(rRetry.ScrubbedSubscriptions, []string{".codex/auth.json"}) {
		t.Fatalf("same-RunOpID warm retry must return cached audit receipts: removed=%v scrubbed=%v", rRetry.Removed, rRetry.ScrubbedSubscriptions)
	}
	rRetry.Removed[0] = "mutated"
	rRetry.ScrubbedSubscriptions[0] = "mutated"
	rRetry2 := srv.Handle(ctx, mkReq("op_1", true))
	if !slices.Equal(rRetry2.Removed, []string{"codex mcp personal"}) || !slices.Equal(rRetry2.ScrubbedSubscriptions, []string{".codex/auth.json"}) {
		t.Fatalf("server cache must return cloned slices: removed=%v scrubbed=%v", rRetry2.Removed, rRetry2.ScrubbedSubscriptions)
	}

	ag.removed = nil
	ag.subscriptions = nil
	rColdFallback := srv.Handle(ctx, mkReq("op_1", false))
	if !rColdFallback.OK || rColdFallback.Warm || rt.starts != 2 {
		t.Fatalf("same-RunOpID cold fallback: resp=%+v starts=%d", rColdFallback, rt.starts)
	}
	if !slices.Equal(rColdFallback.Removed, []string{"codex mcp personal"}) || !slices.Equal(rColdFallback.ScrubbedSubscriptions, []string{".codex/auth.json"}) {
		t.Fatalf("same-RunOpID cold fallback must preserve prior audit receipts: removed=%v scrubbed=%v", rColdFallback.Removed, rColdFallback.ScrubbedSubscriptions)
	}

	rOther := srv.Handle(ctx, mkReq("op_2", true))
	if !rOther.OK || !rOther.Warm || rt.starts != 2 {
		t.Fatalf("different-RunOpID warm adopt: resp=%+v starts=%d", rOther, rt.starts)
	}
	if len(rOther.Removed) != 0 || len(rOther.ScrubbedSubscriptions) != 0 {
		t.Fatalf("different RunOpID must not replay stale audit receipts: removed=%v scrubbed=%v", rOther.Removed, rOther.ScrubbedSubscriptions)
	}

	rOldAgain := srv.Handle(ctx, mkReq("op_1", true))
	if !rOldAgain.OK || !rOldAgain.Warm || len(rOldAgain.Removed) != 0 || len(rOldAgain.ScrubbedSubscriptions) != 0 {
		t.Fatalf("superseded RunOpID must not replay old receipts: %+v", rOldAgain)
	}

	ag.removed = []string{"claude-code skill personal"}
	ag.subscriptions = []string{".claude/.credentials.json"}
	rAnon := srv.Handle(ctx, mkReq("", false))
	if !rAnon.OK || rAnon.Warm || len(rAnon.Removed) != 1 || len(rAnon.ScrubbedSubscriptions) != 1 {
		t.Fatalf("anonymous cold start: %+v", rAnon)
	}
	rAnonWarm := srv.Handle(ctx, mkReq("", true))
	if !rAnonWarm.OK || !rAnonWarm.Warm || len(rAnonWarm.Removed) != 0 || len(rAnonWarm.ScrubbedSubscriptions) != 0 {
		t.Fatalf("empty RunOpID warm adoption must not replay audit receipts: %+v", rAnonWarm)
	}

	if stopResp := srv.Handle(ctx, Request{Op: OpStopRuntime}); !stopResp.OK {
		t.Fatalf("stop: %+v", stopResp)
	}
	d, _, opID, rem, scr := srv.getWarmState()
	if d != "" || opID != "" || len(rem) != 0 || len(scr) != 0 {
		t.Fatalf("OpStopRuntime did not clear warm audit cache: digest=%q op=%q rem=%v scr=%v", d, opID, rem, scr)
	}
}

func TestOpStatusPropagatesRunRestartsAndLastExitCode(t *testing.T) {
	exitCode := 76
	rt := &fakeRuntime{running: false, restarts: 3, runRestarts: 1, lastExitCode: &exitCode}
	srv := &Server{Runtime: rt, Agent: &fakeAgent{}, Logger: quiet}
	resp := srv.Handle(context.Background(), Request{Op: OpStatus})
	if !resp.OK || resp.Status == nil {
		t.Fatalf("status: %+v", resp)
	}
	if resp.Status.Restarts != 3 || resp.Status.RunRestarts != 1 || resp.Status.LastExitCode == nil || *resp.Status.LastExitCode != 76 {
		t.Fatalf("unexpected status: %+v", resp.Status)
	}
}

func TestWarmResumeUpdatesAppliedPolicyRunOpID(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "t3code-policy.json")
	linkPath := filepath.Join(dir, "policy.json")
	if err := os.Symlink(policyPath, linkPath); err != nil {
		t.Fatal(err)
	}
	rawPolicy, err := domain.MarshalManagedPolicy(domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
		Organization:   "Acme",
		EnabledDrivers: []string{domain.ProviderDriverClaudeAgent},
	}))
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRuntime{}
	srv := &Server{
		Runtime:               rt,
		Agent:                 &fakeAgent{},
		Logger:                quiet,
		ManagedPolicyPath:     policyPath,
		ManagedPolicyLinkPath: linkPath,
	}
	ctx := context.Background()

	cold := srv.Handle(ctx, Request{
		Op:            OpStartRuntime,
		RunOpID:       "op_run_cold_1",
		ManagedPolicy: rawPolicy,
	})
	if !cold.OK || cold.Warm || cold.EffectiveRunOpID != "op_run_cold_1" || cold.AppliedPolicyRunOpID != "op_run_cold_1" {
		t.Fatalf("cold start: %+v", cold)
	}

	warm := srv.Handle(ctx, Request{
		Op:            OpStartRuntime,
		RunOpID:       "op_run_warm_2",
		AllowWarm:     true,
		ManagedPolicy: rawPolicy,
	})
	if !warm.OK || !warm.Warm || warm.EffectiveRunOpID != "op_run_warm_2" || warm.AppliedPolicyRunOpID != "op_run_warm_2" {
		t.Fatalf("warm resume must advance AppliedPolicyRunOpID to op_run_warm_2: %+v", warm)
	}

	st := srv.Handle(ctx, Request{Op: OpStatus})
	if !st.OK || st.Status == nil || st.Status.AppliedPolicyRunOpID != "op_run_warm_2" {
		t.Fatalf("status AppliedPolicyRunOpID = %+v, want op_run_warm_2", st.Status)
	}

	repair := srv.Handle(ctx, Request{
		Op:                    OpStartRuntime,
		RunOpID:               "op_run_repair_3",
		AllowWarm:             true,
		InPlaceIdentityRepair: true,
		ManagedPolicy:         rawPolicy,
	})
	if !repair.OK || !repair.Warm || repair.EffectiveRunOpID != "op_run_warm_2" || repair.AppliedPolicyRunOpID != "op_run_warm_2" {
		t.Fatalf("in-place repair warm-adopt must preserve prior AppliedPolicyRunOpID: %+v", repair)
	}
}
