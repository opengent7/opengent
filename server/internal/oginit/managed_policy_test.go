package oginit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestManagedPolicyStatusAndAtomicWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runDir := filepath.Join(dir, "run")
	etcDir := filepath.Join(dir, "etc")
	if err := os.MkdirAll(runDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(etcDir, 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(runDir, "t3code-policy.json")
	link := filepath.Join(etcDir, "policy.json")

	rt := &fakeRuntime{}
	ag := &fakeAgent{}
	srv := &Server{
		Runtime:               rt,
		Agent:                 ag,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
		ManagedPolicyPath:     target,
		ManagedPolicyLinkPath: link,
	}

	st := srv.Handle(context.Background(), Request{Op: OpStatus})
	if !st.OK || st.Status == nil || st.Status.ManagedPolicy {
		t.Fatalf("expected ManagedPolicy=false before symlink exists, got %+v", st)
	}
	doc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
		EnabledDrivers: []string{domain.ProviderDriverClaudeAgent, domain.ProviderDriverCodex},
	})
	raw, err := domain.MarshalManagedPolicy(doc)
	if err != nil {
		t.Fatal(err)
	}
	resp := srv.Handle(context.Background(), Request{Op: OpStartRuntime, ManagedPolicy: raw})
	if resp.OK || rt.starts != 0 {
		t.Fatalf("expected fail-closed when managed policy link missing, got %+v (starts=%d)", resp, rt.starts)
	}

	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	st = srv.Handle(context.Background(), Request{Op: OpStatus})
	if !st.OK || st.Status == nil || !st.Status.ManagedPolicy {
		t.Fatalf("expected ManagedPolicy=true with valid symlink, got %+v", st)
	}

	resp = srv.Handle(context.Background(), Request{Op: OpStartRuntime, ManagedPolicy: raw})
	if !resp.OK || rt.starts != 1 {
		t.Fatalf("expected start success, got %+v (starts=%d)", resp, rt.starts)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat policy target: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("policy mode = %o, want 0644", info.Mode().Perm())
	}
	viaLink, err := os.ReadFile(link)
	if err != nil {
		t.Fatalf("read via symlink: %v", err)
	}
	if err := domain.ValidateManagedPolicyJSON(viaLink); err != nil {
		t.Fatalf("policy via symlink invalid: %v (%s)", err, viaLink)
	}

	bad := json.RawMessage(`{"schemaVersion":1,"organization":"OpenGent","unknownKey":true}`)
	resp = srv.Handle(context.Background(), Request{Op: OpStartRuntime, ManagedPolicy: bad})
	if resp.OK || rt.starts != 1 {
		t.Fatalf("expected invalid managed policy rejected, got %+v (starts=%d)", resp, rt.starts)
	}

	resp = srv.Handle(context.Background(), Request{Op: OpStartRuntime})
	if resp.OK || rt.starts != 1 {
		t.Fatalf("expected start without managed policy to fail closed, got %+v (starts=%d)", resp, rt.starts)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("existing policy file must not be removed on fail-closed reject: %v", err)
	}

	if err := os.Chmod(runDir, 0o777); err != nil { //nolint:gosec // 测试校验宽松目录权限被拒绝
		t.Fatal(err)
	}
	st = srv.Handle(context.Background(), Request{Op: OpStatus})
	if !st.OK || st.Status == nil || st.Status.ManagedPolicy {
		t.Fatalf("expected ManagedPolicy=false for world-writable parent dir, got %+v", st)
	}
}
