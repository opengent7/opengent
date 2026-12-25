package antigravity

import (
	"context"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = "antigravity"

const (
	SkillsDir        = ".gemini/config/skills"
	CLISkillsDir     = ".gemini/antigravity-cli/skills"
	InstructionsFile = ".gemini/config/GEMINI.md"
	legacyInstrFile  = ".gemini/GEMINI.md"
	SubagentsDir     = ".gemini/agents"
	MCPConfig        = ".gemini/config/mcp_config.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	return capsync.ApplyStandardCapabilities(e, p, capsync.StandardAdapter{
		Agent:               Agent,
		Label:               Agent,
		SkillsDir:           SkillsDir,
		UnmanagedSkillRoots: []string{SkillsDir, CLISkillsDir},
		MCPConfig:           MCPConfig,
		MCPLedger:           "antigravity-mcp.json",
		InstructionsFile:    InstructionsFile,
		CleanupInstructions: []string{legacyInstrFile},
		SubagentsDir:        SubagentsDir,
		BuildMCP:            mcpServer,
	})
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		return capsync.StdioMCPServer(m, capsync.MCPVarShell), true
	case "remote":
		s := map[string]any{}
		if m.Transport == "sse" {
			s["url"] = m.URL
			s["type"] = "sse"
		} else {
			s["serverUrl"] = m.URL
			s["type"] = "http"
		}
		if headers := capsync.MCPValueMap(m.Headers, capsync.MCPVarShell); len(headers) > 0 {
			s["headers"] = headers
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
