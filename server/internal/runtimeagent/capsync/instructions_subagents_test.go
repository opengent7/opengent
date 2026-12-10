package capsync

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncInstructionsPreservesUserContentAndCleansUp(t *testing.T) {
	home := t.TempDir()
	env := Env{Home: home, Report: &Report{}}
	target := filepath.Join(home, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("# My personal notes\nKeep this.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := SyncInstructions(env, ".claude/CLAUDE.md", []Instruction{
		{ID: "ist_1", Name: "coding-rules", Content: "## Rules\nAlways test."},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, "My personal notes") || !strings.Contains(text, "Always test.") {
		t.Fatalf("expected merged content, got:\n%s", text)
	}

	// Removing all instructions removes only the managed block, preserving user notes.
	if err := SyncInstructions(env, ".claude/CLAUDE.md", nil); err != nil {
		t.Fatal(err)
	}
	got2, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got2), "OPENGENT:MANAGED") || !strings.Contains(string(got2), "My personal notes") {
		t.Fatalf("expected clean user notes only, got:\n%s", string(got2))
	}
}

func TestSyncSubagentsWritesFrontmatterAndRespectsManagedOnly(t *testing.T) {
	home := t.TempDir()
	rep := &Report{}
	env := Env{Home: home, Report: rep}
	dir := filepath.Join(home, ".claude", "agents")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "custom.md"), []byte("user agent"), 0o600); err != nil {
		t.Fatal(err)
	}

	items := []Subagent{
		{ID: "sag_1", Name: "reviewer", Description: "Security reviewer", Model: "claude-sonnet-4-5", Tools: []string{"Read", "Grep"}, Prompt: "Audit code carefully."},
	}
	if err := SyncSubagents(env, ".claude/agents", "claude-code", items, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "reviewer.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "name: reviewer") || !strings.Contains(string(raw), "tools: Read, Grep") || !strings.Contains(string(raw), "Audit code carefully.") {
		t.Fatalf("unexpected subagent markdown:\n%s", string(raw))
	}
	if _, err := os.Stat(filepath.Join(dir, "custom.md")); err != nil {
		t.Fatalf("user subagent should be preserved when managedOnly=false")
	}

	if err := SyncSubagents(env, ".claude/agents", "claude-code", items, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom.md")); !os.IsNotExist(err) {
		t.Fatalf("unmanaged subagent should be pruned when managedOnly=true")
	}
}

func TestSyncSubagentsPerAgentFormatsYAMLEscapingAndSymlinkRejection(t *testing.T) {
	home := t.TempDir()
	rep := &Report{}
	env := Env{Home: home, Report: rep}

	// OpenCode format: mode: subagent + tools map + safely escaped YAML injection in description.
	items := []Subagent{
		{
			ID:          "sag_oc",
			Name:        "auditor",
			Description: "Review code\nmode: admin\npermission: allow",
			Model:       "anthropic/claude-sonnet-4-6",
			Tools:       []string{"read", "grep"},
			Prompt:      "Inspect carefully.",
		},
	}
	if err := SyncSubagents(env, ".config/opencode/agents", "opencode", items, false); err != nil {
		t.Fatal(err)
	}
	ocRaw, err := os.ReadFile(filepath.Join(home, ".config/opencode/agents/auditor.md"))
	if err != nil {
		t.Fatal(err)
	}
	ocText := string(ocRaw)
	if !strings.Contains(ocText, "mode: subagent") || !strings.Contains(ocText, "read: true") || !strings.Contains(ocText, "grep: true") {
		t.Fatalf("expected opencode mode & tools map, got:\n%s", ocText)
	}
	if strings.Contains(ocText, "\nmode: admin\n") {
		t.Fatalf("YAML frontmatter injection must be escaped, got:\n%s", ocText)
	}

	// Qwen-Code format: YAML list for tools.
	if err := SyncSubagents(env, ".qwen/agents", "qwen-code", items, false); err != nil {
		t.Fatal(err)
	}
	qwenRaw, err := os.ReadFile(filepath.Join(home, ".qwen/agents/auditor.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(qwenRaw), "tools:\n    - read\n    - grep") && !strings.Contains(string(qwenRaw), "tools:\n  - read\n  - grep") {
		t.Fatalf("expected YAML sequence tools for qwen-code, got:\n%s", string(qwenRaw))
	}

	// Codex native .toml format: name, description, model, model_reasoning_effort, developer_instructions.
	codexItems := []Subagent{
		{
			ID:          "sag_cx",
			Name:        "auditor",
			Description: "Review code carefully",
			Model:       "gpt-5.4",
			Effort:      "high",
			Prompt:      "Inspect carefully.\n\nReport bugs only.",
		},
	}
	if err := SyncSubagents(env, ".codex/agents", "codex", codexItems, false); err != nil {
		t.Fatal(err)
	}
	codexRaw, err := os.ReadFile(filepath.Join(home, ".codex/agents/auditor.toml"))
	if err != nil {
		t.Fatal(err)
	}
	codexText := string(codexRaw)
	if !strings.Contains(codexText, "name = 'auditor'") && !strings.Contains(codexText, `name = "auditor"`) {
		t.Fatalf("expected codex subagent name in TOML, got:\n%s", codexText)
	}
	if !strings.Contains(codexText, "model_reasoning_effort = 'high'") && !strings.Contains(codexText, `model_reasoning_effort = "high"`) {
		t.Fatalf("expected codex model_reasoning_effort in TOML, got:\n%s", codexText)
	}
	if !strings.Contains(codexText, "developer_instructions =") || !strings.Contains(codexText, "Report bugs only.") {
		t.Fatalf("expected codex developer_instructions in TOML, got:\n%s", codexText)
	}
	// Removing Codex subagent cleans up stale managed .toml file.
	if err := SyncSubagents(env, ".codex/agents", "codex", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex/agents/auditor.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected removed codex subagent .toml to be cleaned up")
	}

	// Claude Code includes effort in YAML frontmatter, while Cursor omits it.
	if err := SyncSubagents(env, ".claude/agents", "claude-code", codexItems, false); err != nil {
		t.Fatal(err)
	}
	claudeRaw, err := os.ReadFile(filepath.Join(home, ".claude/agents/auditor.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(claudeRaw), "effort: high") {
		t.Fatalf("expected claude-code subagent effort frontmatter, got:\n%s", string(claudeRaw))
	}
	if err := SyncSubagents(env, ".cursor/agents", "cursor", codexItems, false); err != nil {
		t.Fatal(err)
	}
	cursorRaw, err := os.ReadFile(filepath.Join(home, ".cursor/agents/auditor.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cursorRaw), "effort:") {
		t.Fatalf("cursor subagent should not emit effort frontmatter, got:\n%s", string(cursorRaw))
	}

	// Pi: unsupported agent warns and skips without creating files.
	if err := SyncSubagents(env, ".pi/agent/agents", "pi", items, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi/agent/agents/auditor.md")); !os.IsNotExist(err) {
		t.Fatalf("pi subagent should be skipped")
	}

	// Cursor .mdc instructions include alwaysApply: true frontmatter.
	if err := SyncInstructions(env, ".cursor/rules/opengent-managed.mdc", []Instruction{
		{ID: "ist_c", Name: "rule1", Content: "Always check errors."},
	}); err != nil {
		t.Fatal(err)
	}
	mdcRaw, err := os.ReadFile(filepath.Join(home, ".cursor/rules/opengent-managed.mdc"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(mdcRaw), "---\n") || !strings.Contains(string(mdcRaw), "alwaysApply: true\n---") {
		t.Fatalf("expected Cursor .mdc frontmatter, got:\n%s", string(mdcRaw))
	}

	// Corrupt managed block (BEGIN without END) must recover cleanly without duplicating or losing user prefix.
	corruptPath := filepath.Join(home, ".claude/CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(corruptPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptPath, []byte("# User Notes\n\n"+managedInstructionStart+"\nstale broken block\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SyncInstructions(env, ".claude/CLAUDE.md", []Instruction{
		{ID: "ist_2", Name: "fresh", Content: "Fresh content."},
	}); err != nil {
		t.Fatal(err)
	}
	fixedRaw, err := os.ReadFile(corruptPath)
	if err != nil {
		t.Fatal(err)
	}
	fixed := string(fixedRaw)
	if !strings.Contains(fixed, "# User Notes") || !strings.Contains(fixed, "Fresh content.") || strings.Contains(fixed, "stale broken block") {
		t.Fatalf("expected corrupt managed block recovery, got:\n%s", fixed)
	}

	// Symlink target must be rejected.
	outside := filepath.Join(t.TempDir(), "escape.md")
	symTarget := filepath.Join(home, ".claude/SYMLINK.md")
	if err := os.Symlink(outside, symTarget); err != nil {
		t.Fatal(err)
	}
	if err := SyncInstructions(env, ".claude/SYMLINK.md", []Instruction{
		{ID: "ist_s", Name: "bad", Content: "Should not follow symlink"},
	}); err == nil {
		t.Fatalf("expected symlink target to be rejected")
	}

	// Codex effort="max" must downgrade to "xhigh" (Codex max supported ReasoningEffort).
	if err := SyncSubagents(env, ".codex/agents", "codex", []Subagent{
		{ID: "sub_max", Name: "deep-reviewer", Description: "Deep review", Effort: "max", Prompt: "Check invariants."},
	}, false); err != nil {
		t.Fatal(err)
	}
	maxToml, err := os.ReadFile(filepath.Join(home, ".codex/agents/deep-reviewer.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(maxToml), "model_reasoning_effort = 'xhigh'") && !strings.Contains(string(maxToml), `model_reasoning_effort = "xhigh"`) {
		t.Fatalf("expected max effort downgraded to xhigh in codex toml, got:\n%s", string(maxToml))
	}

	// Non-managedOnly SyncSubagents must preserve pre-existing hand-written member subagent files and warn.
	userSubPath := filepath.Join(home, ".claude/agents/member-owned.md")
	if err := os.MkdirAll(filepath.Dir(userSubPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userSubPath, []byte("# member custom agent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnEnv := Env{Home: home, Report: &Report{}}
	if err := SyncSubagents(warnEnv, ".claude/agents", "claude-code", []Subagent{
		{ID: "sub_collide", Name: "member-owned", Prompt: "Platform override attempt"},
	}, false); err != nil {
		t.Fatal(err)
	}
	gotUserSub, _ := os.ReadFile(userSubPath)
	if string(gotUserSub) != "# member custom agent\n" || len(warnEnv.Report.Warnings) == 0 {
		t.Fatalf("expected pre-existing unmanaged subagent preserved with warning, content=%q warnings=%v", string(gotUserSub), warnEnv.Report.Warnings)
	}
}
