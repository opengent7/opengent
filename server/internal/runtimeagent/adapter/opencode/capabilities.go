package opencode

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "opencode"

const (
	// OpenCode 全局用户 Skill 默认目录（XDG_CONFIG_HOME 未覆写时为 ~/.config/opencode/skills）。
	SkillsDir = ".config/opencode/skills"
	// SharedSkillsDir 为 OpenCode 兼容扫描的通用用户 Skill 目录。
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".config/opencode/AGENTS.md"
	SubagentsDir     = ".config/opencode/agents"
	// UserConfig 为 OpenCode 用户级配置文件（包含 mcp 节，与 OPENCODE_CONFIG_CONTENT 深度合并）。
	UserConfig = ".config/opencode/opencode.json"
)

// legacySkillDirs 为 OpenCode 兼容或历史扫描的单数/家目录 Skill 路径，仅托管模式下同步清理。
var legacySkillDirs = []string{
	".config/opencode/skill",
	".opencode/skills",
	".opencode/skill",
}

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		roots := append([]string{SkillsDir, SharedSkillsDir}, legacySkillDirs...)
		for _, root := range roots {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("opencode unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("opencode skills: %w", err)
	}
	servers := map[string]any{}
	origins := map[string]capsync.Origin{}
	disabledTools := map[string]any{}
	for _, m := range capsync.For(p.MCP, Agent) {
		if s, ok := mcpServer(e, m); ok {
			servers[m.Name] = s
			origins[m.Name] = m.Origin()
			if len(m.DisabledTools) > 0 {
				if srvKey := capsync.NormalizeMCPToolToken(m.Name); srvKey != "" {
					for _, tool := range m.DisabledTools {
						if tok := capsync.NormalizeMCPToolToken(tool); tok != "" {
							disabledTools[srvKey+"_"+tok] = false
						}
					}
				}
			}
		}
	}
	ownedTools := make([]string, 0, len(disabledTools))
	for k := range disabledTools {
		ownedTools = append(ownedTools, k)
	}
	sort.Strings(ownedTools)
	managed := capsync.Managed{
		Sections: map[string]map[string]any{"mcp": servers, "tools": disabledTools},
		Origins:  map[string]map[string]capsync.Origin{"mcp": origins},
	}
	if len(ownedTools) > 0 {
		managed.Owned = map[string][]string{"tools": ownedTools}
	}
	if p.ManagedOnly {
		managed.Only = map[string]string{"mcp": Agent + " mcp"}
	}
	var errs []error
	if err := capsync.MergeConfig(e, UserConfig, "json", "opencode-mcp.json", managed); err != nil {
		errs = append(errs, fmt.Errorf("opencode mcp: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("opencode instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("opencode subagents: %w", err))
	}
	return errors.Join(errs...)
}

// OpenCode 配置使用 {env:VAR} 引用环境变量，不落盘明文密钥。
func mcpValue(v capsync.Value) string {
	if v.Var != "" {
		return "{env:" + v.Var + "}"
	}
	return v.Literal
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		cmd := make([]string, 0, 1+len(m.Args))
		cmd = append(cmd, m.Command)
		cmd = append(cmd, m.Args...)
		s := map[string]any{"type": "local", "command": cmd, "enabled": true}
		if len(m.Env) > 0 {
			env := map[string]any{}
			for k, v := range m.Env {
				env[k] = mcpValue(v)
			}
			s["environment"] = env
		}
		return s, true
	case "remote":
		s := map[string]any{"type": "remote", "url": m.URL, "enabled": true}
		if len(m.Headers) > 0 {
			h := map[string]any{}
			for k, v := range m.Headers {
				h[k] = mcpValue(v)
			}
			s["headers"] = h
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
