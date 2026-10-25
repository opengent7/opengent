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

// fakeRunner 记录执行的命令。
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
	// 成员自己的配置与 Skill：必须保留。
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
	// Skill：托管目录只读、带标记；只适用于 Codex 的不安装；与成员目录冲突的跳过。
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
	// MCP：托管条目引用环境变量；成员的条目保留，同名的不覆盖。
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
	if len(rep.Warnings) != 2 { // own skill + member's jira
		t.Fatalf("warnings: %v", rep.Warnings)
	}
	// 插件：本地市场（版本改写）+ claude 命令。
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

	// 第二次同步没有变化：不执行命令。
	run.calls = nil
	if err := ApplyCapabilities(ctx, e, plan); err != nil || len(run.calls) != 0 {
		t.Fatalf("unchanged plan ran commands: %v %v", run.calls, err)
	}

	// 版本变化、移除 Skill 与 MCP、移除插件。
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
