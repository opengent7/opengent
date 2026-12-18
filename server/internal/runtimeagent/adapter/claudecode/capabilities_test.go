package claudecode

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
	calls        []string
	missing      bool
	failContains string
	failOutput   []byte
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.failContains != "" && strings.Contains(call, f.failContains) {
		return f.failOutput, errors.New("command failed")
	}
	return nil, nil
}

func (f *fakeRunner) Has(string) bool { return !f.missing }

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // 测试临时目录
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestApplyCapabilities(t *testing.T) {
	home := t.TempDir()
	run := &fakeRunner{}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: run, Report: rep}
	ctx := context.Background()
	_ = os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"userID":"u","mcpServers":{"mine":{"type":"stdio","command":"x"},"jira":{"command":"member"}}}`), 0o600)
	_ = os.MkdirAll(filepath.Join(home, ".claude/skills/own"), 0o750)

	plan := capsync.Plan{
		Skills: []capsync.Skill{
			{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "v1", "bin/run.sh": "echo"})},
			{ID: "skl_2", Name: "codex-only", Agents: []string{"codex"}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "x"})},
			{ID: "skl_3", Name: "own", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "x"})},
		},
		MCP: []capsync.MCP{
			{
				ID: "mcp_1", Name: "scanner", Kind: "stdio", Command: "npx", Args: []string{"-y", "@acme/mcp@1.2.3"},
				Env: map[string]capsync.Value{"ACME_KEY": {Var: "ACME_KEY"}, "MODE": {Literal: "ro"}},
			},
			{
				ID: "mcp_2", Name: "remote", Kind: "remote", URL: "https://mcp.example.com/x", Transport: "streamable_http",
				Headers: map[string]capsync.Value{"Authorization": {Var: "OG_MCP_REMOTE_AUTHORIZATION"}},
			},
			{ID: "mcp_3", Name: "jira", Kind: "remote", URL: "https://jira.example.com", Transport: "sse"},
		},
		Plugins: []capsync.Plugin{
			{
				ID: "plg_1", Name: "sec", Agent: "claude-code", Tag: "0.3.0-og.1",
				Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sec","version":"0.3.0"}`, "commands/review.md": "x"}),
			},
			{ID: "plg_2", Name: "cx", Agent: "codex", Tag: "1.0.0-og.1", Zip: zipOf(t, map[string]string{".codex-plugin/plugin.json": `{"name":"cx"}`})},
		},
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude/skills/review/SKILL.md")); string(b) != "v1" { //nolint:gosec // 测试临时目录
		t.Fatalf("skill content: %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(home, ".claude/skills/review/bin/run.sh")); fi.Mode().Perm()&0o222 != 0 {
		t.Fatalf("managed files must be read-only: %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude/skills/codex-only")); err == nil {
		t.Fatal("a codex-only skill must not be installed for Claude Code")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude/skills/own", capsync.MarkerFile)); err == nil {
		t.Fatal("the member's own skill directory must not be replaced")
	}
	cfg := readJSON(t, filepath.Join(home, ".claude.json"))
	servers := cfg["mcpServers"].(map[string]any)
	if cfg["userID"] != "u" || servers["mine"] == nil || servers["jira"].(map[string]any)["command"] != "member" {
		t.Fatalf("member config must be kept: %v", cfg)
	}
	scanner := servers["scanner"].(map[string]any)
	if scanner["env"].(map[string]any)["ACME_KEY"] != "${ACME_KEY}" || scanner["env"].(map[string]any)["MODE"] != "ro" {
		t.Fatalf("stdio server: %v", scanner)
	}
	if servers["remote"].(map[string]any)["headers"].(map[string]any)["Authorization"] != "${OG_MCP_REMOTE_AUTHORIZATION}" {
		t.Fatalf("remote server: %v", servers["remote"])
	}
	if len(rep.Warnings) != 2 {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
	mp := readJSON(t, filepath.Join(home, MarketplaceDir, ".claude-plugin/marketplace.json"))
	if mp["name"] != "opengent" || len(mp["plugins"].([]any)) != 1 {
		t.Fatalf("marketplace: %v", mp)
	}
	pj := readJSON(t, filepath.Join(home, MarketplaceDir, "plugins/sec/.claude-plugin/plugin.json"))
	if pj["version"] != "0.3.0-og.1" {
		t.Fatalf("plugin version must be rewritten: %v", pj)
	}
	want := []string{
		"claude plugin marketplace add " + filepath.Join(home, MarketplaceDir) + " --scope user",
		"claude plugin marketplace update opengent",
		"claude plugin install sec@opengent --scope user",
		"claude plugin enable sec@opengent --scope user --json",
	}
	if strings.Join(run.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s", strings.Join(run.calls, "\n"))
	}

	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil || len(run.calls) != 0 {
		t.Fatalf("unchanged plan ran commands: %v %v", run.calls, err)
	}

	plan.Plugins[0].Tag = "0.3.0-og.2"
	plan.Skills = plan.Skills[:1]
	plan.Skills[0].Tag, plan.Skills[0].Zip = "2", zipOf(t, map[string]string{"SKILL.md": "v2"})
	plan.MCP = plan.MCP[:1]
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude/skills/review/SKILL.md")); string(b) != "v2" { //nolint:gosec // 测试临时目录
		t.Fatalf("updated skill: %q", b)
	}
	if !strings.Contains(strings.Join(run.calls, "\n"), "claude plugin update sec@opengent --scope user") {
		t.Fatalf("version change must update the plugin: %v", run.calls)
	}
	servers = readJSON(t, filepath.Join(home, ".claude.json"))["mcpServers"].(map[string]any)
	if servers["remote"] != nil || servers["scanner"] == nil || servers["mine"] == nil {
		t.Fatalf("managed entries must be replaced, member entries kept: %v", servers)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, capsync.Plan{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(run.calls, "\n"), "claude plugin uninstall sec@opengent --scope user") {
		t.Fatalf("removed plugin must be uninstalled: %v", run.calls)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude/skills/review")); err == nil {
		t.Fatal("removed skill must be deleted")
	}
	if _, err := os.Stat(filepath.Join(home, ".claude/skills/own")); err != nil {
		t.Fatal("member skill must be kept")
	}
	if servers = readJSON(t, filepath.Join(home, ".claude.json"))["mcpServers"].(map[string]any); len(servers) != 2 {
		t.Fatalf("only member servers remain: %v", servers)
	}
}

func TestEnablePluginFailureIsReported(t *testing.T) {
	for _, tc := range []struct {
		name          string
		output        string
		wantFailure   bool
		wantInstalled bool
	}{
		{name: "real failure", output: `{"command":"enable","outcome":"failed","failureCode":"permission_denied"}`, wantFailure: true},
		{
			name: "already enabled",
			output: `{"command":"enable","outcome":"failed","failureCode":"already_in_goal_state","alreadyInGoalState":true}` + "\n" +
				`Failed to enable plugin: already enabled`,
			wantInstalled: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			runner := &fakeRunner{failContains: "plugin enable", failOutput: []byte(tc.output)}
			report := &capsync.Report{}
			e := capsync.Env{Home: home, Runner: runner, Report: report}
			plugin := capsync.Plugin{
				Name: "sec", Agent: Agent, Tag: "1-og.1",
				Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sec"}`}),
			}
			if err := ApplyCapabilities(context.Background(), e, capsync.Plan{Plugins: []capsync.Plugin{plugin}}); err != nil {
				t.Fatal(err)
			}
			if got := len(report.Failures) > 0; got != tc.wantFailure {
				t.Fatalf("failure reported=%v, want %v: %v", got, tc.wantFailure, report.Failures)
			}
			_, installed := capsync.LoadPluginState(e, pluginState).Installed["sec"]
			if installed != tc.wantInstalled {
				t.Fatalf("installed state=%v, want %v", installed, tc.wantInstalled)
			}
		})
	}
}

func TestApplyWithoutClaudeCLI(t *testing.T) {
	rep := &capsync.Report{}
	e := capsync.Env{Home: t.TempDir(), Runner: &fakeRunner{missing: true}, Report: rep}
	err := ApplyCapabilities(context.Background(), e, capsync.Plan{Plugins: []capsync.Plugin{{
		Name: "sec", Agent: Agent, Tag: "1-og.1",
		Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sec"}`}),
	}}})
	if err != nil || len(rep.Failures) != 1 || !strings.Contains(rep.Failures[0], "claude is not installed") {
		t.Fatalf("err %v failures %v", err, rep.Failures)
	}
}

func TestPluginFailuresOmitCommandOutput(t *testing.T) {
	for _, command := range []string{"plugin marketplace add", "plugin enable"} {
		t.Run(command, func(t *testing.T) {
			report := &capsync.Report{}
			e := capsync.Env{
				Home: t.TempDir(), Report: report,
				Runner: &fakeRunner{failContains: command, failOutput: []byte("secret-command-output")},
			}
			plugin := capsync.Plugin{
				Name: "sample", Agent: Agent, Tag: "1",
				Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"sample"}`}),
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
		})
	}
}

func TestSyncPluginsSkipsRebuildWhenUnchangedAndSkipsEnableForUnchangedPlugin(t *testing.T) {
	home := t.TempDir()
	run := &fakeRunner{}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: run, Report: rep}
	ctx := context.Background()

	mkPlugin := func(name, tag string) capsync.Plugin {
		return capsync.Plugin{
			ID: "plg_" + name, Name: name, Agent: Agent, Tag: tag,
			Zip: zipOf(t, map[string]string{".claude-plugin/plugin.json": `{"name":"` + name + `","version":"1.0.0"}`}),
		}
	}

	plan := capsync.Plan{Plugins: []capsync.Plugin{
		mkPlugin("alpha", "1.0.0-og.1"),
		mkPlugin("beta", "1.0.0-og.1"),
	}}
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if len(rep.Failures) != 0 {
		t.Fatalf("unexpected failures: %v", rep.Failures)
	}

	// Sentinel file inside MarketplaceDir would be wiped by capsync.BuildMarketplace's archive.RemoveAll.
	sentinel := filepath.Join(home, MarketplaceDir, ".keep-sentinel")
	if err := os.WriteFile(sentinel, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 0 {
		t.Fatalf("unchanged plan must not invoke claude CLI: %v", run.calls)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("unchanged plan must skip BuildMarketplace rebuild (sentinel removed): %v", err)
	}

	// Update only beta; alpha stays unchanged and must NOT re-run claude plugin enable.
	plan.Plugins[1] = mkPlugin("beta", "1.0.0-og.2")
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{
		"claude plugin marketplace add " + filepath.Join(home, MarketplaceDir) + " --scope user",
		"claude plugin marketplace update opengent",
		"claude plugin update beta@opengent --scope user",
		"claude plugin enable beta@opengent --scope user --json",
	}
	if strings.Join(run.calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Fatalf("commands:\n%s\nwant:\n%s", strings.Join(run.calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	st := capsync.LoadPluginState(e, pluginState)
	if !st.Registered || st.Installed["alpha"] != "1.0.0-og.1" || st.Installed["beta"] != "1.0.0-og.2" {
		t.Fatalf("plugin state lost unchanged plugin or missed update: %+v", st)
	}

	// Deleting marketplace manifest on disk forces rebuild even when PluginState matches.
	manifestPath := filepath.Join(home, MarketplaceDir, ".claude-plugin", "marketplace.json")
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("missing marketplace manifest must be rebuilt: %v", err)
	}
	if len(run.calls) != 0 {
		t.Fatalf("rebuilding manifest for unchanged installed plugins must not re-run claude CLI: %v", run.calls)
	}

	// Deleting an extracted plugin directory forces BuildMarketplace rebuild even when marketplace.json exists.
	alphaPluginManifest := filepath.Join(home, MarketplaceDir, "plugins", "alpha", ".claude-plugin", "plugin.json")
	if err := os.Remove(alphaPluginManifest); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(alphaPluginManifest); err != nil {
		t.Fatalf("missing extracted plugin manifest must be rebuilt: %v", err)
	}

	// Manually disabling a managed plugin in .claude/settings.json must cause syncPlugins to re-enable it.
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"enabledPlugins":{"alpha@opengent":false,"beta@opengent":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	wantReenable := []string{
		"claude plugin marketplace add " + filepath.Join(home, MarketplaceDir) + " --scope user",
		"claude plugin marketplace update opengent",
		"claude plugin enable alpha@opengent --scope user --json",
	}
	if strings.Join(run.calls, "\n") != strings.Join(wantReenable, "\n") {
		t.Fatalf("manually disabled managed plugin must be re-enabled:\n%s\nwant:\n%s", strings.Join(run.calls, "\n"), strings.Join(wantReenable, "\n"))
	}

	// Empty .claude/settings.json is readable with no disabled entries and preserves the fast-skip path.
	if err := os.WriteFile(settingsPath, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 0 {
		t.Fatalf("empty settings.json must allow unchanged fast-skip: %v", run.calls)
	}

	// Directory at .claude/settings.json causes ReadFile error with empty bytes; must fail closed and re-enable all managed plugins.
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(settingsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil {
		t.Fatal(err)
	}
	wantFailClosed := []string{
		"claude plugin marketplace add " + filepath.Join(home, MarketplaceDir) + " --scope user",
		"claude plugin marketplace update opengent",
		"claude plugin enable alpha@opengent --scope user --json",
		"claude plugin enable beta@opengent --scope user --json",
	}
	if strings.Join(run.calls, "\n") != strings.Join(wantFailClosed, "\n") {
		t.Fatalf("directory at settings.json must fail closed and re-enable managed plugins:\n%s\nwant:\n%s", strings.Join(run.calls, "\n"), strings.Join(wantFailClosed, "\n"))
	}
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}

	// Unreadable .claude/settings.json (EACCES) must fail closed and re-enable all managed plugins.
	if os.Geteuid() != 0 {
		if err := os.WriteFile(settingsPath, []byte(`{"enabledPlugins":{"alpha@opengent":true}}`), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(settingsPath, 0o600) }) //nolint:gosec // restore test file permissions for TempDir cleanup
		run.calls = nil
		if err := ApplyCapabilities(ctx, e, plan); err != nil {
			t.Fatal(err)
		}
		if strings.Join(run.calls, "\n") != strings.Join(wantFailClosed, "\n") {
			t.Fatalf("unreadable settings.json must fail closed and re-enable managed plugins:\n%s\nwant:\n%s", strings.Join(run.calls, "\n"), strings.Join(wantFailClosed, "\n"))
		}
		_ = os.Chmod(settingsPath, 0o600) //nolint:gosec // restore test file permissions
	}
}
