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
	"sync"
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

func (p *CredentialProxy) sseProbeToolsTimeout() time.Duration {
	if p != nil && p.mcpSSEProbeTimeout > 0 {
		return p.mcpSSEProbeTimeout
	}
	return mcpSSEProbeToolsTimeout
}

func (p *CredentialProxy) probeMCPSSETools(ctx context.Context, client *http.Client, up MCPUpstream, sseBody io.Reader) ([]MCPToolSummary, bool) {
	subCtx, cancel := context.WithTimeout(ctx, p.sseProbeToolsTimeout())
	defer cancel()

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

var (
	errMCPSSEEventTooLarge = errors.New("mcp sse event exceeds filter limit")
	sseDataPrefixBytes     = []byte("data:")
	sseToolsKeyBytes       = []byte(`"tools"`)
	sseUnicodeEscapeBytes  = []byte(`\u`)
)

const (
	mcpSSERetainBufCap = 64 << 10
	mcpSSEReaderBufCap = 32 << 10
)

type mcpSSEFilterBuffers struct {
	br       *bufio.Reader
	lineBuf  []byte
	eventRaw []byte
}

var mcpSSEFilterBufPool = sync.Pool{
	New: func() any {
		return &mcpSSEFilterBuffers{
			br:       bufio.NewReaderSize(nil, mcpSSEReaderBufCap),
			lineBuf:  make([]byte, 0, 4<<10),
			eventRaw: make([]byte, 0, 32<<10),
		}
	},
}

func getMCPSSEFilterBuffers(src io.Reader) *mcpSSEFilterBuffers {
	b, _ := mcpSSEFilterBufPool.Get().(*mcpSSEFilterBuffers)
	if b == nil {
		b = &mcpSSEFilterBuffers{
			br:       bufio.NewReaderSize(src, mcpSSEReaderBufCap),
			lineBuf:  make([]byte, 0, 4<<10),
			eventRaw: make([]byte, 0, 32<<10),
		}
		return b
	}
	b.br.Reset(src)
	b.lineBuf = b.lineBuf[:0]
	b.eventRaw = b.eventRaw[:0]
	return b
}

func putMCPSSEFilterBuffers(b *mcpSSEFilterBuffers) {
	if b == nil {
		return
	}
	b.br.Reset(nil)
	if cap(b.lineBuf) > mcpSSERetainBufCap {
		b.lineBuf = nil
	} else {
		b.lineBuf = b.lineBuf[:0]
	}
	if cap(b.eventRaw) > mcpSSERetainBufCap {
		b.eventRaw = nil
	} else {
		b.eventRaw = b.eventRaw[:0]
	}
	mcpSSEFilterBufPool.Put(b)
}

type sseToolsListFilter struct {
	src            io.ReadCloser
	poolBuf        *mcpSSEFilterBuffers
	br             *bufio.Reader
	disabled       []string
	out            []byte
	lineBuf        []byte
	eventRaw       []byte
	dataBuf        []byte
	filteredBuf    []byte
	firstDataStart int
	firstDataEnd   int
	dataCount      int
	eventBytes     int
	needReset      bool
	stripBOM       bool
	eof            bool
	err            error
}

func newSSEToolsListFilter(src io.ReadCloser, disabled []string) io.ReadCloser {
	pb := getMCPSSEFilterBuffers(src)
	return &sseToolsListFilter{
		src:      src,
		poolBuf:  pb,
		br:       pb.br,
		lineBuf:  pb.lineBuf,
		eventRaw: pb.eventRaw,
		disabled: disabled,
		stripBOM: true,
	}
}

func (f *sseToolsListFilter) releaseBuffers() {
	if f.poolBuf == nil {
		return
	}
	f.poolBuf.lineBuf = f.lineBuf
	f.poolBuf.eventRaw = f.eventRaw
	putMCPSSEFilterBuffers(f.poolBuf)
	f.poolBuf = nil
	f.br = nil
	f.lineBuf = nil
	f.eventRaw = nil
}

func (f *sseToolsListFilter) Close() error { return f.src.Close() }

func (f *sseToolsListFilter) Read(p []byte) (int, error) {
	for len(f.out) == 0 {
		if f.needReset {
			f.resetEvent()
		}
		if cap(f.filteredBuf) > mcpSSERetainBufCap {
			f.filteredBuf = nil
		}
		if f.err != nil {
			f.releaseBuffers()
			return 0, f.err
		}
		if f.eof {
			f.releaseBuffers()
			return 0, io.EOF
		}
		line, eol, err := f.readSSELine()
		if f.stripBOM {
			f.stripBOM = false
			line = bytes.TrimPrefix(line, sseBOMBytes)
		}
		if len(line) > 0 || len(eol) > 0 {
			if ferr := f.consumeLine(line, eol); ferr != nil {
				f.err = ferr
				f.out = nil
				f.releaseBuffers()
				return 0, ferr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				f.eof = true
				if len(f.out) == 0 {
					f.flushEvent(nil)
				}
				if len(f.out) > 0 {
					break
				}
				f.releaseBuffers()
				return 0, io.EOF
			}
			f.err = err
			f.out = nil
			f.releaseBuffers()
			return 0, err
		}
	}
	n := copy(p, f.out)
	f.out = f.out[n:]
	return n, nil
}

func (f *sseToolsListFilter) readSSELine() (line, eol []byte, err error) {
	out := f.lineBuf[:0]
	for {
		avail := f.br.Buffered()
		var buf []byte
		if avail == 0 {
			var perr error
			buf, perr = f.br.Peek(1)
			if perr != nil {
				f.lineBuf = out
				return out, nil, perr
			}
			if n := f.br.Buffered(); n > 1 {
				buf, _ = f.br.Peek(n)
			}
		} else {
			buf, _ = f.br.Peek(avail)
		}
		if len(buf) == 1 {
			b := buf[0]
			if b == '\n' {
				_, _ = f.br.Discard(1)
				f.lineBuf = out
				return out, sseLFBytes, nil
			}
			if b == '\r' {
				_, _ = f.br.Discard(1)
				next, perr := f.br.Peek(1)
				if perr == nil && len(next) == 1 && next[0] == '\n' {
					_, _ = f.br.Discard(1)
					f.lineBuf = out
					return out, sseCRLFBytes, nil
				}
				f.lineBuf = out
				return out, sseCRBytes, perr
			}
			if f.eventBytes+len(out)+1 > mcpToolsFilterMaxBytes {
				f.lineBuf = out[:0]
				return nil, nil, errMCPSSEEventTooLarge
			}
			out = append(out, b)
			_, _ = f.br.Discard(1)
			continue
		}
		if idx := indexCRLF(buf); idx >= 0 {
			if f.eventBytes+len(out)+idx > mcpToolsFilterMaxBytes {
				f.lineBuf = out[:0]
				return nil, nil, errMCPSSEEventTooLarge
			}
			if buf[idx] == '\n' {
				_, _ = f.br.Discard(idx + 1)
				if len(out) == 0 {
					f.lineBuf = out
					return buf[:idx], sseLFBytes, nil
				}
				out = append(out, buf[:idx]...)
				f.lineBuf = out
				return out, sseLFBytes, nil
			}
			if idx+1 < len(buf) {
				if buf[idx+1] == '\n' {
					_, _ = f.br.Discard(idx + 2)
					if len(out) == 0 {
						f.lineBuf = out
						return buf[:idx], sseCRLFBytes, nil
					}
					out = append(out, buf[:idx]...)
					f.lineBuf = out
					return out, sseCRLFBytes, nil
				}
				_, _ = f.br.Discard(idx + 1)
				if len(out) == 0 {
					f.lineBuf = out
					return buf[:idx], sseCRBytes, nil
				}
				out = append(out, buf[:idx]...)
				f.lineBuf = out
				return out, sseCRBytes, nil
			}
			out = append(out, buf[:idx]...)
			_, _ = f.br.Discard(idx + 1)
			next, perr := f.br.Peek(1)
			if perr == nil && len(next) == 1 && next[0] == '\n' {
				_, _ = f.br.Discard(1)
				f.lineBuf = out
				return out, sseCRLFBytes, nil
			}
			f.lineBuf = out
			return out, sseCRBytes, perr
		}
		if f.eventBytes+len(out)+len(buf) > mcpToolsFilterMaxBytes {
			f.lineBuf = out[:0]
			return nil, nil, errMCPSSEEventTooLarge
		}
		out = append(out, buf...)
		_, _ = f.br.Discard(len(buf))
	}
}

func (f *sseToolsListFilter) consumeLine(line, eol []byte) error {
	if len(line) == 0 {
		if len(f.eventRaw) == 0 {
			f.out = eol
			return nil
		}
		f.flushEvent(eol)
		return nil
	}
	f.eventBytes += len(line) + len(eol)
	if f.eventBytes > mcpToolsFilterMaxBytes {
		return errMCPSSEEventTooLarge
	}
	lineStart := len(f.eventRaw)
	f.eventRaw = append(f.eventRaw, line...)
	f.eventRaw = append(f.eventRaw, eol...)
	if bytes.HasPrefix(line, sseDataPrefixBytes) {
		payloadOff := len(sseDataPrefixBytes)
		if len(line) > payloadOff && line[payloadOff] == ' ' {
			payloadOff++
		}
		payloadStart := lineStart + payloadOff
		payloadEnd := lineStart + len(line)
		switch f.dataCount {
		case 0:
			f.firstDataStart = payloadStart
			f.firstDataEnd = payloadEnd
		case 1:
			f.dataBuf = append(f.dataBuf[:0], f.eventRaw[f.firstDataStart:f.firstDataEnd]...)
			f.dataBuf = append(f.dataBuf, '\n')
			f.dataBuf = append(f.dataBuf, f.eventRaw[payloadStart:payloadEnd]...)
		default:
			f.dataBuf = append(f.dataBuf, '\n')
			f.dataBuf = append(f.dataBuf, f.eventRaw[payloadStart:payloadEnd]...)
		}
		f.dataCount++
	}
	return nil
}

func mayContainMCPToolsKey(data []byte) bool {
	return bytes.Contains(data, sseToolsKeyBytes) || bytes.Contains(data, sseUnicodeEscapeBytes)
}

func (f *sseToolsListFilter) flushEvent(trailingEOL []byte) {
	if len(f.eventRaw) == 0 {
		return
	}
	if f.dataCount > 0 {
		var joined []byte
		if f.dataCount == 1 {
			joined = f.eventRaw[f.firstDataStart:f.firstDataEnd]
		} else {
			joined = f.dataBuf
		}
		if mayContainMCPToolsKey(joined) {
			if filtered, changed := filterMCPToolsListJSON(joined, f.disabled); changed {
				f.filteredBuf = f.filteredBuf[:0]
				f.appendEventMetaToFiltered()
				f.filteredBuf = append(f.filteredBuf, "data: "...)
				f.filteredBuf = append(f.filteredBuf, filtered...)
				f.filteredBuf = append(f.filteredBuf, '\n')
				f.filteredBuf = append(f.filteredBuf, trailingEOL...)
				f.resetEvent()
				f.out = f.filteredBuf
				return
			}
		}
	}
	f.eventRaw = append(f.eventRaw, trailingEOL...)
	f.out = f.eventRaw
	f.needReset = true
}

func (f *sseToolsListFilter) appendEventMetaToFiltered() {
	raw := f.eventRaw
	for len(raw) > 0 {
		idx := indexCRLF(raw)
		var line, full []byte
		if idx < 0 {
			line = raw
			full = raw
			raw = nil
		} else {
			end := idx + 1
			if raw[idx] == '\r' && end < len(raw) && raw[end] == '\n' {
				end++
			}
			line = raw[:idx]
			full = raw[:end]
			raw = raw[end:]
		}
		if !bytes.HasPrefix(line, sseDataPrefixBytes) {
			f.filteredBuf = append(f.filteredBuf, full...)
		}
	}
}

func (f *sseToolsListFilter) resetEvent() {
	if cap(f.eventRaw) > mcpSSERetainBufCap {
		f.eventRaw = nil
	} else {
		f.eventRaw = f.eventRaw[:0]
	}
	if cap(f.dataBuf) > mcpSSERetainBufCap {
		f.dataBuf = nil
	} else {
		f.dataBuf = f.dataBuf[:0]
	}
	if cap(f.lineBuf) > mcpSSERetainBufCap {
		f.lineBuf = nil
	} else {
		f.lineBuf = f.lineBuf[:0]
	}
	f.firstDataStart = 0
	f.firstDataEnd = 0
	f.dataCount = 0
	f.eventBytes = 0
	f.needReset = false
}
