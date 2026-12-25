package capsync

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

type MCPVarFormat struct {
	Prefix string
	Suffix string
}

var (
	MCPVarShell = MCPVarFormat{Prefix: "${", Suffix: "}"}
	MCPVarEnv   = MCPVarFormat{Prefix: "${env:", Suffix: "}"}
)

func (f MCPVarFormat) Format(v Value) string {
	if v.Var != "" {
		return f.Prefix + v.Var + f.Suffix
	}
	return v.Literal
}

func MCPValueMap(values map[string]Value, format MCPVarFormat) map[string]any {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]any, len(values))
	for k, v := range values {
		out[k] = format.Format(v)
	}
	return out
}

func StdioMCPServer(m MCP, format MCPVarFormat) map[string]any {
	args := m.Args
	if args == nil {
		args = []string{}
	}
	s := map[string]any{"command": m.Command, "args": args}
	if env := MCPValueMap(m.Env, format); len(env) > 0 {
		s["env"] = env
	}
	return s
}

type StandardAdapter struct {
	Agent               string
	Label               string
	SkillsDir           string
	UnmanagedSkillRoots []string
	MCPConfig           string
	MCPLedger           string
	InstructionsFile    string
	CleanupInstructions []string
	SubagentsDir        string
	BuildMCP            func(Env, MCP) (map[string]any, bool)
}

func ApplyStandardCapabilities(e Env, p Plan, cfg StandardAdapter) error {
	if p.ManagedOnly {
		for _, root := range cfg.UnmanagedSkillRoots {
			if err := RemoveUnmanagedSkills(e, root, cfg.Agent); err != nil {
				return fmt.Errorf("%s unmanaged skills: %w", cfg.Label, err)
			}
		}
	}
	if err := SyncSkills(e, cfg.SkillsDir, For(p.Skills, cfg.Agent), p.Skills); err != nil {
		return fmt.Errorf("%s skills: %w", cfg.Label, err)
	}
	servers := map[string]any{}
	origins := map[string]Origin{}
	for _, m := range AdapterMCP(e.Report, p.MCP, cfg.Agent) {
		if s, ok := cfg.BuildMCP(e, m); ok {
			servers[m.Name] = s
			origins[m.Name] = m.Origin()
		}
	}
	managed := Managed{
		Sections: map[string]map[string]any{"mcpServers": servers},
		Origins:  map[string]map[string]Origin{"mcpServers": origins},
	}
	if p.ManagedOnly {
		managed.Only = map[string]string{"mcpServers": cfg.Agent + " mcp"}
	}
	var errs []error
	if err := MergeConfig(e, cfg.MCPConfig, "json", cfg.MCPLedger, managed); err != nil {
		errs = append(errs, fmt.Errorf("%s mcp: %w", cfg.Label, err))
	}
	if err := SyncInstructions(e, cfg.InstructionsFile, For(p.Instructions, cfg.Agent)); err != nil {
		errs = append(errs, fmt.Errorf("%s instructions: %w", cfg.Label, err))
	}
	for _, path := range cfg.CleanupInstructions {
		_ = SyncInstructions(e, path, nil)
	}
	if err := SyncSubagents(e, cfg.SubagentsDir, cfg.Agent, For(p.Subagents, cfg.Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("%s subagents: %w", cfg.Label, err))
	}
	return errors.Join(errs...)
}

func AdapterMCP(report *Report, items []MCP, agent string) []MCP {
	candidates := For(items, agent)
	winners := make(map[string]MCP, len(candidates))
	for _, item := range candidates {
		if item.Delivery == MCPDeliveryT3 || item.Delivery == MCPDeliveryBlocked {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(item.Name))
		if key == "" {
			if report != nil {
				report.Warn("mcp entry for %s has an empty name; skipped", agent)
			}
			continue
		}
		current, exists := winners[key]
		if !exists || mcpWinnerBeats(item, current) {
			winners[key] = item
		}
	}
	keys := make([]string, 0, len(winners))
	for key := range winners {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]MCP, 0, len(keys))
	for _, key := range keys {
		out = append(out, winners[key])
	}
	return out
}

func mcpWinnerBeats(candidate, current MCP) bool {
	candidateProject := strings.TrimSpace(candidate.ProjectID) != ""
	currentProject := strings.TrimSpace(current.ProjectID) != ""
	if candidateProject != currentProject {
		return candidateProject
	}
	return strings.TrimSpace(candidate.ID) < strings.TrimSpace(current.ID)
}
