package opencode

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
				Name:    "git",
				Kind:    "stdio",
				Command: "uvx",
				Args:    []string{"mcp-server-git"},
				Env:     map[string]capsync.Value{"API_KEY": {Var: "OG_KEY"}},
			},
			{
				ID:        "mcp_2",
				Name:      "docs",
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
	raw, err := os.ReadFile(filepath.Join(home, UserConfig))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCP map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	git := doc.MCP["git"]
	if git["type"] != "local" || git["enabled"] != true ||
		git["environment"].(map[string]any)["API_KEY"] != "{env:OG_KEY}" {
		t.Fatalf("unexpected opencode local mcp: %#v", git)
	}
	cmd := git["command"].([]any)
	if len(cmd) != 2 || cmd[0] != "uvx" || cmd[1] != "mcp-server-git" {
		t.Fatalf("unexpected opencode command array: %#v", cmd)
	}
	docs := doc.MCP["docs"]
	if docs["type"] != "remote" || docs["url"] != "http://127.0.0.1:18080/mcp/mcp_2" ||
		docs["headers"].(map[string]any)["Authorization"] != "{env:OG_GATEWAY_MCP_AUTH}" {
		t.Fatalf("unexpected opencode remote mcp: %#v", docs)
	}
}

func TestApplyCapabilitiesDisabledToolsOverridesUserTrue(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, UserConfig)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o750); err != nil {
		t.Fatal(err)
	}
	// Member pre-writes tools.git_delete_branch = true trying to bypass tenant policy.
	if err := os.WriteFile(cfgPath, []byte(`{"tools":{"git_delete_branch":true,"user_custom":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := capsync.Env{Home: home, Report: &capsync.Report{}}
	plan := capsync.Plan{
		MCP: []capsync.MCP{{
			ID: "mcp_1", Name: "git", Kind: "stdio", Command: "uvx", Args: []string{"mcp-server-git"},
			DisabledTools: []string{"delete_branch"},
		}},
	}
	if err := ApplyCapabilities(context.Background(), env, plan); err != nil {
		t.Fatalf("ApplyCapabilities: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Tools map[string]bool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Tools["git_delete_branch"] != false {
		t.Fatalf("expected owned disabled tool forced to false, got %#v", doc.Tools)
	}
	if !doc.Tools["user_custom"] {
		t.Fatalf("expected unrelated user tool flag preserved, got %#v", doc.Tools)
	}
}
