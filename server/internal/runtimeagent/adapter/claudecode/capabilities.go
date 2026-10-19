package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// Agent 是 Claude Code 在平台中的 Agent 名称。
const Agent = "claude-code"

// Claude Code 的路径（M1b S2 实测：claude 2.1.x）。
const (
	// SkillsDir 是用户级 Skill 目录。
	SkillsDir = ".claude/skills"
	// UserConfig 是用户级配置（mcpServers 为用户作用域的 MCP Server，值中的 ${VAR} 在连接时展开）。
	UserConfig = ".claude.json"
	// MarketplaceDir 是平台本地插件市场。
	MarketplaceDir = ".opengent/marketplaces/claude"
)

var marketplace = capsync.Marketplace{
	Dir:            MarketplaceDir,
	ManifestPath:   ".claude-plugin/marketplace.json",
	PluginManifest: ".claude-plugin/plugin.json",
	Header:         map[string]any{"owner": map[string]any{"name": "OpenGent"}, "description": "Plugins managed by OpenGent"},
	Entry: func(name, path, version string) map[string]any {
		return map[string]any{"name": name, "source": path, "version": version}
	},
}

// ApplyCapabilities 把计划写入 Claude Code：Skill 目录、~/.claude.json 中的托管 MCP Server、本地插件市场与插件安装。
func ApplyCapabilities(ctx context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		if err := capsync.RemoveUnmanagedSkills(e, SkillsDir, Agent); err != nil {
			return fmt.Errorf("claude unmanaged skills: %w", err)
		}
		if err := disableUnmanagedPlugins(e, p.Plugins); err != nil {
			return fmt.Errorf("claude unmanaged plugins: %w", err)
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("claude skills: %w", err)
	}
	servers := map[string]any{}
	origins := map[string]capsync.Origin{}
	for _, m := range capsync.For(p.MCP, Agent) {
		if s, ok := mcpServer(e, m); ok {
			servers[m.Name] = s
			origins[m.Name] = m.Origin()
		}
	}
	managed := capsync.Managed{
		Sections: map[string]map[string]any{"mcpServers": servers},
		Origins:  map[string]map[string]capsync.Origin{"mcpServers": origins},
	}
	if p.ManagedOnly {
		managed.Only = map[string]string{"mcpServers": Agent + " mcp"}
		managed.NestedOnly = map[string]map[string]string{"projects": {"mcpServers": Agent + " mcp"}}
	}
	if err := capsync.MergeConfig(e, UserConfig, "json", "claude-mcp.json", managed); err != nil {
		return fmt.Errorf("claude mcp: %w", err)
	}
	var plugins []capsync.Plugin
	for _, pl := range p.Plugins {
		if pl.Agent == Agent {
			plugins = append(plugins, pl)
		}
	}
	return syncPlugins(ctx, e, plugins)
}

// value 生成配置中的值：密钥只以 ${VAR} 引用（Claude Code 在连接 MCP Server 时从进程环境展开）。
func value(v capsync.Value) string {
	if v.Var != "" {
		return "${" + v.Var + "}"
	}
	return v.Literal
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		s := map[string]any{"type": "stdio", "command": m.Command, "args": nonNil(m.Args)}
		if len(m.Env) > 0 {
			env := map[string]any{}
			for k, v := range m.Env {
				env[k] = value(v)
			}
			s["env"] = env
		}
		return s, true
	case "remote":
		typ := "http"
		if m.Transport == "sse" {
			typ = "sse"
		}
		s := map[string]any{"type": typ, "url": m.URL}
		if len(m.Headers) > 0 {
			h := map[string]any{}
			for k, v := range m.Headers {
				h[k] = value(v)
			}
			s["headers"] = h
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

const pluginState = "claude-plugins.json"

// syncPlugins 重建本地插件市场并用 claude 命令安装、更新或卸载插件（与 `claude plugin marketplace add` +
// `claude plugin install <插件>@opengent` 的效果相同）。插件版本没有变化时不执行命令。
func syncPlugins(ctx context.Context, e capsync.Env, plugins []capsync.Plugin) error {
	prev := capsync.LoadPluginState(e, pluginState)
	if len(plugins) == 0 && len(prev.Installed) == 0 {
		return nil
	}
	built, err := capsync.BuildMarketplace(e, marketplace, plugins)
	if err != nil {
		return fmt.Errorf("claude marketplace: %w", err)
	}
	want := map[string]string{}
	for _, p := range built {
		want[p.Name] = p.Tag
	}
	if prev.Registered && maps.Equal(prev.Installed, want) {
		return nil
	}
	if !e.Runner.Has("claude") {
		e.Report.Fail("claude is not installed; managed plugin state was not applied")
		return nil
	}
	run := func(args ...string) bool {
		out, err := e.Runner.Run(ctx, "claude", args...)
		if err != nil {
			e.Report.Fail("claude %s: %v: %s", strings.Join(args, " "), err, truncate(string(out), 300))
			return false
		}
		return true
	}
	next := capsync.PluginState{Installed: map[string]string{}}
	if !run("plugin", "marketplace", "add", e.Path(MarketplaceDir), "--scope", "user") {
		return capsync.SavePluginState(e, pluginState, prev)
	}
	next.Registered = true
	run("plugin", "marketplace", "update", capsync.MarketplaceName)
	names := slices.Sorted(maps.Keys(want))
	for _, name := range names {
		id := name + "@" + capsync.MarketplaceName
		ok := true
		switch prevTag, had := prev.Installed[name]; {
		case !had:
			ok = run("plugin", "install", id, "--scope", "user")
		case prevTag != want[name]:
			ok = run("plugin", "update", id, "--scope", "user")
		}
		if ok && enablePlugin(ctx, e, id) {
			next.Installed[name] = want[name]
		} else if prevTag, had := prev.Installed[name]; had {
			next.Installed[name] = prevTag
		}
	}
	for name := range prev.Installed {
		if _, keep := want[name]; keep {
			continue
		}
		if !run("plugin", "uninstall", name+"@"+capsync.MarketplaceName, "--scope", "user") {
			next.Installed[name] = prev.Installed[name]
		}
	}
	return capsync.SavePluginState(e, pluginState, next)
}

func enablePlugin(ctx context.Context, e capsync.Env, id string) bool {
	args := []string{"plugin", "enable", id, "--scope", "user", "--json"}
	out, err := e.Runner.Run(ctx, "claude", args...)
	if err == nil {
		return true
	}
	line, _, _ := bytes.Cut(out, []byte{'\n'})
	var result struct {
		FailureCode        string `json:"failureCode"`
		AlreadyInGoalState bool   `json:"alreadyInGoalState"`
	}
	if json.Unmarshal(line, &result) == nil && result.FailureCode == "already_in_goal_state" && result.AlreadyInGoalState {
		return true
	}
	e.Report.Fail("claude %s: %v: %s", strings.Join(args, " "), err, truncate(string(out), 300))
	return false
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Claude records installed plugins separately from their enablement preferences.
// Explicit false entries also disable installed plugins with no existing setting.
func disableUnmanagedPlugins(e capsync.Env, plugins []capsync.Plugin) error {
	var managed []string
	for _, plugin := range plugins {
		if plugin.Agent == Agent {
			managed = append(managed, plugin.Name+"@"+capsync.MarketplaceName)
		}
	}
	b, err := os.ReadFile(e.Path(".claude/plugins/installed_plugins.json")) //nolint:gosec // Fixed native state path.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var state struct {
		Plugins map[string][]struct {
			ProjectPath string `json:"projectPath"`
		} `json:"plugins"`
	}
	if len(b) > 0 && json.Unmarshal(b, &state) != nil {
		return errors.New("invalid Claude installed plugin state")
	}
	if err := capsync.DisableUnmanagedPlugins(e, ".claude/settings.json", "json", "enabledPlugins", "", Agent, slices.Sorted(maps.Keys(state.Plugins)), managed); err != nil {
		return err
	}
	// Project and local enablement overrides user settings. Visit only project roots
	// recorded by Claude; do not scan workspace files or interpret their contents.
	projects := map[string]bool{}
	for _, records := range state.Plugins {
		for _, record := range records {
			if filepath.IsAbs(record.ProjectPath) {
				projects[record.ProjectPath] = true
			}
		}
	}
	b, err = os.ReadFile(e.Path(UserConfig)) //nolint:gosec // Fixed native state path.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var config struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if len(b) > 0 && json.Unmarshal(b, &config) != nil {
		return errors.New("invalid Claude user configuration")
	}
	for project := range config.Projects {
		if filepath.IsAbs(project) {
			projects[project] = true
		}
	}
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		projectEnv := e
		projectEnv.Home = project
		for _, rel := range []string{".claude/settings.json", ".claude/settings.local.json"} {
			if err := capsync.DisableUnmanagedPlugins(projectEnv, rel, "json", "enabledPlugins", "", Agent, nil, managed); err != nil {
				return err
			}
		}
	}
	return nil
}
