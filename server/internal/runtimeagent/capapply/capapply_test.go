package capapply

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/antigravity"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/cursor"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/opencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/pi"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type noRunner struct{}

func (noRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noRunner) Has(string) bool                                        { return false }

type blockingRunner struct {
	calls []string
}

func (r *blockingRunner) Run(ctx context.Context, name string, _ ...string) ([]byte, error) {
	r.calls = append(r.calls, name)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (*blockingRunner) Has(string) bool { return true }

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAdaptersMatchSupportedAgents(t *testing.T) {
	got := make([]string, len(adapters))
	for i, a := range adapters {
		got[i] = a.agent
	}
	want := slices.Clone(domain.SupportedAgents)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("capapply adapters = %v, want domain.SupportedAgents = %v", got, want)
	}
}

func TestApplyReportsAdapterFailures(t *testing.T) {
	home := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(home, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := Apply(context.Background(), home, capsync.Plan{}, noRunner{})
	if len(report.Failures) != len(adapters) {
		t.Fatalf("all %d adapters must report failed desired state, got %v", len(adapters), report.Failures)
	}
}

func TestApplyReportsTimeoutAndSkipsRemainingAdapters(t *testing.T) {
	home := t.TempDir()
	if err := capsync.SavePluginState(capsync.Env{Home: home}, "claude-plugins.json", capsync.PluginState{
		Registered: true, Installed: map[string]string{"old": "1.0.0"},
	}); err != nil {
		t.Fatal(err)
	}
	runner := &blockingRunner{}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	report := Apply(ctx, home, capsync.Plan{CodexProvider: &capsync.CodexProvider{
		Model: "gpt-test", BaseURL: "https://model.example.com/v1", EnvKey: "OPENAI_API_KEY",
	}}, runner)
	if len(runner.calls) != 1 || runner.calls[0] != "claude" {
		t.Fatalf("deadline must stop before the next adapter, calls=%v", runner.calls)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("deadline must prevent the next adapter from changing Codex config: %v", err)
	}
	if failures := strings.Join(report.Failures, "\n"); !strings.Contains(failures, context.DeadlineExceeded.Error()) {
		t.Fatalf("deadline must be returned in the report: %v", report.Failures)
	}
}

func TestApplySyncsSkillsAcrossAllAgentsAndManagedOnly(t *testing.T) {
	home := t.TempDir()
	agentDirs := map[string]string{
		claudecode.Agent:  claudecode.SkillsDir,
		codex.Agent:       codex.SkillsDir,
		opencode.Agent:    opencode.SkillsDir,
		pi.Agent:          pi.SkillsDir,
		antigravity.Agent: antigravity.SkillsDir,
		qwencode.Agent:    qwencode.SkillsDir,
		cursor.Agent:      cursor.SkillsDir,
	}

	personalPaths := []string{
		filepath.Join(opencode.SkillsDir, "personal-oc"),
		filepath.Join(".config/opencode/skill", "personal-oc-legacy"),
		filepath.Join(".opencode/skills", "personal-oc-home"),
		filepath.Join(pi.SkillsDir, "personal-pi"),
		filepath.Join(antigravity.SkillsDir, "personal-agy"),
		filepath.Join(antigravity.CLISkillsDir, "personal-agy-cli"),
		filepath.Join(qwencode.SkillsDir, "personal-qwen"),
		filepath.Join(cursor.SkillsDir, "personal-cursor"),
	}
	for _, rel := range personalPaths {
		dir := filepath.Join(home, rel)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("personal"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	plan := capsync.Plan{
		Skills: []capsync.Skill{
			{ID: "skl_all", Name: "shared-skill", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "all"})},
			{ID: "skl_oc", Name: "oc-only", Agents: []string{opencode.Agent}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "oc"})},
			{ID: "skl_pi", Name: "pi-only", Agents: []string{pi.Agent}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "pi"})},
			{ID: "skl_agy", Name: "agy-only", Agents: []string{antigravity.Agent}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "agy"})},
			{ID: "skl_qwen", Name: "qwen-only", Agents: []string{qwencode.Agent}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "qwen"})},
			{ID: "skl_cursor", Name: "cursor-only", Agents: []string{cursor.Agent}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "cursor"})},
		},
	}

	rep := Apply(context.Background(), home, plan, noRunner{})
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("unexpected report issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}

	for agent, dir := range agentDirs {
		p := filepath.Join(home, dir, "shared-skill", "SKILL.md")
		b, err := os.ReadFile(p) //nolint:gosec // 测试临时目录
		if err != nil || string(b) != "all" {
			t.Fatalf("%s missing shared-skill: content=%q err=%v", agent, string(b), err)
		}
	}

	targeted := map[string]string{
		"oc-only":     opencode.Agent,
		"pi-only":     pi.Agent,
		"agy-only":    antigravity.Agent,
		"qwen-only":   qwencode.Agent,
		"cursor-only": cursor.Agent,
	}
	for skillName, owner := range targeted {
		for agent, dir := range agentDirs {
			_, err := os.Lstat(filepath.Join(home, dir, skillName))
			if agent == owner && err != nil {
				t.Fatalf("expected %s to be linked for %s: %v", skillName, agent, err)
			}
			if agent != owner && err == nil {
				t.Fatalf("unexpected %s link in %s (%s)", skillName, agent, dir)
			}
		}
	}

	for _, rel := range personalPaths {
		if _, err := os.Stat(filepath.Join(home, rel, "SKILL.md")); err != nil {
			t.Fatalf("personal skill %s should be preserved when ManagedOnly=false: %v", rel, err)
		}
	}

	plan.ManagedOnly = true
	rep = Apply(context.Background(), home, plan, noRunner{})
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("managed-only apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}
	for _, rel := range personalPaths {
		if _, err := os.Lstat(filepath.Join(home, rel)); !os.IsNotExist(err) {
			t.Fatalf("personal skill %s must be removed when ManagedOnly=true: err=%v", rel, err)
		}
	}
	for agent, dir := range agentDirs {
		if _, err := os.ReadFile(filepath.Join(home, dir, "shared-skill", "SKILL.md")); err != nil { //nolint:gosec // 测试临时目录
			t.Fatalf("managed shared-skill must stay readable for %s after ManagedOnly: %v", agent, err)
		}
	}

	rep = Apply(context.Background(), home, capsync.Plan{ManagedOnly: true}, noRunner{})
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("empty apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}
	for agent, dir := range agentDirs {
		if _, err := os.Lstat(filepath.Join(home, dir, "shared-skill")); !os.IsNotExist(err) {
			t.Fatalf("managed link must be removed for %s: err=%v", agent, err)
		}
	}
}

func TestApplyPreSyncedSkillsRemovesManagedLinksWhenStoreMarkerTampered(t *testing.T) {
	agentDirs := map[string]string{
		claudecode.Agent:  claudecode.SkillsDir,
		codex.Agent:       codex.SkillsDir,
		opencode.Agent:    opencode.SkillsDir,
		pi.Agent:          pi.SkillsDir,
		antigravity.Agent: antigravity.SkillsDir,
		qwencode.Agent:    qwencode.SkillsDir,
		cursor.Agent:      cursor.SkillsDir,
	}
	cases := []struct {
		name   string
		tamper func(t *testing.T, markerPath string)
	}{
		{
			name: "deleted_marker",
			tamper: func(t *testing.T, markerPath string) {
				t.Helper()
				_ = os.Chmod(filepath.Dir(markerPath), 0o700) //nolint:gosec // test fixture
				_ = os.Chmod(markerPath, 0o600)
				if err := os.Remove(markerPath); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupted_marker",
			tamper: func(t *testing.T, markerPath string) {
				t.Helper()
				_ = os.Chmod(filepath.Dir(markerPath), 0o700) //nolint:gosec // test fixture
				_ = os.Chmod(markerPath, 0o600)
				if err := os.WriteFile(markerPath, []byte("corrupt-json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlinked_marker",
			tamper: func(t *testing.T, markerPath string) {
				t.Helper()
				extMarker := filepath.Join(t.TempDir(), capsync.MarkerFile)
				orig, err := os.ReadFile(markerPath) //nolint:gosec // test temp dir
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(extMarker, orig, 0o600); err != nil {
					t.Fatal(err)
				}
				_ = os.Chmod(filepath.Dir(markerPath), 0o700) //nolint:gosec // test fixture
				_ = os.Chmod(markerPath, 0o600)
				if err := os.Remove(markerPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(extMarker, markerPath); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			plan := capsync.Plan{
				Skills: []capsync.Skill{
					{ID: "skl_shared", Name: "shared-skill", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "managed"})},
					{ID: "skl_healthy", Name: "healthy-skill", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "healthy"})},
				},
			}
			rep := Apply(context.Background(), home, plan, noRunner{})
			if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
				t.Fatalf("initial apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
			}

			storeDir := filepath.Join(home, capsync.SkillStore, "shared-skill")
			storeMD := filepath.Join(storeDir, "SKILL.md")
			_ = os.Chmod(storeDir, 0o700) //nolint:gosec // test fixture
			_ = os.Chmod(storeMD, 0o600)
			if err := os.WriteFile(storeMD, []byte("unmanaged-user-payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			tc.tamper(t, filepath.Join(storeDir, capsync.MarkerFile))

			rep = Apply(context.Background(), home, plan, noRunner{})
			if len(rep.Failures) > 0 {
				t.Fatalf("unexpected failures: %v", rep.Failures)
			}
			if len(rep.Warnings) == 0 {
				t.Fatal("expected warning for unmanaged skill store directory")
			}
			for agent, dir := range agentDirs {
				if _, err := os.Lstat(filepath.Join(home, dir, "shared-skill")); !os.IsNotExist(err) {
					t.Fatalf("%s must not retain or create managed symlink to unverified skill: err=%v", agent, err)
				}
				if b, err := os.ReadFile(filepath.Join(home, dir, "healthy-skill", "SKILL.md")); err != nil || string(b) != "healthy" { //nolint:gosec // test temp dir
					t.Fatalf("%s must keep verified healthy-skill linked: err=%v got=%q", agent, err, string(b))
				}
			}
			if b, err := os.ReadFile(storeMD); err != nil || string(b) != "unmanaged-user-payload" { //nolint:gosec // test temp dir
				t.Fatalf("unmanaged store directory content must remain untouched: err=%v got=%q", err, string(b))
			}
		})
	}
}

func TestApplyPropagatesPartialVerifiedSkillsWhenOneSkillFails(t *testing.T) {
	home := t.TempDir()
	plan := capsync.Plan{
		Skills: []capsync.Skill{
			{ID: "skl_ok", Name: "healthy-skill", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "ok"})},
			{ID: "skl_bad", Name: "bad-zip-skill", Tag: "1", Zip: []byte("not-a-valid-zip")},
		},
	}
	rep := Apply(context.Background(), home, plan, noRunner{})
	if len(rep.Failures) != 1 {
		t.Fatalf("invalid skill must be reported once (not re-run 7x across adapters), got %d failures: %v", len(rep.Failures), rep.Failures)
	}
	for _, dir := range []string{claudecode.SkillsDir, codex.SkillsDir, opencode.SkillsDir, pi.SkillsDir, antigravity.SkillsDir, qwencode.SkillsDir, cursor.SkillsDir} {
		if b, err := os.ReadFile(filepath.Join(home, dir, "healthy-skill", "SKILL.md")); err != nil || string(b) != "ok" { //nolint:gosec // test temp dir
			t.Fatalf("%s missing healthy-skill: err=%v got=%q", dir, err, string(b))
		}
		if _, err := os.Lstat(filepath.Join(home, dir, "bad-zip-skill")); !os.IsNotExist(err) {
			t.Fatalf("%s must not link bad-zip-skill: err=%v", dir, err)
		}
	}
}
