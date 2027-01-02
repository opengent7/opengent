package magpiemarket

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func BenchmarkPerf10WHMagpieSearch_1000Items(b *testing.B) {
	mcps, skills, plugins := Counts()
	if mcps+skills+plugins < 1000 {
		b.Fatalf("expected >= 1000 bundled items, got %d", mcps+skills+plugins)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := Search(ctx, "", "", "browser automation", nil)
		if len(res.Items) == 0 {
			b.Fatal("expected non-empty matches")
		}
	}
}

func BenchmarkPerf10WHMagpieSearchMCPOnline(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		term := r.URL.Query().Get("search")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"servers": []map[string]any{
				{
					"server": map[string]any{
						"name":        "io.example/" + term + "-mcp",
						"version":     "1.0.0",
						"title":       term + " MCP",
						"description": "Online MCP for " + term,
						"remotes": []map[string]any{
							{"type": "streamable-http", "url": "https://" + term + ".example.com/mcp"},
						},
					},
					"_meta": map[string]any{
						"io.modelcontextprotocol.registry/official": map[string]any{"isLatest": true},
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := newOnlineClientForTest(srv.Client(), srv.URL, srv.URL)
	ctx := context.Background()
	const query = "https://github.com/acme/demo-mcp-server"

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		client.mu.Lock()
		clear(client.cache)
		client.cacheOrder = nil
		client.mu.Unlock()
		items, err := client.SearchMCP(ctx, query)
		if err != nil {
			b.Fatal(err)
		}
		if len(items) != 2 {
			b.Fatalf("expected 2 items, got %d", len(items))
		}
	}
}
