package magpiemarket

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestSearchMCPOOnlineConcurrentDeterministicMergeAndPartialFailure(t *testing.T) {
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		term := r.URL.Query().Get("search")
		w.Header().Set("Content-Type", "application/json")
		switch term {
		case "demo-mcp-server":
			time.Sleep(80 * time.Millisecond)
			_, _ = w.Write([]byte(`{"servers":[{"server":{"name":"io.example/first-only","version":"1.0.0","title":"First","description":"From first term","remotes":[{"type":"streamable-http","url":"https://first.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":true}}},{"server":{"name":"io.example/shared","version":"1.0.0","title":"Shared Old","description":"From first term non-latest","remotes":[{"type":"streamable-http","url":"https://shared-old.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":false}}}]}`))
		case "acme":
			time.Sleep(20 * time.Millisecond)
			_, _ = w.Write([]byte(`{"servers":[{"server":{"name":"io.example/shared","version":"1.0.0","title":"Shared Latest","description":"From second term latest","remotes":[{"type":"streamable-http","url":"https://shared-new.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":true}}},{"server":{"name":"io.example/second-only","version":"1.0.0","title":"Second","description":"From second term","remotes":[{"type":"streamable-http","url":"https://second.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":true}}}]}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	client := newOnlineClientForTest(srv.Client(), srv.URL, srv.URL)
	start := time.Now()
	items, err := client.SearchMCP(context.Background(), "https://github.com/acme/demo-mcp-server")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchMCP: %v", err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent term fetches, maxInFlight=%d", maxInFlight.Load())
	}
	if elapsed > 160*time.Millisecond {
		t.Fatalf("SearchMCP took %v; expected concurrent fetch near max(80ms,20ms)", elapsed)
	}

	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ID
	}
	wantIDs := []string{
		"reg:io.example/first-only@1.0.0",
		"reg:io.example/shared@1.0.0",
		"reg:io.example/second-only@1.0.0",
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("merged order mismatch: got=%v want=%v", gotIDs, wantIDs)
	}
	if items[1].Title != "Shared Latest" || items[1].MCPRemote == nil || items[1].MCPRemote.URL != "https://shared-new.example.com/mcp" {
		t.Fatalf("expected isLatest upgrade from second term in original slot: %+v", items[1])
	}

	partialHits := atomic.Int32{}
	partialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		partialHits.Add(1)
		if r.URL.Query().Get("search") == "acme" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"servers":[{"server":{"name":"io.example/ok","version":"1.0.0","title":"OK","description":"ok","remotes":[{"type":"streamable-http","url":"https://ok.example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"isLatest":true}}}]}`)
	}))
	defer partialSrv.Close()

	partialClient := newOnlineClientForTest(partialSrv.Client(), partialSrv.URL, partialSrv.URL)
	gotPartial, err := partialClient.SearchMCP(context.Background(), "https://github.com/acme/demo-mcp-server")
	if err != nil || len(gotPartial) != 1 || gotPartial[0].ID != "reg:io.example/ok@1.0.0" {
		t.Fatalf("partial failure result: items=%+v err=%v", gotPartial, err)
	}
	_, _ = partialClient.SearchMCP(context.Background(), "https://github.com/acme/demo-mcp-server")
	if partialHits.Load() != 4 {
		t.Fatalf("partial failure must not be cached: hits=%d want 4", partialHits.Load())
	}
}

func TestSearchFilterAndAddressParity(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		kind, cat, q string
	}{
		{"", "", "browser automation"},
		{KindMCP, "", "https://github.com/modelcontextprotocol/servers"},
		{KindMCP, "remote", "mcp"},
		{KindSkill, "community", "design"},
		{KindPlugin, "", "security"},
		{"", "", ""},
	} {
		res := Search(ctx, tc.kind, tc.cat, tc.q, nil)
		seen := map[string]bool{}
		for _, it := range res.Items {
			if seen[it.ID] {
				t.Fatalf("duplicate item %s in Search(%q,%q,%q)", it.ID, tc.kind, tc.cat, tc.q)
			}
			seen[it.ID] = true
			if tc.kind != "" && it.Kind != tc.kind {
				t.Fatalf("wrong kind %q in Search(%q,%q,%q)", it.Kind, tc.kind, tc.cat, tc.q)
			}
		}
	}

	stdioUpper := Search(ctx, KindMCP, "STDIO", "", nil)
	stdioLower := Search(ctx, KindMCP, "stdio", "", nil)
	if len(stdioLower.Items) == 0 || len(stdioUpper.Items) != len(stdioLower.Items) {
		t.Fatalf("ASCII case category filter mismatch: upper=%d lower=%d", len(stdioUpper.Items), len(stdioLower.Items))
	}
	unicodeFold := Search(ctx, KindMCP, "\u017Ftdio", "", nil)
	if len(unicodeFold.Items) != 0 {
		t.Fatalf("expected Unicode long-s category filter not to match stdio, got %d items", len(unicodeFold.Items))
	}
}
