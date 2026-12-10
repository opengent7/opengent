package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// mantleWrongRouteRE matches Bedrock Mantle's 4xx refusal when a model is requested at the
// wrong OpenAI prefix (/v1 vs /openai/v1), matching Magpie's internal/gateway/mantle.go.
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

// bedrockClosedGPT reports whether model is an OpenAI closed GPT model on Bedrock
// (served at Mantle's /openai/v1 prefix), excluding open gpt-oss models (served at /v1).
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

// sendBedrockMantle forwards Chat, Responses, Anthropic Messages, and GET /v1/models requests
// to Amazon Bedrock's Mantle endpoint (https://bedrock-mantle.{region}.api.aws), signing with
// AWS SigV4 service "bedrock-mantle" or Bearer API key and auto-learning /v1 vs /openai/v1 routes.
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
	// Check if Mantle rejected the model on this route prefix; if so, retry once on the alternate prefix.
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
	// Neither prefix serves the model: keep previous guess and return first refusal.
	clear(altBody)
	res.Body = io.NopCloser(bytes.NewReader(firstBody))
	return res, nil
}

func stripMantleAnthropicFields(body []byte) []byte {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return body
	}
	if _, hasMeta := root["metadata"]; !hasMeta {
		return body
	}
	delete(root, "metadata")
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

func rewriteMantleChatMaxTokens(body []byte) []byte {
	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return body
	}
	raw, hasMax := root["max_tokens"]
	if !hasMax {
		return body
	}
	if _, hasComp := root["max_completion_tokens"]; !hasComp {
		root["max_completion_tokens"] = raw
	}
	delete(root, "max_tokens")
	out, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return out
}

func extractJSONStringField(body []byte, key string) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		return ""
	}
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// sendBedrockConverse adapts OpenAI Chat Completions requests onto AWS Bedrock's native
// Converse / ConverseStream runtime API, enabling non-Claude models (Nova, Llama, Mistral,
// DeepSeek, Qwen, etc.) and Claude models on Bedrock Runtime over Chat wire protocol.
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
				var input any = map[string]any{}
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					var parsed any
					if json.Unmarshal([]byte(tc.Function.Arguments), &parsed) == nil {
						if obj, ok := parsed.(map[string]any); ok {
							input = obj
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
	if len(in.Stop) > 0 && !bytes.Equal(bytes.TrimSpace(in.Stop), []byte("null")) {
		var single string
		var list []string
		if json.Unmarshal(in.Stop, &single) == nil && single != "" {
			inf["stopSequences"] = []string{single}
		} else if json.Unmarshal(in.Stop, &list) == nil && len(list) > 0 {
			inf["stopSequences"] = list
		}
	}
	if len(inf) > 0 {
		out.InferenceConfig = inf
	}

	if len(in.Tools) > 0 {
		var tools []map[string]any
		for _, t := range in.Tools {
			if t.Function.Name == "" {
				continue
			}
			var schema any = map[string]any{"type": "object", "properties": map[string]any{}}
			if len(t.Function.Parameters) > 0 {
				var parsed any
				if json.Unmarshal(t.Function.Parameters, &parsed) == nil && parsed != nil {
					schema = parsed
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
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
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
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		if s == "" {
			return nil
		}
		return []map[string]any{{"text": s}}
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
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		switch s {
		case "auto":
			return map[string]any{"auto": map[string]any{}}
		case "required":
			return map[string]any{"any": map[string]any{}}
		}
		return nil
	}
	var obj struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(b, &obj) == nil && obj.Function.Name != "" {
		return map[string]any{"tool": map[string]any{"name": obj.Function.Name}}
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

// newBedrockConverseSSEReader decodes AWS Bedrock ConverseStream EventStream binary frames
// into OpenAI Chat Completions SSE chunks so passthrough, translation, and metering work uniformly.
func newBedrockConverseSSEReader(src io.ReadCloser, modelID string) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = src.Close() }()
		br := bufio.NewReader(src)
		var prelude [12]byte
		finishReason := "stop"
		nextToolIdx := 0
		blockToToolIdx := map[int]int{}
		sentFinal := false

		writeChunk := func(delta map[string]any, finish *string, usage map[string]any) {
			choice := map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}
			chunk := map[string]any{
				"id":      "chatcmpl-bedrock-converse",
				"object":  "chat.completion.chunk",
				"model":   modelID,
				"choices": []map[string]any{choice},
			}
			if usage != nil {
				chunk["usage"] = usage
			}
			b, err := json.Marshal(chunk)
			if err != nil {
				return
			}
			_, _ = fmt.Fprintf(pw, "data: %s\n\n", b)
		}

		for {
			_, err := io.ReadFull(br, prelude[:])
			if errors.Is(err, io.EOF) {
				if !sentFinal {
					fr := finishReason
					writeChunk(map[string]any{}, &fr, nil)
				}
				_, _ = io.WriteString(pw, "data: [DONE]\n\n")
				_ = pw.Close()
				return
			}
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			totalLen := binary.BigEndian.Uint32(prelude[0:4])
			headersLen := binary.BigEndian.Uint32(prelude[4:8])
			preludeCRC := binary.BigEndian.Uint32(prelude[8:12])
			if totalLen < 16 || totalLen > 16<<20 || headersLen > totalLen-16 {
				_ = pw.CloseWithError(errors.New("invalid bedrock converse eventstream frame length"))
				return
			}
			if crc32.ChecksumIEEE(prelude[0:8]) != preludeCRC {
				_ = pw.CloseWithError(errors.New("bedrock converse eventstream prelude crc mismatch"))
				return
			}
			restLen := int(totalLen) - 12
			frame := make([]byte, restLen)
			if _, err := io.ReadFull(br, frame); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			msgCRCHash := crc32.NewIEEE()
			_, _ = msgCRCHash.Write(prelude[:])
			_, _ = msgCRCHash.Write(frame[:restLen-4])
			if msgCRCHash.Sum32() != binary.BigEndian.Uint32(frame[restLen-4:]) {
				_ = pw.CloseWithError(errors.New("bedrock converse eventstream message crc mismatch"))
				return
			}
			hdrBytes := frame[:headersLen]
			payloadBytes := frame[headersLen : restLen-4]
			headers := parseEventStreamHeaders(hdrBytes)
			msgType := headers[":message-type"]
			if msgType == "exception" {
				_, _ = io.WriteString(pw, "data: {\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n")
				_ = pw.Close()
				return
			}
			if msgType != "event" {
				continue
			}
			switch headers[":event-type"] {
			case "messageStart":
				writeChunk(map[string]any{"role": "assistant"}, nil, nil)
			case "contentBlockStart":
				var ev struct {
					ContentBlockIndex int `json:"contentBlockIndex"`
					Start             struct {
						ToolUse *struct {
							ToolUseID string `json:"toolUseId"`
							Name      string `json:"name"`
						} `json:"toolUse"`
					} `json:"start"`
				}
				if json.Unmarshal(payloadBytes, &ev) == nil && ev.Start.ToolUse != nil {
					tIdx := nextToolIdx
					nextToolIdx++
					blockToToolIdx[ev.ContentBlockIndex] = tIdx
					writeChunk(map[string]any{
						"tool_calls": []map[string]any{{
							"index": tIdx,
							"id":    ev.Start.ToolUse.ToolUseID,
							"type":  "function",
							"function": map[string]any{
								"name":      ev.Start.ToolUse.Name,
								"arguments": "",
							},
						}},
					}, nil, nil)
				}
			case "contentBlockDelta":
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
				if json.Unmarshal(payloadBytes, &ev) != nil {
					continue
				}
				if ev.Delta.Text != "" {
					writeChunk(map[string]any{"content": ev.Delta.Text}, nil, nil)
				}
				if ev.Delta.ReasoningContent != nil && ev.Delta.ReasoningContent.Text != "" {
					writeChunk(map[string]any{"reasoning_content": ev.Delta.ReasoningContent.Text}, nil, nil)
				}
				if ev.Delta.ToolUse != nil && ev.Delta.ToolUse.Input != "" {
					tIdx := blockToToolIdx[ev.ContentBlockIndex]
					writeChunk(map[string]any{
						"tool_calls": []map[string]any{{
							"index": tIdx,
							"function": map[string]any{
								"arguments": ev.Delta.ToolUse.Input,
							},
						}},
					}, nil, nil)
				}
			case "messageStop":
				var ev struct {
					StopReason string `json:"stopReason"`
				}
				if json.Unmarshal(payloadBytes, &ev) == nil && ev.StopReason != "" {
					finishReason = mapConverseStopReason(ev.StopReason)
				}
			case "metadata":
				var ev struct {
					Usage struct {
						InputTokens          int64 `json:"inputTokens"`
						OutputTokens         int64 `json:"outputTokens"`
						CacheReadInputTokens int64 `json:"cacheReadInputTokens"`
					} `json:"usage"`
				}
				if json.Unmarshal(payloadBytes, &ev) == nil {
					promptTokens := ev.Usage.InputTokens + ev.Usage.CacheReadInputTokens
					usage := map[string]any{
						"prompt_tokens":     promptTokens,
						"completion_tokens": ev.Usage.OutputTokens,
						"total_tokens":      promptTokens + ev.Usage.OutputTokens,
					}
					if ev.Usage.CacheReadInputTokens > 0 {
						usage["prompt_tokens_details"] = map[string]any{
							"cached_tokens": ev.Usage.CacheReadInputTokens,
						}
					}
					fr := finishReason
					writeChunk(map[string]any{}, &fr, usage)
					sentFinal = true
				}
			}
		}
	}()
	return &closeBothReadCloser{ReadCloser: pr, extra: src}
}
