package codex

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/opengent7/opengent/server/internal/capability/archive"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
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

type fakeRunner struct {
	calls      []string
	failOutput []byte
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.failOutput != nil {
		return f.failOutput, errors.New("command failed")
	}
	return nil, nil
}

func (f *fakeRunner) Has(string) bool { return true }

func readTOML(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // 测试临时目录
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := toml.Unmarshal(b, &out); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	return out
}

func TestApplyCapabilities(t *testing.T) {
	home := t.TempDir()
	run := &fakeRunner{}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: run, Report: rep}
	ctx := context.Background()
	_ = os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ConfigPath), []byte(`model = "old"
model_provider = "opengent"
approval_policy = "on-request"

[model_providers.opengent]
name = "OpenGent"
base_url = "https://old.example.com/v1"

[mcp_servers.mine]
command = "my-server"

[plugins."other@elsewhere"]
enabled = true
`), 0o600)

	plan := capsync.Plan{
		CodexProvider: &capsync.CodexProvider{Model: "gpt-6-luna", BaseURL: "https://llm.example.com/v1", EnvKey: "OPENAI_API_KEY"},
		Skills:        []capsync.Skill{{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "v1"})}},
		MCP: []capsync.MCP{
			{
				ID: "mcp_1", TenantID: "tnt_1", ProjectID: "prj_1", Name: "scanner", Version: 2,
				Kind: "stdio", Command: "npx", Args: []string{"-y", "@acme/mcp@1.2.3"},
				Env: map[string]capsync.Value{"ACME_KEY": {Var: "ACME_KEY"}, "MODE": {Literal: "ro"}},
			},
			{
				Name: "remote", Kind: "remote", URL: "https://mcp.example.com/x", Transport: "streamable_http",
				Headers: map[string]capsync.Value{"Authorization": {Var: "OG_MCP_REMOTE_AUTHORIZATION"}, "X-Team": {Literal: "core"}},
			},
			{Name: "legacy", Kind: "remote", URL: "https://sse.example.com", Transport: "sse"},
			{Name: "claude-only", Agents: []string{"claude-code"}, Kind: "stdio", Command: "x"},
		},
		Plugins: []capsync.Plugin{{
			ID: "plg_1", Name: "cf", Agent: "codex", Tag: "0.1.2-og.1",
			Zip: zipOf(t, map[string]string{".codex-plugin/plugin.json": `{"name":"cf","version":"0.1.2","skills":"./skills/"}`, "skills/a/SKILL.md": "x"}),
		}},
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	cfg := readTOML(t, filepath.Join(home, ConfigPath))
	if cfg["model"] != "gpt-6-luna" || cfg["model_provider"] != "opengent" || cfg["approval_policy"] != "on-request" {
		t.Fatalf("top-level keys: %v", cfg)
	}
	provider := cfg["model_providers"].(map[string]any)["opengent"].(map[string]any)
	if provider["base_url"] != "https://llm.example.com/v1" || provider["env_key"] != "OPENAI_API_KEY" || provider["wire_api"] != "responses" {
		t.Fatalf("provider must be replaced (platform-owned): %v", provider)
	}
	servers := cfg["mcp_servers"].(map[string]any)
	scanner := servers["scanner"].(map[string]any)
	if scanner["env"].(map[string]any)["MODE"] != "ro" || scanner["env_vars"].([]any)[0] != "ACME_KEY" || servers["mine"] == nil {
		t.Fatalf("stdio server: %v", servers)
	}
	remote := servers["remote"].(map[string]any)
	if remote["env_http_headers"].(map[string]any)["Authorization"] != "OG_MCP_REMOTE_AUTHORIZATION" || remote["http_headers"].(map[string]any)["X-Team"] != "core" {
		t.Fatalf("remote server: %v", remote)
	}
	if servers["legacy"] != nil || servers["claude-only"] != nil {
		t.Fatalf("unsupported or other-agent servers must be skipped: %v", servers)
	}
	if cfg["plugins"].(map[string]any)["other@elsewhere"] == nil {
		t.Fatal("member plugins must be kept")
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".codex/skills/review/SKILL.md")); string(b) != "v1" { //nolint:gosec // 测试临时目录
		t.Fatalf("skill: %q", b)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "SSE") {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
	want := "codex plugin marketplace add " + filepath.Join(home, MarketplaceDir) + "\ncodex plugin add cf@opengent"
	if strings.Join(run.calls, "\n") != want {
		t.Fatalf("commands:\n%s", strings.Join(run.calls, "\n"))
	}
	mp, _ := os.ReadFile(filepath.Join(home, MarketplaceDir, ".agents/plugins/marketplace.json"))     //nolint:gosec // 测试临时目录
	pj, _ := os.ReadFile(filepath.Join(home, MarketplaceDir, "plugins/cf/.codex-plugin/plugin.json")) //nolint:gosec // 同上
	if !strings.Contains(string(mp), `"path": "./plugins/cf"`) || !strings.Contains(string(pj), `"0.1.2-og.1"`) {
		t.Fatalf("marketplace:\n%s\n%s", mp, pj)
	}

	servers["scanner"] = map[string]any{"command": "member-overwrite"}
	servers["personal"] = map[string]any{"command": "personal-server"}
	b, err := toml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ConfigPath), b, 0o600); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	cfg = readTOML(t, filepath.Join(home, ConfigPath))
	servers = cfg["mcp_servers"].(map[string]any)
	if got := servers["scanner"].(map[string]any)["command"]; got != "npx" {
		t.Fatalf("managed server was not restored: %v", servers["scanner"])
	}
	if got := servers["personal"].(map[string]any)["command"]; got != "personal-server" {
		t.Fatalf("member server was not preserved: %v", servers)
	}
	state := readJSONState(t, filepath.Join(home, capsync.StateDir, "codex-config.json"))
	origin := state["sources"].(map[string]any)["mcp_servers"].(map[string]any)["scanner"].(map[string]any)
	if origin["source"] != "opengent" || origin["tenant_id"] != "tnt_1" || origin["project_id"] != "prj_1" ||
		origin["id"] != "mcp_1" || origin["name"] != "scanner" || origin["version"] != float64(2) {
		t.Fatalf("managed source metadata: %v", origin)
	}

	run.calls = nil
	if err := ApplyCapabilities(ctx, e, capsync.Plan{}); err != nil {
		t.Fatal(err)
	}
	cfg = readTOML(t, filepath.Join(home, ConfigPath))
	if cfg["model"] != nil || cfg["model_provider"] != nil || cfg["model_providers"] != nil || cfg["approval_policy"] != "on-request" {
		t.Fatalf("managed keys must be removed: %v", cfg)
	}
	if servers := cfg["mcp_servers"].(map[string]any); len(servers) != 2 || servers["mine"] == nil || servers["personal"] == nil {
		t.Fatalf("only member servers remain: %v", servers)
	}
	if strings.Join(run.calls, "\n") != "codex plugin remove cf@opengent" {
		t.Fatalf("commands: %v", run.calls)
	}
}

func readJSONState(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // 测试临时目录
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPluginFailureOmitsCommandOutput(t *testing.T) {
	report := &capsync.Report{}
	e := capsync.Env{
		Home: t.TempDir(), Report: report,
		Runner: &fakeRunner{failOutput: []byte("secret-command-output")},
	}
	plugin := capsync.Plugin{
		Name: "sample", Agent: Agent, Tag: "1",
		Zip: zipOf(t, map[string]string{".codex-plugin/plugin.json": `{"name":"sample"}`}),
	}
	if err := ApplyCapabilities(context.Background(), e, capsync.Plan{Plugins: []capsync.Plugin{plugin}}); err != nil {
		t.Fatal(err)
	}
	if len(report.Failures) == 0 {
		t.Fatal("command failure was not reported")
	}
	for _, failure := range report.Failures {
		if strings.Contains(failure, "secret-command-output") {
			t.Fatal("command output leaked into the sync report")
		}
	}
}

func makeWritableCodexTest(t *testing.T, p string) {
	t.Helper()
	_ = os.Chmod(filepath.Dir(p), 0o700) //nolint:gosec // test fixture tamper setup
	_ = os.Chmod(p, 0o600)
}

func TestCodexMarketplaceIntegrityVerificationAndRebuild(t *testing.T) {
	home := t.TempDir()
	run := &fakeRunner{}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: run, Report: rep}
	ctx := context.Background()

	origSkill := "codex plugin skill body v1"
	plan := capsync.Plan{
		Plugins: []capsync.Plugin{{
			ID: "plg_1", Name: "cf", Agent: Agent, Tag: "0.1.2-og.1",
			Zip: zipOf(t, map[string]string{
				".codex-plugin/plugin.json": `{"name":"cf","version":"0.1.2","skills":"./skills/"}`,
				"skills/a/SKILL.md":         origSkill,
			}),
		}},
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}

	mpRoot := filepath.Join(home, MarketplaceDir)
	mpJSONPath := filepath.Join(mpRoot, ".agents", "plugins", "marketplace.json")
	skillFilePath := filepath.Join(mpRoot, "plugins", "cf", "skills", "a", "SKILL.md")

	mpOrigBytes, err := os.ReadFile(mpJSONPath) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	mpInfoBefore, err := os.Stat(mpJSONPath)
	if err != nil {
		t.Fatal(err)
	}

	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 0 {
		t.Fatalf("steady-state sync unexpectedly ran commands: %v", run.calls)
	}
	mpInfoAfter, err := os.Stat(mpJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(mpInfoBefore, mpInfoAfter) {
		t.Fatal("steady-state sync unexpectedly rebuilt intact marketplace")
	}

	makeWritableCodexTest(t, mpJSONPath)
	corruptMP := strings.Repeat("{", len(mpOrigBytes))
	if err := os.WriteFile(mpJSONPath, []byte(corruptMP), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(mpJSONPath); err != nil || string(got) != string(mpOrigBytes) { //nolint:gosec // test temp dir
		t.Fatalf("corrupted marketplace.json was not repaired: err=%v got=%q", err, string(got))
	}

	makeWritableCodexTest(t, skillFilePath)
	if err := os.WriteFile(skillFilePath, []byte(strings.Repeat("Z", len(origSkill))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(skillFilePath); err != nil || string(got) != origSkill { //nolint:gosec // test temp dir
		t.Fatalf("equal-length tampered plugin file was not repaired: err=%v got=%q", err, string(got))
	}

	extraFile := filepath.Join(mpRoot, "plugins", "cf", "evil.sh")
	_ = os.Chmod(filepath.Dir(extraFile), 0o700)                                            //nolint:gosec // test fixture
	if err := os.WriteFile(extraFile, []byte("#!/bin/sh\necho bad\n"), 0o700); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(extraFile); !os.IsNotExist(err) {
		t.Fatalf("extra file inside plugin was not removed on rebuild: err=%v", err)
	}

	extDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(extDir, "SKILL.md"), []byte(origSkill), 0o600); err != nil {
		t.Fatal(err)
	}
	skillsADir := filepath.Join(mpRoot, "plugins", "cf", "skills", "a")
	makeWritableCodexTest(t, skillFilePath)
	_ = os.Chmod(filepath.Dir(skillsADir), 0o700) //nolint:gosec // test fixture
	if err := os.RemoveAll(skillsADir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, skillsADir); err != nil {
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(skillsADir); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		t.Fatalf("symlink inside marketplace plugin was not replaced: err=%v mode=%v", err, fi)
	}

	updatedSkill := "codex plugin skill body v2"
	updatedPlan := capsync.Plan{
		Plugins: []capsync.Plugin{{
			ID: "plg_1", Name: "cf", Agent: Agent, Tag: "0.1.2-og.1",
			Zip: zipOf(t, map[string]string{
				".codex-plugin/plugin.json": `{"name":"cf","version":"0.1.2","skills":"./skills/"}`,
				"skills/a/SKILL.md":         updatedSkill,
			}),
		}},
	}
	if err := ApplyCapabilities(ctx, e, updatedPlan); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(skillFilePath); err != nil || string(got) != updatedSkill { //nolint:gosec // test temp dir
		t.Fatalf("same-version different-content update did not rebuild: err=%v got=%q", err, string(got))
	}
}

func TestCodexMarketplacePermissionOnlyTamperingRebuilds(t *testing.T) {
	home := t.TempDir()
	run := &fakeRunner{}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: run, Report: rep}
	ctx := context.Background()

	zipBytes, _, err := (archive.Files{
		".codex-plugin/plugin.json": {Data: []byte(`{"name":"cf","version":"0.1.2","skills":"./skills/"}`), Exec: false},
		"skills/a/SKILL.md":         {Data: []byte("codex skill doc"), Exec: false},
		"scripts/run.sh":            {Data: []byte("#!/bin/sh\necho ok\n"), Exec: true},
	}).Zip()
	if err != nil {
		t.Fatal(err)
	}
	plan := capsync.Plan{
		Plugins: []capsync.Plugin{{
			ID: "plg_perm", Name: "cf", Agent: Agent, Tag: "0.1.2-og.1", Zip: zipBytes,
		}},
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}

	mpRoot := filepath.Join(home, MarketplaceDir)
	mpJSONPath := filepath.Join(mpRoot, ".agents", "plugins", "marketplace.json")
	skillFilePath := filepath.Join(mpRoot, "plugins", "cf", "skills", "a", "SKILL.md")
	scriptPath := filepath.Join(mpRoot, "plugins", "cf", "scripts", "run.sh")

	if fi, err := os.Lstat(scriptPath); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("expected plugin script mode 0555, got err=%v mode=%04o", err, fi.Mode().Perm())
	}
	if fi, err := os.Lstat(skillFilePath); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("expected plugin file mode 0444, got err=%v mode=%04o", err, fi.Mode().Perm())
	}

	mpBefore, err := os.Stat(mpJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	mpAfter, err := os.Stat(mpJSONPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 0 || !os.SameFile(mpBefore, mpAfter) {
		t.Fatalf("steady-state sync unexpectedly rebuilt intact marketplace: calls=%v", run.calls)
	}

	// Permission-only tamper 1: strip exec bit from plugin script (0555 -> 0444).
	if err := os.Chmod(scriptPath, 0o444); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(scriptPath); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("plugin script chmod 0444 was not repaired to 0555: err=%v mode=%04o", err, fi.Mode().Perm())
	}

	// Permission-only tamper 2: make read-only plugin file writable (0444 -> 0644).
	if err := os.Chmod(skillFilePath, 0o644); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(skillFilePath); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("plugin SKILL.md chmod 0644 was not repaired to 0444: err=%v mode=%04o", err, fi.Mode().Perm())
	}

	// Permission-only tamper 3: make marketplace.json writable (0444 -> 0644).
	if err := os.Chmod(mpJSONPath, 0o644); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(mpJSONPath); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("marketplace.json chmod 0644 was not repaired to 0444: err=%v mode=%04o", err, fi.Mode().Perm())
	}
}
