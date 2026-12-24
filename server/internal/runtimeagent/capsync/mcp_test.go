package capsync

import (
	"encoding/json"
	"os"
	"testing"
)

func TestManagedMCPRetirementPreservesMemberReplacements(t *testing.T) {
	for _, format := range []string{"json", "toml"} {
		t.Run(format, func(t *testing.T) {
			e := Env{Home: t.TempDir(), Report: &Report{}}
			servers := map[string]any{}
			origins := map[string]Origin{}
			for _, name := range []string{"owned", "replaced", "legacy", "unknown"} {
				servers[name] = map[string]any{"command": "managed"}
				origins[name] = MCP{Name: name, ID: name}.Origin()
			}
			const ledger = "mcp.json"
			config := "config." + format
			run := func() {
				t.Helper()
				if err := MergeConfig(e, config, format, ledger, Managed{Sections: map[string]map[string]any{"mcp": servers}, Origins: map[string]map[string]Origin{"mcp": origins}}); err != nil {
					t.Fatal(err)
				}
			}
			run()
			var prev managedState
			raw, err := os.ReadFile(e.Path(StateDir + "/" + ledger))
			if err != nil || json.Unmarshal(raw, &prev) != nil {
				t.Fatal("missing ownership ledger")
			}
			delete(prev.Values["mcp"], "legacy")
			delete(prev.Sources["mcp"], "unknown")
			if err := saveState(e, ledger, prev); err != nil {
				t.Fatal(err)
			}
			servers["replaced"] = map[string]any{"command": "member"}
			servers["mine"] = map[string]any{"command": "mine"}
			content, err := marshal(format, map[string]any{"mcp": servers})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(e.Path(config), content, 0o600); err != nil {
				t.Fatal(err)
			}
			clear(servers)
			clear(origins)
			run()
			run()
			raw, err = os.ReadFile(e.Path(config))
			var got map[string]any
			if err != nil || unmarshal(format, raw, &got) != nil {
				t.Fatal("invalid CLI configuration")
			}
			remaining, _ := got["mcp"].(map[string]any)
			if len(remaining) != 4 || remaining["mine"] == nil || remaining["replaced"] == nil || remaining["legacy"] == nil || remaining["unknown"] == nil {
				t.Fatalf("incorrect ownership cleanup: %v", sortedNames(remaining))
			}
		})
	}
}

func TestAdapterMCPDeduplicatesByScopeAndStableID(t *testing.T) {
	report := &Report{}
	got := AdapterMCP(report, []MCP{
		{ID: "tenant-z", Name: "Search", ProjectID: "", Agents: []string{"codex"}},
		{ID: "project-z", Name: "search", ProjectID: "project-1", Agents: []string{"codex"}},
		{ID: "project-a", Name: "SEARCH", ProjectID: "project-1", Agents: []string{"codex"}},
		{ID: "t3-only", Name: "owned-by-t3", Delivery: "t3", Agents: []string{"codex"}},
	}, "codex")
	if len(got) != 1 || got[0].ID != "project-a" {
		t.Fatalf("unexpected winners: %+v", got)
	}
	if len(report.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", report.Warnings)
	}
}

func TestAdapterMCPFiltersAgentAndT3OwnedEntries(t *testing.T) {
	got := AdapterMCP(&Report{}, []MCP{
		{ID: "claude", Name: "claude-only", Agents: []string{"claude-code"}},
		{ID: "blocked", Name: "blocked", Delivery: "blocked"},
		{ID: "kept", Name: "kept"},
	}, "codex")
	if len(got) != 1 || got[0].ID != "kept" {
		t.Fatalf("unexpected adapter entries: %+v", got)
	}
}
