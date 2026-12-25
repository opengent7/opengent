package pi

import (
	"context"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "pi"

const (
	SkillsDir        = ".pi/agent/skills"
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".pi/agent/AGENTS.md"
	SubagentsDir     = ".pi/agent/agents"
	MCPConfig        = ".pi/agent/mcp.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	return capsync.ApplyStandardCapabilities(e, p, capsync.StandardAdapter{
		Agent:               Agent,
		Label:               Agent,
		SkillsDir:           SkillsDir,
		UnmanagedSkillRoots: []string{SkillsDir, SharedSkillsDir},
		MCPConfig:           MCPConfig,
		MCPLedger:           "pi-mcp.json",
		InstructionsFile:    InstructionsFile,
		SubagentsDir:        SubagentsDir,
		BuildMCP:            mcpServer,
	})
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		return capsync.StdioMCPServer(m, capsync.MCPVarShell), true
	case "remote":
		if m.Transport == "sse" {
			e.Report.Warn("mcp %s: pi does not support legacy SSE transport, skipping", m.Name)
			return nil, false
		}
		s := map[string]any{"type": "http", "url": m.URL}
		if headers := capsync.MCPValueMap(m.Headers, capsync.MCPVarShell); len(headers) > 0 {
			s["headers"] = headers
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
