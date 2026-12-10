package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// Never copies upstream error bodies; LatencyMS is populated only when OK is true.
type ProtocolProbeResult struct {
	Protocol         wire.Protocol
	BaseURL          string
	SuggestedBaseURL string
	OK               bool
	StatusCode       int
	LatencyMS        int64
	ErrorClass       string
	Model            string
}

type probeBodyOpts struct {
	stream              bool
	maxCompletionTokens bool
	responsesStringIn   bool
}

type probeRetryHints struct {
	wantMaxCompletionTokens bool
	wantStringInput         bool
	wantStream              bool
}

func detectProbeRetryHints(raw []byte) probeRetryHints {
	return probeRetryHints{
		wantMaxCompletionTokens: wantsMaxCompletionTokens(raw),
		wantStringInput:         wantsStringInput(raw),
		wantStream:              isStreamRequiredError(raw),
	}
}

// Minimal probe; retries sibling /v1 on 404/405 and bounded protocol compat variants
// (max_completion_tokens on reasoning Chat models, stream:true on stream-only endpoints,
// string input fallback on legacy Responses relays) without ever echoing error bodies.
func (p *Plugin) ProbeProtocol(ctx context.Context, up modelgateway.Upstream, model string) ProtocolProbeResult {
	res := p.probeCompat(ctx, up, model)
	if res.OK || (res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed) {
		return res
	}
	alt, ok := siblingProbeBase(up.BaseURL, up.Protocol)
	if !ok {
		return res
	}
	altUp := up
	altUp.BaseURL = alt
	altRes := p.probeCompat(ctx, altUp, model)
	if altRes.OK {
		return altRes
	}
	return res
}

func (p *Plugin) probeCompat(ctx context.Context, up modelgateway.Upstream, model string) ProtocolProbeResult {
	opts := probeBodyOpts{}
	res, hints := p.probeOnce(ctx, up, model, opts)
	if res.OK {
		return res
	}
	if res.StatusCode != http.StatusBadRequest && res.StatusCode != http.StatusUnprocessableEntity {
		return res
	}
	// Retry once with max_completion_tokens for OpenAI/Azure reasoning models on Chat.
	if up.Protocol == wire.Chat && hints.wantMaxCompletionTokens {
		opts.maxCompletionTokens = true
		res, hints = p.probeOnce(ctx, up, model, opts)
		if res.OK {
			return res
		}
	}
	// Retry once with plain string input if a legacy Responses relay rejects item-array input.
	if up.Protocol == wire.Responses && !opts.responsesStringIn && hints.wantStringInput {
		opts.responsesStringIn = true
		res, hints = p.probeOnce(ctx, up, model, opts)
		if res.OK {
			return res
		}
	}
	// Retry once with stream:true for stream-only endpoints (e.g. Codex / CRS / Sub2API Responses relays).
	if !opts.stream && (res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity) && hints.wantStream {
		opts.stream = true
		res, _ = p.probeOnce(ctx, up, model, opts)
	}
	return res
}

func (p *Plugin) probeOnce(ctx context.Context, up modelgateway.Upstream, model string, opts probeBodyOpts) (ProtocolProbeResult, probeRetryHints) {
	out := ProtocolProbeResult{
		Protocol: up.Protocol,
		Model:    model,
	}
	if up.BaseURL != nil {
		out.BaseURL = strings.TrimRight(up.BaseURL.String(), "/")
	}
	if up.BaseURL == nil {
		out.ErrorClass = "no_address"
		return out, probeRetryHints{}
	}
	if up.Credential.Value == "" {
		out.ErrorClass = "no_credential"
		return out, probeRetryHints{}
	}
	if model == "" {
		out.ErrorClass = "bad_request"
		return out, probeRetryHints{}
	}
	body, err := minimalProbeBody(up.Protocol, model, opts)
	if err != nil {
		out.ErrorClass = "unsupported"
		return out, probeRetryHints{}
	}
	start := p.clock.Now()
	probeUp := up
	if probeUp.Model == "" {
		probeUp.Model = model
	}
	probePath, probeQuery := translate.UpstreamPathAndQuery(up.Protocol, model, opts.stream, "")
	resp, err := p.send(ctx, http.MethodPost, probeUp, probePath, probeQuery, nil, nil, body, opts.stream)
	if err != nil {
		out.ErrorClass = probeErrorClass(ctx, err)
		return out, probeRetryHints{}
	}
	defer func() { _ = resp.Body.Close() }()
	out.StatusCode = resp.StatusCode
	if resp.StatusCode >= http.StatusBadRequest {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		defer clear(raw)
		hints := detectProbeRetryHints(raw)
		ce := classifyBodyError(resp.StatusCode, raw, resp.Header.Get("Retry-After"), p.clock)
		out.ErrorClass = string(ce.Class)
		return out, hints
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		out.ErrorClass = string(modelgateway.ErrorUpstreamHTTP)
		return out, probeRetryHints{}
	}
	if opts.stream && wire.IsEventStreamContentType(resp.Header.Get("Content-Type")) {
		ok, errClass, errStatus := validateProtocolSSE(up.Protocol, resp.Body, resp.Header.Get("Retry-After"), p.clock)
		if !ok {
			if errStatus >= http.StatusBadRequest {
				out.StatusCode = errStatus
			}
			out.ErrorClass = errClass
			return out, probeRetryHints{}
		}
		out.OK = true
		out.SuggestedBaseURL = out.BaseURL
		out.LatencyMS = max(p.clock.Now().Sub(start).Milliseconds(), 0)
		return out, probeRetryHints{}
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	defer clear(raw)
	if opts.stream && bytes.Contains(raw, []byte("data:")) {
		ok, errClass, errStatus := validateProtocolSSE(up.Protocol, bytes.NewReader(raw), resp.Header.Get("Retry-After"), p.clock)
		if !ok {
			if errStatus >= http.StatusBadRequest {
				out.StatusCode = errStatus
			}
			out.ErrorClass = errClass
			return out, probeRetryHints{}
		}
		out.OK = true
		out.SuggestedBaseURL = out.BaseURL
		out.LatencyMS = max(p.clock.Now().Sub(start).Milliseconds(), 0)
		return out, probeRetryHints{}
	}
	// Reject HTML or pseudo-200 error pages (e.g. a marketing/gateway page answering 200 to POST).
	if pe := pseudo200JSONError(raw, resp.Header.Get("Retry-After"), p.clock); pe != nil {
		if pe.StatusCode >= http.StatusBadRequest {
			out.StatusCode = pe.StatusCode
		}
		out.ErrorClass = string(pe.Class)
		return out, probeRetryHints{}
	}
	if !looksLikeProtocolReply(up.Protocol, raw) {
		out.ErrorClass = string(modelgateway.ErrorUpstreamHTTP)
		return out, probeRetryHints{}
	}
	out.OK = true
	out.SuggestedBaseURL = out.BaseURL
	out.LatencyMS = max(p.clock.Now().Sub(start).Milliseconds(), 0)
	return out, probeRetryHints{}
}

func probeErrorClass(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	c := modelgateway.Classify(err)
	if c == "" {
		return "internal"
	}
	return string(c)
}

func minimalProbeBody(proto wire.Protocol, model string, opts probeBodyOpts) ([]byte, error) {
	switch proto {
	case wire.Chat:
		m := map[string]any{
			"model":    model,
			"stream":   opts.stream,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		}
		if opts.maxCompletionTokens {
			m["max_completion_tokens"] = 16
		} else {
			m["max_tokens"] = 16
		}
		return json.Marshal(m)
	case wire.Responses:
		var input any = []map[string]any{
			{
				"type":    "message",
				"role":    "user",
				"content": []map[string]string{{"type": "input_text", "text": "hi"}},
			},
		}
		if opts.responsesStringIn {
			input = "hi"
		}
		return json.Marshal(map[string]any{
			"model":             model,
			"max_output_tokens": 16,
			"stream":            opts.stream,
			"input":             input,
		})
	case wire.Anthropic:
		return json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 16,
			"stream":     opts.stream,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		})
	case wire.Gemini:
		return json.Marshal(map[string]any{
			"contents": []map[string]any{
				{
					"role":  "user",
					"parts": []map[string]string{{"text": "hi"}},
				},
			},
			"generationConfig": map[string]any{
				"maxOutputTokens": 16,
			},
		})
	default:
		return nil, modelgateway.ErrUnsupported
	}
}

func wantsMaxCompletionTokens(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	low := strings.ToLower(string(raw))
	return strings.Contains(low, "max_completion_tokens")
}

func isStreamRequiredError(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	low := strings.ToLower(string(raw))
	if strings.Contains(low, "stream") &&
		(strings.Contains(low, "must be") || strings.Contains(low, "set to true") ||
			strings.Contains(low, "required") || strings.Contains(low, "only") ||
			strings.Contains(low, "true")) {
		return true
	}
	return strings.Contains(low, "仅支持流式") || strings.Contains(low, "必须开启流式") || strings.Contains(low, "需要流式")
}

func wantsStringInput(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	low := strings.ToLower(string(raw))
	return strings.Contains(low, "input") && (strings.Contains(low, "string") || strings.Contains(low, "unmarshal"))
}

// validateProtocolSSE inspects streamed SSE events up to the first valid content/completion event
// (or stream-level error), never echoing upstream error text.
func validateProtocolSSE(proto wire.Protocol, r io.Reader, retryAfter string, clk clock.Clock) (ok bool, errClass string, errStatus int) {
	sc := bufio.NewScanner(io.LimitReader(r, 256<<10))
	sc.Buffer(make([]byte, 0, 16*1024), 256<<10)
	sawResponseCreated := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		data, hasData := strings.CutPrefix(line, "data:")
		if !hasData {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		if pe := pseudo200JSONError([]byte(data), retryAfter, clk); pe != nil {
			return false, string(pe.Class), pe.StatusCode
		}
		var ev struct {
			Type       string          `json:"type"`
			Object     string          `json:"object"`
			Choices    json.RawMessage `json:"choices"`
			Candidates json.RawMessage `json:"candidates"`
			Response   struct {
				Error json.RawMessage `json:"error"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Type == "error" || ev.Type == "response.failed" {
			ce := classifyBodyError(http.StatusBadRequest, []byte(data), retryAfter, clk)
			return false, string(ce.Class), ce.StatusCode
		}
		if len(bytes.TrimSpace(ev.Response.Error)) > 0 && string(bytes.TrimSpace(ev.Response.Error)) != "null" {
			ce := classifyBodyError(http.StatusBadRequest, ev.Response.Error, retryAfter, clk)
			return false, string(ce.Class), ce.StatusCode
		}
		switch proto {
		case wire.Chat:
			if ev.Object == "chat.completion.chunk" || len(bytes.TrimSpace(ev.Choices)) > 0 {
				return true, "", 0
			}
		case wire.Responses:
			if ev.Type == "response.created" {
				sawResponseCreated = true
				continue
			}
			if ev.Type == "response.output_item.added" || ev.Type == "response.output_item.done" ||
				ev.Type == "response.completed" ||
				(strings.HasPrefix(ev.Type, "response.") && strings.HasSuffix(ev.Type, ".delta")) {
				return true, "", 0
			}
		case wire.Anthropic:
			if ev.Type == "message_start" || ev.Type == "content_block_start" || ev.Type == "content_block_delta" || ev.Type == "message_delta" {
				return true, "", 0
			}
		case wire.Gemini:
			if len(bytes.TrimSpace(ev.Candidates)) > 0 {
				return true, "", 0
			}
		}
	}
	if sawResponseCreated && sc.Err() == nil {
		return true, "", 0
	}
	return false, string(modelgateway.ErrorUpstreamHTTP), 0
}

func looksLikeProtocolReply(proto wire.Protocol, raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] != '{' {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	if errVal, hasErr := obj["error"]; hasErr {
		trimmedErr := strings.TrimSpace(string(errVal))
		if trimmedErr != "" && trimmedErr != "null" {
			return false
		}
	}
	isArray := func(k string) bool {
		v, ok := obj[k]
		if !ok {
			return false
		}
		t := strings.TrimSpace(string(v))
		return len(t) > 0 && t[0] == '['
	}
	strVal := func(k string) string {
		v, ok := obj[k]
		if !ok {
			return ""
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			return s
		}
		return ""
	}
	switch proto {
	case wire.Chat:
		return isArray("choices") || strVal("object") == "chat.completion"
	case wire.Responses:
		return isArray("output") || strVal("object") == "response"
	case wire.Anthropic:
		return strVal("type") == "message" || (isArray("content") && strVal("role") == "assistant")
	case wire.Gemini:
		return isArray("candidates")
	}
	return false
}

func siblingProbeBase(base *url.URL, proto wire.Protocol) (*url.URL, bool) {
	if base == nil {
		return nil, false
	}
	u := *base
	p := strings.TrimRight(u.Path, "/")
	switch proto {
	case wire.Chat, wire.Responses:
		if p == "" {
			u.Path = "/v1"
			return &u, true
		}
	case wire.Anthropic:
		if strings.HasSuffix(p, "/v1") {
			u.Path = strings.TrimSuffix(p, "/v1")
			return &u, true
		}
	case wire.Gemini:
		if strings.HasSuffix(p, "/v1beta") {
			u.Path = strings.TrimSuffix(p, "/v1beta")
			return &u, true
		}
	}
	return nil, false
}

func DeriveProbeBaseURLs(typedBase, chatURL, responsesURL, anthropicURL string) map[wire.Protocol]string {
	return DeriveProbeBaseURLsWithGemini(typedBase, chatURL, responsesURL, anthropicURL, "")
}

func DeriveProbeBaseURLsWithGemini(typedBase, chatURL, responsesURL, anthropicURL, geminiURL string) map[wire.Protocol]string {
	out := map[wire.Protocol]string{}
	base := strings.TrimRight(strings.TrimSpace(typedBase), "/")
	if chatURL = strings.TrimRight(strings.TrimSpace(chatURL), "/"); chatURL != "" {
		out[wire.Chat] = chatURL
	} else if base != "" {
		out[wire.Chat] = defaultVersionedURL(base)
	}
	if responsesURL = strings.TrimRight(strings.TrimSpace(responsesURL), "/"); responsesURL != "" {
		out[wire.Responses] = responsesURL
	} else if base != "" {
		out[wire.Responses] = defaultVersionedURL(base)
	}
	if anthropicURL = strings.TrimRight(strings.TrimSpace(anthropicURL), "/"); anthropicURL != "" {
		out[wire.Anthropic] = anthropicURL
	} else if base != "" {
		out[wire.Anthropic] = defaultAnthropicRoot(base)
	}
	if geminiURL = strings.TrimRight(strings.TrimSpace(geminiURL), "/"); geminiURL != "" {
		out[wire.Gemini] = geminiURL
	}
	return out
}

func defaultVersionedURL(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		u.Path = "/v1"
		return strings.TrimRight(u.String(), "/")
	}
	return base
}

func defaultAnthropicRoot(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	p := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(p, "/v1") {
		u.Path = strings.TrimSuffix(p, "/v1")
		return strings.TrimRight(u.String(), "/")
	}
	return base
}
