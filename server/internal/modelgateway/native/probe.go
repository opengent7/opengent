package native

import (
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
)

// ProtocolProbeResult is the sanitized result of probing one upstream protocol endpoint (D-124).
// Upstream error bodies are never copied or echoed; latency is populated only when OK is true.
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

// ProbeProtocol sends the smallest non-streaming inference request (max_tokens=1) to up on
// up.Protocol using model, matching Magpie's internal/provider/detect.go semantics while obeying
// OpenGent's D-076 redline (no raw error body echo; latency only on OK).
// When the first URL returns 404/405 and appending or removing /v1 yields a distinct sibling URL,
// ProbeProtocol retries that sibling once and reports it in SuggestedBaseURL if it succeeds.
func (p *Plugin) ProbeProtocol(ctx context.Context, up modelgateway.Upstream, model string) ProtocolProbeResult {
	res := p.probeOnce(ctx, up, model)
	if res.OK || (res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusMethodNotAllowed) {
		return res
	}
	alt, ok := siblingProbeBase(up.BaseURL, up.Protocol)
	if !ok {
		return res
	}
	altUp := up
	altUp.BaseURL = alt
	altRes := p.probeOnce(ctx, altUp, model)
	if altRes.OK {
		return altRes
	}
	return res
}

func (p *Plugin) probeOnce(ctx context.Context, up modelgateway.Upstream, model string) ProtocolProbeResult {
	out := ProtocolProbeResult{
		Protocol: up.Protocol,
		Model:    model,
	}
	if up.BaseURL != nil {
		out.BaseURL = strings.TrimRight(up.BaseURL.String(), "/")
	}
	if up.BaseURL == nil {
		out.ErrorClass = "no_address"
		return out
	}
	if up.Credential.Value == "" {
		out.ErrorClass = "no_credential"
		return out
	}
	if model == "" {
		out.ErrorClass = "bad_request"
		return out
	}
	body, err := minimalProbeBody(up.Protocol, model)
	if err != nil {
		out.ErrorClass = "unsupported"
		return out
	}
	start := p.clock.Now()
	resp, err := p.send(ctx, http.MethodPost, up, translate.Path(up.Protocol), "", nil, nil, body, false)
	if err != nil {
		out.ErrorClass = probeErrorClass(ctx, err)
		return out
	}
	defer func() { _ = resp.Body.Close() }()
	out.StatusCode = resp.StatusCode
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	defer clear(raw)
	if resp.StatusCode >= http.StatusBadRequest {
		ce := classifyBodyError(resp.StatusCode, raw, resp.Header.Get("Retry-After"), p.clock)
		out.ErrorClass = string(ce.Class)
		return out
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		out.ErrorClass = string(modelgateway.ErrorUpstreamHTTP)
		return out
	}
	// Reject HTML or pseudo-200 error pages (e.g. a marketing/gateway page answering 200 to POST).
	if pe := pseudo200JSONError(raw, resp.Header.Get("Retry-After"), p.clock); pe != nil {
		if pe.StatusCode >= http.StatusBadRequest {
			out.StatusCode = pe.StatusCode
		}
		out.ErrorClass = string(pe.Class)
		return out
	}
	if !looksLikeProtocolReply(up.Protocol, raw) {
		out.ErrorClass = string(modelgateway.ErrorUpstreamHTTP)
		return out
	}
	out.OK = true
	out.SuggestedBaseURL = out.BaseURL
	out.LatencyMS = max(p.clock.Now().Sub(start).Milliseconds(), 0)
	return out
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

func minimalProbeBody(proto wire.Protocol, model string) ([]byte, error) {
	switch proto {
	case wire.Chat:
		return json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"stream":     false,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		})
	case wire.Responses:
		return json.Marshal(map[string]any{
			"model":             model,
			"max_output_tokens": 16,
			"stream":            false,
			"input":             "hi",
		})
	case wire.Anthropic:
		return json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 1,
			"stream":     false,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		})
	default:
		return nil, modelgateway.ErrUnsupported
	}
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
	}
	return false
}

// siblingProbeBase computes an alternative base URL when the first try returns 404/405:
// for Chat/Responses without a path segment, try adding /v1; for Anthropic with /v1, try stripping /v1.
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
	}
	return nil, false
}

// DeriveProbeBaseURLs maps a user-typed single base_url + explicit per-protocol overrides
// to the candidate probe URL for each wire protocol (matching Magpie's DetectBase rules).
func DeriveProbeBaseURLs(typedBase, chatURL, responsesURL, anthropicURL string) map[wire.Protocol]string {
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
