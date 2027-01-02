package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var mantleWrongRouteRE = regexp.MustCompile(`(?i)(?:isn't|is not|not) supported on this route`)

type mantleRouteCache struct {
	mu      sync.Mutex
	flipped map[string]bool
}

func (c *mantleRouteCache) isFlipped(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flipped[key]
}

func (c *mantleRouteCache) setFlipped(key string, v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flipped == nil {
		c.flipped = make(map[string]bool)
	}
	if !v {
		delete(c.flipped, key)
		return
	}
	if len(c.flipped) >= 512 {
		clear(c.flipped)
	}
	c.flipped[key] = true
}

func isMantleHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return strings.HasPrefix(h, "bedrock-mantle.") && strings.HasSuffix(h, ".api.aws")
}

func isBedrockMantle(up modelgateway.Upstream) bool {
	if up.CloudConfig.AWSAPIMode == domain.AWSAPIModeMantle {
		return true
	}
	return up.BaseURL != nil && isMantleHost(up.BaseURL.Hostname())
}

func bedrockClosedGPT(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(m, "openai.gpt-") && !strings.Contains(m, "gpt-oss")
}

func mantleUsesOpenAIPrefix(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return bedrockClosedGPT(m) || strings.HasPrefix(m, "xai.")
}

func mantleAPIPrefix(model string, flipped bool) string {
	if mantleUsesOpenAIPrefix(model) != flipped {
		return "/openai/v1"
	}
	return "/v1"
}

func (p *Plugin) sendBedrockMantle(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	region := strings.TrimSpace(up.CloudConfig.AWSRegion)
	if region == "" {
		region = "us-east-1"
	}
	var base url.URL
	if up.BaseURL != nil {
		base = *up.BaseURL
	} else {
		base = url.URL{Scheme: "https", Host: "bedrock-mantle." + region + ".api.aws"}
	}
	base.RawPath, base.Fragment, base.User = "", "", nil
	rootPrefix := strings.TrimRight(base.Path, "/")
	for _, suf := range []string{"/openai/v1", "/anthropic/v1", "/anthropic", "/v1"} {
		if strings.HasSuffix(rootPrefix, suf) {
			rootPrefix = strings.TrimSuffix(rootPrefix, suf)
			break
		}
	}
	cleanRest := strings.Trim(rest, "/")

	if method == http.MethodGet && strings.HasSuffix(cleanRest, "models") {
		target := base
		target.Path = rootPrefix + "/v1/models"
		target.RawQuery = query
		return p.doBedrockHTTP(ctx, http.MethodGet, &target, region, "bedrock-mantle", up, in, extra, nil, "application/json")
	}

	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}

	if up.Protocol == wire.Anthropic {
		target := base
		sub := strings.TrimPrefix(cleanRest, "v1/")
		if sub == "" {
			sub = "messages"
		}
		target.Path = rootPrefix + "/anthropic/v1/" + sub
		target.RawQuery = query
		sendBody := stripMantleAnthropicFields(body)
		return p.doBedrockHTTP(ctx, http.MethodPost, &target, region, "bedrock-mantle", up, in, extra, sendBody, accept)
	}

	if up.Protocol != wire.Chat && up.Protocol != wire.Responses {
		return nil, modelgateway.ErrUnsupported
	}

	sub := strings.TrimPrefix(cleanRest, "v1/")
	if sub == "" {
		if up.Protocol == wire.Responses {
			sub = "responses"
		} else {
			sub = "chat/completions"
		}
	}
	sendBody := body
	if up.Protocol == wire.Chat {
		sendBody = rewriteMantleChatMaxTokens(body)
	}
	modelID := strings.TrimSpace(up.Model)
	if modelID == "" {
		modelID = extractJSONStringField(sendBody, "model")
	}

	cacheKey := strings.ToLower(base.Host) + "\x00" + modelID + "\x00" + string(up.Protocol)
	flipped := modelID != "" && p.mantleRoutes.isFlipped(cacheKey)

	buildTarget := func(isFlipped bool) *url.URL {
		t := base
		t.Path = rootPrefix + mantleAPIPrefix(modelID, isFlipped) + "/" + sub
		t.RawQuery = query
		return &t
	}

	res, err := p.doBedrockHTTP(ctx, http.MethodPost, buildTarget(flipped), region, "bedrock-mantle", up, in, extra, sendBody, accept)
	if err != nil {
		return nil, err
	}
	if modelID == "" || res.StatusCode < http.StatusBadRequest || res.StatusCode >= http.StatusInternalServerError {
		return res, nil
	}
	firstBody, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
	_ = res.Body.Close()
	if !mantleWrongRouteRE.Match(firstBody) {
		res.Body = io.NopCloser(bytes.NewReader(firstBody))
		return res, nil
	}
	altFlipped := !flipped
	again, err := p.doBedrockHTTP(ctx, http.MethodPost, buildTarget(altFlipped), region, "bedrock-mantle", up, in, extra, sendBody, accept)
	if err != nil {
		res.Body = io.NopCloser(bytes.NewReader(firstBody))
		return res, nil
	}
	if again.StatusCode < http.StatusBadRequest {
		clear(firstBody)
		p.mantleRoutes.setFlipped(cacheKey, altFlipped)
		return again, nil
	}
	altBody, _ := io.ReadAll(io.LimitReader(again.Body, maxErrorBody))
	_ = again.Body.Close()
	if !mantleWrongRouteRE.Match(altBody) {
		clear(firstBody)
		p.mantleRoutes.setFlipped(cacheKey, altFlipped)
		again.Body = io.NopCloser(bytes.NewReader(altBody))
		return again, nil
	}
	clear(altBody)
	res.Body = io.NopCloser(bytes.NewReader(firstBody))
	return res, nil
}

func stripMantleAnthropicFields(body []byte) []byte {
	var fieldBuf [16]wire.TopLevelField
	nFields := 0
	var overflowFields []wire.TopLevelField
	hasMeta := false
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if nFields < len(fieldBuf) {
			fieldBuf[nFields] = f
			nFields++
		} else {
			if overflowFields == nil {
				overflowFields = make([]wire.TopLevelField, nFields, 32)
				copy(overflowFields, fieldBuf[:nFields])
			}
			overflowFields = append(overflowFields, f)
		}
		if !hasMeta && f.KeyEquals(body, "metadata") {
			hasMeta = true
		}
		return true
	})
	if !ok || !hasMeta {
		return body
	}
	fields := overflowFields
	if fields == nil {
		fields = make([]wire.TopLevelField, nFields)
		copy(fields, fieldBuf[:nFields])
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "metadata"})
}

func rewriteMantleChatMaxTokens(body []byte) []byte {
	var fieldBuf [16]wire.TopLevelField
	nFields := 0
	var overflowFields []wire.TopLevelField
	var maxRaw []byte
	hasComp := false
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if nFields < len(fieldBuf) {
			fieldBuf[nFields] = f
			nFields++
		} else {
			if overflowFields == nil {
				overflowFields = make([]wire.TopLevelField, nFields, 32)
				copy(overflowFields, fieldBuf[:nFields])
			}
			overflowFields = append(overflowFields, f)
		}
		if f.KeyEquals(body, "max_tokens") {
			maxRaw = f.ValRaw(body)
		} else if f.KeyEquals(body, "max_completion_tokens") {
			hasComp = true
		}
		return true
	})
	if !ok || maxRaw == nil {
		return body
	}
	fields := overflowFields
	if fields == nil {
		fields = make([]wire.TopLevelField, nFields)
		copy(fields, fieldBuf[:nFields])
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	if hasComp {
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "max_tokens"})
	}
	return obj.Splice(
		wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "max_tokens"},
		wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "max_completion_tokens", RawValue: maxRaw},
	)
}

func decodeTrimmedJSONString(raw []byte) string {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return ""
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return strings.TrimSpace(string(inner))
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func extractJSONStringField(body []byte, key string) string {
	var raw []byte
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if f.KeyEquals(body, key) {
			raw = f.ValRaw(body)
		}
		return true
	})
	if !ok || raw == nil {
		return ""
	}
	return decodeTrimmedJSONString(raw)
}

func (p *Plugin) sendBedrockConverse(ctx context.Context, up modelgateway.Upstream, query string,
	extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if up.Protocol != wire.Chat {
		return nil, modelgateway.ErrUnsupported
	}
	region := strings.TrimSpace(up.CloudConfig.AWSRegion)
	if region == "" {
		region = "us-east-1"
	}
	modelID := strings.TrimSpace(up.Model)
	if modelID == "" {
		modelID = extractJSONStringField(body, "model")
	}
	if modelID == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	converseBody, err := transformChatToBedrockConverse(body)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}

	var base url.URL
	if up.BaseURL != nil {
		base = *up.BaseURL
	} else {
		base = url.URL{Scheme: "https", Host: "bedrock-runtime." + region + ".amazonaws.com"}
	}
	action := "converse"
	accept := "application/json"
	if stream {
		action = "converse-stream"
		accept = "application/vnd.amazon.eventstream"
	}
	prefixPath := strings.TrimRight(base.Path, "/")
	prefixEscaped := strings.TrimRight(base.EscapedPath(), "/")
	base.Path = prefixPath + "/model/" + modelID + "/" + action
	base.RawPath = prefixEscaped + "/model/" + url.PathEscape(modelID) + "/" + action
	base.RawQuery = query
	base.Fragment, base.User = "", nil

	res, err := p.doBedrockHTTP(ctx, http.MethodPost, &base, region, "bedrock", up, nil, extra, converseBody, accept)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= http.StatusBadRequest {
		return res, nil
	}
	if stream {
		res.Body = newBedrockConverseSSEReader(res.Body, modelID)
		res.Header.Set("Content-Type", "text/event-stream")
		return res, nil
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxModelsBody))
	_ = res.Body.Close()
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamStream, res.StatusCode, nil)
	}
	adapted, err := transformBedrockConverseToChat(raw, modelID)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, res.StatusCode, nil)
	}
	res.Body = io.NopCloser(bytes.NewReader(adapted))
	res.ContentLength = int64(len(adapted))
	res.Header.Set("Content-Type", "application/json")
	return res, nil
}

const bedrockMaxFastDepth = 64

var (
	emptyJSONObjectRaw   = json.RawMessage(`{}`)
	defaultToolSchemaRaw = json.RawMessage(`{"properties":{},"type":"object"}`)
	jsonNullBytes        = []byte("null")
)

func isBedrockSafeFloat64JSONNumber(num []byte) bool {
	if len(num) == 0 {
		return false
	}
	digits := num
	neg := false
	if digits[0] == '-' {
		neg = true
		digits = digits[1:]
		if len(digits) == 0 {
			return false
		}
	}
	hasDot := false
	for _, c := range digits {
		if c == 'e' || c == 'E' {
			return false
		}
		if c == '.' {
			hasDot = true
		}
	}
	if !hasDot {
		if neg && len(digits) == 1 && digits[0] == '0' {
			return false
		}
		return len(digits) <= 15
	}
	if len(digits) > 15 {
		return false
	}
	f, err := strconv.ParseFloat(string(num), 64)
	return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func bedrockHasDuplicateKeySpans(b []byte, spans []wire.Span) bool {
	m := len(spans)
	if m <= 1 {
		return false
	}
	if m <= 32 {
		for i := range m {
			ki := b[spans[i].Start:spans[i].End]
			for j := i + 1; j < m; j++ {
				if bytes.Equal(ki, b[spans[j].Start:spans[j].End]) {
					return true
				}
			}
		}
		return false
	}
	seen := make(map[string]struct{}, m)
	for _, sp := range spans {
		k := string(b[sp.Start:sp.End])
		if _, dup := seen[k]; dup {
			return true
		}
		seen[k] = struct{}{}
	}
	return false
}

func scanBedrockSafeJSONValue(b []byte, pos int, depth int, keys []wire.Span) (int, bool) {
	n := len(b)
	if depth > bedrockMaxFastDepth || pos >= n {
		return 0, false
	}
	switch b[pos] {
	case '{':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == '}' {
			return pos + 1, true
		}
		keyBase := len(keys)
		for {
			keyStart := pos
			keyEnd, hasEsc, _, ok := wire.ScanJSONStringMeta(b, pos)
			if !ok || hasEsc {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, keyEnd)
			if pos >= n || b[pos] != ':' {
				return 0, false
			}
			valStart := wire.SkipJSONSpace(b, pos+1)
			if valStart >= n {
				return 0, false
			}
			keys = append(keys, wire.Span{Start: keyStart + 1, End: keyEnd - 1})
			valEnd, ok := scanBedrockSafeJSONValue(b, valStart, depth+1, keys)
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, valEnd)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return 0, false
				}
				continue
			}
			if b[pos] == '}' {
				if bedrockHasDuplicateKeySpans(b, keys[keyBase:]) {
					return 0, false
				}
				return pos + 1, true
			}
			return 0, false
		}
	case '[':
		pos = wire.SkipJSONSpace(b, pos+1)
		if pos >= n {
			return 0, false
		}
		if b[pos] == ']' {
			return pos + 1, true
		}
		for {
			next, ok := scanBedrockSafeJSONValue(b, pos, depth+1, keys)
			if !ok {
				return 0, false
			}
			pos = wire.SkipJSONSpace(b, next)
			if pos >= n {
				return 0, false
			}
			if b[pos] == ',' {
				pos = wire.SkipJSONSpace(b, pos+1)
				if pos >= n {
					return 0, false
				}
				continue
			}
			if b[pos] == ']' {
				return pos + 1, true
			}
			return 0, false
		}
	case '"':
		end, _, _, ok := wire.ScanJSONStringMeta(b, pos)
		return end, ok
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		end, ok := wire.SkipJSONValue(b, pos)
		if !ok || !isBedrockSafeFloat64JSONNumber(b[pos:end]) {
			return 0, false
		}
		return end, true
	default:
		return wire.SkipJSONValue(b, pos)
	}
}

func isBedrockRawJSONSafe(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var keyBacking [64]wire.Span
	end, ok := scanBedrockSafeJSONValue(raw, 0, 0, keyBacking[:0])
	return ok && end == len(raw)
}

type converseRequest struct {
	Messages        []converseMessage `json:"messages"`
	System          []map[string]any  `json:"system,omitempty"`
	InferenceConfig map[string]any    `json:"inferenceConfig,omitempty"`
	ToolConfig      map[string]any    `json:"toolConfig,omitempty"`
}

type converseMessage struct {
	Role    string           `json:"role"`
	Content []map[string]any `json:"content"`
}

func transformChatToBedrockConverse(body []byte) ([]byte, error) {
	var in struct {
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
		MaxTokens           *int64          `json:"max_tokens"`
		MaxCompletionTokens *int64          `json:"max_completion_tokens"`
		Temperature         *float64        `json:"temperature"`
		TopP                *float64        `json:"top_p"`
		Stop                json.RawMessage `json:"stop"`
		Tools               []struct {
			Type     string `json:"type"`
			Function struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				Parameters  json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}

	var out converseRequest
	appendMsg := func(role string, blocks []map[string]any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == role {
			out.Messages[n-1].Content = append(out.Messages[n-1].Content, blocks...)
			return
		}
		out.Messages = append(out.Messages, converseMessage{Role: role, Content: blocks})
	}

	for _, m := range in.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "system", "developer":
			if txt := extractChatTextContent(m.Content); txt != "" {
				out.System = append(out.System, map[string]any{"text": txt})
			}
		case "tool":
			txt := extractChatTextContent(m.Content)
			if txt == "" {
				txt = "{}"
			}
			appendMsg("user", []map[string]any{{
				"toolResult": map[string]any{
					"toolUseId": m.ToolCallID,
					"content":   []map[string]any{{"text": txt}},
				},
			}})
		case "assistant":
			blocks := chatContentToConverseBlocks(m.Content)
			for _, tc := range m.ToolCalls {
				var input any = emptyJSONObjectRaw
				if trimmed := strings.TrimSpace(tc.Function.Arguments); len(trimmed) > 0 && trimmed[0] == '{' {
					raw := []byte(trimmed)
					if isBedrockRawJSONSafe(raw) {
						input = json.RawMessage(raw)
					} else {
						var parsed any
						if json.Unmarshal(raw, &parsed) == nil {
							if obj, ok := parsed.(map[string]any); ok {
								input = obj
							}
						}
					}
				}
				blocks = append(blocks, map[string]any{
					"toolUse": map[string]any{
						"toolUseId": tc.ID,
						"name":      tc.Function.Name,
						"input":     input,
					},
				})
			}
			appendMsg("assistant", blocks)
		default:
			blocks := chatContentToConverseBlocks(m.Content)
			if len(blocks) == 0 {
				blocks = []map[string]any{{"text": " "}}
			}
			appendMsg("user", blocks)
		}
	}

	inf := map[string]any{}
	if in.MaxCompletionTokens != nil && *in.MaxCompletionTokens > 0 {
		inf["maxTokens"] = *in.MaxCompletionTokens
	} else if in.MaxTokens != nil && *in.MaxTokens > 0 {
		inf["maxTokens"] = *in.MaxTokens
	}
	if in.Temperature != nil {
		inf["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		inf["topP"] = *in.TopP
	}
	if stopRaw := bytes.TrimSpace(in.Stop); len(stopRaw) > 0 && !bytes.Equal(stopRaw, jsonNullBytes) {
		switch stopRaw[0] {
		case '"':
			var single string
			if json.Unmarshal(stopRaw, &single) == nil && single != "" {
				inf["stopSequences"] = []string{single}
			}
		case '[':
			var list []string
			if json.Unmarshal(stopRaw, &list) == nil && len(list) > 0 {
				inf["stopSequences"] = list
			}
		}
	}
	if len(inf) > 0 {
		out.InferenceConfig = inf
	}

	if len(in.Tools) > 0 {
		tools := make([]map[string]any, 0, len(in.Tools))
		for _, t := range in.Tools {
			if t.Function.Name == "" {
				continue
			}
			var schema any = defaultToolSchemaRaw
			if raw := bytes.TrimSpace(t.Function.Parameters); len(raw) > 0 && !bytes.Equal(raw, jsonNullBytes) {
				if isBedrockRawJSONSafe(raw) {
					schema = json.RawMessage(raw)
				} else {
					var parsed any
					if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
						schema = parsed
					}
				}
			}
			spec := map[string]any{
				"name":        t.Function.Name,
				"inputSchema": map[string]any{"json": schema},
			}
			if t.Function.Description != "" {
				spec["description"] = t.Function.Description
			}
			tools = append(tools, map[string]any{"toolSpec": spec})
		}
		if len(tools) > 0 {
			tc := map[string]any{"tools": tools}
			if choice := mapConverseToolChoice(in.ToolChoice); choice != nil {
				tc["toolChoice"] = choice
			}
			out.ToolConfig = tc
		}
	}

	return json.Marshal(out)
}

func extractChatTextContent(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, jsonNullBytes) {
		return ""
	}
	if b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			return s
		}
		return ""
	}
	if b[0] != '[' {
		return ""
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(b, &parts) == nil {
		var sb strings.Builder
		for _, part := range parts {
			if part.Text != "" {
				sb.WriteString(part.Text)
			}
		}
		return sb.String()
	}
	return ""
}

func chatContentToConverseBlocks(raw json.RawMessage) []map[string]any {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, jsonNullBytes) {
		return nil
	}
	if b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			if s == "" {
				return nil
			}
			return []map[string]any{{"text": s}}
		}
		return nil
	}
	if b[0] != '[' {
		return nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(b, &parts) != nil {
		return nil
	}
	var blocks []map[string]any
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				blocks = append(blocks, map[string]any{"text": part.Text})
			}
		case "image_url":
			if part.ImageURL != nil && strings.HasPrefix(part.ImageURL.URL, "data:") {
				if format, dataB64, ok := parseDataURIImage(part.ImageURL.URL); ok {
					blocks = append(blocks, map[string]any{
						"image": map[string]any{
							"format": format,
							"source": map[string]any{"bytes": dataB64},
						},
					})
				}
			}
		}
	}
	return blocks
}

func parseDataURIImage(uri string) (format, b64 string, ok bool) {
	rest, found := strings.CutPrefix(uri, "data:")
	if !found {
		return "", "", false
	}
	meta, payload, found := strings.Cut(rest, ",")
	if !found || !strings.HasSuffix(strings.ToLower(meta), ";base64") {
		return "", "", false
	}
	mime := strings.ToLower(strings.TrimSuffix(meta, ";base64"))
	switch mime {
	case "image/png":
		return "png", payload, true
	case "image/jpeg", "image/jpg":
		return "jpeg", payload, true
	case "image/gif":
		return "gif", payload, true
	case "image/webp":
		return "webp", payload, true
	default:
		return "", "", false
	}
}

func mapConverseToolChoice(raw json.RawMessage) map[string]any {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, jsonNullBytes) {
		return nil
	}
	if b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			switch s {
			case "auto":
				return map[string]any{"auto": map[string]any{}}
			case "required":
				return map[string]any{"any": map[string]any{}}
			}
		}
		return nil
	}
	if b[0] == '{' {
		var obj struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if json.Unmarshal(b, &obj) == nil && obj.Function.Name != "" {
			return map[string]any{"tool": map[string]any{"name": obj.Function.Name}}
		}
	}
	return nil
}

func mapConverseStopReason(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens":
		return "length"
	case "content_filtered", "guardrail_intervened":
		return "content_filter"
	default:
		return "stop"
	}
}

func transformBedrockConverseToChat(raw []byte, modelID string) ([]byte, error) {
	var resp struct {
		Output struct {
			Message struct {
				Role    string `json:"role"`
				Content []struct {
					Text             string `json:"text"`
					ReasoningContent *struct {
						ReasoningText *struct {
							Text string `json:"text"`
						} `json:"reasoningText"`
					} `json:"reasoningContent"`
					ToolUse *struct {
						ToolUseID string          `json:"toolUseId"`
						Name      string          `json:"name"`
						Input     json.RawMessage `json:"input"`
					} `json:"toolUse"`
				} `json:"content"`
			} `json:"message"`
		} `json:"output"`
		StopReason string `json:"stopReason"`
		Usage      struct {
			InputTokens           int64 `json:"inputTokens"`
			OutputTokens          int64 `json:"outputTokens"`
			TotalTokens           int64 `json:"totalTokens"`
			CacheReadInputTokens  int64 `json:"cacheReadInputTokens"`
			CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	var textBuf, reasonBuf strings.Builder
	var toolCalls []map[string]any
	for _, blk := range resp.Output.Message.Content {
		if blk.Text != "" {
			textBuf.WriteString(blk.Text)
		}
		if blk.ReasoningContent != nil && blk.ReasoningContent.ReasoningText != nil {
			reasonBuf.WriteString(blk.ReasoningContent.ReasoningText.Text)
		}
		if blk.ToolUse != nil {
			args := "{}"
			if len(blk.ToolUse.Input) > 0 {
				args = string(blk.ToolUse.Input)
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   blk.ToolUse.ToolUseID,
				"type": "function",
				"function": map[string]any{
					"name":      blk.ToolUse.Name,
					"arguments": args,
				},
			})
		}
	}

	msg := map[string]any{
		"role":    "assistant",
		"content": textBuf.String(),
	}
	if reasonBuf.Len() > 0 {
		msg["reasoning_content"] = reasonBuf.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}

	promptTokens := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens
	usage := map[string]any{
		"prompt_tokens":     promptTokens,
		"completion_tokens": resp.Usage.OutputTokens,
		"total_tokens":      promptTokens + resp.Usage.OutputTokens,
	}
	if resp.Usage.CacheReadInputTokens > 0 {
		usage["prompt_tokens_details"] = map[string]any{
			"cached_tokens": resp.Usage.CacheReadInputTokens,
		}
	}

	out := map[string]any{
		"id":      "chatcmpl-bedrock-converse",
		"object":  "chat.completion",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": mapConverseStopReason(resp.StopReason)}},
		"usage":   usage,
	}
	return json.Marshal(out)
}

var (
	converseEventMessageStart      = []byte("messageStart")
	converseEventContentBlockStart = []byte("contentBlockStart")
	converseEventContentBlockDelta = []byte("contentBlockDelta")
	converseEventMessageStop       = []byte("messageStop")
	converseEventMetadata          = []byte("metadata")
	jsonUnicodeEscapePrefix        = []byte(`\u`)
)

const (
	converseDeltaPrefix     = `data: {"choices":[{"delta":{`
	converseToolDeltaPrefix = `data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":`
	converseToolStartPrefix = `data: {"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"","name":`
	converseFinalPrefix     = `data: {"choices":[{"delta":{},"finish_reason":"`
	converseFinalMid        = `","index":0}],"id":"chatcmpl-bedrock-converse","model":`
	converseFinalObjTail    = `,"object":"chat.completion.chunk"`
	converseDoneLine        = "data: [DONE]\n\n"
	converseErrorLine       = "data: {\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n"
)

type bedrockConverseSSEReader struct {
	eventStreamFrameReader
	modelJSON      []byte
	chunkSuffix    []byte
	finishReason   string
	nextToolIdx    int
	blockToToolIdx map[int]int
	sentFinal      bool
}

func newBedrockConverseSSEReader(src io.ReadCloser, modelID string) io.ReadCloser {
	modelJSON := wire.AppendJSONString(nil, modelID)
	suffixPrefix := `},"finish_reason":null,"index":0}],"id":"chatcmpl-bedrock-converse","model":`
	suffixTail := `,"object":"chat.completion.chunk"}` + "\n\n"
	var chunkSuffix []byte
	if len(modelJSON) <= 128 {
		chunkSuffix = make([]byte, 0, 256)
	}
	chunkSuffix = append(chunkSuffix, suffixPrefix...)
	chunkSuffix = append(chunkSuffix, modelJSON...)
	chunkSuffix = append(chunkSuffix, suffixTail...)
	return &bedrockConverseSSEReader{
		eventStreamFrameReader: eventStreamFrameReader{
			src:       src,
			errPrefix: "bedrock converse eventstream",
		},
		modelJSON:    modelJSON,
		chunkSuffix:  chunkSuffix,
		finishReason: "stop",
	}
}

func (r *bedrockConverseSSEReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if !r.beginReadLocked() {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	defer func() {
		rec := recover()
		r.endReadLocked(rec != nil)
		r.mu.Unlock()
		if rec != nil {
			panic(rec)
		}
	}()

	for {
		if n, ok := r.drainOutLocked(p); ok {
			return n, nil
		}
		if r.eof {
			r.closeSrc()
			r.releaseLocked()
			return 0, io.EOF
		}
		if r.err != nil {
			r.closeSrc()
			r.releaseLocked()
			return 0, r.err
		}
		if len(p) == 0 {
			return 0, nil
		}

		hdr, payload, err := r.nextFrameLocked()
		if errors.Is(err, io.EOF) {
			if r.closed.Load() {
				return 0, io.ErrClosedPipe
			}
			r.eof = true
			r.closeSrc()
			if !r.sentFinal {
				r.appendFinalChunkLocked(r.finishReason, false, 0, 0, 0)
			}
			r.appendOutStringLocked(converseDoneLine)
			continue
		}
		if err != nil {
			r.trimLargeFrameLocked()
			if r.closed.Load() {
				r.releaseLocked()
				return 0, io.ErrClosedPipe
			}
			r.err = err
			r.closeSrc()
			r.releaseLocked()
			return 0, err
		}
		if r.closed.Load() {
			r.trimLargeFrameLocked()
			r.releaseLocked()
			return 0, io.ErrClosedPipe
		}
		stop := r.handleFrameLocked(hdr, payload)
		r.trimLargeFrameLocked()
		if stop {
			r.eof = true
			r.closeSrc()
		}
	}
}

func (r *bedrockConverseSSEReader) handleFrameLocked(hdr eventStreamHeaders, payload []byte) bool {
	if bytes.Equal(hdr.messageType, eventStreamMsgTypeException) || bytes.Equal(hdr.messageType, eventStreamMsgTypeError) {
		r.appendOutStringLocked(converseErrorLine)
		return true
	}
	if !bytes.Equal(hdr.messageType, eventStreamMsgTypeEvent) {
		return false
	}
	switch {
	case bytes.Equal(hdr.eventType, converseEventContentBlockDelta):
		r.handleContentBlockDeltaLocked(payload)
	case bytes.Equal(hdr.eventType, converseEventMessageStart):
		out := r.ensureOutBufLocked(len(converseDeltaPrefix) + len(`"role":"assistant"`) + len(r.chunkSuffix))
		out = append(out, converseDeltaPrefix...)
		out = append(out, `"role":"assistant"`...)
		out = append(out, r.chunkSuffix...)
		*r.outBufPtr = out
	case bytes.Equal(hdr.eventType, converseEventContentBlockStart):
		var ev struct {
			ContentBlockIndex int `json:"contentBlockIndex"`
			Start             struct {
				ToolUse *struct {
					ToolUseID string `json:"toolUseId"`
					Name      string `json:"name"`
				} `json:"toolUse"`
			} `json:"start"`
		}
		if json.Unmarshal(payload, &ev) == nil && ev.Start.ToolUse != nil {
			tIdx := r.nextToolIdx
			r.nextToolIdx++
			if r.blockToToolIdx == nil {
				r.blockToToolIdx = make(map[int]int, 4)
			}
			r.blockToToolIdx[ev.ContentBlockIndex] = tIdx
			r.appendToolStartLocked(tIdx, ev.Start.ToolUse.ToolUseID, ev.Start.ToolUse.Name)
		}
	case bytes.Equal(hdr.eventType, converseEventMessageStop):
		var ev struct {
			StopReason string `json:"stopReason"`
		}
		if json.Unmarshal(payload, &ev) == nil && ev.StopReason != "" {
			r.finishReason = mapConverseStopReason(ev.StopReason)
		}
	case bytes.Equal(hdr.eventType, converseEventMetadata):
		var ev struct {
			Usage struct {
				InputTokens          int64 `json:"inputTokens"`
				OutputTokens         int64 `json:"outputTokens"`
				CacheReadInputTokens int64 `json:"cacheReadInputTokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(payload, &ev) == nil {
			r.appendFinalChunkLocked(r.finishReason, true, ev.Usage.InputTokens, ev.Usage.OutputTokens, ev.Usage.CacheReadInputTokens)
			r.sentFinal = true
		}
	}
	return false
}

func (r *bedrockConverseSSEReader) handleContentBlockDeltaLocked(payload []byte) {
	if blockIdx, rawText, rawReasoning, rawToolInput, ok := parseBedrockConverseDeltaFast(payload); ok {
		if len(rawText) > 2 {
			r.appendDeltaRawFieldLocked(`"content":`, rawText)
		}
		if len(rawReasoning) > 2 {
			r.appendDeltaRawFieldLocked(`"reasoning_content":`, rawReasoning)
		}
		if len(rawToolInput) > 2 {
			r.appendToolDeltaRawLocked(r.blockToToolIdx[blockIdx], rawToolInput)
		}
		return
	}
	var ev struct {
		ContentBlockIndex int `json:"contentBlockIndex"`
		Delta             struct {
			Text             string `json:"text"`
			ReasoningContent *struct {
				Text string `json:"text"`
			} `json:"reasoningContent"`
			ToolUse *struct {
				Input string `json:"input"`
			} `json:"toolUse"`
		} `json:"delta"`
	}
	if json.Unmarshal(payload, &ev) != nil {
		return
	}
	if ev.Delta.Text != "" {
		r.appendDeltaStringFieldLocked(`"content":`, ev.Delta.Text)
	}
	if ev.Delta.ReasoningContent != nil && ev.Delta.ReasoningContent.Text != "" {
		r.appendDeltaStringFieldLocked(`"reasoning_content":`, ev.Delta.ReasoningContent.Text)
	}
	if ev.Delta.ToolUse != nil && ev.Delta.ToolUse.Input != "" {
		r.appendToolDeltaStringLocked(r.blockToToolIdx[ev.ContentBlockIndex], ev.Delta.ToolUse.Input)
	}
}

func (r *bedrockConverseSSEReader) appendDeltaRawFieldLocked(fieldPrefix string, rawJSONString []byte) {
	out := r.ensureOutBufLocked(len(converseDeltaPrefix) + len(fieldPrefix) + len(rawJSONString) + len(r.chunkSuffix))
	out = append(out, converseDeltaPrefix...)
	out = append(out, fieldPrefix...)
	out = append(out, rawJSONString...)
	out = append(out, r.chunkSuffix...)
	*r.outBufPtr = out
}

func boundJSONStringLen(s string) int {
	if len(s) > eventStreamMaxFrameLen {
		return 6*eventStreamMaxFrameLen + 2
	}
	n := 2 + len(s)
	for i := range len(s) {
		c := s[i]
		if c < 0x20 {
			n += 5
		} else if c == '"' || c == '\\' {
			n++
		} else if c >= 0x80 {
			n += 2
		}
	}
	return n
}

func (r *bedrockConverseSSEReader) appendDeltaStringFieldLocked(fieldPrefix, val string) {
	out := r.ensureOutBufLocked(len(converseDeltaPrefix) + len(fieldPrefix) + boundJSONStringLen(val) + len(r.chunkSuffix))
	oldFull := out[:cap(out)]
	out = append(out, converseDeltaPrefix...)
	out = append(out, fieldPrefix...)
	out = wire.AppendJSONString(out, val)
	out = append(out, r.chunkSuffix...)
	commitBufZeroOld(r.outBufPtr, oldFull, out)
}

func (r *bedrockConverseSSEReader) appendToolDeltaRawLocked(toolIdx int, rawJSONInput []byte) {
	out := r.ensureOutBufLocked(len(converseToolDeltaPrefix) + len(rawJSONInput) + 40 + len(r.chunkSuffix))
	out = append(out, converseToolDeltaPrefix...)
	out = append(out, rawJSONInput...)
	out = append(out, `},"index":`...)
	out = strconv.AppendInt(out, int64(toolIdx), 10)
	out = append(out, `}]`...)
	out = append(out, r.chunkSuffix...)
	*r.outBufPtr = out
}

func (r *bedrockConverseSSEReader) appendToolDeltaStringLocked(toolIdx int, input string) {
	out := r.ensureOutBufLocked(len(converseToolDeltaPrefix) + boundJSONStringLen(input) + 40 + len(r.chunkSuffix))
	oldFull := out[:cap(out)]
	out = append(out, converseToolDeltaPrefix...)
	out = wire.AppendJSONString(out, input)
	out = append(out, `},"index":`...)
	out = strconv.AppendInt(out, int64(toolIdx), 10)
	out = append(out, `}]`...)
	out = append(out, r.chunkSuffix...)
	commitBufZeroOld(r.outBufPtr, oldFull, out)
}

func (r *bedrockConverseSSEReader) appendToolStartLocked(toolIdx int, toolUseID, name string) {
	out := r.ensureOutBufLocked(len(converseToolStartPrefix) + boundJSONStringLen(name) + boundJSONStringLen(toolUseID) + 64 + len(r.chunkSuffix))
	oldFull := out[:cap(out)]
	out = append(out, converseToolStartPrefix...)
	out = wire.AppendJSONString(out, name)
	commitBufZeroOld(r.outBufPtr, oldFull, out)
	oldFull = out[:cap(out)]
	out = append(out, `},"id":`...)
	out = wire.AppendJSONString(out, toolUseID)
	commitBufZeroOld(r.outBufPtr, oldFull, out)
	oldFull = out[:cap(out)]
	out = append(out, `,"index":`...)
	out = strconv.AppendInt(out, int64(toolIdx), 10)
	out = append(out, `,"type":"function"}]`...)
	out = append(out, r.chunkSuffix...)
	commitBufZeroOld(r.outBufPtr, oldFull, out)
}

func (r *bedrockConverseSSEReader) appendFinalChunkLocked(finishReason string, hasUsage bool, inputTokens, outputTokens, cacheReadTokens int64) {
	out := r.ensureOutBufLocked(len(converseFinalPrefix) + len(finishReason) + len(converseFinalMid) + len(r.modelJSON) + len(converseFinalObjTail) + 256)
	out = append(out, converseFinalPrefix...)
	out = append(out, finishReason...)
	out = append(out, converseFinalMid...)
	out = append(out, r.modelJSON...)
	out = append(out, converseFinalObjTail...)
	if hasUsage {
		promptTokens := inputTokens + cacheReadTokens
		out = append(out, `,"usage":{"completion_tokens":`...)
		out = strconv.AppendInt(out, outputTokens, 10)
		out = append(out, `,"prompt_tokens":`...)
		out = strconv.AppendInt(out, promptTokens, 10)
		if cacheReadTokens > 0 {
			out = append(out, `,"prompt_tokens_details":{"cached_tokens":`...)
			out = strconv.AppendInt(out, cacheReadTokens, 10)
			out = append(out, '}')
		}
		out = append(out, `,"total_tokens":`...)
		out = strconv.AppendInt(out, promptTokens+outputTokens, 10)
		out = append(out, '}')
	}
	out = append(out, '}', '\n', '\n')
	*r.outBufPtr = out
}

func parseBedrockConverseDeltaFast(payload []byte) (blockIdx int, rawText, rawReasoning, rawToolInput []byte, ok bool) {
	var topFields [8]wire.TopLevelField
	nTop, overflow, valid := wire.ScanTopLevelFields(payload, topFields[:])
	if !valid || overflow {
		return 0, nil, nil, nil, false
	}
	var (
		seenIdx   bool
		seenDelta bool
		deltaRaw  []byte
	)
	for i := range nTop {
		f := topFields[i]
		if f.HasEscape || f.HasNonASCII {
			return 0, nil, nil, nil, false
		}
		switch {
		case f.KeyEqualFold(payload, "contentblockindex"):
			if seenIdx {
				return 0, nil, nil, nil, false
			}
			seenIdx = true
			v, intOK := parseJSONIntOrNull(f.ValRaw(payload))
			if !intOK {
				return 0, nil, nil, nil, false
			}
			blockIdx = v
		case f.KeyEqualFold(payload, "delta"):
			if seenDelta {
				return 0, nil, nil, nil, false
			}
			seenDelta = true
			deltaRaw = f.ValRaw(payload)
		}
	}
	if !seenDelta || bytes.Equal(deltaRaw, jsonNullLiteral) {
		return blockIdx, nil, nil, nil, true
	}
	var deltaFields [8]wire.TopLevelField
	nDelta, dOverflow, dValid := wire.ScanTopLevelFields(deltaRaw, deltaFields[:])
	if !dValid || dOverflow {
		return 0, nil, nil, nil, false
	}
	var seenText, seenReasoning, seenToolUse bool
	for i := range nDelta {
		f := deltaFields[i]
		if f.HasEscape || f.HasNonASCII {
			return 0, nil, nil, nil, false
		}
		switch {
		case f.KeyEqualFold(deltaRaw, "text"):
			if seenText {
				return 0, nil, nil, nil, false
			}
			seenText = true
			v, strOK := parseFastPathJSONStringOrNull(f.ValRaw(deltaRaw))
			if !strOK {
				return 0, nil, nil, nil, false
			}
			rawText = v
		case f.KeyEqualFold(deltaRaw, "reasoningcontent"):
			if seenReasoning {
				return 0, nil, nil, nil, false
			}
			seenReasoning = true
			rcRaw := f.ValRaw(deltaRaw)
			if bytes.Equal(rcRaw, jsonNullLiteral) {
				continue
			}
			v, subOK := extractSingleFastStringField(rcRaw, "text")
			if !subOK {
				return 0, nil, nil, nil, false
			}
			rawReasoning = v
		case f.KeyEqualFold(deltaRaw, "tooluse"):
			if seenToolUse {
				return 0, nil, nil, nil, false
			}
			seenToolUse = true
			tuRaw := f.ValRaw(deltaRaw)
			if bytes.Equal(tuRaw, jsonNullLiteral) {
				continue
			}
			v, subOK := extractSingleFastStringField(tuRaw, "input")
			if !subOK {
				return 0, nil, nil, nil, false
			}
			rawToolInput = v
		}
	}
	return blockIdx, rawText, rawReasoning, rawToolInput, true
}

func extractSingleFastStringField(obj []byte, lowerKey string) ([]byte, bool) {
	var fields [8]wire.TopLevelField
	n, overflow, valid := wire.ScanTopLevelFields(obj, fields[:])
	if !valid || overflow {
		return nil, false
	}
	var (
		seen bool
		val  []byte
	)
	for i := range n {
		f := fields[i]
		if f.HasEscape || f.HasNonASCII {
			return nil, false
		}
		if f.KeyEqualFold(obj, lowerKey) {
			if seen {
				return nil, false
			}
			seen = true
			v, strOK := parseFastPathJSONStringOrNull(f.ValRaw(obj))
			if !strOK {
				return nil, false
			}
			val = v
		}
	}
	return val, true
}

func parseFastPathJSONStringOrNull(raw []byte) ([]byte, bool) {
	if bytes.Equal(raw, jsonNullLiteral) {
		return nil, true
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, false
	}
	if !utf8.Valid(raw) {
		return nil, false
	}
	if bytes.IndexByte(raw, '\\') >= 0 && bytes.Contains(raw, jsonUnicodeEscapePrefix) {
		return nil, false
	}
	return raw, true
}

func parseJSONIntOrNull(raw []byte) (int, bool) {
	if bytes.Equal(raw, jsonNullLiteral) {
		return 0, true
	}
	if len(raw) == 0 {
		return 0, false
	}
	neg := false
	i := 0
	if raw[0] == '-' {
		neg = true
		i = 1
		if i >= len(raw) {
			return 0, false
		}
	}
	if raw[i] == '0' {
		if i+1 != len(raw) {
			return 0, false
		}
		return 0, true
	}
	var limit uint64
	if neg {
		limit = uint64(math.MaxInt) + 1
	} else {
		limit = uint64(math.MaxInt)
	}
	var v uint64
	for ; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (limit-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if neg {
		if v == uint64(math.MaxInt)+1 {
			return math.MinInt, true
		}
		return -int(v), true
	}
	return int(v), true
}
