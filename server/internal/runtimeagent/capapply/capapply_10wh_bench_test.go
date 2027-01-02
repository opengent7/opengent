package capapply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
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

type trackedFileKey struct {
	dev   uint64
	ino   uint64
	mtime int64
}

func snapshotFileKey(path string) (trackedFileKey, bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return trackedFileKey{}, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return trackedFileKey{}, false
	}
	return trackedFileKey{
		dev:   uint64(st.Dev), //nolint:gosec // dev/ino are non-negative POSIX identifiers
		ino:   uint64(st.Ino),
		mtime: fi.ModTime().UnixNano(),
	}, true
}

func buildNoOpBenchmarkPlan(tb testing.TB, skillCount, mcpCount, subagentCount int) (capsync.Plan, map[string]string) {
	tb.Helper()
	skills := make([]capsync.Skill, 0, skillCount)
	preVerified := make(map[string]string, skillCount)
	managedStates := make([]capsync.ManagedSkillState, 0, 5)
	for i := 0; i < skillCount; i++ {
		name := fmt.Sprintf("skill-%03d", i)
		z := zipOfTB(tb, map[string]string{
			"SKILL.md": fmt.Sprintf("# %s\nManaged skill documentation.\n", name),
		})
		sum := sha256.Sum256(z)
		preVerified[name] = hex.EncodeToString(sum[:])
		skills = append(skills, capsync.Skill{
			ID:   fmt.Sprintf("skl_%03d", i),
			Name: name,
			Tag:  "1.0.0-og.1",
			Zip:  z,
		})
		if i < 5 {
			managedStates = append(managedStates, capsync.ManagedSkillState{
				WinningCapabilityID: fmt.Sprintf("skl_%03d", i),
				SkillName:           name,
				EffectiveMode:       domain.ModeDefault,
				Enabled:             true,
			})
		}
	}

	mcps := make([]capsync.MCP, 0, mcpCount)
	for i := 0; i < mcpCount; i++ {
		var disabled []string
		if i < 2 {
			disabled = []string{"dangerous_tool", "legacy_tool"}
		}
		mcps = append(mcps, capsync.MCP{
			ID:            fmt.Sprintf("mcp_%02d", i),
			Name:          fmt.Sprintf("server-%02d", i),
			Kind:          "remote",
			URL:           fmt.Sprintf("https://mcp-%02d.example.test/sse", i),
			Transport:     "http",
			DisabledTools: disabled,
			Version:       1,
		})
	}

	subagents := make([]capsync.Subagent, 0, subagentCount)
	for i := 0; i < subagentCount; i++ {
		subagents = append(subagents, capsync.Subagent{
			ID:          fmt.Sprintf("sag_%02d", i),
			Name:        fmt.Sprintf("reviewer-%02d", i),
			Description: fmt.Sprintf("Reviewer %d", i),
			Model:       "gpt-5.4",
			Tools:       []string{"Read", "Grep"},
			Prompt:      "Inspect code thoroughly.",
			Version:     1,
		})
	}

	plan := capsync.Plan{
		ManagedOnly:        true,
		Revision:           1,
		Skills:             skills,
		ManagedSkillStates: managedStates,
		MCP:                mcps,
		Subagents:          subagents,
	}
	return plan, preVerified
}

func seedSharedAgentSkills(tb testing.TB, home string, count int) {
	tb.Helper()
	root := filepath.Join(home, ".agents", "skills")
	if err := os.MkdirAll(root, 0o750); err != nil {
		tb.Fatal(err)
	}
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("shared-skill-%03d", i)
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			tb.Fatal(err)
		}
		markerRaw, _ := json.Marshal(map[string]string{
			"source": "opengent",
			"id":     fmt.Sprintf("skl_shared_%03d", i),
			"tag":    "1.0.0-og.1",
		})
		if err := os.WriteFile(filepath.Join(dir, capsync.MarkerFile), markerRaw, 0o444); err != nil { //nolint:gosec // test marker file
			tb.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name+"\n"), 0o444); err != nil { //nolint:gosec // test skill file
			tb.Fatal(err)
		}
	}
}

func trackedSteadyStatePaths(home string) []string {
	rels := []string{
		claudecode.UserConfig,
		".claude/settings.json",
		codex.ConfigPath,
		opencode.UserConfig,
		pi.MCPConfig,
		antigravity.MCPConfig,
		qwencode.SettingsConfig,
		cursor.MCPConfig,
		capsync.StateDir + "/claude-mcp.json",
		capsync.StateDir + "/claude-mcp-tools-deny.json",
		capsync.StateDir + "/codex-config.json",
		capsync.StateDir + "/opencode-mcp.json",
		capsync.StateDir + "/pi-mcp.json",
		capsync.StateDir + "/antigravity-mcp.json",
		capsync.StateDir + "/qwencode-mcp.json",
		capsync.StateDir + "/cursor-mcp.json",
		claudecode.SubagentsDir + "/" + capsync.MarkerFile,
		codex.SubagentsDir + "/" + capsync.MarkerFile,
		opencode.SubagentsDir + "/" + capsync.MarkerFile,
		antigravity.SubagentsDir + "/" + capsync.MarkerFile,
		qwencode.SubagentsDir + "/" + capsync.MarkerFile,
		cursor.SubagentsDir + "/" + capsync.MarkerFile,
		managedSkillsLedgerRelPath,
	}
	out := make([]string, len(rels))
	for i, r := range rels {
		out[i] = filepath.Join(home, filepath.FromSlash(r))
	}
	return out
}

func BenchmarkPerf10WHCapApplyNoOp_7Adapters_100Skills(b *testing.B) {
	home := b.TempDir()
	plan, preVerified := buildNoOpBenchmarkPlan(b, 100, 10, 5)
	seedSharedAgentSkills(b, home, 100)

	rep := Apply(context.Background(), home, plan, &spyRunner{})
	if len(rep.Failures) > 0 {
		b.Fatalf("initial apply failures: %v", rep.Failures)
	}

	steadyPlan := plan
	steadyPlan.PreVerifiedSkills = preVerified
	steadyPlan.Skills = make([]capsync.Skill, len(plan.Skills))
	for i, s := range plan.Skills {
		s.Zip = nil
		steadyPlan.Skills[i] = s
	}

	rep = Apply(context.Background(), home, steadyPlan, &spyRunner{})
	if len(rep.Failures) > 0 {
		b.Fatalf("warmup steady apply failures: %v", rep.Failures)
	}

	tracked := trackedSteadyStatePaths(home)
	past := time.Unix(1_700_000_000, 0)
	beforeKeys := make([]trackedFileKey, len(tracked))
	for i, p := range tracked {
		_ = os.Chtimes(p, past, past)
		k, ok := snapshotFileKey(p)
		if !ok {
			b.Fatalf("expected tracked steady-state file to exist: %s", p)
		}
		beforeKeys[i] = k
	}

	var totalRewrites int64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := Apply(context.Background(), home, steadyPlan, &spyRunner{})
		if len(r.Failures) > 0 {
			b.Fatal(r.Failures)
		}
		b.StopTimer()
		for j, p := range tracked {
			after, ok := snapshotFileKey(p)
			if !ok || after != beforeKeys[j] {
				totalRewrites++
				_ = os.Chtimes(p, past, past)
				beforeKeys[j], _ = snapshotFileKey(p)
			}
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(totalRewrites)/float64(b.N), "rewrites/op")
}

func TestCapApplyNoOpZeroRewritesAndSecurityRepair(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	plan, preVerified := buildNoOpBenchmarkPlan(t, 20, 10, 5)
	seedSharedAgentSkills(t, home, 20)

	unmanagedDir := filepath.Join(home, ".agents", "skills", "rogue-skill")
	if err := os.MkdirAll(unmanagedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedDir, "SKILL.md"), []byte("# rogue\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep := Apply(context.Background(), home, plan, &spyRunner{})
	if len(rep.Failures) > 0 {
		t.Fatalf("initial apply failures: %v", rep.Failures)
	}
	if _, err := os.Stat(unmanagedDir); !os.IsNotExist(err) {
		t.Fatalf("unmanaged skill in .agents/skills was not removed: %v", err)
	}
	foundRogueRemoved := false
	for _, r := range rep.Removed {
		if r == "codex skill rogue-skill" {
			foundRogueRemoved = true
		}
	}
	if !foundRogueRemoved {
		t.Fatalf("expected Report.Removed to contain codex skill rogue-skill, got %v", rep.Removed)
	}

	steadyPlan := plan
	steadyPlan.PreVerifiedSkills = preVerified
	steadyPlan.Skills = make([]capsync.Skill, len(plan.Skills))
	for i, s := range plan.Skills {
		s.Zip = nil
		steadyPlan.Skills[i] = s
	}

	tracked := trackedSteadyStatePaths(home)
	past := time.Unix(1_700_000_000, 0)
	beforeKeys := make([]trackedFileKey, len(tracked))
	for i, p := range tracked {
		_ = os.Chtimes(p, past, past)
		k, ok := snapshotFileKey(p)
		if !ok {
			t.Fatalf("missing steady-state file: %s", p)
		}
		beforeKeys[i] = k
	}

	rep2 := Apply(context.Background(), home, steadyPlan, &spyRunner{})
	if len(rep2.Failures) > 0 {
		t.Fatalf("steady-state apply failures: %v", rep2.Failures)
	}
	for i, p := range tracked {
		after, ok := snapshotFileKey(p)
		if !ok || after != beforeKeys[i] {
			t.Fatalf("steady-state no-op unexpectedly rewrote %s", p)
		}
	}

	modeTargets := []struct {
		rel      string
		badMode  os.FileMode
		wantMode os.FileMode
	}{
		{claudecode.UserConfig, 0o644, 0o600},
		{".claude/settings.json", 0o644, 0o600},
		{capsync.StateDir + "/claude-mcp.json", 0o644, 0o600},
		{capsync.StateDir + "/claude-mcp-tools-deny.json", 0o644, 0o600},
		{claudecode.SubagentsDir + "/" + capsync.MarkerFile, 0o600, 0o644},
		{managedSkillsLedgerRelPath, 0o644, 0o600},
	}
	for _, tc := range modeTargets {
		full := filepath.Join(home, filepath.FromSlash(tc.rel))
		if err := os.Chmod(full, tc.badMode); err != nil { //nolint:gosec // intentional test mode tamper
			t.Fatal(err)
		}
	}
	rep3 := Apply(context.Background(), home, steadyPlan, &spyRunner{})
	if len(rep3.Failures) > 0 {
		t.Fatalf("mode repair apply failures: %v", rep3.Failures)
	}
	for _, tc := range modeTargets {
		full := filepath.Join(home, filepath.FromSlash(tc.rel))
		fi, err := os.Lstat(full)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != tc.wantMode {
			t.Fatalf("file %s mode = %#o, want %#o", tc.rel, fi.Mode().Perm(), tc.wantMode)
		}
	}

	symlinkTargets := []string{
		claudecode.UserConfig,
		".claude/settings.json",
		capsync.StateDir + "/claude-mcp.json",
		capsync.StateDir + "/claude-mcp-tools-deny.json",
		managedSkillsLedgerRelPath,
	}
	for _, rel := range symlinkTargets {
		full := filepath.Join(home, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full) //nolint:gosec // test temp dir
		if err != nil {
			t.Fatal(err)
		}
		decoy := full + ".decoy"
		if err := os.WriteFile(decoy, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(full); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(decoy, full); err != nil {
			t.Fatal(err)
		}
	}
	rep4 := Apply(context.Background(), home, steadyPlan, &spyRunner{})
	if len(rep4.Failures) > 0 {
		t.Fatalf("symlink replacement apply failures: %v", rep4.Failures)
	}
	for _, rel := range symlinkTargets {
		full := filepath.Join(home, filepath.FromSlash(rel))
		fi, err := os.Lstat(full)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			t.Fatalf("file %s remained a symlink after apply (mode=%v)", rel, fi.Mode())
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("replaced file %s mode = %#o, want 0600", rel, fi.Mode().Perm())
		}
	}

	manifestPath := filepath.Join(home, filepath.FromSlash(claudecode.SubagentsDir+"/"+capsync.MarkerFile))
	rawManifest, err := os.ReadFile(manifestPath) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	manifestDecoy := manifestPath + ".decoy"
	if err := os.WriteFile(manifestDecoy, rawManifest, 0o644); err != nil { //nolint:gosec // test decoy file
		t.Fatal(err)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(manifestDecoy, manifestPath); err != nil {
		t.Fatal(err)
	}
	rep5 := Apply(context.Background(), home, steadyPlan, &spyRunner{})
	if len(rep5.Failures) == 0 {
		t.Fatal("expected symlinked subagents manifest to fail closed")
	}

	errHome := t.TempDir()
	badAgentsFile := filepath.Join(errHome, ".agents")
	if err := os.WriteFile(badAgentsFile, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	envErr := capsync.Env{Home: errHome, Report: &capsync.Report{}, CleanedSkillRoots: map[string]bool{}}
	if err := capsync.RemoveUnmanagedSkills(envErr, ".agents/skills", "codex"); err == nil {
		t.Fatal("expected non-dir .agents component error")
	}
	if err := capsync.RemoveUnmanagedSkills(envErr, ".agents/skills", "opencode"); err == nil {
		t.Fatal("failed RemoveUnmanagedSkills must not cache cleaned root")
	}
}
