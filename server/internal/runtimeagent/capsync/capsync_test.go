package capsync

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(data))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type noRunner struct{}

func (noRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noRunner) Has(string) bool                                        { return false }

func TestSyncSkillsLinksIntoTheStore(t *testing.T) {
	home := t.TempDir()
	rep := &Report{}
	e := Env{Home: home, Runner: noRunner{}, Report: rep}
	review := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "v1"})}
	codexOnly := Skill{ID: "skl_2", Name: "cx", Agents: []string{"codex"}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "x"})}
	all := []Skill{review, codexOnly}

	old := filepath.Join(home, ".claude/skills/review")
	_ = os.MkdirAll(old, 0o750)
	_ = os.WriteFile(filepath.Join(old, MarkerFile), []byte(`{"source":"opengent","id":"skl_1","tag":"0"}`), 0o600)
	_ = os.MkdirAll(filepath.Join(home, ".claude/skills/mine"), 0o750)
	_ = os.Symlink("/somewhere/else", filepath.Join(home, ".claude/skills/linked-by-member"))

	if err := SyncSkills(e, ".claude/skills", For(all, "claude-code"), all); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", For(all, "codex"), all); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{".claude/skills/review", ".codex/skills/review", ".codex/skills/cx"} {
		target, err := os.Readlink(filepath.Join(home, link))
		if err != nil || target != "../../.opengent/skills/"+filepath.Base(link) {
			t.Fatalf("%s must link into the store: %q %v", link, target, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude/skills/review/SKILL.md")); string(b) != "v1" { //nolint:gosec // 测试临时目录
		t.Fatalf("content through the link: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude/skills/cx")); err == nil {
		t.Fatal("a codex-only skill must not be linked for Claude Code")
	}
	if fi, err := os.Lstat(filepath.Join(home, ".claude/skills/mine")); err != nil || !fi.IsDir() {
		t.Fatal("member directory must be kept")
	}
	if target, _ := os.Readlink(filepath.Join(home, ".claude/skills/linked-by-member")); target != "/somewhere/else" {
		t.Fatal("member link must be kept")
	}
	if _, ok := readMarker(filepath.Join(home, SkillStore, "review")); !ok {
		t.Fatal("store entry must carry the marker")
	}

	if err := SyncSkills(e, ".claude/skills", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".claude/skills/review", ".codex/skills/cx", SkillStore + "/review"} {
		if _, err := os.Lstat(filepath.Join(home, p)); err == nil {
			t.Fatalf("%s must be removed", p)
		}
	}
	if len(rep.Warnings) != 0 {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
}

func TestRemovingOneAgentSkillLinkKeepsSharedSkillReadable(t *testing.T) {
	home := t.TempDir()
	e := Env{Home: home, Runner: noRunner{}, Report: &Report{}}
	skill := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "shared"})}

	if err := SyncSkills(e, ".claude/skills", []Skill{skill}, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", []Skill{skill}, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	codexOnly := skill
	codexOnly.Agents = []string{"codex"}
	if err := SyncSkills(e, ".claude/skills", nil, []Skill{codexOnly}); err != nil {
		t.Fatal(err)
	}

	shared := filepath.Join(home, SkillStore, skill.Name)
	info, err := os.Stat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("shared skill mode changed when only the Claude link was removed: got %04o, want 0755", got)
	}
	content, err := os.ReadFile(filepath.Join(home, ".codex/skills/review/SKILL.md")) //nolint:gosec // 测试临时目录
	if err != nil || string(content) != "shared" {
		t.Fatalf("Codex retained skill is unreadable: content=%q error=%v", content, err)
	}
}

func TestMergeConfigRejectsNullWithoutOverwriting(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	path := e.Path("config.json")
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := Managed{Top: map[string]any{"model": "managed"}}
	if err := MergeConfig(e, "config.json", "json", "config-state.json", managed); err == nil {
		t.Fatal("null must be rejected as a non-object configuration")
	}
	got, err := os.ReadFile(path) //nolint:gosec // 测试临时目录中的固定配置文件。
	if err != nil || string(got) != "null\n" {
		t.Fatalf("invalid member configuration changed: %q, %v", got, err)
	}
}

func TestBuildMarketplaceRejectsNullPluginManifest(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	mk := Marketplace{
		Dir: ".opengent/marketplace", ManifestPath: "marketplace.json", PluginManifest: "plugin.json",
		Entry: func(name, path, version string) map[string]any {
			return map[string]any{"name": name, "source": path, "version": version}
		},
	}
	plugins := []Plugin{{Name: "invalid", Tag: "1", Zip: zipOf(t, map[string]string{"plugin.json": "null"})}}
	installed, err := BuildMarketplace(e, mk, plugins)
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) != 0 || len(e.Report.Failures) != 1 {
		t.Fatalf("null manifest must be rejected: installed=%v failures=%v", installed, e.Report.Failures)
	}
}

func TestBuildMarketplaceKeepsPreviousReleaseWhenUpgradeIsInvalid(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	mk := Marketplace{
		Dir: ".opengent/marketplace", ManifestPath: "marketplace.json", PluginManifest: "plugin.json",
		Entry: func(name, path, version string) map[string]any {
			return map[string]any{"name": name, "source": path, "version": version}
		},
	}
	valid := Plugin{Name: "stable", Tag: "1", Zip: zipOf(t, map[string]string{"plugin.json": "{\"name\":\"stable\"}"})}
	if _, err := BuildMarketplace(e, mk, []Plugin{valid}); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(e.Path(".opengent/marketplace/plugins/stable/plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	reportFailures := len(e.Report.Failures)
	invalid := Plugin{Name: "stable", Tag: "2", Zip: zipOf(t, map[string]string{"plugin.json": "null"})}
	if _, err := BuildMarketplace(e, mk, []Plugin{invalid}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(e.Path(".opengent/marketplace/plugins/stable/plugin.json"))
	if err != nil || string(got) != string(old) || len(e.Report.Failures) <= reportFailures {
		t.Fatalf("previous marketplace was not preserved: old=%q got=%q err=%v failures=%v", old, got, err, e.Report.Failures)
	}
}
