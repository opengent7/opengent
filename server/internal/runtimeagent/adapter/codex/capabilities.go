package codex

import (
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

const Agent = "codex"

const (
	SkillsDir        = ".codex/skills"
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".codex/AGENTS.md"
	SubagentsDir     = ".codex/agents"
	MarketplaceDir   = ".opengent/marketplaces/codex"
	ProviderName     = "opengent"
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
	for _, s := range capsync.AdapterMCP(e.Report, p.MCP, Agent) {
		if v, ok := mcpServer(e, s); ok {
			m.Sections["mcp_servers"][s.Name] = v
			m.Origins["mcp_servers"][s.Name] = s.Origin()
		}
	}
	var errs []error
	if err := capsync.MergeConfig(e, ConfigPath, "toml", "codex-config.json", m); err != nil {
		errs = append(errs, fmt.Errorf("codex config: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("codex instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("codex subagents: %w", err))
	}
	var plugins []capsync.Plugin
	for _, pl := range p.Plugins {
		if pl.Agent == Agent {
			plugins = append(plugins, pl)
		}
	}
	if err := syncPlugins(ctx, e, plugins); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// external: Codex remote MCP only supports Streamable HTTP (SSE is unsupported).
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
		if len(m.DisabledTools) > 0 {
			s["disabled_tools"] = m.DisabledTools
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
		if len(m.DisabledTools) > 0 {
			s["disabled_tools"] = m.DisabledTools
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}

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

func marketplaceIntact(e capsync.Env, desired map[string]string) bool {
	root := e.Path(MarketplaceDir)
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(marketplace.ManifestPath)))
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	for name, wantTag := range desired {
		pmPath := filepath.Join(root, "plugins", name, filepath.FromSlash(marketplace.PluginManifest))
		pinfo, perr := os.Lstat(pmPath)
		if perr != nil || !pinfo.Mode().IsRegular() {
			return false
		}
		raw, rerr := os.ReadFile(pmPath) //nolint:gosec // Fixed managed marketplace path.
		if rerr != nil {
			return false
		}
		var doc struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.Version != wantTag {
			return false
		}
	}
	return true
}

func syncPlugins(ctx context.Context, e capsync.Env, plugins []capsync.Plugin) error {
	prev := capsync.LoadPluginState(e, pluginState)
	if len(plugins) == 0 && len(prev.Installed) == 0 {
		return nil
	}
	desired := make(map[string]string, len(plugins))
	for _, p := range plugins {
		desired[p.Name] = p.Tag
	}
	if prev.Registered && maps.Equal(prev.Installed, desired) && marketplaceIntact(e, desired) {
		return nil
	}
	failures := len(e.Report.Failures)
	built, err := capsync.BuildMarketplace(e, marketplace, plugins)
	if err != nil {
		return fmt.Errorf("codex marketplace: %w", err)
	}
	if len(e.Report.Failures) > failures {
		return capsync.SavePluginState(e, pluginState, prev)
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
		_, err := e.Runner.Run(ctx, "codex", args...)
		if err != nil {
			e.Report.Fail("codex %s: %v", strings.Join(args, " "), err)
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
