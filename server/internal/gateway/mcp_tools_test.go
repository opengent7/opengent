package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestMCPToolsDiscoveryAndDisabledToolsEnforcement(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}

	var upstreamCallCount atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/search") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[{"title":"OpenGent","url":"https://example.com","content":"ok"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var rpc struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &rpc)
		switch rpc.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-tools-1")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","serverInfo":{"name":"mock"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.URL.Query().Get("sse") == "1" {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"list_issues\",\"description\":\"List issues\"},{\"name\":\"delete_issue\",\"description\":\"Delete issue\"}]}}\n\n")
				return
			}
			if r.URL.Query().Get("gzip") == "1" {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", "gzip")
				var buf bytes.Buffer
				gz := gzip.NewWriter(&buf)
				_, _ = gz.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"list_issues","description":"List issues"},{"name":"delete_issue","description":"Delete issue"}]}}`))
				_ = gz.Close()
				_, _ = w.Write(buf.Bytes())
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"list_issues","description":"List issues"},{"name":"delete_issue","description":"Delete issue"}]}}`)
		case "tools/call":
			upstreamCallCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"called `+rpc.Params.Name+`"}]}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL + "/mcp")

	proxy := &CredentialProxy{
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
		MCPProxy: fakeMCPProxyResolver{fn: func(_ context.Context, _, _, mcpID string) (MCPUpstream, error) {
			return MCPUpstream{
				TenantID: "tnt_1", ProjectID: "prj_1", UserID: "usr_1",
				MCPServerID: mcpID, MCPServerName: "linear", Transport: "streamable_http",
				BaseURL: upURL, DisabledTools: []string{"delete_issue"},
			}, nil
		}},
		MCPProber: fakeMCPProbeResolver{fn: func(_ context.Context, _, mcpID string) (MCPUpstream, error) {
			if mcpID == "mcp_builtin" {
				sxURL, _ := url.Parse(upstream.URL)
				return MCPUpstream{
					TenantID: "tnt_1", MCPServerID: mcpID, MCPServerName: "websearch",
					Transport:        "streamable_http",
					BuiltinWebSearch: &MCPBuiltinWebSearchUpstream{Provider: domain.WebSearchProviderSearXNG, BaseURL: sxURL},
				}, nil
			}
			return MCPUpstream{
				TenantID: "tnt_1", MCPServerID: mcpID, MCPServerName: "linear",
				Transport: "streamable_http", BaseURL: upURL,
			}, nil
		}},
	}

	srv, instClient, cpClient := startTestMCPCredentialServer(t, proxy, ca)

	// 1. Control-plane :test discovers tools over Streamable HTTP.
	probeBody := bytes.NewBufferString(`{"tenant_id":"tnt_1","mcp_server_id":"mcp_1"}`)
	resp, err := cpClient.Post(srv.URL+MCPProxyTestPath, "application/json", probeBody)
	if err != nil {
		t.Fatalf("probe request failed: %v", err)
	}
	var probeRes MCPProbeResult
	if err := json.NewDecoder(resp.Body).Decode(&probeRes); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !probeRes.OK || len(probeRes.Tools) != 2 || probeRes.Tools[0].Name != "list_issues" || probeRes.Tools[1].Name != "delete_issue" {
		t.Fatalf("unexpected Streamable HTTP tools discovery result: %+v", probeRes)
	}

	// 2. Control-plane :test on builtin websearch returns web_search tool.
	resp, err = cpClient.Post(srv.URL+MCPProxyTestPath, "application/json", bytes.NewBufferString(`{"tenant_id":"tnt_1","mcp_server_id":"mcp_builtin"}`))
	if err != nil {
		t.Fatalf("builtin probe failed: %v", err)
	}
	var builtinRes MCPProbeResult
	if err := json.NewDecoder(resp.Body).Decode(&builtinRes); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !builtinRes.OK || len(builtinRes.Tools) != 1 || builtinRes.Tools[0].Name != "web_search" {
		t.Fatalf("unexpected builtin websearch tools discovery: %+v", builtinRes)
	}

	mcpID := ids.New(ids.MCPServer)

	// 3. Instance tools/list (JSON) has disabled tool filtered out.
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawList, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(rawList), "delete_issue") || !strings.Contains(string(rawList), "list_issues") {
		t.Fatalf("expected delete_issue filtered out of JSON tools/list: %s", rawList)
	}

	// 4. Instance tools/list (SSE) has disabled tool filtered out.
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID+"?sse=1", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawSSE, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(rawSSE), "delete_issue") || !strings.Contains(string(rawSSE), "list_issues") {
		t.Fatalf("expected delete_issue filtered out of SSE tools/list: %s", rawSSE)
	}

	// 5. Instance tools/call for disabled tool is blocked locally with JSON-RPC -32602 (never hits upstream).
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"delete_issue","arguments":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawBlocked, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(rawBlocked), `-32601`) || !strings.Contains(string(rawBlocked), `disabled`) {
		t.Fatalf("expected JSON-RPC -32601 disabled error, got: %s", rawBlocked)
	}
	if upstreamCallCount.Load() != 0 {
		t.Fatalf("disabled tool call must not reach upstream, got %d calls", upstreamCallCount.Load())
	}

	// 6. Instance tools/call for allowed tool succeeds and reaches upstream.
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawAllowed, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(rawAllowed), "called list_issues") || upstreamCallCount.Load() != 1 {
		t.Fatalf("expected allowed tool call to reach upstream, got body=%s calls=%d", rawAllowed, upstreamCallCount.Load())
	}

	// 7. Gzipped JSON tools/list response is decompressed and disabled tool is stripped.
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID+"?gzip=1", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":11,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawGz, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(string(rawGz), "delete_issue") || !strings.Contains(string(rawGz), "list_issues") {
		t.Fatalf("expected gzip JSON tools/list filtered cleanly, status=%d body=%s", resp.StatusCode, rawGz)
	}

	// 8. Case-folded / duplicate JSON-RPC keys fail closed with -32700 without touching upstream.
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"delete_issue","NAME":"list_issues"}}`))
	if err != nil {
		t.Fatal(err)
	}
	rawFold, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(rawFold), "-32700") || upstreamCallCount.Load() != 1 {
		t.Fatalf("expected -32700 fail-closed for case-folded keys, body=%s calls=%d", rawFold, upstreamCallCount.Load())
	}

	// 9. Oversized (>1 MiB) request body fails closed with 413 without touching upstream.
	oversized := `{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"delete_issue","pad":"` + strings.Repeat("a", mcpCallPeekMaxBytes+64) + `"}}`
	resp, err = instClient.Post(srv.URL+"/mcp/"+mcpID, "application/json", strings.NewReader(oversized))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || upstreamCallCount.Load() != 1 {
		t.Fatalf("expected 413 fail-closed on oversized body, status=%d calls=%d", resp.StatusCode, upstreamCallCount.Load())
	}

	// 10. Multi-line WHATWG SSE data: event framing filters disabled tools cleanly.
	multiLineSSE := "event: message\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\r\n" +
		"data: \"result\":{\"tools\":[{\"name\":\"delete_issue\"},{\"name\":\"list_issues\"}]}}\r\n\r\n"
	filteredReader := newSSEToolsListFilter(io.NopCloser(strings.NewReader(multiLineSSE)), []string{"delete_issue"})
	gotMulti, err := io.ReadAll(filteredReader)
	if err != nil {
		t.Fatalf("read filtered multi-line SSE: %v", err)
	}
	if strings.Contains(string(gotMulti), "delete_issue") || !strings.Contains(string(gotMulti), "list_issues") {
		t.Fatalf("expected multi-line SSE to strip delete_issue and keep list_issues, got: %q", string(gotMulti))
	}
}
