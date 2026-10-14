//go:build agentcli

// 用真实的 codex 命令验证插件安装与 config.toml 合并（需要本机安装 Codex；go test -tags=agentcli）。
// HOME 与 CODEX_HOME 指向临时目录，不影响本机配置。
package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestRealCodexCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: capsync.ExecRunner{Dir: home}, Report: rep}
	if !e.Runner.Has("codex") {
		t.Skip("codex is not installed")
	}
	plugin := func(tag string) capsync.Plugin {
		return capsync.Plugin{Name: "cf", Agent: Agent, Tag: tag, Zip: zipOf(t, map[string]string{
			".codex-plugin/plugin.json": `{"name":"cf","version":"0.1.2","description":"test","skills":"./skills/"}`, "skills/a/SKILL.md": "---\nname: a\ndescription: a\n---\nx",
		})}
	}
	plan := capsync.Plan{
		CodexProvider: &capsync.CodexProvider{Model: "gpt-6-luna", BaseURL: "https://llm.example.com/v1", EnvKey: "OPENAI_API_KEY"},
		MCP:           []capsync.MCP{{Name: "scanner", Kind: "stdio", Command: "echo", Env: map[string]capsync.Value{"ACME_KEY": {Var: "ACME_KEY"}}}},
		Plugins:       []capsync.Plugin{plugin("0.1.2-og.1")},
	}
	ctx := context.Background()
	list := func() string {
		out, err := exec.Command("codex", "plugin", "list").CombinedOutput()
		if err != nil {
			t.Fatalf("codex plugin list: %v %s", err, out)
		}
		return string(out)
	}
	if err := ApplyCapabilities(ctx, e, plan); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("install: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	if l := list(); !strings.Contains(l, "cf@opengent") || !strings.Contains(l, "0.1.2-og.1") {
		t.Fatalf("plugin list:\n%s", l)
	}
	out, err := exec.Command("codex", "mcp", "list").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "scanner") {
		t.Fatalf("codex must read the merged config: %v\n%s", err, out)
	}
	plan.Plugins = []capsync.Plugin{plugin("0.1.2-og.2")}
	if err := ApplyCapabilities(ctx, e, plan); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("update: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	if l := list(); !strings.Contains(l, "0.1.2-og.2") {
		t.Fatalf("plugin list after update:\n%s", l)
	}
	if err := ApplyCapabilities(ctx, e, capsync.Plan{}); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("remove: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	if l := list(); strings.Contains(l, "cf@opengent  installed") {
		t.Fatalf("plugin still installed:\n%s", l)
	}
	b, _ := os.ReadFile(filepath.Join(home, ConfigPath))
	t.Logf("final config.toml:\n%s", b)
}
