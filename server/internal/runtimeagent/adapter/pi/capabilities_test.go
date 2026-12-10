package pi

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
				Name:    "linear",
				Kind:    "stdio",
				Command: "npx",
				Args:    []string{"-y", "@linear/mcp"},
				Env:     map[string]capsync.Value{"LINEAR_API_KEY": {Var: "OG_LIN"}},
			},
			{
				ID:        "mcp_2",
				Name:      "search",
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
	if doc.MCPServers["linear"]["env"].(map[string]any)["LINEAR_API_KEY"] != "${OG_LIN}" {
		t.Fatalf("unexpected pi stdio entry: %#v", doc.MCPServers["linear"])
	}
	if doc.MCPServers["search"]["type"] != "http" || doc.MCPServers["search"]["url"] != "http://127.0.0.1:18080/mcp/mcp_2" {
		t.Fatalf("unexpected pi remote entry: %#v", doc.MCPServers["search"])
	}

	// Legacy SSE MCP must be skipped with a warning so Pi 0.99+ does not reject mcp.json.
	envSSE := capsync.Env{Home: t.TempDir(), Report: &capsync.Report{}}
	if err := ApplyCapabilities(context.Background(), envSSE, capsync.Plan{
		MCP: []capsync.MCP{{ID: "mcp_sse", Name: "legacy-sse", Kind: "remote", Transport: "sse", URL: "https://mcp.example.com/sse"}},
	}); err != nil {
		t.Fatalf("ApplyCapabilities sse: %v", err)
	}
	if len(envSSE.Report.Warnings) == 0 {
		t.Fatalf("expected warning when skipping legacy SSE MCP for Pi")
	}
}
