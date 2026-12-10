package cursor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestApplyCapabilitiesMCP(t *testing.T) {
	home := t.TempDir()
	env := capsync.Env{Home: home, Report: &capsync.Report{}}
	plan := capsync.Plan{
		MCP: []capsync.MCP{
			{
				ID:      "mcp_1",
				Name:    "db",
				Kind:    "stdio",
				Command: "mcp-db",
				Args:    []string{"--ro"},
				Env:     map[string]capsync.Value{"DSN": {Var: "OG_DSN"}},
			},
			{
				ID:        "mcp_2",
				Name:      "gw",
				Kind:      "remote",
				Transport: "streamable_http",
				URL:       "http://127.0.0.1:18080/mcp/mcp_2",
				Headers:   map[string]capsync.Value{"Authorization": {Var: "OG_GATEWAY_MCP_AUTH"}},
			},
		},
	}
	if err := ApplyCapabilities(context.Background(), env, plan); err != nil {
		t.Fatalf("ApplyCapabilities: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(home, MCPConfig))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MCPServers["db"]["env"].(map[string]any)["DSN"] != "${env:OG_DSN}" {
		t.Fatalf("cursor should use ${env:VAR} syntax: %#v", doc.MCPServers["db"])
	}
	if doc.MCPServers["gw"]["headers"].(map[string]any)["Authorization"] != "${env:OG_GATEWAY_MCP_AUTH}" {
		t.Fatalf("cursor headers should use ${env:VAR} syntax: %#v", doc.MCPServers["gw"])
	}
}
