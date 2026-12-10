package cursor

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "cursor"

const (
	// Cursor 全局用户 Skill 目录。
	SkillsDir = ".cursor/skills"
	// SharedSkillsDir 为 Cursor 兼容扫描的通用用户 Skill 目录，仅托管模式下同步清理。
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".cursor/rules/opengent-managed.mdc"
	SubagentsDir     = ".cursor/agents"
	// MCPConfig 为 Cursor 全局用户 MCP 配置文件。
	MCPConfig = ".cursor/mcp.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("cursor unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("cursor skills: %w", err)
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
	if err := capsync.MergeConfig(e, MCPConfig, "json", "cursor-mcp.json", managed); err != nil {
		errs = append(errs, fmt.Errorf("cursor mcp: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("cursor instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("cursor subagents: %w", err))
	}
	return errors.Join(errs...)
}

// Cursor 原生使用 ${env:VAR} 引用进程环境变量，不落盘明文密钥。
func mcpValue(v capsync.Value) string {
	if v.Var != "" {
		return "${env:" + v.Var + "}"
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
				h[k] = mcpValue(v)
			}
			s["headers"] = h
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
