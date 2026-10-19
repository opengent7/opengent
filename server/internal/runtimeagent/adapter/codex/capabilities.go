package codex

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// Agent 是 Codex 在平台中的 Agent 名称。
const Agent = "codex"

// Codex 的路径（M1b S2 实测：codex 0.162）。
const (
	// SkillsDir 是用户级 Skill 目录（$CODEX_HOME/skills）。
	SkillsDir = ".codex/skills"
	// SharedSkillsDir is the additional user skill root recognized by Codex.
	SharedSkillsDir = ".agents/skills"
	// MarketplaceDir 是平台本地插件市场。
	MarketplaceDir = ".opengent/marketplaces/codex"
	// ProviderName 是平台模型供应商在 config.toml 中的名称（平台保留）。
	ProviderName = "opengent"
)

var marketplace = capsync.Marketplace{
	Dir:            MarketplaceDir,
	ManifestPath:   ".agents/plugins/marketplace.json",
	PluginManifest: ".codex-plugin/plugin.json",
	Header:         map[string]any{"interface": map[string]any{"displayName": "OpenGent"}},
	Entry: func(name, path, _ string) map[string]any {
		return map[string]any{
			"name":     name,
			"source":   map[string]any{"source": "local", "path": path},
			"policy":   map[string]any{"installation": "AVAILABLE", "authentication": "ON_INSTALL"},
			"category": "Developer Tools",
		}
	},
}

// ApplyCapabilities 把计划写入 Codex：Skill 目录、config.toml 中的托管段（平台模型供应商与 MCP Server，保留成员的其他设置）、
// 本地插件市场与插件安装。
func ApplyCapabilities(ctx context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		var managed []string
		for _, plugin := range p.Plugins {
			if plugin.Agent == Agent {
				managed = append(managed, plugin.Name+"@"+capsync.MarketplaceName)
			}
		}
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("codex unmanaged skills: %w", err)
			}
		}
		if err := capsync.DisableUnmanagedPlugins(e, ConfigPath, "toml", "plugins", "enabled", Agent, nil, managed); err != nil {
			return fmt.Errorf("codex unmanaged plugins: %w", err)
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("codex skills: %w", err)
	}
	m := capsync.Managed{
		Sections: map[string]map[string]any{"mcp_servers": {}, "model_providers": {}},
		Top:      map[string]any{},
		Owned:    map[string][]string{"model_providers": {ProviderName}},
		Origins:  map[string]map[string]capsync.Origin{"mcp_servers": {}},
	}
	if p.ManagedOnly {
		m.Only = map[string]string{"mcp_servers": Agent + " mcp"}
	}
	if cp := p.CodexProvider; cp != nil {
		if cp.Model != "" {
			m.Top["model"] = cp.Model
		}
		m.Top["model_provider"] = ProviderName
		m.Sections["model_providers"][ProviderName] = map[string]any{
			"name": "OpenGent", "base_url": cp.BaseURL, "env_key": cp.EnvKey, "wire_api": "responses",
		}
	}
	for _, s := range capsync.For(p.MCP, Agent) {
		if v, ok := mcpServer(e, s); ok {
			m.Sections["mcp_servers"][s.Name] = v
			m.Origins["mcp_servers"][s.Name] = s.Origin()
		}
	}
	if err := capsync.MergeConfig(e, ConfigPath, "toml", "codex-config.json", m); err != nil {
		return fmt.Errorf("codex config: %w", err)
	}
	var plugins []capsync.Plugin
	for _, pl := range p.Plugins {
		if pl.Agent == Agent {
			plugins = append(plugins, pl)
		}
	}
	return syncPlugins(ctx, e, plugins)
}

// mcpServer 生成 config.toml 中的 MCP Server：密钥类环境变量用 env_vars 从进程环境透传，请求头用 env_http_headers 引用环境变量。
// Codex 的远程 MCP 只支持 Streamable HTTP，SSE 跳过并警告。
func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		s := map[string]any{"command": m.Command}
		if len(m.Args) > 0 {
			s["args"] = m.Args
		}
		literal, passthrough := split(m.Env)
		if len(literal) > 0 {
			s["env"] = literal
		}
		if len(passthrough) > 0 {
			vars := slices.Sorted(maps.Values(passthrough))
			s["env_vars"] = vars
			for name, v := range passthrough {
				if name != v {
					e.Report.Warn("mcp %s: environment variable %s must be passed as %s for Codex", m.Name, name, v)
				}
			}
		}
		return s, true
	case "remote":
		if m.Transport == "sse" {
			e.Report.Warn("mcp %s: Codex does not support SSE servers; skipped", m.Name)
			return nil, false
		}
		s := map[string]any{"url": m.URL}
		literal, fromEnv := split(m.Headers)
		if len(literal) > 0 {
			s["http_headers"] = literal
		}
		if len(fromEnv) > 0 {
			s["env_http_headers"] = fromEnv
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}

// split 把值分成字面值与"名称 → 环境变量名"。
func split(vals map[string]capsync.Value) (map[string]any, map[string]string) {
	literal, vars := map[string]any{}, map[string]string{}
	for k, v := range vals {
		if v.Var != "" {
			vars[k] = v.Var
		} else {
			literal[k] = v.Literal
		}
	}
	return literal, vars
}

const pluginState = "codex-plugins.json"

// syncPlugins 重建本地插件市场并用 codex 命令安装或移除插件（与 `codex plugin marketplace add` + `codex plugin add
// <插件>@opengent` 的效果相同）。插件版本没有变化时不执行命令；版本变化时重新 add（Codex 按版本缓存插件）。
func syncPlugins(ctx context.Context, e capsync.Env, plugins []capsync.Plugin) error {
	prev := capsync.LoadPluginState(e, pluginState)
	if len(plugins) == 0 && len(prev.Installed) == 0 {
		return nil
	}
	built, err := capsync.BuildMarketplace(e, marketplace, plugins)
	if err != nil {
		return fmt.Errorf("codex marketplace: %w", err)
	}
	want := map[string]string{}
	for _, p := range built {
		want[p.Name] = p.Tag
	}
	if prev.Registered && maps.Equal(prev.Installed, want) {
		return nil
	}
	if !e.Runner.Has("codex") {
		e.Report.Fail("codex is not installed; managed plugin state was not applied")
		return nil
	}
	run := func(args ...string) bool {
		out, err := e.Runner.Run(ctx, "codex", args...)
		if err != nil {
			e.Report.Fail("codex %s: %v: %s", strings.Join(args, " "), err, truncate(string(out), 300))
			return false
		}
		return true
	}
	next := capsync.PluginState{Installed: map[string]string{}, Registered: prev.Registered}
	if !prev.Registered {
		if !run("plugin", "marketplace", "add", e.Path(MarketplaceDir)) {
			return capsync.SavePluginState(e, pluginState, prev)
		}
		next.Registered = true
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if prev.Installed[name] == want[name] {
			next.Installed[name] = want[name]
			continue
		}
		if run("plugin", "add", name+"@"+capsync.MarketplaceName) {
			next.Installed[name] = want[name]
		} else if tag, had := prev.Installed[name]; had {
			next.Installed[name] = tag
		}
	}
	for name := range prev.Installed {
		if _, keep := want[name]; keep {
			continue
		}
		if !run("plugin", "remove", name+"@"+capsync.MarketplaceName) {
			next.Installed[name] = prev.Installed[name]
		}
	}
	return capsync.SavePluginState(e, pluginState, next)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
