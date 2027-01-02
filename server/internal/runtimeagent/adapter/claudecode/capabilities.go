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

const Agent = "claude-code"

const (
	SkillsDir        = ".claude/skills"
	InstructionsFile = ".claude/CLAUDE.md"
	SubagentsDir     = ".claude/agents"
	UserConfig       = ".claude.json"
	MarketplaceDir   = ".opengent/marketplaces/claude"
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

func ApplyCapabilities(ctx context.Context, e capsync.Env, p capsync.Plan) error {
	var errs []error
	if p.ManagedOnly {
		if err := capsync.RemoveUnmanagedSkills(e, SkillsDir, Agent); err != nil {
			errs = append(errs, fmt.Errorf("claude unmanaged skills: %w", err))
		}
		if err := disableUnmanagedPlugins(e, p.Plugins); err != nil {
			errs = append(errs, fmt.Errorf("claude unmanaged plugins: %w", err))
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		errs = append(errs, fmt.Errorf("claude skills: %w", err))
	}
	servers := map[string]any{}
	origins := map[string]capsync.Origin{}
	for _, m := range capsync.AdapterMCP(e.Report, p.MCP, Agent) {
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
		errs = append(errs, fmt.Errorf("claude mcp: %w", err))
	}
	if err := syncDisabledMCPTools(e, capsync.AdapterMCP(e.Report, p.MCP, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("claude disabled mcp tools: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("claude instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("claude subagents: %w", err))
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

func marketplaceIntact(e capsync.Env, desired map[string]string) bool {
	root := e.Path(MarketplaceDir)
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(marketplace.ManifestPath)))
	if err != nil || info.IsDir() {
		return false
	}
	for name := range desired {
		pinfo, perr := os.Stat(filepath.Join(root, "plugins", name, filepath.FromSlash(marketplace.PluginManifest)))
		if perr != nil || pinfo.IsDir() {
			return false
		}
	}
	return true
}

func claudeExplicitlyDisabledPlugins(e capsync.Env) (map[string]bool, bool) {
	raw, err := os.ReadFile(e.Path(".claude/settings.json")) //nolint:gosec // Fixed native settings path.
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, true
	}
	var doc struct {
		EnabledPlugins map[string]any `json:"enabledPlugins"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil, false
	}
	disabled := map[string]bool{}
	for id, v := range doc.EnabledPlugins {
		if b, ok := v.(bool); ok && !b {
			disabled[id] = true
		}
	}
	return disabled, true
}

func anyDesiredPluginDisabled(desired map[string]string, disabled map[string]bool, readable bool) bool {
	if !readable {
		return len(desired) > 0
	}
	for name := range desired {
		if disabled[name+"@"+capsync.MarketplaceName] {
			return true
		}
	}
	return false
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
	disabled, settingsReadable := claudeExplicitlyDisabledPlugins(e)
	if prev.Registered && maps.Equal(prev.Installed, desired) && marketplaceIntact(e, desired) && !anyDesiredPluginDisabled(desired, disabled, settingsReadable) {
		return nil
	}
	failures := len(e.Report.Failures)
	built, err := capsync.BuildMarketplace(e, marketplace, plugins)
	if err != nil {
		return fmt.Errorf("claude marketplace: %w", err)
	}
	if len(e.Report.Failures) > failures {
		return capsync.SavePluginState(e, pluginState, prev)
	}
	want := map[string]string{}
	for _, p := range built {
		want[p.Name] = p.Tag
	}
	if prev.Registered && maps.Equal(prev.Installed, want) && !anyDesiredPluginDisabled(want, disabled, settingsReadable) {
		return nil
	}
	if !e.Runner.Has("claude") {
		e.Report.Fail("claude is not installed; managed plugin state was not applied")
		return nil
	}
	run := func(args ...string) bool {
		_, err := e.Runner.Run(ctx, "claude", args...)
		if err != nil {
			e.Report.Fail("claude %s: %v", strings.Join(args, " "), err)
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
		prevTag, had := prev.Installed[name]
		if prev.Registered && had && prevTag == want[name] && settingsReadable && !disabled[id] {
			next.Installed[name] = prevTag
			continue
		}
		ok := true
		switch {
		case !had:
			ok = run("plugin", "install", id, "--scope", "user")
		case prevTag != want[name]:
			ok = run("plugin", "update", id, "--scope", "user")
		}
		if ok && enablePlugin(ctx, e, id) {
			next.Installed[name] = want[name]
		} else if had {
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
	e.Report.Fail("claude %s: %v", strings.Join(args, " "), err)
	return false
}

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

const claudeMCPDenyState = ".opengent/state/claude-mcp-tools-deny.json"

func syncDisabledMCPTools(e capsync.Env, servers []capsync.MCP) error {
	want := make([]string, 0)
	seen := map[string]struct{}{}
	for _, m := range servers {
		srv := capsync.NormalizeMCPToolToken(m.Name)
		if srv == "" {
			continue
		}
		for _, tool := range m.DisabledTools {
			tok := capsync.NormalizeMCPToolToken(tool)
			if tok == "" {
				continue
			}
			rule := "mcp__" + srv + "__" + tok
			if _, dup := seen[rule]; dup {
				continue
			}
			seen[rule] = struct{}{}
			want = append(want, rule)
		}
	}
	slices.Sort(want)

	statePath := e.Path(claudeMCPDenyState)
	var prev []string
	var prevStateRaw []byte
	prevStateExisted := false
	if raw, err := os.ReadFile(statePath); err == nil { //nolint:gosec // Fixed native state path.
		prevStateRaw = raw
		prevStateExisted = true
		_ = json.Unmarshal(raw, &prev)
	}
	if len(want) == 0 && len(prev) == 0 {
		return nil
	}

	settingsPath := e.Path(".claude/settings.json")
	doc := map[string]any{}
	var prevSettingsRaw []byte
	prevSettingsExisted := false
	if raw, err := os.ReadFile(settingsPath); err == nil { //nolint:gosec // Fixed native settings path.
		prevSettingsRaw = raw
		prevSettingsExisted = true
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &doc); uerr != nil {
				return fmt.Errorf("parse .claude/settings.json: %w", uerr)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	perms, _ := doc["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	var cur []string
	if rawDeny, ok := perms["deny"].([]any); ok {
		for _, it := range rawDeny {
			if s, ok := it.(string); ok {
				cur = append(cur, s)
			}
		}
	}
	prevSet := map[string]bool{}
	for _, p := range prev {
		prevSet[p] = true
	}
	next := make([]string, 0, len(cur)+len(want))
	added := map[string]bool{}
	for _, c := range cur {
		if prevSet[c] {
			continue
		}
		if !added[c] {
			added[c] = true
			next = append(next, c)
		}
	}
	for _, w := range want {
		if !added[w] {
			added[w] = true
			next = append(next, w)
		}
	}

	if len(next) > 0 {
		perms["deny"] = next
		doc["permissions"] = perms
	} else {
		delete(perms, "deny")
		if len(perms) == 0 {
			delete(doc, "permissions")
		} else {
			doc["permissions"] = perms
		}
	}

	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if !prevSettingsExisted || !bytes.Equal(prevSettingsRaw, encoded) || !capsync.IsRegularFileWithMode(settingsPath, 0o600) {
		if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
			return err
		}
		if err := writeAtomicClaudeFile(settingsPath, encoded, 0o600); err != nil {
			return err
		}
	}
	stateEncoded, err := json.Marshal(want)
	if err != nil {
		return err
	}
	if prevStateExisted && bytes.Equal(prevStateRaw, stateEncoded) && capsync.IsRegularFileWithMode(statePath, 0o600) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return err
	}
	return writeAtomicClaudeFile(statePath, stateEncoded, 0o600)
}

func writeAtomicClaudeFile(dst string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".og-claude-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
