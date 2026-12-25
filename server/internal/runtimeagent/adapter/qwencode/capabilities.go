package qwencode

import (
	"context"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const Agent = Key

const (
	SkillsDir        = ".qwen/skills"
	SharedSkillsDir  = ".agents/skills"
	InstructionsFile = ".qwen/QWEN.md"
	SubagentsDir     = ".qwen/agents"
	SettingsConfig   = ".qwen/settings.json"
)

func ApplyCapabilities(_ context.Context, e capsync.Env, p capsync.Plan) error {
	return capsync.ApplyStandardCapabilities(e, p, capsync.StandardAdapter{
		Agent:               Agent,
		Label:               "qwen-code",
		SkillsDir:           SkillsDir,
		UnmanagedSkillRoots: []string{SkillsDir, SharedSkillsDir},
		MCPConfig:           SettingsConfig,
		MCPLedger:           "qwencode-mcp.json",
		InstructionsFile:    InstructionsFile,
		SubagentsDir:        SubagentsDir,
		BuildMCP:            mcpServer,
	})
}

func mcpServer(e capsync.Env, m capsync.MCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		s := capsync.StdioMCPServer(m, capsync.MCPVarShell)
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
		if headers := capsync.MCPValueMap(m.Headers, capsync.MCPVarShell); len(headers) > 0 {
			s["headers"] = headers
		}
		if len(m.DisabledTools) > 0 {
			s["excludeTools"] = m.DisabledTools
		}
		return s, true
	}
	e.Report.Warn("mcp %s: unsupported kind %q", m.Name, m.Kind)
	return nil, false
}
