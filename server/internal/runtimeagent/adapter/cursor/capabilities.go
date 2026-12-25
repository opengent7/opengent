package cursor

import (
	"context"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "cursor"

const (
	SkillsDir        = ".cursor/skills"
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".cursor/rules/opengent-managed.mdc"
	SubagentsDir     = ".cursor/agents"
	MCPConfig        = ".cursor/mcp.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	return capsync.ApplyStandardCapabilities(e, p, capsync.StandardAdapter{
		Agent:               Agent,
		Label:               Agent,
		SkillsDir:           SkillsDir,
		UnmanagedSkillRoots: []string{SkillsDir, SharedSkillsDir},
		MCPConfig:           MCPConfig,
		MCPLedger:           "cursor-mcp.json",
		InstructionsFile:    InstructionsFile,
		SubagentsDir:        SubagentsDir,
		BuildMCP:            mcpServer,
	})
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		return capsync.StdioMCPServer(m, capsync.MCPVarEnv), true
	case "remote":
		typ := "http"
		if m.Transport == "sse" {
			typ = "sse"
		}
		s := map[string]any{"type": typ, "url": m.URL}
		if headers := capsync.MCPValueMap(m.Headers, capsync.MCPVarEnv); len(headers) > 0 {
			s["headers"] = headers
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
