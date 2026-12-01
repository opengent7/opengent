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
	"strings"
	"sync"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeRuntime struct {
	env       map[string]string
	prelaunch []File
	running   bool
	starts    int
	stops     int
}

func (f *fakeRuntime) Start(env map[string]string, prelaunch []File) error {
	f.env, f.prelaunch, f.running = env, prelaunch, true
	f.starts++
	return nil
}

func (f *fakeRuntime) Status() Status { return Status{RuntimeRunning: f.running} }

func (f *fakeRuntime) Stop() {
	f.running = false
	f.stops++
}

type fakeAgent struct {
	files        []File
	nextRun      *time.Time
	secrets      []SecretFile
	plan         json.RawMessage
	plans        []json.RawMessage
	scopes       []string
	label        string
	revokedLabel string
	syncErr      error
	removed      []string
	fileWrites   int
	secretWrites int
	// reloads 是 SignalProviderReload 收到的版本；reloadErr 让它失败。
	reloads   []int64
	reloadErr error
	// packed 是 PackVolumes 写出的内容，unpacked 是 UnpackVolumes 读到的内容。
	packed   []byte
	packErr  error
	unpacked []byte
	// subscriptions 是家目录中残留的订阅凭据文件；scrubCalls 记录 ScrubSubscriptions 的 dryRun 参数，scrubErr 让删除失败。
	subscriptions []string
	scrubCalls    []bool
	scrubErr      error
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
	return nil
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

func (f *fakeAgent) ScrubSubscriptions(_ context.Context, dryRun bool) ([]string, error) {
	f.scrubCalls = append(f.scrubCalls, dryRun)
	if f.scrubErr != nil && !dryRun {
		return nil, f.scrubErr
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

// TestStartRuntimeMigratesSubscriptionState 覆盖 start_runtime 的 managed 状态迁移（plan-model-gateway-plugins §7.1）：有残留
// 的订阅凭据时先停止 T3 再删除、之后才写配置与启动；没有残留时不停止 T3（重复应用、重启与唤醒为空操作）；删除失败时
// start_runtime 失败且 T3 不启动。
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
	// Skill、MCP 与插件：启动时同步并返回警告；单独同步不重启 T3。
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
	// 调用方不能指定权限范围：始终签发固定的成员权限。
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
	// 受控访问（M5 B1）：只能取只读范围，标签必须是 opengent-break-glass-<授权 ID>。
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

	// 启动时 T3 随后（重新）启动，本来就读取新配置，不需要信号；相同内容的后续同步（周期补偿）也不通知。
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

	// 过期计划没有改动任何文件，不通知。
	if r := sync(`{"revision":1,"skills":[{"tag":"old"}]}`); !r.OK || !r.Stale || len(agent.reloads) != 1 {
		t.Fatalf("a stale plan must not signal a reload: %+v reloads=%v", r, agent.reloads)
	}

	// 信号失败只是警告，同步本身成功；下一次同步（即使内容相同）重试通知。
	agent.reloadErr = errors.New("write-files: permission denied")
	r = sync(`{"revision":5,"skills":[{"tag":"b"}]}`)
	if !r.OK || len(r.Warnings) != 2 || !strings.Contains(r.Warnings[1], "reload was not signalled") {
		t.Fatalf("a failed reload signal must be a warning: %+v", r)
	}
	agent.reloadErr = nil
	if r := sync(`{"revision":6,"skills":[{"tag":"b"}]}`); !r.OK || !slices.Equal(agent.reloads, []int64{3, 5, 6}) {
		t.Fatalf("a failed signal must be retried by the next sync: %+v reloads=%v", r, agent.reloads)
	}

	// 适配器部分失败时其余文件已更新：仍然通知，同步返回失败以便重试；重试成功（内容相同）再通知一次。
	agent.syncErr = &CapabilityApplyError{Failures: []string{"plugin install failed"}}
	if r := sync(`{"revision":7,"plugins":[{"name":"p"}]}`); r.OK {
		t.Fatalf("adapter failure must fail the sync: %+v", r)
	}
	agent.syncErr = nil
	if r := sync(`{"revision":7,"plugins":[{"name":"p"}]}`); !r.OK || !slices.Equal(agent.reloads, []int64{3, 5, 6, 7, 7}) {
		t.Fatalf("partially applied plans must signal before and after the retry: %+v reloads=%v", r, agent.reloads)
	}

	// 计划无法执行时什么都没写，不通知。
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
		PeerUID: func(net.Conn) (uint32, error) { return 10001, nil }, // agent 用户尝试连接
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
	write := func(files string) error { return writeSecrets(strings.NewReader(files), dir) }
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
	// 轮换：覆盖只读文件。
	if err := write(`[{"name":"gh-token","content":"ghp_y"}]`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "gh-token")); string(b) != "ghp_y" { //nolint:gosec // 测试临时目录
		t.Fatalf("rotated content: %q", b)
	}
	// 没有挂载 tmpfs：没有密钥时什么也不做，有密钥时报错（不会写到别处）。
	missing := filepath.Join(dir, "missing")
	if err := writeSecrets(strings.NewReader(`[]`), missing); err != nil {
		t.Fatal(err)
	}
	if err := writeSecrets(strings.NewReader(`[{"name":"a","content":"x"}]`), missing); err == nil {
		t.Fatal("writing secrets without the tmpfs must fail")
	}
}

// 排空会话只带 environment:maintain，调用方不能指定其他范围（M3 R6）。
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

// start_runtime 把环境 ID 文件交给 Runtime，在每次启动 T3 前重写（plan-client-instance-environment §6.2）。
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
