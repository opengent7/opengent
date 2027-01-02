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

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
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

const (
	mcpCanonMethod uint8 = 1 << iota
	mcpCanonParams
	mcpCanonName
	mcpCanonID
)

const (
	mcpFieldOther uint8 = iota
	mcpFieldMethod
	mcpFieldParams
	mcpFieldName
	mcpFieldID
)

type mcpMethodKind uint8

const (
	mcpMethodOther mcpMethodKind = iota
	mcpMethodToolsList
	mcpMethodToolsCall
)

var (
	mcpMethodToolsListBytes = []byte("tools/list")
	mcpMethodToolsCallBytes = []byte("tools/call")
	mcpNullBytes            = []byte("null")
)

type mcpDisabledToolMatcher struct {
	list []string
	set  map[string]struct{}
}

func newMCPDisabledToolMatcher(disabled []string) mcpDisabledToolMatcher {
	if len(disabled) <= 8 {
		return mcpDisabledToolMatcher{list: disabled}
	}
	set := make(map[string]struct{}, len(disabled))
	for _, name := range disabled {
		set[name] = struct{}{}
	}
	return mcpDisabledToolMatcher{list: disabled, set: set}
}

func (m *mcpDisabledToolMatcher) matchString(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(m.list) == 0 {
		return false
	}
	if m.set != nil {
		_, ok := m.set[trimmed]
		return ok
	}
	return slices.Contains(m.list, trimmed)
}

func (m *mcpDisabledToolMatcher) matchBytes(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || len(m.list) == 0 {
		return false
	}
	if m.set != nil {
		_, ok := m.set[string(trimmed)]
		return ok
	}
	for _, d := range m.list {
		if len(d) == len(trimmed) && string(trimmed) == d {
			return true
		}
	}
	return false
}

func addBoundedMCPCap(base, delta, limit int) int {
	if limit <= 0 {
		return 0
	}
	if base < 0 {
		base = 0
	}
	if base >= limit {
		return limit
	}
	if delta <= 0 {
		return base
	}
	if delta > limit-base {
		return limit
	}
	return base + delta
}

func classifyMCPJSONMethod(raw []byte) (mcpMethodKind, bool) {
	if bytes.Equal(raw, mcpNullBytes) {
		return mcpMethodOther, true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return mcpMethodOther, false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if bytes.Equal(inner, mcpMethodToolsListBytes) {
			return mcpMethodToolsList, true
		}
		if bytes.Equal(inner, mcpMethodToolsCallBytes) {
			return mcpMethodToolsCall, true
		}
		return mcpMethodOther, true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return mcpMethodOther, false
	}
	switch s {
	case "tools/list":
		return mcpMethodToolsList, true
	case "tools/call":
		return mcpMethodToolsCall, true
	default:
		return mcpMethodOther, true
	}
}

func checkMCPToolNameDisabled(raw []byte, disabled []string) (blocked bool, valid bool) {
	if bytes.Equal(raw, mcpNullBytes) {
		return false, true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false, false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		trimmed := bytes.TrimSpace(inner)
		if len(trimmed) == 0 || len(disabled) == 0 {
			return false, true
		}
		for _, d := range disabled {
			if len(d) == len(trimmed) && string(trimmed) == d {
				return true, true
			}
		}
		return false, true
	}
	var toolName string
	if json.Unmarshal(raw, &toolName) != nil {
		return false, false
	}
	return isMCPToolDisabled(disabled, strings.TrimSpace(toolName)), true
}

func scanStrictMCPKey(
	src []byte,
	pos int,
	seenCanon *uint8,
	seenRaw *[16][]byte,
	seenRawN *int,
	seenMap *map[string]struct{},
) (keyEnd int, fieldKind uint8, syntaxOK bool, strictOK bool) {
	end, hasEsc, hasNonASCII, ok := wire.ScanJSONStringMeta(src, pos)
	if !ok {
		return 0, mcpFieldOther, false, false
	}
	if !hasEsc && !hasNonASCII {
		rawKey := src[pos+1 : end-1]
		switch len(rawKey) {
		case 2:
			if wire.EqualFoldASCIIBytes(rawKey, "id") {
				if rawKey[0] != 'i' || rawKey[1] != 'd' || (*seenCanon&mcpCanonID) != 0 {
					return end, mcpFieldOther, true, false
				}
				*seenCanon |= mcpCanonID
				return end, mcpFieldID, true, true
			}
		case 4:
			if wire.EqualFoldASCIIBytes(rawKey, "name") {
				if string(rawKey) != "name" || (*seenCanon&mcpCanonName) != 0 {
					return end, mcpFieldOther, true, false
				}
				*seenCanon |= mcpCanonName
				return end, mcpFieldName, true, true
			}
		case 6:
			if wire.EqualFoldASCIIBytes(rawKey, "method") {
				if string(rawKey) != "method" || (*seenCanon&mcpCanonMethod) != 0 {
					return end, mcpFieldOther, true, false
				}
				*seenCanon |= mcpCanonMethod
				return end, mcpFieldMethod, true, true
			}
			if wire.EqualFoldASCIIBytes(rawKey, "params") {
				if string(rawKey) != "params" || (*seenCanon&mcpCanonParams) != 0 {
					return end, mcpFieldOther, true, false
				}
				*seenCanon |= mcpCanonParams
				return end, mcpFieldParams, true, true
			}
		}
		if *seenMap == nil {
			for i := range *seenRawN {
				if bytes.Equal((*seenRaw)[i], rawKey) {
					return end, mcpFieldOther, true, false
				}
			}
			if *seenRawN < len(*seenRaw) {
				(*seenRaw)[*seenRawN] = rawKey
				*seenRawN++
			} else {
				m := make(map[string]struct{}, 32)
				for i := range *seenRawN {
					m[string((*seenRaw)[i])] = struct{}{}
				}
				m[string(rawKey)] = struct{}{}
				*seenMap = m
			}
		} else {
			if _, dup := (*seenMap)[string(rawKey)]; dup {
				return end, mcpFieldOther, true, false
			}
			(*seenMap)[string(rawKey)] = struct{}{}
		}
		return end, mcpFieldOther, true, true
	}

	var keyStr string
	if !hasEsc && utf8.Valid(src[pos+1:end-1]) {
		keyStr = string(src[pos+1 : end-1])
	} else if json.Unmarshal(src[pos:end], &keyStr) != nil {
		return 0, mcpFieldOther, false, false
	}
	lower := strings.ToLower(keyStr)
	switch lower {
	case "id":
		if keyStr != "id" || (*seenCanon&mcpCanonID) != 0 {
			return end, mcpFieldOther, true, false
		}
		*seenCanon |= mcpCanonID
		return end, mcpFieldID, true, true
	case "name":
		if keyStr != "name" || (*seenCanon&mcpCanonName) != 0 {
			return end, mcpFieldOther, true, false
		}
		*seenCanon |= mcpCanonName
		return end, mcpFieldName, true, true
	case "method":
		if keyStr != "method" || (*seenCanon&mcpCanonMethod) != 0 {
			return end, mcpFieldOther, true, false
		}
		*seenCanon |= mcpCanonMethod
		return end, mcpFieldMethod, true, true
	case "params":
		if keyStr != "params" || (*seenCanon&mcpCanonParams) != 0 {
			return end, mcpFieldOther, true, false
		}
		*seenCanon |= mcpCanonParams
		return end, mcpFieldParams, true, true
	}
	keyBytes := []byte(keyStr)
	if *seenMap == nil {
		for i := range *seenRawN {
			if bytes.Equal((*seenRaw)[i], keyBytes) {
				return end, mcpFieldOther, true, false
			}
		}
		if *seenRawN < len(*seenRaw) {
			(*seenRaw)[*seenRawN] = keyBytes
			*seenRawN++
		} else {
			m := make(map[string]struct{}, 32)
			for i := range *seenRawN {
				m[string((*seenRaw)[i])] = struct{}{}
			}
			m[keyStr] = struct{}{}
			*seenMap = m
		}
	} else {
		if _, dup := (*seenMap)[keyStr]; dup {
			return end, mcpFieldOther, true, false
		}
		(*seenMap)[keyStr] = struct{}{}
	}
	return end, mcpFieldOther, true, true
}

const (
	mcpMaxJSONDepth      = 10000
	mcpMaxDepthStackWord = (mcpMaxJSONDepth + 63) / 64
)

func skipMCPJSONValueAtDepth(b []byte, pos, baseDepth int) (int, bool) {
	n := len(b)
	if pos >= n {
		return 0, false
	}
	switch b[pos] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return wire.SkipJSONValue(b, pos)
	case 't':
		if pos+4 <= n && b[pos+1] == 'r' && b[pos+2] == 'u' && b[pos+3] == 'e' {
			return pos + 4, true
		}
		return 0, false
	case 'f':
		if pos+5 <= n && b[pos+1] == 'a' && b[pos+2] == 'l' && b[pos+3] == 's' && b[pos+4] == 'e' {
			return pos + 5, true
		}
		return 0, false
	case 'n':
		if pos+4 <= n && b[pos+1] == 'u' && b[pos+2] == 'l' && b[pos+3] == 'l' {
			return pos + 4, true
		}
		return 0, false
	case '{', '[':
	default:
		return 0, false
	}

	var stackArr [16]uint64
	stack := stackArr[:]
	depth := 0

	for {
		if pos >= n {
			return 0, false
		}
		switch b[pos] {
		case '{':
			if baseDepth+depth >= mcpMaxJSONDepth {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			if b[pos] == '}' {
				pos++
			} else {
				word := depth >> 6
				if word >= len(stack) {
					newLen := addBoundedMCPCap(len(stack), len(stack), mcpMaxDepthStackWord)
					if newLen <= word {
						newLen = mcpMaxDepthStackWord
					}
					grown := make([]uint64, newLen)
					copy(grown, stack)
					stack = grown
				}
				stack[word] |= uint64(1) << (uint(depth) & 63)
				depth++

				if b[pos] != '"' {
					return 0, false
				}
				var ok bool
				pos, ok = wire.SkipJSONValue(b, pos)
				if !ok {
					return 0, false
				}
				pos = wire.SkipJSONSpace(b, pos)
				if pos >= n || b[pos] != ':' {
					return 0, false
				}
				pos = wire.SkipJSONSpace(b, pos+1)
				continue
			}
		case '[':
			if baseDepth+depth >= mcpMaxJSONDepth {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, pos+1)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ']' {
				pos++
			} else {
				word := depth >> 6
				if word >= len(stack) {
					newLen := addBoundedMCPCap(len(stack), len(stack), mcpMaxDepthStackWord)
					if newLen <= word {
						newLen = mcpMaxDepthStackWord
					}
					grown := make([]uint64, newLen)
					copy(grown, stack)
					stack = grown
				}
				stack[word] &^= uint64(1) << (uint(depth) & 63)
				depth++
				continue
			}
		case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			var ok bool
			pos, ok = wire.SkipJSONValue(b, pos)
			if !ok {
				return 0, false
			}
		case 't':
			if pos+4 > n || b[pos+1] != 'r' || b[pos+2] != 'u' || b[pos+3] != 'e' {
				return 0, false
			}
			pos += 4
		case 'f':
			if pos+5 > n || b[pos+1] != 'a' || b[pos+2] != 'l' || b[pos+3] != 's' || b[pos+4] != 'e' {
				return 0, false
			}
			pos += 5
		case 'n':
			if pos+4 > n || b[pos+1] != 'u' || b[pos+2] != 'l' || b[pos+3] != 'l' {
				return 0, false
			}
			pos += 4
		default:
			return 0, false
		}

		for {
			if depth == 0 {
				return pos, true
			}
			pos = wire.SkipJSONSpace(b, pos)
			if pos >= n {
				return 0, false
			}
			d := depth - 1
			isObj := (stack[d>>6] & (uint64(1) << (uint(d) & 63))) != 0
			if isObj {
				switch b[pos] {
				case ',':
					pos = wire.SkipJSONSpace(b, pos+1)
					if pos >= n || b[pos] != '"' {
						return 0, false
					}
					var ok bool
					pos, ok = wire.SkipJSONValue(b, pos)
					if !ok {
						return 0, false
					}
					pos = wire.SkipJSONSpace(b, pos)
					if pos >= n || b[pos] != ':' {
						return 0, false
					}
					pos = wire.SkipJSONSpace(b, pos+1)
				case '}':
					pos++
					depth--
					continue
				default:
					return 0, false
				}
			} else {
				switch b[pos] {
				case ',':
					pos = wire.SkipJSONSpace(b, pos+1)
				case ']':
					pos++
					depth--
					continue
				default:
					return 0, false
				}
			}
			break
		}
	}
}

func scanStrictMCPParamsAt(src []byte, pos, baseDepth int) (end int, strictOK bool, hasName bool, nameSpan wire.Span, syntaxOK bool) {
	n := len(src)
	if pos >= n || src[pos] != '{' || baseDepth >= mcpMaxJSONDepth {
		return 0, false, false, wire.Span{}, false
	}
	fieldDepth := baseDepth + 1
	pos = wire.SkipJSONSpace(src, pos+1)
	if pos >= n {
		return 0, false, false, wire.Span{}, false
	}
	if src[pos] == '}' {
		return pos + 1, true, false, wire.Span{}, true
	}

	var (
		seenCanon uint8
		seenRaw   [16][]byte
		seenRawN  int
		seenMap   map[string]struct{}
	)
	strictOK = true
	for {
		var (
			keyEnd    int
			fieldKind uint8
			keySynOK  bool
			keyStrOK  bool
		)
		if strictOK {
			keyEnd, fieldKind, keySynOK, keyStrOK = scanStrictMCPKey(src, pos, &seenCanon, &seenRaw, &seenRawN, &seenMap)
			if !keySynOK {
				return 0, false, false, wire.Span{}, false
			}
			if !keyStrOK {
				strictOK = false
			}
		} else {
			var ok bool
			keyEnd, _, _, ok = wire.ScanJSONStringMeta(src, pos)
			if !ok {
				return 0, false, false, wire.Span{}, false
			}
		}
		pos = wire.SkipJSONSpace(src, keyEnd)
		if pos >= n || src[pos] != ':' {
			return 0, false, false, wire.Span{}, false
		}
		valStart := wire.SkipJSONSpace(src, pos+1)
		valEnd, ok := skipMCPJSONValueAtDepth(src, valStart, fieldDepth)
		if !ok {
			return 0, false, false, wire.Span{}, false
		}
		if strictOK && fieldKind == mcpFieldName {
			hasName = true
			nameSpan = wire.Span{Start: valStart, End: valEnd}
		}
		pos = wire.SkipJSONSpace(src, valEnd)
		if pos >= n {
			return 0, false, false, wire.Span{}, false
		}
		if src[pos] == ',' {
			pos = wire.SkipJSONSpace(src, pos+1)
			if pos >= n {
				return 0, false, false, wire.Span{}, false
			}
			continue
		}
		if src[pos] == '}' {
			return pos + 1, strictOK, hasName, nameSpan, true
		}
		return 0, false, false, wire.Span{}, false
	}
}

func inspectStrictMCPObjAt(src []byte, pos, baseDepth int, disabled []string) (nextPos int, blocked bool, blockedID json.RawMessage, isToolsList bool, invalid bool) {
	n := len(src)
	if pos >= n || src[pos] != '{' || baseDepth >= mcpMaxJSONDepth {
		return 0, false, nil, false, true
	}
	fieldDepth := baseDepth + 1
	pos = wire.SkipJSONSpace(src, pos+1)
	if pos >= n {
		return 0, false, nil, false, true
	}
	if src[pos] == '}' {
		return pos + 1, false, nil, false, false
	}

	var (
		seenCanon      uint8
		seenRaw        [16][]byte
		seenRawN       int
		seenMap        map[string]struct{}
		hasMethod      bool
		methodSpan     wire.Span
		hasID          bool
		idSpan         wire.Span
		hasParams      bool
		paramsIsObj    bool
		paramsStrictOK bool
		paramsHasName  bool
		paramsNameSpan wire.Span
	)

	for {
		keyEnd, fieldKind, keySynOK, keyStrOK := scanStrictMCPKey(src, pos, &seenCanon, &seenRaw, &seenRawN, &seenMap)
		if !keySynOK || !keyStrOK {
			return 0, false, nil, false, true
		}
		pos = wire.SkipJSONSpace(src, keyEnd)
		if pos >= n || src[pos] != ':' {
			return 0, false, nil, false, true
		}
		valStart := wire.SkipJSONSpace(src, pos+1)
		var valEnd int
		if fieldKind == mcpFieldParams {
			hasParams = true
			if valStart < n && src[valStart] == '{' {
				var pSyntaxOK bool
				valEnd, paramsStrictOK, paramsHasName, paramsNameSpan, pSyntaxOK = scanStrictMCPParamsAt(src, valStart, fieldDepth)
				if !pSyntaxOK {
					return 0, false, nil, false, true
				}
				paramsIsObj = true
			} else {
				var ok bool
				valEnd, ok = skipMCPJSONValueAtDepth(src, valStart, fieldDepth)
				if !ok {
					return 0, false, nil, false, true
				}
			}
		} else {
			var ok bool
			valEnd, ok = skipMCPJSONValueAtDepth(src, valStart, fieldDepth)
			if !ok {
				return 0, false, nil, false, true
			}
			switch fieldKind {
			case mcpFieldMethod:
				hasMethod = true
				methodSpan = wire.Span{Start: valStart, End: valEnd}
			case mcpFieldID:
				hasID = true
				idSpan = wire.Span{Start: valStart, End: valEnd}
			}
		}
		pos = wire.SkipJSONSpace(src, valEnd)
		if pos >= n {
			return 0, false, nil, false, true
		}
		if src[pos] == ',' {
			pos = wire.SkipJSONSpace(src, pos+1)
			if pos >= n {
				return 0, false, nil, false, true
			}
			continue
		}
		if src[pos] == '}' {
			nextPos = pos + 1
			break
		}
		return 0, false, nil, false, true
	}

	method := mcpMethodOther
	if hasMethod {
		var ok bool
		method, ok = classifyMCPJSONMethod(src[methodSpan.Start:methodSpan.End])
		if !ok {
			return nextPos, false, nil, false, true
		}
	}
	switch method {
	case mcpMethodToolsList:
		return nextPos, false, nil, true, false
	case mcpMethodToolsCall:
		if !hasParams || !paramsIsObj || !paramsStrictOK || !paramsHasName {
			return nextPos, false, nil, false, true
		}
		isBlocked, nameValid := checkMCPToolNameDisabled(src[paramsNameSpan.Start:paramsNameSpan.End], disabled)
		if !nameValid {
			return nextPos, false, nil, false, true
		}
		if isBlocked {
			var idRaw json.RawMessage
			if hasID {
				idRaw = json.RawMessage(src[idSpan.Start:idSpan.End])
			}
			return nextPos, true, idRaw, false, false
		}
	}
	return nextPos, false, nil, false, false
}

func inspectMCPRequestBody(body []byte, disabled []string) (blocked bool, blockedID json.RawMessage, isToolsList bool, invalid bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false, nil, false, false
	}
	if trimmed[0] == '[' {
		n := len(trimmed)
		pos := wire.SkipJSONSpace(trimmed, 1)
		if pos >= n {
			return false, nil, false, true
		}
		if trimmed[pos] == ']' {
			if wire.SkipJSONSpace(trimmed, pos+1) != n {
				return false, nil, false, true
			}
			return false, nil, false, false
		}
		for {
			nextPos, b, id, list, inv := inspectStrictMCPObjAt(trimmed, pos, 1, disabled)
			if inv {
				return false, nil, false, true
			}
			if b {
				return true, id, false, false
			}
			if list {
				isToolsList = true
			}
			pos = wire.SkipJSONSpace(trimmed, nextPos)
			if pos >= n {
				return false, nil, false, true
			}
			if trimmed[pos] == ',' {
				pos = wire.SkipJSONSpace(trimmed, pos+1)
				if pos >= n {
					return false, nil, false, true
				}
				continue
			}
			if trimmed[pos] == ']' {
				if wire.SkipJSONSpace(trimmed, pos+1) != n {
					return false, nil, false, true
				}
				return false, nil, isToolsList, false
			}
			return false, nil, false, true
		}
	}
	nextPos, b, id, list, inv := inspectStrictMCPObjAt(trimmed, 0, 0, disabled)
	if inv || wire.SkipJSONSpace(trimmed, nextPos) != len(trimmed) {
		return false, nil, false, true
	}
	return b, id, list, false
}

type mcpToolsSplicePlan struct {
	toolsStart int
	toolsEnd   int
	kept       []wire.Span
	changed    bool
	useSlow    bool
}

func isMCPToolObjectDisabled(toolRaw []byte, matcher *mcpDisabledToolMatcher) bool {
	if len(toolRaw) == 0 || toolRaw[0] != '{' {
		return false
	}
	var (
		nameCount int
		nameSpan  wire.Span
	)
	visitedOK := wire.VisitObjectFields(toolRaw, func(f wire.TopLevelField) bool {
		if !f.HasEscape && !f.HasNonASCII {
			key := toolRaw[f.KeyStart+1 : f.KeyEnd-1]
			if len(key) == 4 && wire.EqualFoldASCIIBytes(key, "name") {
				nameCount++
				nameSpan = wire.Span{Start: f.ValStart, End: f.ValEnd}
			}
			return true
		}
		if f.KeyEqualFold(toolRaw, "name") {
			nameCount++
			nameSpan = wire.Span{Start: f.ValStart, End: f.ValEnd}
		}
		return true
	})
	if !visitedOK || nameCount == 0 {
		return false
	}
	if nameCount > 1 {
		var meta struct {
			Name string `json:"name"`
		}
		return json.Unmarshal(toolRaw, &meta) == nil && matcher.matchString(meta.Name)
	}
	val := toolRaw[nameSpan.Start:nameSpan.End]
	if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
		return false
	}
	inner := val[1 : len(val)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return matcher.matchBytes(inner)
	}
	var name string
	if json.Unmarshal(val, &name) != nil {
		return false
	}
	return matcher.matchString(name)
}

func planMCPToolsListSplice(raw []byte, matcher *mcpDisabledToolMatcher, keptBuf []wire.Span) mcpToolsSplicePlan {
	var (
		resCount int
		resStart int
		resEnd   int
		useSlow  bool
	)
	rootOK := wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
		if !f.HasEscape {
			if string(raw[f.KeyStart+1:f.KeyEnd-1]) == "result" {
				resCount++
				resStart = f.ValStart
				resEnd = f.ValEnd
			}
			return true
		}
		if f.KeyEquals(raw, "result") {
			useSlow = true
		}
		return true
	})
	if !rootOK {
		return mcpToolsSplicePlan{}
	}
	if useSlow || resCount > 1 {
		return mcpToolsSplicePlan{useSlow: true}
	}
	if resCount == 0 {
		return mcpToolsSplicePlan{}
	}

	resBytes := raw[resStart:resEnd]
	var (
		toolsCount int
		toolsStart int
		toolsEnd   int
	)
	resOK := wire.VisitObjectFields(resBytes, func(f wire.TopLevelField) bool {
		if !f.HasEscape {
			if string(resBytes[f.KeyStart+1:f.KeyEnd-1]) == "tools" {
				toolsCount++
				toolsStart = resStart + f.ValStart
				toolsEnd = resStart + f.ValEnd
			}
			return true
		}
		if f.KeyEquals(resBytes, "tools") {
			useSlow = true
		}
		return true
	})
	if !resOK {
		return mcpToolsSplicePlan{}
	}
	if useSlow || toolsCount > 1 {
		return mcpToolsSplicePlan{useSlow: true}
	}
	if toolsCount == 0 || toolsStart >= toolsEnd || raw[toolsStart] != '[' {
		return mcpToolsSplicePlan{}
	}

	toolsBytes := raw[toolsStart:toolsEnd]
	kept := keptBuf[:0]
	changed := false
	arrOK := wire.VisitArraySpans(toolsBytes, func(elStart, elEnd int) bool {
		if isMCPToolObjectDisabled(toolsBytes[elStart:elEnd], matcher) {
			changed = true
			return true
		}
		kept = append(kept, wire.Span{Start: elStart, End: elEnd})
		return true
	})
	if !arrOK || !changed {
		return mcpToolsSplicePlan{}
	}
	return mcpToolsSplicePlan{
		toolsStart: toolsStart,
		toolsEnd:   toolsEnd,
		kept:       kept,
		changed:    true,
	}
}

func appendSplicedMCPToolsListObject(dst, raw []byte, plan mcpToolsSplicePlan) []byte {
	toolsBytes := raw[plan.toolsStart:plan.toolsEnd]
	dst = append(dst, raw[:plan.toolsStart]...)
	dst = append(dst, '[')
	for i, sp := range plan.kept {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, toolsBytes[sp.Start:sp.End]...)
	}
	dst = append(dst, ']')
	dst = append(dst, raw[plan.toolsEnd:]...)
	return dst
}

func splicedMCPToolsListLen(raw []byte, plan mcpToolsSplicePlan) int {
	limit := len(raw)
	n := addBoundedMCPCap(plan.toolsStart, 2, limit)
	n = addBoundedMCPCap(n, len(raw)-plan.toolsEnd, limit)
	for i, sp := range plan.kept {
		if i > 0 {
			n = addBoundedMCPCap(n, 1, limit)
		}
		n = addBoundedMCPCap(n, sp.End-sp.Start, limit)
	}
	return n
}

func filterMCPToolsListObjectSlow(raw []byte, matcher *mcpDisabledToolMatcher) ([]byte, bool) {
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
		if json.Unmarshal(tRaw, &meta) == nil && matcher.matchString(meta.Name) {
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

func compactIfMultilineJSON(raw []byte) []byte {
	if bytes.IndexByte(raw, '\n') < 0 && bytes.IndexByte(raw, '\r') < 0 {
		return raw
	}
	var buf bytes.Buffer
	buf.Grow(len(raw))
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return buf.Bytes()
}

func filterMCPToolsListObjectWithMatcher(raw []byte, matcher *mcpDisabledToolMatcher) ([]byte, bool) {
	if len(matcher.list) == 0 || len(bytes.TrimSpace(raw)) == 0 {
		return raw, false
	}
	var keptStack [256]wire.Span
	plan := planMCPToolsListSplice(raw, matcher, keptStack[:0])
	if plan.useSlow {
		return filterMCPToolsListObjectSlow(raw, matcher)
	}
	if !plan.changed {
		return raw, false
	}
	outCap := splicedMCPToolsListLen(raw, plan)
	out := make([]byte, 0, outCap)
	out = appendSplicedMCPToolsListObject(out, raw, plan)
	return compactIfMultilineJSON(out), true
}

func filterMCPToolsListJSON(body []byte, disabled []string) ([]byte, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || len(disabled) == 0 {
		return body, false
	}
	matcher := newMCPDisabledToolMatcher(disabled)
	if trimmed[0] == '[' {
		var elemStack [16]wire.Span
		elems := elemStack[:0]
		arrOK := wire.VisitArraySpans(trimmed, func(start, end int) bool {
			elems = append(elems, wire.Span{Start: start, End: end})
			return true
		})
		if !arrOK || len(elems) == 0 {
			return body, false
		}
		var keptStack [256]wire.Span
		var out []byte
		anyChanged := false
		for i, sp := range elems {
			item := trimmed[sp.Start:sp.End]
			plan := planMCPToolsListSplice(item, &matcher, keptStack[:0])
			var slowOut []byte
			itemChanged := plan.changed
			if plan.useSlow {
				slowOut, itemChanged = filterMCPToolsListObjectSlow(item, &matcher)
			}
			if !itemChanged {
				if anyChanged {
					out = append(out, ',')
					out = append(out, item...)
				}
				continue
			}
			if !anyChanged {
				anyChanged = true
				out = make([]byte, 0, len(trimmed))
				out = append(out, '[')
				for j := range i {
					if j > 0 {
						out = append(out, ',')
					}
					prev := elems[j]
					out = append(out, trimmed[prev.Start:prev.End]...)
				}
			}
			if i > 0 {
				out = append(out, ',')
			}
			if plan.useSlow {
				out = append(out, slowOut...)
			} else {
				out = appendSplicedMCPToolsListObject(out, item, plan)
			}
		}
		if !anyChanged {
			return body, false
		}
		out = append(out, ']')
		return compactIfMultilineJSON(out), true
	}
	return filterMCPToolsListObjectWithMatcher(trimmed, &matcher)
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
				filtered = compactIfMultilineJSON(filtered)
				f.filteredBuf = f.filteredBuf[:0]
				f.appendEventMetaToFiltered()
				appendSSEDataPayload(&f.filteredBuf, filtered)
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

func appendSSEDataPayload(dst *[]byte, payload []byte) {
	if bytes.IndexByte(payload, '\n') < 0 && bytes.IndexByte(payload, '\r') < 0 {
		*dst = append(*dst, "data: "...)
		*dst = append(*dst, payload...)
		*dst = append(*dst, '\n')
		return
	}
	rem := payload
	for {
		idx := indexCRLF(rem)
		if idx < 0 {
			*dst = append(*dst, "data: "...)
			*dst = append(*dst, rem...)
			*dst = append(*dst, '\n')
			return
		}
		*dst = append(*dst, "data: "...)
		*dst = append(*dst, rem[:idx]...)
		*dst = append(*dst, '\n')
		end := idx + 1
		if rem[idx] == '\r' && end < len(rem) && rem[end] == '\n' {
			end++
		}
		rem = rem[end:]
	}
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
