//go:build agentcli

// 用真实的 claude 命令验证插件安装（需要本机安装 Claude Code；go test -tags=agentcli）。HOME 指向临时目录，不影响本机配置。
package claudecode

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestRealClaudeCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if v, ok := os.LookupEnv("CLAUDE_CONFIG_DIR"); ok {
		t.Cleanup(func() { _ = os.Setenv("CLAUDE_CONFIG_DIR", v) })
		_ = os.Unsetenv("CLAUDE_CONFIG_DIR")
	}
	rep := &capsync.Report{}
	e := capsync.Env{Home: home, Runner: capsync.ExecRunner{Dir: home}, Report: rep}
	if !e.Runner.Has("claude") {
		t.Skip("claude is not installed")
	}
	plugin := func(tag, body string) capsync.Plugin {
		return capsync.Plugin{Name: "sec", Agent: Agent, Tag: tag, Zip: zipOf(t, map[string]string{
			".claude-plugin/plugin.json": `{"name":"sec","version":"0.3.0","description":"test"}`, "commands/review.md": body,
		})}
	}
	ctx := context.Background()
	if err := ApplyCapabilities(ctx, e, capsync.Plan{Plugins: []capsync.Plugin{plugin("0.3.0-og.1", "v1")}}); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("install: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	check := func(want string) {
		t.Helper()
		got := installedPlugins(e)["sec@opengent"]
		if want == "" {
			if got != nil {
				t.Fatalf("plugin still installed: %v", got)
			}
			return
		}
		list, _ := got.([]any)
		if len(list) == 0 || list[0].(map[string]any)["version"] != want {
			t.Fatalf("installed: %v, want %s", got, want)
		}
		b, err := os.ReadFile(list[0].(map[string]any)["installPath"].(string) + "/commands/review.md")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s", want, b)
	}
	check("0.3.0-og.1")
	if err := ApplyCapabilities(ctx, e, capsync.Plan{Plugins: []capsync.Plugin{plugin("0.3.0-og.2", "v2")}}); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("update: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	check("0.3.0-og.2")
	if err := ApplyCapabilities(ctx, e, capsync.Plan{}); err != nil || len(rep.Warnings) > 0 || len(rep.Failures) > 0 {
		t.Fatalf("uninstall: err=%v warnings=%v failures=%v", err, rep.Warnings, rep.Failures)
	}
	check("")
}

// installedPlugins 读取 Claude Code 记录的已安装插件。
func installedPlugins(e capsync.Env) map[string]any {
	b, err := os.ReadFile(e.Path(".claude/plugins/installed_plugins.json"))
	if err != nil {
		return nil
	}
	var doc struct {
		Plugins map[string]any `json:"plugins"`
	}
	_ = json.Unmarshal(b, &doc)
	return doc.Plugins
}
