package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	mcpToolsMaxCount         = 256
	mcpToolMaxDescRunes      = 240
	mcpToolsProbeMaxBytes    = 256 << 10
	mcpToolsFilterMaxBytes   = 2 << 20
	mcpCallPeekMaxBytes      = 1 << 20
	mcpSSEProbeToolsTimeout  = 4 * time.Second
	mcpProbeInitializedBody  = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	mcpProbeToolsListBody    = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	mcpDisabledToolRPCReason = "tool disabled by tenant policy"
)

// MCPToolSummary is read-only metadata returned by POST /mcp-servers/{id}:test (D-133 #1).
type MCPToolSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func isMCPToolDisabled(disabled []string, name string) bool {
	if len(disabled) == 0 || name == "" {
		return false
	}
	return slices.Contains(disabled, name)
}

func scrubMCPToolText(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if maxRunes > 0 && utf8.RuneCountInString(s) > maxRunes {
		r := []rune(s)
		return string(r[:maxRunes]) + "…"
	}
	return s
}

func parseMCPToolsListPayload(raw []byte) ([]MCPToolSummary, bool, bool) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Result *struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Result == nil || envelope.Result.Tools == nil {
		return nil, false, false
	}
	truncated := len(envelope.Result.Tools) > mcpToolsMaxCount
	limit := len(envelope.Result.Tools)
	if truncated {
		limit = mcpToolsMaxCount
	}
	out := make([]MCPToolSummary, 0, limit)
	seen := make(map[string]struct{}, limit)
	for i := 0; i < limit; i++ {
		name := scrubMCPToolText(envelope.Result.Tools[i].Name, 128)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, MCPToolSummary{
			Name:        name,
			Description: scrubMCPToolText(envelope.Result.Tools[i].Description, mcpToolMaxDescRunes),
		})
	}
	return out, truncated, true
}

func parseMCPToolsFromSSEBytes(data []byte) ([]MCPToolSummary, bool, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 16<<10), mcpToolsProbeMaxBytes)
	var dataLines []string
	flush := func() ([]MCPToolSummary, bool, bool) {
		if len(dataLines) == 0 {
			return nil, false, false
		}
		joined := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		return parseMCPToolsListPayload([]byte(joined))
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if tools, trunc, ok := flush(); ok {
				return tools, trunc, true
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimPrefix(after, " "))
		}
	}
	return flush()
}

func (p *CredentialProxy) probeMCPStreamableTools(ctx context.Context, client *http.Client, up MCPUpstream, sessionID string) ([]MCPToolSummary, bool) {
	send := func(payload string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, up.BaseURL.String(), strings.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		applyMCPUpstreamHeaders(req.Header, up.Headers)
		return client.Do(req)
	}
	// Best-effort initialized notification; some servers require it before tools/list.
	if initResp, err := send(mcpProbeInitializedBody); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(initResp.Body, 4<<10))
		_ = initResp.Body.Close()
	}
	resp, err := send(mcpProbeToolsListBody)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mcpToolsProbeMaxBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > mcpToolsProbeMaxBytes {
		return nil, false
	}
	ct := resp.Header.Get("Content-Type")
	if isEventStream(ct) {
		tools, trunc, _ := parseMCPToolsFromSSEBytes(raw)
		return tools, trunc
	}
	if isJSONMediaType(ct) {
		tools, trunc, _ := parseMCPToolsListPayload(raw)
		return tools, trunc
	}
	return nil, false
}

// probeMCPSSETools attempts read-only tools/list discovery over a legacy SSE MCP connection.
// Any failure or timeout returns nil tools without failing the connectivity check.
func (p *CredentialProxy) probeMCPSSETools(ctx context.Context, client *http.Client, up MCPUpstream, sseBody io.Reader) ([]MCPToolSummary, bool) {
	subCtx, cancel := context.WithTimeout(ctx, mcpSSEProbeToolsTimeout)
	defer cancel()

	// Read SSE stream on a helper goroutine so context cancellation never hangs.
	type sseEvt struct {
		event string
		data  string
	}
	events := make(chan sseEvt, 8)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(io.LimitReader(sseBody, mcpToolsProbeMaxBytes))
		sc.Buffer(make([]byte, 0, 16<<10), mcpToolsProbeMaxBytes)
		var evName string
		var dataLines []string
		emit := func() bool {
			if len(dataLines) == 0 {
				evName = ""
				return true
			}
			ev := sseEvt{event: evName, data: strings.Join(dataLines, "\n")}
			evName = ""
			dataLines = dataLines[:0]
			select {
			case events <- ev:
				return true
			case <-subCtx.Done():
				return false
			}
		}
		for sc.Scan() {
			line := strings.TrimSuffix(sc.Text(), "\r")
			if line == "" {
				if !emit() {
					return
				}
				continue
			}
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				evName = strings.TrimSpace(after)
			} else if after, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimPrefix(after, " "))
			}
		}
		emit()
	}()

	var endpointURL *url.URL
	for endpointURL == nil {
		select {
		case <-subCtx.Done():
			return nil, false
		case ev, ok := <-events:
			if !ok {
				return nil, false
			}
			if ev.event == "endpoint" || (ev.event == "" && strings.HasPrefix(strings.TrimSpace(ev.data), "/")) {
				ref, err := url.Parse(strings.TrimSpace(ev.data))
				if err != nil {
					return nil, false
				}
				resolved := up.BaseURL.ResolveReference(ref)
				if canonicalOrigin(resolved) != canonicalOrigin(up.BaseURL) || p.checkMCPURL(resolved) != nil {
					return nil, false
				}
				endpointURL = resolved
			}
		}
	}

	postTo := func(payload string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(subCtx, http.MethodPost, endpointURL.String(), strings.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		applyMCPUpstreamHeaders(req.Header, up.Headers)
		return client.Do(req)
	}
	for _, body := range []string{mcpProbeInitBody, mcpProbeInitializedBody, mcpProbeToolsListBody} {
		resp, err := postTo(body)
		if err != nil {
			return nil, false
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, mcpToolsProbeMaxBytes))
		_ = resp.Body.Close()
		if body == mcpProbeToolsListBody && len(raw) > 0 && isJSONMediaType(resp.Header.Get("Content-Type")) {
			if tools, trunc, ok := parseMCPToolsListPayload(raw); ok {
				return tools, trunc
			}
		}
	}
	for {
		select {
		case <-subCtx.Done():
			return nil, false
		case ev, ok := <-events:
			if !ok {
				return nil, false
			}
			if tools, trunc, ok := parseMCPToolsListPayload([]byte(ev.data)); ok {
				return tools, trunc
			}
		}
	}
}

// inspectMCPRequestBody inspects a bounded JSON-RPC request body (single object or batch)
// to block tools/call for any disabled tool and detect tools/list requests.
func inspectMCPRequestBody(body []byte, disabled []string) (blocked bool, blockedID json.RawMessage, isToolsList bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false, nil, false
	}
	checkOne := func(raw json.RawMessage) (bool, json.RawMessage, bool) {
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &rpc); err != nil {
			return false, nil, false
		}
		switch rpc.Method {
		case "tools/list":
			return false, nil, true
		case "tools/call":
			if isMCPToolDisabled(disabled, strings.TrimSpace(rpc.Params.Name)) {
				return true, rpc.ID, false
			}
		}
		return false, nil, false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return false, nil, false
		}
		for _, item := range batch {
			b, id, list := checkOne(item)
			if b {
				return true, id, false
			}
			if list {
				isToolsList = true
			}
		}
		return false, nil, isToolsList
	}
	return checkOne(trimmed)
}

func filterMCPToolsListObject(raw []byte, disabled []string) ([]byte, bool) {
	if len(disabled) == 0 || !bytes.Contains(raw, []byte(`"tools"`)) {
		return raw, false
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return raw, false
	}
	resRaw, ok := root["result"]
	if !ok {
		return raw, false
	}
	var res map[string]json.RawMessage
	if err := json.Unmarshal(resRaw, &res); err != nil {
		return raw, false
	}
	toolsRaw, ok := res["tools"]
	if !ok {
		return raw, false
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return raw, false
	}
	kept := make([]json.RawMessage, 0, len(tools))
	changed := false
	for _, tRaw := range tools {
		var meta struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(tRaw, &meta) == nil && isMCPToolDisabled(disabled, strings.TrimSpace(meta.Name)) {
			changed = true
			continue
		}
		kept = append(kept, tRaw)
	}
	if !changed {
		return raw, false
	}
	encodedTools, err := json.Marshal(kept)
	if err != nil {
		return raw, false
	}
	res["tools"] = encodedTools
	encodedRes, err := json.Marshal(res)
	if err != nil {
		return raw, false
	}
	root["result"] = encodedRes
	out, err := json.Marshal(root)
	if err != nil {
		return raw, false
	}
	return out, true
}

func filterMCPToolsListJSON(body []byte, disabled []string) ([]byte, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || len(disabled) == 0 || !bytes.Contains(trimmed, []byte(`"tools"`)) {
		return body, false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return body, false
		}
		anyChanged := false
		for i, item := range batch {
			if next, changed := filterMCPToolsListObject(item, disabled); changed {
				batch[i] = next
				anyChanged = true
			}
		}
		if !anyChanged {
			return body, false
		}
		out, err := json.Marshal(batch)
		if err != nil {
			return body, false
		}
		return out, true
	}
	return filterMCPToolsListObject(trimmed, disabled)
}

// sseToolsListFilter streams SSE events and strips disabled tools from any JSON-RPC tools/list data payload.
type sseToolsListFilter struct {
	src      io.ReadCloser
	br       *bufio.Reader
	disabled []string
	pending  bytes.Buffer
	eof      bool
}

func newSSEToolsListFilter(src io.ReadCloser, disabled []string) io.ReadCloser {
	return &sseToolsListFilter{
		src:      src,
		br:       bufio.NewReaderSize(src, 16<<10),
		disabled: disabled,
	}
}

func (f *sseToolsListFilter) Close() error { return f.src.Close() }

func (f *sseToolsListFilter) Read(p []byte) (int, error) {
	for f.pending.Len() == 0 {
		if f.eof {
			return 0, io.EOF
		}
		line, err := f.br.ReadBytes('\n')
		if len(line) > 0 {
			f.processLine(line)
		}
		if err != nil {
			if err == io.EOF {
				f.eof = true
				if f.pending.Len() > 0 {
					break
				}
				return 0, io.EOF
			}
			return 0, err
		}
	}
	return f.pending.Read(p)
}

func (f *sseToolsListFilter) processLine(line []byte) {
	trimmed := bytes.TrimRight(line, "\r\n")
	eol := line[len(trimmed):]
	if bytes.HasPrefix(trimmed, []byte("data:")) {
		payload := bytes.TrimPrefix(trimmed[len("data:"):], []byte(" "))
		if filtered, changed := filterMCPToolsListJSON(payload, f.disabled); changed {
			f.pending.WriteString("data: ")
			f.pending.Write(filtered)
			f.pending.Write(eol)
			return
		}
	}
	f.pending.Write(line)
}
