package antigravity

import (
	"context"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "antigravity"

const (
	// Antigravity (agy) 首选用户 Skill 目录，供 agy 与 T3 私有 GEMINI_HOME 软链读取。
	SkillsDir = ".gemini/config/skills"
	// CLISkillsDir 为 Antigravity CLI 额外扫描的用户 Skill 目录，仅托管模式下同步清理。
	CLISkillsDir     = ".gemini/antigravity-cli/skills"
	InstructionsFile = ".gemini/config/GEMINI.md"
	legacyInstrFile  = ".gemini/GEMINI.md"
	SubagentsDir     = ".gemini/agents"
	// MCPConfig 为 Antigravity 读取用户级 MCP Server 的配置文件。
	MCPConfig = ".gemini/config/mcp_config.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	if p.ManagedOnly {
		for _, root := range []string{SkillsDir, CLISkillsDir} {
			if err := capsync.RemoveUnmanagedSkills(e, root, Agent); err != nil {
				return fmt.Errorf("antigravity unmanaged skills: %w", err)
			}
		}
	}
	if err := capsync.SyncSkills(e, SkillsDir, capsync.For(p.Skills, Agent), p.Skills); err != nil {
		return fmt.Errorf("antigravity skills: %w", err)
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
	if err := capsync.MergeConfig(e, MCPConfig, "json", "antigravity-mcp.json", managed); err != nil {
		errs = append(errs, fmt.Errorf("antigravity mcp: %w", err))
	}
	if err := capsync.SyncInstructions(e, InstructionsFile, capsync.For(p.Instructions, Agent)); err != nil {
		errs = append(errs, fmt.Errorf("antigravity instructions: %w", err))
	}
	// Strip any legacy OpenGent-managed block from ~/.gemini/GEMINI.md while preserving member-written text.
	_ = capsync.SyncInstructions(e, legacyInstrFile, nil)
	if err := capsync.SyncSubagents(e, SubagentsDir, Agent, capsync.For(p.Subagents, Agent), p.ManagedOnly); err != nil {
		errs = append(errs, fmt.Errorf("antigravity subagents: %w", err))
	}
	return errors.Join(errs...)
}

// 密钥仅以 ${VAR} 引用，由 Antigravity 连接 MCP 时从进程环境展开。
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
		s := map[string]any{}
		if m.Transport == "sse" {
			s["url"] = m.URL
			s["type"] = "sse"
		} else {
			s["serverUrl"] = m.URL
			s["type"] = "http"
		}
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
