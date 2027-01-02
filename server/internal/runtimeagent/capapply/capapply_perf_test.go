package capapply

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/antigravity"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/cursor"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/opencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/pi"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type spyRunner struct {
	calls []string
}

func (r *spyRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	return nil, nil
}

func (*spyRunner) Has(string) bool { return true }

func zipOfTB(tb testing.TB, files map[string]string) []byte {
	tb.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			tb.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func buildHugeCapabilityPlan(tb testing.TB, skillCount, pluginCount int) capsync.Plan {
	tb.Helper()
	docBody := strings.Repeat("# Skill Documentation\nStep-by-step instructions and reference rules.\n", 1800)
	helperBody := strings.Repeat("echo 'helper line'\n", 1500)

	skills := make([]capsync.Skill, 0, skillCount)
	for i := 0; i < skillCount; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		skills = append(skills, capsync.Skill{
			ID:   fmt.Sprintf("skl_%02d", i),
			Name: name,
			Tag:  "1.0.0-og.1",
			Zip: zipOfTB(tb, map[string]string{
				"SKILL.md":          fmt.Sprintf("# %s\n%s", name, docBody),
				"scripts/helper.sh": helperBody,
				"README.md":         fmt.Sprintf("readme for %s", name),
			}),
		})
	}

	pluginBody := strings.Repeat("# Plugin Skill Content\nCodex workflow instructions.\n", 800)
	plugins := make([]capsync.Plugin, 0, pluginCount)
	for i := 0; i < pluginCount; i++ {
		name := fmt.Sprintf("codex-plg-%02d", i)
		plugins = append(plugins, capsync.Plugin{
			ID:    fmt.Sprintf("plg_%02d", i),
			Name:  name,
			Agent: codex.Agent,
			Tag:   "0.2.0-og.1",
			Zip: zipOfTB(tb, map[string]string{
				".codex-plugin/plugin.json": fmt.Sprintf(`{"name":%q,"version":"0.2.0","skills":"./skills/"}`, name),
				"skills/main/SKILL.md":      fmt.Sprintf("# %s\n%s", name, pluginBody),
			}),
		})
	}
	return capsync.Plan{Skills: skills, Plugins: plugins}
}

func makeWritableForTamperTest(t *testing.T, path string) {
	t.Helper()
	_ = os.Chmod(filepath.Dir(path), 0o700) //nolint:gosec // test fixture tamper setup
	_ = os.Chmod(path, 0o600)
}

func TestApplyHugeCapabilitySetSteadyStateAndTamperRepair(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	plan := buildHugeCapabilityPlan(t, 3, 2)
	runner := &spyRunner{}

	rep := Apply(context.Background(), home, plan, runner)
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("fresh apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("expected 3 codex plugin calls on fresh install, got %d: %v", len(runner.calls), runner.calls)
	}
	agentDirs := []string{
		claudecode.SkillsDir, codex.SkillsDir, opencode.SkillsDir,
		pi.SkillsDir, antigravity.SkillsDir, qwencode.SkillsDir, cursor.SkillsDir,
	}
	for _, dir := range agentDirs {
		if _, err := os.Stat(filepath.Join(home, dir, "skill-00", "SKILL.md")); err != nil {
			t.Fatalf("missing skill link in %s: %v", dir, err)
		}
	}

	mpPath := filepath.Join(home, codex.MarketplaceDir, ".agents", "plugins", "marketplace.json")
	mpInfoBefore, err := os.Stat(mpPath)
	if err != nil {
		t.Fatal(err)
	}
	skillMarkerPath := filepath.Join(home, capsync.SkillStore, "skill-00", capsync.MarkerFile)
	markerInfoBefore, err := os.Stat(skillMarkerPath)
	if err != nil {
		t.Fatal(err)
	}

	runner.calls = nil
	rep = Apply(context.Background(), home, plan, runner)
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("steady-state apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("expected 0 codex calls on steady state, got %v", runner.calls)
	}
	mpInfoAfter, err := os.Stat(mpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(mpInfoBefore, mpInfoAfter) {
		t.Fatal("steady-state codex sync unexpectedly rebuilt marketplace")
	}
	markerInfoAfter, err := os.Stat(skillMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(markerInfoBefore, markerInfoAfter) {
		t.Fatal("steady-state skill sync unexpectedly re-extracted intact skill")
	}

	s0File := filepath.Join(home, capsync.SkillStore, "skill-00", "SKILL.md")
	makeWritableForTamperTest(t, s0File)
	if err := os.Remove(s0File); err != nil {
		t.Fatal(err)
	}
	s1File := filepath.Join(home, capsync.SkillStore, "skill-01", "scripts", "helper.sh")
	makeWritableForTamperTest(t, s1File)
	if err := os.WriteFile(s1File, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2File := filepath.Join(home, capsync.SkillStore, "skill-02", "README.md")
	makeWritableForTamperTest(t, s2File)
	if err := os.Remove(s2File); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", s2File); err != nil {
		t.Fatal(err)
	}
	p0Manifest := filepath.Join(home, codex.MarketplaceDir, "plugins", "codex-plg-00", ".codex-plugin", "plugin.json")
	makeWritableForTamperTest(t, p0Manifest)
	if err := os.Remove(p0Manifest); err != nil {
		t.Fatal(err)
	}
	p1Manifest := filepath.Join(home, codex.MarketplaceDir, "plugins", "codex-plg-01", ".codex-plugin", "plugin.json")
	makeWritableForTamperTest(t, p1Manifest)
	if err := os.WriteFile(p1Manifest, []byte(`{"name":"codex-plg-01","version":"tampered"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rep = Apply(context.Background(), home, plan, runner)
	if len(rep.Failures) > 0 || len(rep.Warnings) > 0 {
		t.Fatalf("repair apply issues: warnings=%v failures=%v", rep.Warnings, rep.Failures)
	}
	if b, err := os.ReadFile(s0File); err != nil || !strings.HasPrefix(string(b), "# skill-00\n") { //nolint:gosec // test temp dir
		t.Fatalf("deleted skill file was not repaired: err=%v len=%d", err, len(b))
	}
	if b, err := os.ReadFile(s1File); err != nil || len(b) < 1000 { //nolint:gosec // test temp dir
		t.Fatalf("truncated skill file was not repaired: err=%v len=%d", err, len(b))
	}
	if fi, err := os.Lstat(s2File); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("symlink-tampered skill file was not repaired: err=%v mode=%v", err, fi)
	}
	if b, err := os.ReadFile(p0Manifest); err != nil || !strings.Contains(string(b), `"0.2.0-og.1"`) { //nolint:gosec // test temp dir
		t.Fatalf("deleted codex plugin manifest was not repaired: err=%v content=%q", err, string(b))
	}
	if b, err := os.ReadFile(p1Manifest); err != nil || !strings.Contains(string(b), `"0.2.0-og.1"`) { //nolint:gosec // test temp dir
		t.Fatalf("tampered codex plugin manifest was not repaired: err=%v content=%q", err, string(b))
	}
}

func BenchmarkApply20Skills7Adapters_SteadyState(b *testing.B) {
	home := b.TempDir()
	plan := buildHugeCapabilityPlan(b, 20, 0)
	rep := Apply(context.Background(), home, plan, &spyRunner{})
	if len(rep.Failures) > 0 {
		b.Fatal(rep.Failures)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := Apply(context.Background(), home, plan, &spyRunner{})
		if len(r.Failures) > 0 {
			b.Fatal(r.Failures)
		}
	}
}

func BenchmarkApply20Skills7Adapters_Fresh(b *testing.B) {
	plan := buildHugeCapabilityPlan(b, 20, 0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		home := b.TempDir()
		r := Apply(context.Background(), home, plan, &spyRunner{})
		if len(r.Failures) > 0 {
			b.Fatal(r.Failures)
		}
	}
}

func BenchmarkCodexSync5Plugins_SteadyState(b *testing.B) {
	home := b.TempDir()
	plan := buildHugeCapabilityPlan(b, 0, 5)
	runner := &spyRunner{}
	e := capsync.Env{Home: home, Runner: runner, Report: &capsync.Report{}}
	if err := codex.ApplyCapabilities(context.Background(), e, plan); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e := capsync.Env{Home: home, Runner: runner, Report: &capsync.Report{}}
		if err := codex.ApplyCapabilities(context.Background(), e, plan); err != nil {
			b.Fatal(err)
		}
	}
}
