package oginit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

type fakeIDEProc struct {
	mu          sync.Mutex
	specs       []ProcSpec
	running     bool
	listening   bool
	stops       int
	listenOnRun bool
}

func (p *fakeIDEProc) Run(spec ProcSpec, _ time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.specs = append(p.specs, spec)
	p.running, p.listening = true, p.listenOnRun
}

func (p *fakeIDEProc) Stop(time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		p.stops++
	}
	p.running, p.listening = false, false
}

func (p *fakeIDEProc) State() (bool, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running, 0
}

func (p *fakeIDEProc) isListening() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listening
}

type ideFixture struct {
	ide     *CodeServer
	proc    *fakeIDEProc
	clock   *clocktest.Fake
	conns   int
	foreign bool
	connErr error
}

func newIDEFixture(t *testing.T) *ideFixture {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "code-server")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // 测试用可执行文件
		t.Fatal(err)
	}
	f := &ideFixture{proc: &fakeIDEProc{listenOnRun: true}, clock: clocktest.New(time.Date(2026, 10, 22, 8, 0, 0, 0, time.UTC))}
	f.ide = &CodeServer{
		Proc: f.proc, Agent: &AgentExec{UID: 10001, GID: 10001, Home: "/home/agent", T3Home: "/home/agent/.t3"},
		Bin: bin, Workspace: "/workspace", Clock: f.clock, CheckEvery: time.Hour, Logger: quiet,
		Conns: func(port int) (int, error) {
			if port != IDEPort {
				t.Errorf("connections counted on port %d", port)
			}
			return f.conns, f.connErr
		},
		Ready: func(_ context.Context, addr string) bool {
			if addr != "127.0.0.1:13337" {
				t.Errorf("readiness probed on %s", addr)
			}
			return f.foreign || f.proc.isListening()
		},
	}
	return f
}

func TestCodeServerStartIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newIDEFixture(t)
	st, err := f.ide.Start(context.Background(), map[string]string{"HTTPS_PROXY": "http://127.0.0.1:3128", "OPENAI_API_KEY": "sk-secret"}, IDEOptions{})
	if err != nil || st != (IDEStatus{Running: true, Port: IDEPort, Started: true}) {
		t.Fatalf("start: %+v %v", st, err)
	}
	if len(f.proc.specs) != 1 {
		t.Fatalf("runs: %d", len(f.proc.specs))
	}
	spec := f.proc.specs[0]
	args := strings.Join(spec.Args, " ")
	for _, want := range []string{
		"--bind-addr 127.0.0.1:13337", "--auth none", "--disable-telemetry", "--disable-update-check", "--disable-proxy",
		"--user-data-dir /home/agent/.opengent/code-server/data", "--extensions-dir /home/agent/.opengent/code-server/extensions",
		"--config /home/agent/.opengent/code-server/config.yaml",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if spec.Args[len(spec.Args)-1] != "/workspace" || spec.Dir != "/workspace" || spec.UID != 10001 || spec.GID != 10001 {
		t.Fatalf("spec: %+v", spec)
	}
	if !slices.Contains(spec.Env, "HTTPS_PROXY=http://127.0.0.1:3128") || !slices.Contains(spec.Env, "https_proxy=http://127.0.0.1:3128") {
		t.Fatalf("proxy env: %v", spec.Env)
	}
	for _, e := range spec.Env {
		if strings.Contains(e, "sk-secret") {
			t.Fatalf("non-proxy variables must not reach code-server: %v", spec.Env)
		}
	}

	st, err = f.ide.Start(context.Background(), nil, IDEOptions{})
	if err != nil || st != (IDEStatus{Running: true, Port: IDEPort}) || len(f.proc.specs) != 1 {
		t.Fatalf("second start: %+v %v runs=%d", st, err, len(f.proc.specs))
	}
}

func TestCodeServerStopsWhenIdle(t *testing.T) {
	t.Parallel()
	f := newIDEFixture(t)
	if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(29 * time.Minute)
	if f.ide.CheckIdle() {
		t.Fatal("stopped before the idle timeout")
	}
	f.conns = 1
	if f.ide.CheckIdle() {
		t.Fatal("stopped with an open connection")
	}
	f.conns = 0
	f.clock.Advance(29 * time.Minute)
	if f.ide.CheckIdle() || f.proc.stops != 0 {
		t.Fatal("the connection must reset the idle timer")
	}
	f.connErr = errors.New("no /proc")
	f.clock.Advance(time.Hour)
	if f.ide.CheckIdle() || f.proc.stops != 0 {
		t.Fatal("an unreadable connection table must not stop the IDE")
	}
	f.connErr = nil
	f.clock.Advance(30 * time.Minute)
	if !f.ide.CheckIdle() || f.proc.stops != 1 {
		t.Fatalf("idle stop: stops=%d", f.proc.stops)
	}
	if running, _ := f.proc.State(); running {
		t.Fatal("code-server still running after the idle stop")
	}
	st, err := f.ide.Start(context.Background(), nil, IDEOptions{})
	if err != nil || !st.Started || len(f.proc.specs) != 2 {
		t.Fatalf("restart after idle: %+v %v", st, err)
	}
}

func TestCodeServerStartRefreshesIdleTimer(t *testing.T) {
	t.Parallel()
	f := newIDEFixture(t)
	if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(25 * time.Minute)
	if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(25 * time.Minute)
	if f.ide.CheckIdle() {
		t.Fatal("opening the IDE again must reset the idle timer")
	}
}

func TestCodeServerStartErrors(t *testing.T) {
	t.Parallel()
	t.Run("missing binary", func(t *testing.T) {
		f := newIDEFixture(t)
		f.ide.Bin = filepath.Join(t.TempDir(), "absent")
		if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err == nil || len(f.proc.specs) != 0 {
			t.Fatalf("missing code-server: %v", err)
		}
	})
	t.Run("port in use", func(t *testing.T) {
		f := newIDEFixture(t)
		f.foreign = true
		if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err == nil || !strings.Contains(err.Error(), "in use") || len(f.proc.specs) != 0 {
			t.Fatalf("port in use: %v", err)
		}
	})
	t.Run("does not listen", func(t *testing.T) {
		f := newIDEFixture(t)
		f.proc.listenOnRun = false
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		if _, err := f.ide.Start(ctx, nil, IDEOptions{}); err == nil || f.proc.stops != 1 {
			t.Fatalf("not listening: %v stops=%d", err, f.proc.stops)
		}
	})
	t.Run("restarts a crashed process", func(t *testing.T) {
		f := newIDEFixture(t)
		if _, err := f.ide.Start(context.Background(), nil, IDEOptions{}); err != nil {
			t.Fatal(err)
		}
		f.proc.mu.Lock()
		f.proc.listening = false
		f.proc.mu.Unlock()
		st, err := f.ide.Start(context.Background(), nil, IDEOptions{})
		if err != nil || !st.Started || len(f.proc.specs) != 2 {
			t.Fatalf("restart: %+v %v", st, err)
		}
	})
}

type fakeIDE struct {
	env   map[string]string
	opts  IDEOptions
	calls int
}

func (f *fakeIDE) Start(_ context.Context, env map[string]string, opts IDEOptions) (IDEStatus, error) {
	f.env, f.opts = env, opts
	f.calls++
	return IDEStatus{Running: true, Port: IDEPort, Started: f.calls == 1}, nil
}

func TestHandleStartIDE(t *testing.T) {
	t.Parallel()
	s := &Server{Runtime: &fakeRuntime{}, Agent: &fakeAgent{}, Logger: quiet}
	if r := s.Handle(context.Background(), Request{Op: OpStartIDE}); r.OK || r.Error == "" {
		t.Fatalf("without an IDE: %+v", r)
	}
	ide := &fakeIDE{}
	s.IDE = ide
	if r := s.Handle(context.Background(), Request{Op: OpStartIDE, Env: map[string]string{"LD_PRELOAD": "/x.so"}}); r.OK || ide.calls != 0 {
		t.Fatalf("invalid env: %+v", r)
	}
	r := s.Handle(context.Background(), Request{Op: OpStartIDE, Env: map[string]string{"HTTPS_PROXY": "http://p:3128"}})
	if !r.OK || r.IDE == nil || *r.IDE != (IDEStatus{Running: true, Port: IDEPort, Started: true}) || ide.env["HTTPS_PROXY"] != "http://p:3128" {
		t.Fatalf("start_ide: %+v", r)
	}
	if r := s.Handle(context.Background(), Request{Op: OpStartIDE}); !r.OK || r.IDE.Started || ide.opts != (IDEOptions{}) {
		t.Fatalf("second start_ide: %+v", r)
	}
	opts := IDEOptions{InheritEnv: true, Marketplace: IDEMarketplaceCustom, GalleryURL: "https://vsx.example.com"}
	if r := s.Handle(context.Background(), Request{Op: OpStartIDE, IDE: &opts}); !r.OK || ide.opts != opts {
		t.Fatalf("start_ide with options: %+v %+v", r, ide.opts)
	}
	calls := ide.calls
	for _, bad := range []IDEOptions{
		{Marketplace: "vs"},
		{Marketplace: IDEMarketplaceCustom, GalleryURL: "http://vsx.example.com"},
		{Marketplace: IDEMarketplaceCustom},
		{Marketplace: IDEMarketplaceDisabled, GalleryURL: "https://vsx.example.com"},
		{Marketplace: IDEMarketplaceCustom, GalleryURL: "https://u:p@vsx.example.com"}, //nolint:gosec // 测试：带用户信息的地址被拒绝
	} {
		if r := s.Handle(context.Background(), Request{Op: OpStartIDE, IDE: &bad}); r.OK || ide.calls != calls {
			t.Errorf("%+v: %+v", bad, r)
		}
	}
}

func TestCodeServerOptions(t *testing.T) {
	t.Parallel()
	envOf := func(spec ProcSpec) map[string]string {
		out := map[string]string{}
		for _, e := range spec.Env {
			k, v, _ := strings.Cut(e, "=")
			out[k] = v
		}
		return out
	}
	f := newIDEFixture(t)
	env := map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:3128", "OPENAI_API_KEY": "sk-placeholder", "GH_TOKEN": "gh-member",
		"T3CODE_OPENGENT_PLATFORM": "1", "EXTENSIONS_GALLERY": `{"serviceUrl":"https://evil.example.com"}`,
	}
	if _, err := f.ide.Start(context.Background(), env, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	got := envOf(f.proc.specs[0])
	if got["OPENAI_API_KEY"] != "" || got["GH_TOKEN"] != "" || got["EXTENSIONS_GALLERY"] != "" || got["HTTPS_PROXY"] == "" {
		t.Fatalf("default env: %v", got)
	}
	if st, err := f.ide.Start(context.Background(), env, IDEOptions{}); err != nil || st.Started || len(f.proc.specs) != 1 {
		t.Fatalf("same settings: %+v %v", st, err)
	}
	st, err := f.ide.Start(context.Background(), env, IDEOptions{InheritEnv: true, Marketplace: IDEMarketplaceDisabled})
	if err != nil || !st.Started || len(f.proc.specs) != 2 || f.proc.stops != 1 {
		t.Fatalf("changed settings: %+v %v specs=%d stops=%d", st, err, len(f.proc.specs), f.proc.stops)
	}
	got = envOf(f.proc.specs[1])
	if got["OPENAI_API_KEY"] != "sk-placeholder" || got["GH_TOKEN"] != "gh-member" || got["T3CODE_OPENGENT_PLATFORM"] != "" ||
		got["HOME"] != "/home/agent" || got["https_proxy"] != "http://127.0.0.1:3128" ||
		got["EXTENSIONS_GALLERY"] != `{"itemUrl":"","resourceUrlTemplate":"","serviceUrl":""}` {
		t.Fatalf("inherited env: %v", got)
	}
	if _, err := f.ide.Start(context.Background(), env, IDEOptions{Marketplace: IDEMarketplaceCustom, GalleryURL: "https://vsx.example.com/"}); err != nil {
		t.Fatal(err)
	}
	got = envOf(f.proc.specs[2])
	if got["EXTENSIONS_GALLERY"] != `{"itemUrl":"https://vsx.example.com/vscode/item","resourceUrlTemplate":"https://vsx.example.com/vscode/unpkg/{publisher}/{name}/{version}/{path}","serviceUrl":"https://vsx.example.com/vscode/gallery"}` ||
		got["GH_TOKEN"] != "" {
		t.Fatalf("custom gallery env: %v", got)
	}
}

func TestCodeServerAgentHomeEnv(t *testing.T) {
	t.Parallel()
	has := func(spec ProcSpec, kv string) bool { return slices.Contains(spec.Env, kv) }
	f := newIDEFixture(t)
	env := map[string]string{
		"HTTPS_PROXY": "http://127.0.0.1:3128", "OPENAI_API_KEY": "sk-placeholder",
		"OPENGENT_AGENT_HOME_CLAUDE_CODE": "/opt/opengent/agents/claude-code/2.1.308",
	}
	if _, err := f.ide.Start(context.Background(), env, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	spec := f.proc.specs[0]
	if !has(spec, "OPENGENT_AGENT_HOME_CLAUDE_CODE=/opt/opengent/agents/claude-code/2.1.308") || has(spec, "OPENAI_API_KEY=sk-placeholder") {
		t.Fatalf("default env: %v", spec.Env)
	}
	env["HTTPS_PROXY"] = "http://127.0.0.1:3129"
	if st, err := f.ide.Start(context.Background(), env, IDEOptions{}); err != nil || st.Started || len(f.proc.specs) != 1 {
		t.Fatalf("proxy change: %+v %v", st, err)
	}
	env["OPENGENT_AGENT_HOME_CLAUDE_CODE"] = "/opt/opengent/agents/claude-code/2.1.310"
	st, err := f.ide.Start(context.Background(), env, IDEOptions{})
	if err != nil || !st.Started || len(f.proc.specs) != 2 || !has(f.proc.specs[1], "OPENGENT_AGENT_HOME_CLAUDE_CODE=/opt/opengent/agents/claude-code/2.1.310") {
		t.Fatalf("agent home change: %+v %v specs=%d", st, err, len(f.proc.specs))
	}
	delete(env, "OPENGENT_AGENT_HOME_CLAUDE_CODE")
	if _, err := f.ide.Start(context.Background(), env, IDEOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, kv := range f.proc.specs[len(f.proc.specs)-1].Env {
		if strings.HasPrefix(kv, AgentHomeEnvPrefix) {
			t.Fatalf("agent home without a package: %s", kv)
		}
	}
}

func TestCountEstablished(t *testing.T) {
	t.Parallel()
	const table = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:3419 00000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1 1 ffff 100 0 0 10 0
   1: 0100007F:3419 0100007F:C350 01 00000000:00000000 00:00000000 00000000 10001        0 2 1 ffff 20 4 30 10 -1
   2: 0100007F:C350 0100007F:3419 01 00000000:00000000 00:00000000 00000000 10002        0 3 1 ffff 20 4 30 10 -1
   3: 0100007F:0EBD 0100007F:C351 01 00000000:00000000 00:00000000 00000000 10001        0 4 1 ffff 20 4 30 10 -1
   4: 0100007F:3419 0100007F:C352 06 00000000:00000000 00:00000000 00000000 10001        0 5 1 ffff 20 4 30 10 -1
`
	n, err := countEstablished(strings.NewReader(table), IDEPort)
	if err != nil || n != 1 {
		t.Fatalf("count: %d %v", n, err)
	}
}

func TestCodeServerStatusDoesNotBlockDuringStart(t *testing.T) {
	t.Parallel()
	f := newIDEFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	f.ide.Ready = func(context.Context, string) bool {
		once.Do(func() {
			close(entered)
			<-release
		})
		return false
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.ide.Start(ctx, nil, IDEOptions{})
		done <- err
	}()
	<-entered

	statusDone := make(chan IDEStatus, 1)
	go func() {
		statusDone <- f.ide.Status()
	}()
	select {
	case st := <-statusDone:
		if st.Running || st.Port != IDEPort {
			t.Fatalf("unexpected status during blocked Start: %+v", st)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("CodeServer.Status blocked on Start mutex")
	}

	cancel()
	close(release)
	<-done

	nilProc := &CodeServer{active: true, Port: IDEPort}
	if st := nilProc.Status(); !st.Running || st.Port != IDEPort {
		t.Fatalf("nil Proc fallback status = %+v, want running on %d", st, IDEPort)
	}
}
