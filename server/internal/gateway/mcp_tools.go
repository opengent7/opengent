package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// inspectMCPRequestBody strictly parses JSON-RPC 2.0 single or batch requests when disabled_tools is active.
// It rejects malformed JSON, trailing data, duplicate keys, or case-folded variants of method/params/name/id
// so case-sensitive upstream MCP servers cannot be bypassed via Go's case-insensitive encoding/json struct matching.
func inspectMCPRequestBody(body []byte, disabled []string) (blocked bool, blockedID json.RawMessage, isToolsList bool, invalid bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false, nil, false, false
	}
	checkOne := func(raw []byte) (bool, json.RawMessage, bool, bool) {
		obj, ok := parseStrictJSONObject(raw)
		if !ok {
			return false, nil, false, true
		}
		var method string
		if mRaw, hasMethod := obj["method"]; hasMethod {
			if err := json.Unmarshal(mRaw, &method); err != nil {
				return false, nil, false, true
			}
		}
		switch method {
		case "tools/list":
			return false, nil, true, false
		case "tools/call":
			pRaw, hasParams := obj["params"]
			if !hasParams {
				return false, nil, false, true
			}
			paramsObj, ok := parseStrictJSONObject(pRaw)
			if !ok {
				return false, nil, false, true
			}
			nRaw, hasName := paramsObj["name"]
			if !hasName {
				return false, nil, false, true
			}
			var toolName string
			if err := json.Unmarshal(nRaw, &toolName); err != nil {
				return false, nil, false, true
			}
			if isMCPToolDisabled(disabled, strings.TrimSpace(toolName)) {
				return true, obj["id"], false, false
			}
		}
		return false, nil, false, false
	}
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		tok, err := dec.Token()
		if err != nil || tok != json.Delim('[') {
			return false, nil, false, true
		}
		for dec.More() {
			var item json.RawMessage
			if err := dec.Decode(&item); err != nil {
				return false, nil, false, true
			}
			b, id, list, inv := checkOne(item)
			if inv {
				return false, nil, false, true
			}
			if b {
				return true, id, false, false
			}
			if list {
				isToolsList = true
			}
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
			return false, nil, false, true
		}
		if _, err := dec.Token(); err != io.EOF {
			return false, nil, false, true
		}
		return false, nil, isToolsList, false
	}
	return checkOne(trimmed)
}

// parseStrictJSONObject decodes a single top-level JSON object while rejecting:
// - trailing bytes after the object,
// - duplicate keys (exact or case-folded for JSON-RPC control keys),
// - non-lowercase case variants of JSON-RPC control keys (method, params, name, id).
func parseStrictJSONObject(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage, 8)
	seenFold := make(map[string]bool, 8)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, false
		}
		lower := strings.ToLower(key)
		switch lower {
		case "method", "params", "name", "id":
			if key != lower || seenFold[lower] {
				return nil, false
			}
		}
		if _, dup := out[key]; dup {
			return nil, false
		}
		seenFold[lower] = true
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false
		}
		out[key] = val
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

func filterMCPToolsListObject(raw []byte, disabled []string) ([]byte, bool) {
	if len(disabled) == 0 || len(bytes.TrimSpace(raw)) == 0 {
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
	if len(trimmed) == 0 || len(disabled) == 0 {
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

var errMCPSSEEventTooLarge = errors.New("mcp sse event exceeds filter limit")

// sseToolsListFilter wraps an MCP SSE response stream, framing complete WHATWG SSE events
// (supporting \r\n, \n, and standalone \r line endings as well as multi-line data: blocks)
// and filtering disabled tools out of any tools/list JSON-RPC payload.
type sseToolsListFilter struct {
	src        io.ReadCloser
	br         *bufio.Reader
	disabled   []string
	pending    bytes.Buffer
	eventRaw   bytes.Buffer
	eventMeta  bytes.Buffer
	eventData  [][]byte
	eventBytes int
	stripBOM   bool
	eof        bool
}

func newSSEToolsListFilter(src io.ReadCloser, disabled []string) io.ReadCloser {
	return &sseToolsListFilter{
		src:      src,
		br:       bufio.NewReaderSize(src, 16<<10),
		disabled: disabled,
		stripBOM: true,
	}
}

func (f *sseToolsListFilter) Close() error { return f.src.Close() }

func (f *sseToolsListFilter) Read(p []byte) (int, error) {
	for f.pending.Len() == 0 {
		if f.eof {
			return 0, io.EOF
		}
		line, eol, err := f.readSSELine()
		if f.stripBOM {
			f.stripBOM = false
			line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
		}
		if len(line) > 0 || len(eol) > 0 {
			if ferr := f.consumeLine(line, eol); ferr != nil {
				return 0, ferr
			}
		}
		if err != nil {
			if err == io.EOF {
				f.eof = true
				f.flushEvent(nil)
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

// readSSELine reads one SSE line terminated by \r\n, \n, or standalone \r, bounded by mcpToolsFilterMaxBytes.
func (f *sseToolsListFilter) readSSELine() (line []byte, eol []byte, err error) {
	var buf []byte
	for {
		b, rerr := f.br.ReadByte()
		if rerr != nil {
			return buf, nil, rerr
		}
		if b == '\n' {
			return buf, []byte{'\n'}, nil
		}
		if b == '\r' {
			next, perr := f.br.Peek(1)
			if perr == nil && len(next) == 1 && next[0] == '\n' {
				_, _ = f.br.ReadByte()
				return buf, []byte{'\r', '\n'}, nil
			}
			return buf, []byte{'\r'}, nil
		}
		buf = append(buf, b)
		if len(buf)+f.eventBytes > mcpToolsFilterMaxBytes {
			return nil, nil, errMCPSSEEventTooLarge
		}
	}
}

func (f *sseToolsListFilter) consumeLine(line, eol []byte) error {
	if len(line) == 0 {
		if f.eventRaw.Len() == 0 {
			f.pending.Write(eol)
			return nil
		}
		f.flushEvent(eol)
		return nil
	}
	f.eventBytes += len(line) + len(eol)
	if f.eventBytes > mcpToolsFilterMaxBytes {
		return errMCPSSEEventTooLarge
	}
	f.eventRaw.Write(line)
	f.eventRaw.Write(eol)
	if bytes.HasPrefix(line, []byte("data:")) {
		payload := bytes.TrimPrefix(line[len("data:"):], []byte(" "))
		f.eventData = append(f.eventData, append([]byte(nil), payload...))
	} else {
		f.eventMeta.Write(line)
		f.eventMeta.Write(eol)
	}
	return nil
}

func (f *sseToolsListFilter) flushEvent(trailingEOL []byte) {
	if f.eventRaw.Len() == 0 {
		return
	}
	if len(f.eventData) > 0 {
		joined := bytes.Join(f.eventData, []byte{'\n'})
		if filtered, changed := filterMCPToolsListJSON(joined, f.disabled); changed {
			f.pending.Write(f.eventMeta.Bytes())
			f.pending.WriteString("data: ")
			f.pending.Write(filtered)
			f.pending.WriteByte('\n')
			f.pending.Write(trailingEOL)
			f.resetEvent()
			return
		}
	}
	f.pending.Write(f.eventRaw.Bytes())
	f.pending.Write(trailingEOL)
	f.resetEvent()
}

func (f *sseToolsListFilter) resetEvent() {
	f.eventRaw.Reset()
	f.eventMeta.Reset()
	f.eventData = f.eventData[:0]
	f.eventBytes = 0
}
