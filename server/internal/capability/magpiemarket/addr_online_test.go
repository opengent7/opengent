package magpiemarket

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAddressAndCustomAt(t *testing.T) {
	if got := Address("not an address"); got != "" {
		t.Fatalf("expected empty address for words, got %q", got)
	}
	if got := Address("https://mcp.example.com/mcp"); got != "mcp.example.com/mcp" {
		t.Fatalf("Address(https) = %q", got)
	}
	if got := Address("@playwright/mcp@latest"); got != "@playwright/mcp" {
		t.Fatalf("Address(@pkg) = %q", got)
	}

	// Remote HTTPS endpoint -> remote streamable_http
	c := CustomAt("https://mcp.acme.dev/v1/mcp", nil)
	if c == nil || c.Kind != "remote" || c.Transport != "streamable_http" || c.Name != "acme" || c.URL != "https://mcp.acme.dev/v1/mcp" {
		t.Fatalf("CustomAt(https) = %+v", c)
	}

	// Remote SSE endpoint -> remote sse
	cSSE := CustomAt("https://mcp.acme.dev/sse", nil)
	if cSSE == nil || cSSE.Kind != "remote" || cSSE.Transport != "sse" {
		t.Fatalf("CustomAt(sse) = %+v", cSSE)
	}

	// Scoped npm package -> stdio npx
	cNPM := CustomAt("@acme/mcp-tools", nil)
	if cNPM == nil || cNPM.Kind != "stdio" || cNPM.Command != "npx" || len(cNPM.Args) != 2 || cNPM.Args[1] != "@acme/mcp-tools" {
		t.Fatalf("CustomAt(npm) = %+v", cNPM)
	}

	// PyPI package URL -> stdio uvx
	cPy := CustomAt("https://pypi.org/project/mcp-server-git/", nil)
	if cPy == nil || cPy.Kind != "stdio" || cPy.Command != "uvx" || len(cPy.Args) != 1 || cPy.Args[0] != "mcp-server-git" {
		t.Fatalf("CustomAt(pypi) = %+v", cPy)
	}

	// When an exact match already exists in found, CustomAt returns nil.
	if got := CustomAt("https://mcp.acme.dev/v1/mcp", []Item{{ID: "mcp:acme", Match: true}}); got != nil {
		t.Fatalf("expected nil CustomAt when match exists, got %+v", got)
	}
}

func TestOnlineClientSearchCacheDegradeAndResolve(t *testing.T) {
	skillHits := 0
	skillsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		skillHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"skills":[{"source":"acme/kit","skillId":"my-live-skill","name":"My Live Skill","installs":42}]}`))
	}))
	defer skillsSrv.Close()

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"servers":[{"server":{"name":"io.example/live-mcp","version":"1.0.0","title":"Live MCP Old","description":"Old version","remotes":[{"type":"streamable-http","url":"https://old.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":false}}},{"server":{"name":"io.example/live-mcp","version":"1.2.3","title":"Live MCP","description":"Remote live server","remotes":[{"type":"streamable-http","url":"https://live.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":true}}}]}`))
	}))
	defer mcpSrv.Close()

	client := newOnlineClientForTest(skillsSrv.Client(), skillsSrv.URL, mcpSrv.URL)

	// SearchSkills merges online results and caches by query.
	res1 := Search(context.Background(), KindSkill, "", "my-live-skill", client)
	if res1.Degraded || res1.Source == SourceOffline || len(res1.Items) == 0 {
		t.Fatalf("unexpected online skill search: %+v", res1)
	}
	if res1.Items[0].ID != "sk:acme/kit/my-live-skill" || res1.Items[0].Origin != OriginOnline {
		t.Fatalf("unexpected skill item: %+v", res1.Items[0])
	}
	_ = Search(context.Background(), KindSkill, "", "my-live-skill", client)
	if skillHits != 1 {
		t.Fatalf("expected cached search (1 upstream hit), got %d", skillHits)
	}

	// Resolve online skill & MCP strictly server-side.
	sk, err := client.Resolve(context.Background(), "sk:acme/kit/my-live-skill")
	if err != nil || sk.Git == nil || sk.Git.URL != "https://github.com/acme/kit.git" || sk.SkillID != "my-live-skill" {
		t.Fatalf("Resolve(sk) = (%+v, %v)", sk, err)
	}
	if _, err := client.Resolve(context.Background(), "sk:acme/../evil/skill"); err == nil {
		t.Fatal("expected traversal skill id to be rejected")
	}

	// Unpinned reg:<name> prefers _meta.isLatest=true over earlier non-latest versions.
	mcpLatest, err := client.Resolve(context.Background(), "reg:io.example/live-mcp")
	if err != nil || mcpLatest.MCPRemote == nil || mcpLatest.MCPRemote.URL != "https://live.example.com/mcp" {
		t.Fatalf("Resolve(reg latest) = (%+v, %v)", mcpLatest, err)
	}
	mcpPinned, err := client.Resolve(context.Background(), "reg:io.example/live-mcp@1.0.0")
	if err != nil || mcpPinned.MCPRemote == nil || mcpPinned.MCPRemote.URL != "https://old.example.com/mcp" {
		t.Fatalf("Resolve(reg pinned 1.0.0) = (%+v, %v)", mcpPinned, err)
	}

	// Cache order stays strictly in sync with cache map across expirations and refreshes.
	now := time.Now()
	client.now = func() time.Time { return now }
	client.cacheSet("k1", nil)
	now = now.Add(onlineCacheTTL + time.Second)
	if _, ok := client.cacheGet("k1"); ok {
		t.Fatal("expected expired entry k1 to miss")
	}
	client.cacheSet("k1", nil)
	if len(client.cacheOrder) != len(client.cache) {
		t.Fatalf("cacheOrder len=%d diverged from cache len=%d", len(client.cacheOrder), len(client.cache))
	}

	// Upstream failure degrades gracefully to offline without returning error.
	deadClient := newOnlineClientForTest(&http.Client{Timeout: 50 * time.Millisecond}, "http://127.0.0.1:1", "http://127.0.0.1:1")
	resDegraded := Search(context.Background(), KindSkill, "", "nonexistent-xyz-query", deadClient)
	if !resDegraded.Degraded || resDegraded.Source != SourceOffline {
		t.Fatalf("expected degraded offline fallback, got degraded=%v source=%q", resDegraded.Degraded, resDegraded.Source)
	}
}
