package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func TestApplyCapabilitiesMCP(t *testing.T) {
	home := t.TempDir()
	// Pre-populate a user-defined MCP server to verify merge & ManagedOnly pruning.
	cfgPath := filepath.Join(home, MCPConfig)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"user-custom":{"command":"echo"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := capsync.Env{Home: home, Report: &capsync.Report{}}
	plan := capsync.Plan{
		MCP: []capsync.MCP{
			{
				ID:      "mcp_1",
				Name:    "github",
				Kind:    "stdio",
				Command: "npx",
				Args:    []string{"-y", "@modelcontextprotocol/server-github"},
				Env:     map[string]capsync.Value{"GITHUB_TOKEN": {Var: "OG_SECRET_GH"}},
			},
			{
				ID:        "mcp_2",
				Name:      "remote-http",
				Kind:      "remote",
				Transport: "streamable_http",
				URL:       "http://127.0.0.1:18080/mcp/mcp_2",
				Headers:   map[string]capsync.Value{"Authorization": {Var: "OG_GATEWAY_MCP_AUTH"}},
			},
			{
				ID:        "mcp_3",
				Name:      "remote-sse",
				Kind:      "remote",
				Transport: "sse",
				URL:       "https://mcp.example.com/sse",
			},
		},
	}
	if err := ApplyCapabilities(context.Background(), env, plan); err != nil {
		t.Fatalf("ApplyCapabilities: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.MCPServers["user-custom"]; !ok {
		t.Fatal("user-custom should be preserved when ManagedOnly is false")
	}
	gh := doc.MCPServers["github"]
	if gh["command"] != "npx" || gh["env"].(map[string]any)["GITHUB_TOKEN"] != "${OG_SECRET_GH}" {
		t.Fatalf("unexpected stdio entry: %#v", gh)
	}
	httpSrv := doc.MCPServers["remote-http"]
	if httpSrv["serverUrl"] != "http://127.0.0.1:18080/mcp/mcp_2" || httpSrv["type"] != "http" ||
		httpSrv["headers"].(map[string]any)["Authorization"] != "${OG_GATEWAY_MCP_AUTH}" {
		t.Fatalf("unexpected remote http entry: %#v", httpSrv)
	}
	if doc.MCPServers["remote-sse"]["type"] != "sse" || doc.MCPServers["remote-sse"]["url"] != "https://mcp.example.com/sse" {
		t.Fatalf("unexpected remote sse entry: %#v", doc.MCPServers["remote-sse"])
	}

	// ManagedOnly prunes unmanaged user-custom entry.
	plan.ManagedOnly = true
	if err := ApplyCapabilities(context.Background(), env, plan); err != nil {
		t.Fatalf("ApplyCapabilities managed_only: %v", err)
	}
	raw, _ = os.ReadFile(cfgPath)
	doc.MCPServers = nil
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.MCPServers["user-custom"]; ok {
		t.Fatal("user-custom should be removed under ManagedOnly")
	}
	if len(doc.MCPServers) != 3 {
		t.Fatalf("expected 3 managed servers, got %d", len(doc.MCPServers))
	}
}

func TestApplyCapabilitiesInstructionsPathAndLegacyCleanup(t *testing.T) {
	home := t.TempDir()
	// Pre-populate legacy ~/.gemini/GEMINI.md with both member text and an old OpenGent managed block.
	legacyPath := filepath.Join(home, legacyInstrFile)
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o750); err != nil {
		t.Fatal(err)
	}
	legacySeed := "# User Gemini Notes\n\n<!-- OPENGENT:MANAGED:START -->\nstale managed instruction\n<!-- OPENGENT:MANAGED:END -->\n"
	if err := os.WriteFile(legacyPath, []byte(legacySeed), 0o600); err != nil {
		t.Fatal(err)
	}
	env := capsync.Env{Home: home, Report: &capsync.Report{}}
	if err := ApplyCapabilities(context.Background(), env, capsync.Plan{
		Instructions: []capsync.Instruction{{ID: "ist_1", Name: "policy", Content: "Always cite files."}},
	}); err != nil {
		t.Fatalf("ApplyCapabilities: %v", err)
	}
	gotNew, err := os.ReadFile(filepath.Join(home, InstructionsFile))
	if err != nil {
		t.Fatalf("expected instructions at %s: %v", InstructionsFile, err)
	}
	if !strings.Contains(string(gotNew), "Always cite files.") {
		t.Fatalf("missing instruction in %s: %s", InstructionsFile, string(gotNew))
	}
	gotLegacy, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("legacy file with user notes should remain: %v", err)
	}
	if !strings.Contains(string(gotLegacy), "# User Gemini Notes") || strings.Contains(string(gotLegacy), "stale managed instruction") {
		t.Fatalf("expected legacy managed block stripped while preserving user notes, got:\n%s", string(gotLegacy))
	}
}
