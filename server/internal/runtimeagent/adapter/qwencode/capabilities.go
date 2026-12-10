package qwencode

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = Key

const (
	// Qwen Code 全局用户 Skill 目录。
	SkillsDir = ".qwen/skills"
	// SharedSkillsDir 为通用用户 Skill 目录，仅托管模式下同步清理。
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".qwen/QWEN.md"
	SubagentsDir     = ".qwen/agents"
	// SettingsConfig 为 Qwen Code 用户级配置文件（包含 mcpServers）。
	SettingsConfig = ".qwen/settings.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("qwen-code unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("qwen-code skills: %w", err)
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
	}
	var errs []error
	if err := capsync.MergeConfig(e, SettingsConfig, "json", "qwencode-mcp.json", managed); err != nil {
		errs = append(errs, fmt.Errorf("qwen-code mcp: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("qwen-code instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("qwen-code subagents: %w", err))
	}
	return errors.Join(errs...)
}

// 密钥仅以 ${VAR} 引用，由 Qwen Code 连接 MCP 时从进程环境展开。
func mcpValue(v capsync.Value) string {
	if v.Var != "" {
		return "${" + v.Var + "}"
	}
	return v.Literal
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		args := m.Args
		if args == nil {
			args = []string{}
		}
		s := map[string]any{"command": m.Command, "args": args}
		if len(m.Env) > 0 {
			env := map[string]any{}
			for k, v := range m.Env {
				env[k] = mcpValue(v)
			}
			s["env"] = env
		}
		if len(m.DisabledTools) > 0 {
			s["excludeTools"] = m.DisabledTools
		}
		return s, true
	case "remote":
		s := map[string]any{}
		if m.Transport == "sse" {
			s["url"] = m.URL
		} else {
			s["httpUrl"] = m.URL
		}
		if len(m.Headers) > 0 {
			h := map[string]any{}
			for k, v := range m.Headers {
				h[k] = mcpValue(v)
			}
			s["headers"] = h
		}
		if len(m.DisabledTools) > 0 {
			s["excludeTools"] = m.DisabledTools
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
