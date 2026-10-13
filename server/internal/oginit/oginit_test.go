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
	"strings"
	"testing"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type fakeRuntime struct {
	env     map[string]string
	running bool
	starts  int
}

func (f *fakeRuntime) Start(env map[string]string) error {
	f.env, f.running = env, true
	f.starts++
	return nil
}

func (f *fakeRuntime) Status() Status { return Status{RuntimeRunning: f.running} }

type fakeAgent struct {
	files   []File
	secrets []SecretFile
	plan    json.RawMessage
	scopes  []string
}

func (f *fakeAgent) WriteSecrets(_ context.Context, s []SecretFile) error { f.secrets = s; return nil }

func (f *fakeAgent) SyncCapabilities(_ context.Context, plan json.RawMessage) ([]string, error) {
	f.plan = plan
	return []string{"skill x: skipped"}, nil
}

func (f *fakeAgent) WriteFiles(_ context.Context, files []File) error { f.files = files; return nil }

func (f *fakeAgent) IssuePairing(_ context.Context, scopes []string) (*Pairing, error) {
	f.scopes = scopes
	return &Pairing{ID: "p1", Credential: "secret-cred", Scopes: scopes}, nil
}
func (f *fakeAgent) RevokeSessions(context.Context) (int, error) { return 3, nil }

func (f *fakeAgent) IssueSession(_ context.Context, scopes []string, _, _ string) (string, error) {
	if len(scopes) != 1 || scopes[0] != "orchestration:read" {
		return "", errors.New("reader sessions must be read-only")
	}
	return "reader-token", nil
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
	if r := s.Handle(ctx, Request{Op: OpRevokeSessions}); !r.OK || r.Revoked != 3 {
		t.Fatalf("revoke: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: OpIssueReaderSession}); !r.OK || r.Token != "reader-token" {
		t.Fatalf("reader session: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: OpStatus}); !r.OK || !r.Status.RuntimeRunning {
		t.Fatalf("status: %+v", r)
	}
	if r := s.Handle(ctx, Request{Op: "exec"}); r.OK {
		t.Fatal("unknown operations must be rejected")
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
