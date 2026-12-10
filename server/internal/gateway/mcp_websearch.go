package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

// MCPBuiltinWebSearchUpstream 仅驻留 Gateway 内存；APIKey 严禁写入日志或响应。
type MCPBuiltinWebSearchUpstream struct {
	Provider   string
	APIKey     string
	BaseURL    *url.URL
	MaxResults int
}

const (
	webSearchMCPMaxBodyBytes = 64 << 10
	webSearchUpstreamTimeout = 15 * time.Second
	webSearchMaxRespBytes    = 1 << 20
)

type webSearchItem struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

func (p *CredentialProxy) serveBuiltinWebSearchMCP(w http.ResponseWriter, r *http.Request, up MCPUpstream, instanceID, mcpID string, start time.Time) {
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	var bytesIn int64
	auditStatus := 0
	outcome := domain.MCPProxyStatusOK
	errClass := ""
	defer func() {
		st := auditStatus
		if st == 0 {
			st = cw.status
		}
		p.recordMCPRequest(r, up, instanceID, mcpID, start, st, outcome, errClass, bytesIn, cw.n)
	}()

	if r.Method == http.MethodGet || r.Method == http.MethodDelete {
		// Streamable HTTP allows GET/DELETE for optional SSE / session close; acknowledge cleanly.
		cw.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST, DELETE")
		outcome, errClass = domain.MCPProxyStatusDenied, domain.MCPProxyErrorBadRequest
		http.Error(cw, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, webSearchMCPMaxBodyBytes+1))
	bytesIn = int64(len(raw))
	if err != nil || len(raw) > webSearchMCPMaxBodyBytes {
		outcome, errClass = domain.MCPProxyStatusFailed, domain.MCPProxyErrorBadRequest
		http.Error(cw, "invalid or oversized mcp request", http.StatusBadRequest)
		return
	}
	var rpc struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params,omitempty"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil || rpc.Method == "" {
		outcome, errClass = domain.MCPProxyStatusFailed, domain.MCPProxyErrorBadRequest
		writeJSONRPCError(cw, nil, -32700, "invalid JSON-RPC request")
		return
	}
	if rpc.Method == "notifications/initialized" || len(bytes.TrimSpace(rpc.ID)) == 0 {
		cw.WriteHeader(http.StatusAccepted)
		return
	}

	switch rpc.Method {
	case "initialize":
		writeJSONRPCResult(cw, rpc.ID, map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{
				"name":    "opengent-web-search",
				"version": "1.0.0",
			},
		})
	case "ping":
		writeJSONRPCResult(cw, rpc.ID, map[string]any{})
	case "tools/list":
		tools := []map[string]any{}
		if !isMCPToolDisabled(up.DisabledTools, "web_search") {
			tools = append(tools, map[string]any{
				"name":        "web_search",
				"description": "Search the public web via the tenant-configured search backend (" + up.BuiltinWebSearch.Provider + ").",
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{
							"type":        "string",
							"description": "Search query string",
						},
						"max_results": map[string]any{
							"type":        "integer",
							"description": "Optional max number of results (1-20)",
							"minimum":     1,
							"maximum":     20,
						},
					},
					"required": []string{"query"},
				},
			})
		}
		writeJSONRPCResult(cw, rpc.ID, map[string]any{"tools": tools})
	case "tools/call":
		var callParams struct {
			Name      string `json:"name"`
			Arguments struct {
				Query      string `json:"query"`
				MaxResults int    `json:"max_results"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal(rpc.Params, &callParams); err != nil || callParams.Name != "web_search" {
			outcome, errClass = domain.MCPProxyStatusFailed, domain.MCPProxyErrorBadRequest
			writeJSONRPCError(cw, rpc.ID, -32602, "unknown tool or invalid parameters")
			return
		}
		if isMCPToolDisabled(up.DisabledTools, callParams.Name) {
			outcome, errClass = domain.MCPProxyStatusDenied, domain.MCPProxyErrorForbiddenTool
			writeJSONRPCError(cw, rpc.ID, -32601, mcpDisabledToolRPCReason)
			return
		}
		q := strings.TrimSpace(callParams.Arguments.Query)
		if q == "" || len(q) > 1000 {
			outcome, errClass = domain.MCPProxyStatusFailed, domain.MCPProxyErrorBadRequest
			writeJSONRPCError(cw, rpc.ID, -32602, "query must be 1-1000 characters")
			return
		}
		limit := up.BuiltinWebSearch.MaxResults
		if limit < 1 || limit > 20 {
			limit = 5
		}
		if callParams.Arguments.MaxResults >= 1 && callParams.Arguments.MaxResults <= 20 && callParams.Arguments.MaxResults < limit {
			limit = callParams.Arguments.MaxResults
		}
		items, statusCode, class, serr := p.executeWebSearch(r.Context(), up.BuiltinWebSearch, q, limit)
		if serr != nil {
			outcome = domain.MCPProxyStatusUpstreamError
			switch class {
			case domain.MCPProxyErrorForbiddenAddress:
				outcome = domain.MCPProxyStatusDenied
			case domain.MCPProxyErrorTimeout:
				outcome = domain.MCPProxyStatusFailed
			}
			errClass = class
			if statusCode >= 400 {
				auditStatus = statusCode
			}
			writeJSONRPCResult(cw, rpc.ID, map[string]any{
				"isError": true,
				"content": []map[string]any{
					{"type": "text", "text": "web_search failed: " + class},
				},
			})
			return
		}
		encoded, _ := json.Marshal(map[string]any{
			"provider": up.BuiltinWebSearch.Provider,
			"results":  items,
		})
		writeJSONRPCResult(cw, rpc.ID, map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": string(encoded)},
			},
		})
	default:
		writeJSONRPCError(cw, rpc.ID, -32601, "method not found")
	}
}

func (p *CredentialProxy) probeBuiltinWebSearch(ctx context.Context, up MCPUpstream) MCPProbeResult {
	start := p.now()
	done := func(class string, status int) MCPProbeResult {
		end := p.now()
		return MCPProbeResult{
			OK:         class == "",
			ErrorClass: class,
			Transport:  "streamable_http",
			StatusCode: status,
			LatencyMS:  max(end.Sub(start).Milliseconds(), 0),
			CheckedAt:  end.UTC(),
		}
	}
	if up.BuiltinWebSearch == nil || up.BuiltinWebSearch.BaseURL == nil {
		return done(domain.MCPProxyErrorBadRequest, 0)
	}
	if p.checkMCPURL(up.BuiltinWebSearch.BaseURL) != nil {
		return done(domain.MCPProxyErrorForbiddenAddress, 0)
	}
	_, statusCode, class, err := p.executeWebSearch(ctx, up.BuiltinWebSearch, "opengent", 1)
	if err != nil {
		return done(class, statusCode)
	}
	res := done("", statusCode)
	res.Tools = []MCPToolSummary{
		{
			Name:        "web_search",
			Description: "Search the public web via the tenant-configured search backend (" + up.BuiltinWebSearch.Provider + ").",
		},
	}
	return res
}

func (p *CredentialProxy) executeWebSearch(ctx context.Context, ws *MCPBuiltinWebSearchUpstream, query string, maxResults int) ([]webSearchItem, int, string, error) {
	if ws == nil || ws.BaseURL == nil {
		return nil, 0, domain.MCPProxyErrorBadRequest, errors.New("missing web search config")
	}
	if p.checkMCPURL(ws.BaseURL) != nil {
		return nil, http.StatusForbidden, domain.MCPProxyErrorForbiddenAddress, egress.ErrForbiddenDestination
	}
	ctx, cancel := context.WithTimeout(ctx, webSearchUpstreamTimeout)
	defer cancel()

	var (
		req *http.Request
		err error
	)
	switch ws.Provider {
	case domain.WebSearchProviderTavily:
		payload, _ := json.Marshal(map[string]any{
			"query":       query,
			"max_results": maxResults,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, ws.BaseURL.String(), bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+ws.APIKey)
		}
	case domain.WebSearchProviderExa:
		payload, _ := json.Marshal(map[string]any{
			"query":      query,
			"numResults": maxResults,
		})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, ws.BaseURL.String(), bytes.NewReader(payload))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", ws.APIKey)
		}
	case domain.WebSearchProviderBrave:
		u := *ws.BaseURL
		q := u.Query()
		q.Set("q", query)
		q.Set("count", strconv.Itoa(maxResults))
		u.RawQuery = q.Encode()
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err == nil {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Subscription-Token", ws.APIKey)
		}
	case domain.WebSearchProviderSearXNG:
		u := *ws.BaseURL
		if !strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/search") {
			u.Path = strings.TrimRight(u.Path, "/") + "/search"
		}
		q := u.Query()
		q.Set("q", query)
		q.Set("format", "json")
		u.RawQuery = q.Encode()
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err == nil {
			req.Header.Set("Accept", "application/json")
			if ws.APIKey != "" {
				req.Header.Set("Authorization", "Bearer "+ws.APIKey)
			}
		}
	default:
		return nil, 0, domain.MCPProxyErrorBadRequest, fmt.Errorf("unsupported search provider %q", ws.Provider)
	}
	if err != nil {
		return nil, 0, domain.MCPProxyErrorInternal, err
	}
	req.Header.Set("User-Agent", "opengent-mcp-websearch/1.0")
	client := &http.Client{
		Transport:     p.mcpTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, egress.ErrForbiddenDestination):
			return nil, http.StatusForbidden, domain.MCPProxyErrorForbiddenAddress, err
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || classifyMCPTransportError(err) == domain.MCPProxyErrorTimeout:
			return nil, http.StatusGatewayTimeout, domain.MCPProxyErrorTimeout, err
		default:
			return nil, http.StatusBadGateway, domain.MCPProxyErrorUpstreamUnreachable, err
		}
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, webSearchMaxRespBytes))
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return nil, res.StatusCode, domain.MCPProxyErrorAuth, errors.New("upstream auth error")
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, res.StatusCode, domain.MCPProxyErrorRateLimited, errors.New("upstream rate limited")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, res.StatusCode, domain.MCPProxyErrorUpstreamHTTP, errors.New("upstream http error")
	}
	items := parseWebSearchResults(ws.Provider, raw, maxResults)
	return items, res.StatusCode, "", nil
}

func parseWebSearchResults(provider string, raw []byte, maxResults int) []webSearchItem {
	out := make([]webSearchItem, 0, maxResults)
	trim := func(s string, maxBytes int) string {
		s = strings.TrimSpace(s)
		if len(s) <= maxBytes {
			return s
		}
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	switch provider {
	case domain.WebSearchProviderTavily, domain.WebSearchProviderExa, domain.WebSearchProviderSearXNG:
		var env struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
				Text    string `json:"text"`
				Snippet string `json:"snippet"`
			} `json:"results"`
		}
		if json.Unmarshal(raw, &env) == nil {
			for _, r := range env.Results {
				if len(out) >= maxResults {
					break
				}
				snip := r.Content
				if snip == "" {
					snip = r.Snippet
				}
				if snip == "" {
					snip = r.Text
				}
				out = append(out, webSearchItem{Title: trim(r.Title, 300), URL: trim(r.URL, 1024), Snippet: trim(snip, 1500)})
			}
		}
	case domain.WebSearchProviderBrave:
		var env struct {
			Web struct {
				Results []struct {
					Title       string `json:"title"`
					URL         string `json:"url"`
					Description string `json:"description"`
				} `json:"results"`
			} `json:"web"`
		}
		if json.Unmarshal(raw, &env) == nil {
			for _, r := range env.Web.Results {
				if len(out) >= maxResults {
					break
				}
				out = append(out, webSearchItem{Title: trim(r.Title, 300), URL: trim(r.URL, 1024), Snippet: trim(r.Description, 1500)})
			}
		}
	}
	return out
}

func writeJSONRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}
