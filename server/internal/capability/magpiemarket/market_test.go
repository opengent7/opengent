package magpiemarket

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestBundledMarketplaceLoadsAndNormalizes(t *testing.T) {
	mcps, skills, plugins := Counts()
	if mcps < 100 || skills < 200 || plugins < 250 {
		t.Fatalf("unexpected marketplace counts: mcp=%d skills=%d plugins=%d", mcps, skills, plugins)
	}

	for _, kind := range []string{KindMCP, KindSkill, KindPlugin} {
		items := Query(kind, "", "")
		if len(items) == 0 {
			t.Fatalf("expected non-empty items for kind %s", kind)
		}
		for _, it := range items {
			if !domain.ValidCapabilityName(it.SuggestedName) {
				t.Fatalf("item %s produced invalid capability name %q", it.ID, it.SuggestedName)
			}
			got, ok := Get(it.ID)
			if !ok || got.ID != it.ID {
				t.Fatalf("Get(%q) failed", it.ID)
			}
			// Secret-flagged MCP headers/env vars must never ship a literal default value.
			if it.MCPRemote != nil {
				for _, h := range it.MCPRemote.Headers {
					if h.Secret && h.Default != "" {
						t.Fatalf("item %s remote header %s is secret but has default %q", it.ID, h.Name, h.Default)
					}
				}
			}
			if it.MCPStdio != nil {
				for _, e := range it.MCPStdio.Env {
					if e.Secret && e.Default != "" {
						t.Fatalf("item %s stdio env %s is secret but has default %q", it.ID, e.Name, e.Default)
					}
				}
			}
			// Plugins must never set Plugin lookup when sourced from external URL/repo.
			if it.Kind == KindPlugin && it.Git != nil && it.Git.Plugin != "" {
				t.Fatalf("plugin %s unexpectedly set Git.Plugin=%q", it.ID, it.Git.Plugin)
			}
		}
	}

	// Standalone url-type plugin (e.g. aikido) must point at root (Path == "", Plugin == "") with commit SHA.
	aikido, ok := Get("plugin:aikido")
	if !ok || aikido.Git == nil {
		t.Fatal("expected plugin:aikido in catalog")
	}
	if aikido.Git.Path != "" || aikido.Git.Plugin != "" || aikido.Git.Commit == "" {
		t.Fatalf("plugin:aikido git spec = %+v, want root path/empty plugin/pinned commit", aikido.Git)
	}

	// Non-strict LSP plugins (e.g. gopls-lsp / typescript-lsp) must be excluded.
	for _, excluded := range []string{"plugin:gopls-lsp", "plugin:typescript-lsp", "plugin:pyright-lsp"} {
		if _, found := Get(excluded); found {
			t.Fatalf("expected strict:false plugin %s to be excluded", excluded)
		}
	}

	browserHits := Query(KindMCP, "", "browser")
	if len(browserHits) == 0 {
		t.Fatal("expected browser MCP hits")
	}
	if browserHits[0].MCPRemote == nil && browserHits[0].MCPStdio == nil {
		t.Fatalf("expected remote or stdio spec on MCP item: %+v", browserHits[0])
	}

	skillHits := Query(KindSkill, "", "design")
	if len(skillHits) == 0 || skillHits[0].Git == nil || skillHits[0].Git.URL == "" {
		t.Fatalf("expected skill hits with Git URL, got %d", len(skillHits))
	}

	pluginHits := Query(KindPlugin, "", "security")
	if len(pluginHits) == 0 || pluginHits[0].Git == nil || pluginHits[0].Git.URL == "" {
		t.Fatalf("expected plugin hits with Git URL, got %d", len(pluginHits))
	}
}
