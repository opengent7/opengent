package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestBuiltinWebSearchMCPInitializeListAndCall(t *testing.T) {
	var gotAuth string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"OpenGent Docs","url":"https://docs.opengent.io","content":"Multi-tenant coding agent platform."}]}`))
	}))
	defer upstream.Close()

	baseURL, _ := url.Parse(upstream.URL)
	p := &CredentialProxy{
		Logger:           slog.New(slog.DiscardHandler),
		MCPTransport:     upstream.Client().Transport,
		AllowLoopbackMCP: true,
	}
	up := MCPUpstream{
		TenantID:      "tnt_1",
		ProjectID:     "prj_1",
		UserID:        "usr_1",
		MCPServerID:   ids.New(ids.MCPServer),
		MCPServerName: "web-search",
		Transport:     "streamable_http",
		Authorized:    true,
		BaseURL:       baseURL,
		BuiltinWebSearch: &MCPBuiltinWebSearchUpstream{
			Provider:   domain.WebSearchProviderTavily,
			APIKey:     "tvly-secret-test",
			BaseURL:    baseURL,
			MaxResults: 5,
		},
	}

	// 1. tools/list
	listReq := httptest.NewRequest(http.MethodPost, "/mcp/"+up.MCPServerID, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	listRec := httptest.NewRecorder()
	p.serveBuiltinWebSearchMCP(listRec, listReq, up, "ins_1", up.MCPServerID, time.Now())
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"web_search"`) {
		t.Fatalf("tools/list failed: code=%d body=%s", listRec.Code, listRec.Body.String())
	}

	// 2. tools/call -> web_search
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"web_search","arguments":{"query":"opengent","max_results":3}}}`
	callReq := httptest.NewRequest(http.MethodPost, "/mcp/"+up.MCPServerID, bytes.NewBufferString(callBody))
	callRec := httptest.NewRecorder()
	p.serveBuiltinWebSearchMCP(callRec, callReq, up, "ins_1", up.MCPServerID, time.Now())
	if callRec.Code != http.StatusOK {
		t.Fatalf("tools/call failed: code=%d body=%s", callRec.Code, callRec.Body.String())
	}
	if gotAuth != "Bearer tvly-secret-test" {
		t.Fatalf("expected Tavily bearer token injected on Gateway, got %q", gotAuth)
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(callRec.Body.Bytes(), &resp); err != nil || len(resp.Result.Content) == 0 {
		t.Fatalf("unexpected tools/call response: %s", callRec.Body.String())
	}
	if !strings.Contains(resp.Result.Content[0].Text, "OpenGent Docs") {
		t.Fatalf("expected search result in MCP content, got %s", resp.Result.Content[0].Text)
	}
}
