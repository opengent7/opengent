package pi

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "pi"

const (
	// Pi 全局用户 Skill 目录（与 .pi/agent/models.json 同属 ~/.pi/agent）。
	SkillsDir = ".pi/agent/skills"
	// SharedSkillsDir 为 Pi 兼容扫描的通用用户 Skill 目录。
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".pi/agent/AGENTS.md"
	SubagentsDir     = ".pi/agent/agents"
	// MCPConfig 为 Pi 用户级 MCP 配置文件。
	MCPConfig = ".pi/agent/mcp.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, SharedSkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("pi unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("pi skills: %w", err)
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
	if err := capsync.MergeConfig(e, MCPConfig, "json", "pi-mcp.json", managed); err != nil {
		errs = append(errs, fmt.Errorf("pi mcp: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("pi instructions: %w", err))
	}
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("pi subagents: %w", err))
	}
	return errors.Join(errs...)
}

// 密钥仅以 ${VAR} 引用，由 Pi 连接 MCP 时从进程环境展开。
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
		return s, true
	case "remote":
		if m.Transport == "sse" {
			e.Report.Warn("mcp %s: pi does not support legacy SSE transport, skipping", m.Name)
			return nil, false
		}
		s := map[string]any{"type": "http", "url": m.URL}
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
