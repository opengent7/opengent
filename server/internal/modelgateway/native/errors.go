package native

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// maxErrorBody 是在内存中分类上游错误、以及首字节前窥探伪 200 错误时最多读取的字节数（D-078 / D-122）。
const maxErrorBody = 64 << 10

// upstreamError classifies a failed upstream reply (status ≥ 400): by its status (modelgateway.ClassifyStatus),
// refined in memory by the error type/code and allow-listed error patterns — never copying, storing, logging
// or echoing any message text — and its Retry-After header. The body is read up to maxErrorBody, wiped with
// clear(body) before returning, and never passed to the client or into the error.
func upstreamError(res *http.Response, clk clock.Clock) *modelgateway.Error {
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
	return classifyBodyError(res.StatusCode, body, res.Header.Get("Retry-After"), clk)
}

func classifyBodyError(status int, body []byte, retryHdr string, clk clock.Clock) *modelgateway.Error {
	defer clear(body)
	class, modelScoped, namedStatus := classifyError(status, body)
	effStatus := status
	if effStatus < http.StatusBadRequest && namedStatus >= http.StatusBadRequest {
		effStatus = namedStatus
	}
	e := modelgateway.NewError(class, effStatus, nil)
	e.ModelScoped = modelScoped
	e.RetryAfter = retryAfter(retryHdr, clk)
	return e
}

type decodedUpstreamError struct {
	types       []string
	message     string
	namedStatus int
}

// parseUpstreamError extracts structured error fields in memory solely for fixed-enum classification.
// Callers must never retain, log, or return the decoded message.
func parseUpstreamError(body []byte) (decodedUpstreamError, bool) {
	if !bytes.Contains(body, []byte(`"error"`)) {
		return decodedUpstreamError{}, false
	}
	var env struct {
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		Response struct {
			Error json.RawMessage `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &env) != nil {
		return decodedUpstreamError{}, false
	}
	rawErr := env.Error
	if len(rawErr) == 0 || bytes.Equal(rawErr, []byte("null")) {
		rawErr = env.Response.Error
	}
	if len(rawErr) == 0 || bytes.Equal(rawErr, []byte("null")) {
		if env.Type == "error" || env.Type == "response.failed" {
			return decodedUpstreamError{}, true
		}
		return decodedUpstreamError{}, false
	}
	var out decodedUpstreamError
	var strErr string
	if json.Unmarshal(rawErr, &strErr) == nil {
		out.message = strErr
		return out, strErr != ""
	}
	var inner struct {
		Type    string `json:"type"`
		Code    any    `json:"code"`
		Status  any    `json:"status"`
		Message string `json:"message"`
	}
	if json.Unmarshal(rawErr, &inner) != nil {
		return decodedUpstreamError{}, false
	}
	if inner.Type != "" {
		out.types = append(out.types, inner.Type)
	}
	switch c := inner.Code.(type) {
	case string:
		if c != "" {
			out.types = append(out.types, c)
		}
		if n, err := strconv.Atoi(c); err == nil && n >= 400 && n < 600 {
			out.namedStatus = n
		}
	case float64:
		n := int(c)
		if float64(n) == c {
			out.types = append(out.types, strconv.Itoa(n))
			if n >= 400 && n < 600 {
				out.namedStatus = n
			}
		}
	}
	switch s := inner.Status.(type) {
	case string:
		if s != "" {
			out.types = append(out.types, s)
		}
	case float64:
		n := int(s)
		if float64(n) == s && n >= 400 && n < 600 && out.namedStatus == 0 {
			out.namedStatus = n
		}
	}
	out.message = inner.Message
	return out, true
}

// classifyError maps an upstream failure status + body (read only in memory) to a fixed
// ErrorClass, whether the cooldown should be scoped to (account × model) rather than the
// entire account, and any embedded HTTP status named inside a pseudo-200 error payload (#4855).
func classifyError(status int, body []byte) (class modelgateway.ErrorClass, modelScoped bool, namedStatus int) {
	parsed, hasErr := parseUpstreamError(body)
	namedStatus = parsed.namedStatus
	effStatus := status
	if effStatus < http.StatusBadRequest && namedStatus >= http.StatusBadRequest {
		effStatus = namedStatus
	}
	class = modelgateway.ClassifyStatus(effStatus)
	if class == "" {
		class = modelgateway.ErrorUpstreamHTTP
	}
	if !hasErr {
		return class, false, namedStatus
	}

	for _, t := range parsed.types {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "authentication_error", "permission_error", "invalid_api_key", "invalid_authentication", "unauthorized", "account_deactivated", "account_suspended":
			return modelgateway.ErrorAuth, false, namedStatus
		case "rate_limit_error", "rate_limit_exceeded", "insufficient_quota", "quota_exceeded", "billing_error", "resource_exhausted", "1302", "1308", "1310":
			return modelgateway.ErrorRateLimited, isModelScopedMessage(parsed.message), namedStatus
		case "model_rate_limit", "model_quota_exceeded":
			return modelgateway.ErrorRateLimited, true, namedStatus
		case "model_overloaded", "model_unavailable", "no_available_channel":
			return modelgateway.ErrorUpstreamHTTP, true, namedStatus
		case "overloaded_error", "server_error", "api_error", "service_unavailable", "unavailable":
			if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
				return modelgateway.ErrorUpstreamHTTP, isModelScopedMessage(parsed.message), namedStatus
			}
			return class, isModelScopedMessage(parsed.message), namedStatus
		}
	}

	msg := strings.ToLower(parsed.message)
	if msg == "" {
		return class, false, namedStatus
	}
	modelScoped = isModelScopedMessage(msg)

	switch {
	case containsAny(msg,
		"account suspended", "account has been suspended", "account deactivated",
		"account disabled", "account restricted", "organization has been disabled",
		"invalid api key", "incorrect api key", "authentication failed",
	):
		return modelgateway.ErrorAuth, false, namedStatus
	case containsAny(msg,
		"rate limit", "too many requests", "quota exceeded", "insufficient_quota",
		"insufficient quota", "credit balance is too low", "out of credits",
		"exceeded your current quota", "usage limit", "当前并发过高", "额度不足", "余额不足",
	):
		return modelgateway.ErrorRateLimited, modelScoped, namedStatus
	case containsAny(msg,
		"no available channel for model", "no available channels for model",
		"model is currently overloaded", "model overloaded", "model is temporarily unavailable",
		"当前分组上游负载已饱和", "无可用渠道",
	):
		return modelgateway.ErrorUpstreamHTTP, true, namedStatus
	case containsAny(msg,
		"overloaded", "temporarily unavailable", "service unavailable",
		"bad gateway", "try again later", "upstream timed out",
	):
		if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
			return modelgateway.ErrorUpstreamHTTP, modelScoped, namedStatus
		}
	}
	return class, modelScoped, namedStatus
}

// isModelScopedMessage checks whether an error message points to a single model's
// limit/overload/channel shortage rather than an account-wide failure (D-122).
func isModelScopedMessage(msg string) bool {
	if msg == "" {
		return false
	}
	m := strings.ToLower(msg)
	return containsAny(m,
		"for model", "this model", "model overloaded", "model is currently overloaded",
		"model is temporarily unavailable", "model rate limit", "model quota",
		"无可用渠道", "模型限流", "该模型",
	)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// pseudo200JSONError inspects a non-streaming HTTP 200 body (already buffered up to maxErrorBody)
// and returns a classified *modelgateway.Error when the payload is an error envelope rather than
// a completion reply (#4855, D-122). Returns nil for normal replies. The caller must wipe body
// when an error is returned.
func pseudo200JSONError(body []byte, retryHdr string, clk clock.Clock) *modelgateway.Error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !bytes.Contains(trimmed, []byte(`"error"`)) {
		return nil
	}
	var shape struct {
		Type       string          `json:"type"`
		Error      json.RawMessage `json:"error"`
		Choices    json.RawMessage `json:"choices"`
		Content    json.RawMessage `json:"content"`
		Output     json.RawMessage `json:"output"`
		Candidates json.RawMessage `json:"candidates"`
	}
	if json.Unmarshal(trimmed, &shape) != nil {
		return nil
	}
	if len(shape.Error) == 0 || bytes.Equal(shape.Error, []byte("null")) {
		return nil
	}
	// If the reply also carries completion payload (e.g. partial output), treat it as a reply.
	if hasJSONValue(shape.Choices) || hasJSONValue(shape.Content) || hasJSONValue(shape.Output) || hasJSONValue(shape.Candidates) {
		return nil
	}
	cp := append([]byte(nil), trimmed...)
	return classifyBodyError(http.StatusOK, cp, retryHdr, clk)
}

func hasJSONValue(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	return len(b) > 0 && !bytes.Equal(b, []byte("null")) && !bytes.Equal(b, []byte("[]"))
}

// isInferencePath reports whether method + path is a primary inference endpoint where
// pre-first-byte empty-reply detection applies (excluding count_tokens, models, GET, etc.).
func isInferencePath(proto wire.Protocol, method, path string) bool {
	if method != "" && method != http.MethodPost {
		return false
	}
	return strings.Trim(path, "/") == translate.Path(proto)
}

// isEmptyReplyJSON reports whether a complete non-streaming HTTP 200 JSON body on an inference
// endpoint carries no assistant output (empty body, empty content/choices/output with no text,
// reasoning, or tool calls), so the gateway can retry another candidate before writing to the
// client (D-122). Returns false on non-JSON or unrecognized payloads.
func isEmptyReplyJSON(proto wire.Protocol, body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	if trimmed[0] != '{' {
		return false
	}
	switch proto {
	case wire.Anthropic:
		var v struct {
			Content []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if len(v.Content) == 0 {
			return true
		}
		for _, raw := range v.Content {
			var block struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			}
			if json.Unmarshal(raw, &block) != nil {
				return false
			}
			switch block.Type {
			case "text":
				if strings.TrimSpace(block.Text) != "" {
					return false
				}
			case "thinking":
				if strings.TrimSpace(block.Thinking) != "" {
					return false
				}
			default:
				// tool_use, server_tool_use, redacted_thinking, or unknown block: non-empty
				return false
			}
		}
		return true
	case wire.Chat:
		var v struct {
			Choices []struct {
				Message struct {
					Content          json.RawMessage   `json:"content"`
					ToolCalls        []json.RawMessage `json:"tool_calls"`
					FunctionCall     json.RawMessage   `json:"function_call"`
					ReasoningContent string            `json:"reasoning_content"`
					Reasoning        string            `json:"reasoning"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if len(v.Choices) == 0 {
			return true
		}
		for _, c := range v.Choices {
			m := c.Message
			if len(m.ToolCalls) > 0 || hasJSONValue(m.FunctionCall) ||
				strings.TrimSpace(m.ReasoningContent) != "" || strings.TrimSpace(m.Reasoning) != "" ||
				hasNonEmptyContent(m.Content) {
				return false
			}
		}
		return true
	case wire.Responses:
		var v struct {
			Output     []json.RawMessage `json:"output"`
			OutputText string            `json:"output_text"`
		}
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if strings.TrimSpace(v.OutputText) != "" {
			return false
		}
		if len(v.Output) == 0 {
			return true
		}
		for _, raw := range v.Output {
			var item struct {
				Type    string            `json:"type"`
				Content []json.RawMessage `json:"content"`
			}
			if json.Unmarshal(raw, &item) != nil {
				return false
			}
			if item.Type != "message" {
				return false
			}
			for _, cr := range item.Content {
				var part struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if json.Unmarshal(cr, &part) != nil {
					return false
				}
				if part.Type != "output_text" || strings.TrimSpace(part.Text) != "" {
					return false
				}
			}
		}
		return true
	}
	return false
}

func hasNonEmptyContent(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return false
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return strings.TrimSpace(s) != ""
	}
	var arr []json.RawMessage
	if json.Unmarshal(b, &arr) == nil {
		return len(arr) > 0
	}
	return true
}

// isEmptyFirstChatChunk reports whether the very first SSE data payload on a Chat stream already
// terminates with a non-empty finish_reason while carrying an empty delta (no text, reasoning, or
// tool calls), indicating an immediate empty reply before first byte (D-122).
func isEmptyFirstChatChunk(payload []byte) bool {
	if !bytes.Contains(payload, []byte(`"finish_reason"`)) {
		return false
	}
	var v struct {
		Choices []struct {
			Delta struct {
				Content          json.RawMessage   `json:"content"`
				ToolCalls        []json.RawMessage `json:"tool_calls"`
				FunctionCall     json.RawMessage   `json:"function_call"`
				ReasoningContent string            `json:"reasoning_content"`
				Reasoning        string            `json:"reasoning"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(payload, &v) != nil || len(v.Choices) == 0 {
		return false
	}
	sawFinish := false
	for _, c := range v.Choices {
		if c.FinishReason != "" {
			sawFinish = true
		}
		d := c.Delta
		if len(d.ToolCalls) > 0 || hasJSONValue(d.FunctionCall) ||
			strings.TrimSpace(d.ReasoningContent) != "" || strings.TrimSpace(d.Reasoning) != "" ||
			hasNonEmptyContent(d.Content) {
			return false
		}
	}
	return sawFinish
}

// peekSSEFirstEvent buffers only the first non-comment SSE event (or bare JSON error line) up to
// maxErrorBody bytes so that a pseudo-200 stream whose very first event is an error, or an
// immediate empty stream (0 events, bare [DONE], bare message_stop, or immediate empty finish),
// can be caught before any byte is written to the client (Wrote: false), allowing route.Dispatch
// to fail over (D-122). Normal streams flush the buffered bytes immediately via io.MultiReader.
func peekSSEFirstEvent(r io.Reader) (buffered []byte, errPayload []byte, empty bool, readErr error) {
	br := bufio.NewReaderSize(r, 4096)
	var raw bytes.Buffer
	var eventName string
	var data bytes.Buffer
	hasData := false

	for raw.Len() < maxErrorBody {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A single line longer than 4 KiB (e.g. huge first chunk): keep accumulating up to maxErrorBody,
			// and if it overflows maxErrorBody, stop peeking and stream normally.
			raw.Write(line)
			for errors.Is(err, bufio.ErrBufferFull) && raw.Len() < maxErrorBody {
				line, err = br.ReadSlice('\n')
				raw.Write(line)
			}
			if raw.Len() >= maxErrorBody {
				return flushPeeked(raw.Bytes(), br), nil, false, nil
			}
			// Continue with the assembled full line below by falling through only if we didn't overflow;
			// since we already wrote the full line to raw, check if we still need to inspect it.
			return flushPeeked(raw.Bytes(), br), nil, false, nil
		}
		if len(line) > 0 {
			if raw.Len()+len(line) > maxErrorBody {
				raw.Write(line)
				return flushPeeked(raw.Bytes(), br), nil, false, nil
			}
			raw.Write(line)
			trimmed := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
			switch {
			case len(trimmed) == 0:
				if hasData {
					payload := bytes.TrimSpace(data.Bytes())
					if isSSEErrorPayload(eventName, payload) {
						return raw.Bytes(), append([]byte(nil), payload...), false, nil
					}
					if bytes.Equal(payload, []byte("[DONE]")) || isEmptyFirstChatChunk(payload) {
						return flushPeeked(raw.Bytes(), br), nil, true, nil
					}
					return flushPeeked(raw.Bytes(), br), nil, false, nil
				}
				eventName = ""
			case trimmed[0] == ':':
				// Flush keepalive comments immediately so clients waiting on slow upstreams
				// (e.g. slot waits) do not hit idle timeouts while peeking.
				return flushPeeked(raw.Bytes(), br), nil, false, nil
			case bytes.HasPrefix(trimmed, []byte("event:")):
				eventName = strings.TrimSpace(string(trimmed[6:]))
				if eventName == "message_stop" {
					// Stream terminated immediately before any message_start or content event.
					return flushPeeked(raw.Bytes(), br), nil, true, nil
				}
				if eventName != "" && eventName != "error" && eventName != "response.failed" {
					// A named non-error SSE event (e.g. message_start, response.created, ping)
					// cannot be a pseudo-200 error; flush immediately without waiting for its data line.
					return flushPeeked(raw.Bytes(), br), nil, false, nil
				}
			case bytes.HasPrefix(trimmed, []byte("data:")):
				part := bytes.TrimPrefix(trimmed[5:], []byte(" "))
				if hasData {
					data.WriteByte('\n')
				}
				data.Write(part)
				hasData = true
				// Some relays omit blank separators and send one JSON object per data line.
				if payload := bytes.TrimSpace(data.Bytes()); bytes.Equal(payload, []byte("[DONE]")) || json.Valid(payload) {
					if isSSEErrorPayload(eventName, payload) {
						return raw.Bytes(), append([]byte(nil), payload...), false, nil
					}
					if bytes.Equal(payload, []byte("[DONE]")) || isEmptyFirstChatChunk(payload) {
						return flushPeeked(raw.Bytes(), br), nil, true, nil
					}
					return flushPeeked(raw.Bytes(), br), nil, false, nil
				}
			default:
				// Bare JSON error line without data: prefix (8c733bb36).
				if !hasData {
					t := bytes.TrimSpace(trimmed)
					if len(t) > 0 && t[0] == '{' && bytes.Contains(t, []byte(`"error"`)) && json.Valid(t) {
						if isSSEErrorPayload("error", t) {
							return raw.Bytes(), append([]byte(nil), t...), false, nil
						}
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if hasData {
					payload := bytes.TrimSpace(data.Bytes())
					if isSSEErrorPayload(eventName, payload) {
						return raw.Bytes(), append([]byte(nil), payload...), false, nil
					}
					if bytes.Equal(payload, []byte("[DONE]")) || isEmptyFirstChatChunk(payload) {
						return flushPeeked(raw.Bytes(), br), nil, true, nil
					}
					return flushPeeked(raw.Bytes(), br), nil, false, nil
				}
				// Immediate EOF with zero events / only whitespace.
				return flushPeeked(raw.Bytes(), br), nil, len(bytes.TrimSpace(raw.Bytes())) == 0, nil
			}
			return raw.Bytes(), nil, false, err
		}
	}
	return flushPeeked(raw.Bytes(), br), nil, false, nil
}

func flushPeeked(raw []byte, br *bufio.Reader) []byte {
	n := br.Buffered()
	if n == 0 {
		return raw
	}
	extra, _ := br.Peek(n)
	out := make([]byte, len(raw)+len(extra))
	copy(out, raw)
	copy(out[len(raw):], extra)
	return out
}

func isSSEErrorPayload(eventName string, payload []byte) bool {
	if eventName == "error" || eventName == "response.failed" {
		return true
	}
	if len(payload) == 0 || payload[0] != '{' {
		return false
	}
	var env struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(payload, &env) != nil {
		return false
	}
	if env.Type == "error" || env.Type == "response.failed" {
		return true
	}
	return env.Type == "" && len(env.Error) > 0 && !bytes.Equal(env.Error, []byte("null"))
}

// isAdaptiveThinkingRefusal reports whether an Anthropic 400 error body refused
// thinking.type="enabled" because the upstream model only accepts adaptive thinking (be55c4542).
func isAdaptiveThinkingRefusal(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	parsed, ok := parseUpstreamError(body)
	if !ok || parsed.message == "" {
		return false
	}
	m := strings.ToLower(parsed.message)
	return (strings.Contains(m, "thinking.type.enabled") && strings.Contains(m, "adaptive")) ||
		strings.Contains(m, "requires adaptive thinking") ||
		(strings.Contains(m, "adaptive") && strings.Contains(m, "thinking") && strings.Contains(m, "not supported"))
}

// rewriteThinkingAdaptive rewrites a Messages request body whose thinking.type is "enabled"
// to {"type":"adaptive","display":"summarized"}, mapping budget_tokens to output_config.effort
// when no effort is already present (be55c4542). Returns (nil, false) if unchanged.
func rewriteThinkingAdaptive(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte(`"thinking"`)) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	th, ok := m["thinking"].(map[string]any)
	if !ok {
		return nil, false
	}
	if typ, _ := th["type"].(string); typ != "enabled" {
		return nil, false
	}
	budget := 0
	if bn, ok := th["budget_tokens"].(json.Number); ok {
		if n, err := bn.Int64(); err == nil {
			budget = int(n)
		}
	}
	nextThinking := map[string]any{"type": "adaptive", "display": "summarized"}
	if disp, ok := th["display"].(string); ok && disp != "" {
		nextThinking["display"] = disp
	}
	m["thinking"] = nextThinking
	if budget > 0 {
		oc, _ := m["output_config"].(map[string]any)
		hasEffort := false
		if oc != nil {
			if e, _ := oc["effort"].(string); e != "" {
				hasEffort = true
			}
		}
		if !hasEffort {
			effort := "medium"
			switch {
			case budget <= 4096:
				effort = "low"
			case budget <= 12000:
				effort = "medium"
			case budget <= 24000:
				effort = "high"
			default:
				effort = "max"
			}
			if oc == nil {
				oc = map[string]any{}
			}
			oc["effort"] = effort
			m["output_config"] = oc
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(m) != nil {
		return nil, false
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), true
}

// retryAfter reads Retry-After as seconds or an HTTP date; 0 when absent or unreadable.
func retryAfter(v string, clk clock.Clock) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		// Upstream seconds may exceed Duration's nanosecond range; do not wrap into a shorter retry.
		if n > math.MaxInt64/int64(time.Second) {
			return time.Duration(math.MaxInt64)
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(clk.Now()); d > 0 {
			return d
		}
	}
	return 0
}

// WriteError writes err, a plugin error that left nothing written (CallResult.Wrote false), to the client in
// its protocol: the upstream's status where it says something to the client (400, 429, 5xx), OpenGent's own
// error code and fixed message. Hosts call it once they give up switching upstreams; the upstream's error body
// was never kept to be echoed.
func WriteError(w http.ResponseWriter, proto wire.Protocol, err error) {
	status := 0
	var e *modelgateway.Error
	if errors.As(err, &e) {
		status = e.StatusCode
		if e.RetryAfter > 0 {
			seconds := e.RetryAfter / time.Second
			if e.RetryAfter%time.Second != 0 {
				seconds++
			}
			w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
	}
	code, msg, fallback := errs.CodeUnavailable, "the upstream model call failed", http.StatusBadGateway
	switch modelgateway.Classify(err) {
	case modelgateway.ErrorBadRequest:
		code, msg, fallback = errs.CodeInvalidArgument, "the upstream model rejected the request", http.StatusBadRequest
	case modelgateway.ErrorAuth:
		// the client's own credential is not what failed: never its 401 / 403
		code, msg, status = errs.CodeUnavailable, "the upstream model credential was rejected", http.StatusBadGateway
	case modelgateway.ErrorRateLimited:
		code, msg, fallback = errs.CodeRateLimited, "the upstream model is rate limited", http.StatusTooManyRequests
	case modelgateway.ErrorUnsupported:
		code, msg, status = errs.CodeInvalidArgument, "the model gateway does not support this request", http.StatusNotImplemented
	case modelgateway.ErrorUpstreamUnreachable:
		fallback = http.StatusGatewayTimeout
	case modelgateway.ErrorLoopDetected:
		code, msg, status = errs.CodeUnavailable, loopDetectedMessage, http.StatusBadGateway
	case modelgateway.ErrorInternal:
		code, msg, fallback = errs.CodeInternal, "the model gateway failed", http.StatusInternalServerError
	}
	if status < http.StatusBadRequest {
		status = fallback
	}
	wire.WriteError(w, proto, status, code, msg)
}
