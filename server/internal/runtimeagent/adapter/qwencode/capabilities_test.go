package qwencode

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
	cfgPath := filepath.Join(home, SettingsConfig)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"theme":"dark","mcpServers":{"user-only":{"command":"ls"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := capsync.Env{Home: home, Report: &capsync.Report{}}
	plan := capsync.Plan{
		MCP: []capsync.MCP{
			{
				ID:      "mcp_1",
				Name:    "fs",
				Kind:    "stdio",
				Command: "mcp-fs",
				Env:     map[string]capsync.Value{"TOKEN": {Var: "OG_TOK"}},
			},
			{
				ID:        "mcp_2",
				Name:      "search",
				Kind:      "remote",
				Transport: "streamable_http",
				URL:       "http://127.0.0.1:18080/mcp/mcp_2",
				Headers:   map[string]capsync.Value{"Authorization": {Var: "OG_GATEWAY_MCP_AUTH"}},
			},
			{
				ID:        "mcp_3",
				Name:      "events",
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
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("existing user settings should be preserved: %#v", doc)
	}
	srvs := doc["mcpServers"].(map[string]any)
	if srvs["search"].(map[string]any)["httpUrl"] != "http://127.0.0.1:18080/mcp/mcp_2" {
		t.Fatalf("unexpected qwen remote http entry: %#v", srvs["search"])
	}
	if srvs["events"].(map[string]any)["url"] != "https://mcp.example.com/sse" {
		t.Fatalf("unexpected qwen remote sse entry: %#v", srvs["events"])
	}
	if srvs["fs"].(map[string]any)["env"].(map[string]any)["TOKEN"] != "${OG_TOK}" {
		t.Fatalf("unexpected qwen stdio env: %#v", srvs["fs"])
	}

	plan.ManagedOnly = true
	if err := ApplyCapabilities(context.Background(), env, plan); err != nil {
		t.Fatalf("ApplyCapabilities managed_only: %v", err)
	}
	raw, _ = os.ReadFile(cfgPath)
	doc = nil
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	srvs = doc["mcpServers"].(map[string]any)
	if _, ok := srvs["user-only"]; ok {
		t.Fatal("user-only should be pruned under ManagedOnly")
	}
}
