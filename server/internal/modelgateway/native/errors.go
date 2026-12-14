package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/translate"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

const (
	maxErrorBody      = 64 << 10
	maxErrorDetailLen = 1024
)

// 补充 domain.RedactLines 刻意保留或未覆盖的模式（占位符 og-ph-、ogps2.、ya29.、查询串密钥与非标准云请求头）。
var secretScrubExtraRE = regexp.MustCompile(`(?i)(?:og-ph-[0-9a-f]{16,}|ogps2\.[A-Za-z0-9._-]{12,}|ya29\.[A-Za-z0-9._-]{16,}|sk-[a-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[0-9A-Za-z]{20,}|github_pat_[0-9A-Za-z_]{20,}|og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_-]{12,}|ogvk\.[A-Za-z0-9._-]{12,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|[?&;](?:key|api_key|access_token|client_secret|refresh_token)=[^\s&;"',}]+|(?:x-api-key|api-key|api_key|authorization|x-goog-api-key|x-amz-security-token|aws_secret_access_key|secret_access_key|client_secret|refresh_token|access_token|password)["']?\s*[:=]\s*["']?(?:(?:bearer|basic)\s+)?[^\s"',}\[]+)`)

func scrubSecretsText(text string) string {
	lines := strings.Split(text, "\n")
	domain.RedactLines(lines)
	text = strings.Join(lines, "\n")
	return secretScrubExtraRE.ReplaceAllString(text, domain.RedactedMarker)
}

// ScrubPreview 对请求/响应正文执行凭据清洗并按字节截断，仅供 D-129 双层开启正文留存时使用。
// 先多读一段 lookahead 缓冲区清洗凭据后再截断，避免密钥跨截断边界时残留半截明文。
func ScrubPreview(raw []byte, maxBytes int) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if maxBytes <= 0 {
		maxBytes = 16384
	}
	const lookahead = 4096
	truncated := len(raw) > maxBytes
	scanSlice := raw
	if len(scanSlice) > maxBytes+lookahead {
		scanSlice = raw[:maxBytes+lookahead]
	}
	text := string(scanSlice)
	for !utf8.ValidString(text) && len(text) > 0 {
		text = text[:len(text)-1]
	}
	text = scrubSecretsText(text)
	if len(text) > maxBytes {
		truncated = true
		text = text[:maxBytes]
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
	}
	return text, truncated
}

// ScrubErrorDetail 清洗潜在凭据并按字节截断，仅供 D-129 双层开启 upstream_error_echo 时使用。
func ScrubErrorDetail(body []byte) string {
	var text string
	if parsed, ok := parseUpstreamError(body); ok && strings.TrimSpace(parsed.message) != "" {
		text = strings.TrimSpace(parsed.message)
	} else {
		text = strings.TrimSpace(string(body))
	}
	if text == "" {
		return ""
	}
	text = scrubSecretsText(text)
	if len(text) > maxErrorDetailLen {
		text = text[:maxErrorDetailLen]
		for !utf8.ValidString(text) && len(text) > 0 {
			text = text[:len(text)-1]
		}
		text += "…"
	}
	return text
}

func classifyBodyError(status int, body []byte, retryHdr string, clk clock.Clock) *modelgateway.Error {
	return classifyBodyErrorWithEcho(status, body, retryHdr, clk, false)
}

func classifyBodyErrorWithEcho(status int, body []byte, retryHdr string, clk clock.Clock, echo bool) *modelgateway.Error {
	defer clear(body)
	class, modelScoped, quotaExhausted, namedStatus := classifyError(status, body)
	effStatus := status
	if effStatus < http.StatusBadRequest && namedStatus >= http.StatusBadRequest {
		effStatus = namedStatus
	}
	e := modelgateway.NewError(class, effStatus, nil)
	e.ModelScoped = modelScoped
	e.QuotaExhausted = quotaExhausted
	e.RetryAfter = retryAfter(retryHdr, clk)
	if echo {
		e.Detail = ScrubErrorDetail(body)
	}
	return e
}

type decodedUpstreamError struct {
	types       []string
	message     string
	namedStatus int
}

// Callers must never retain, log, or return decoded error messages.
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

func classifyError(status int, body []byte) (class modelgateway.ErrorClass, modelScoped, quotaExhausted bool, namedStatus int) {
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
	if effStatus == http.StatusPaymentRequired {
		class, quotaExhausted = modelgateway.ErrorRateLimited, true
	}
	if !hasErr {
		return class, false, quotaExhausted, namedStatus
	}

	for _, t := range parsed.types {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "authentication_error", "permission_error", "invalid_api_key", "invalid_authentication", "unauthorized", "account_deactivated", "account_suspended":
			return modelgateway.ErrorAuth, false, false, namedStatus
		case "insufficient_quota", "quota_exceeded", "billing_error", "insufficient_balance":
			return modelgateway.ErrorRateLimited, isModelScopedMessage(parsed.message), true, namedStatus
		case "rate_limit_error", "rate_limit_exceeded", "resource_exhausted", "1302", "1308", "1310":
			return modelgateway.ErrorRateLimited, isModelScopedMessage(parsed.message), isQuotaExhaustedMessage(parsed.message), namedStatus
		case "model_rate_limit":
			return modelgateway.ErrorRateLimited, true, false, namedStatus
		case "model_quota_exceeded":
			return modelgateway.ErrorRateLimited, true, true, namedStatus
		case "model_overloaded", "model_unavailable", "no_available_channel":
			return modelgateway.ErrorUpstreamHTTP, true, false, namedStatus
		case "overloaded_error", "server_error", "api_error", "service_unavailable", "unavailable", "100041":
			if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
				return modelgateway.ErrorUpstreamHTTP, isModelScopedMessage(parsed.message), false, namedStatus
			}
			return class, isModelScopedMessage(parsed.message), false, namedStatus
		}
	}

	msg := strings.ToLower(parsed.message)
	if msg == "" {
		return class, false, quotaExhausted, namedStatus
	}
	modelScoped = isModelScopedMessage(msg)

	switch {
	case containsAny(msg,
		"account suspended", "account has been suspended", "account deactivated",
		"account disabled", "account restricted", "organization has been disabled",
		"invalid api key", "incorrect api key", "authentication failed",
		"token_revoked", "invalidated oauth token", "refresh_token_reused",
	):
		return modelgateway.ErrorAuth, false, false, namedStatus
	case isConcurrentLimitMessage(msg):
		// Concurrent request caps (403/429) are transient rate limits, never permanent quota exhaustion (Magpie bc3482a).
		return modelgateway.ErrorRateLimited, modelScoped, false, namedStatus
	case isHighDemandMessage(msg) && !isQuotaExhaustedMessage(msg):
		// Vendor "high demand" refusals rest briefly as overload rather than out-of-credit (Magpie e4ccb33).
		return modelgateway.ErrorUpstreamHTTP, modelScoped, false, namedStatus
	case isQuotaExhaustedMessage(msg):
		return modelgateway.ErrorRateLimited, modelScoped, true, namedStatus
	case containsAny(msg,
		"rate limit", "too many requests", "usage limit", "当前并发过高",
	):
		return modelgateway.ErrorRateLimited, modelScoped, false, namedStatus
	case containsAny(msg,
		"no available channel for model", "no available channels for model",
		"model is currently overloaded", "model overloaded", "model is temporarily unavailable",
		"当前分组上游负载已饱和", "无可用渠道",
	):
		return modelgateway.ErrorUpstreamHTTP, true, false, namedStatus
	case containsAny(msg,
		"overloaded", "temporarily unavailable", "service unavailable",
		"bad gateway", "try again later", "upstream timed out",
		"content safety", "safety screening",
	):
		if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
			return modelgateway.ErrorUpstreamHTTP, modelScoped, false, namedStatus
		}
	}
	return class, modelScoped, quotaExhausted, namedStatus
}

func isConcurrentLimitMessage(msg string) bool {
	if msg == "" {
		return false
	}
	return containsAny(msg,
		"concurrent request", "concurrency limit", "too many concurrent",
		"maximum concurrent", "max concurrent", "并发数超限", "并发请求超限",
	)
}

func isHighDemandMessage(msg string) bool {
	if msg == "" {
		return false
	}
	return containsAny(msg,
		"high demand", "experiencing high demand", "currently experiencing high traffic",
		"demand is currently high", "heavy load",
	)
}

func isQuotaExhaustedMessage(msg string) bool {
	if msg == "" {
		return false
	}
	m := strings.ToLower(msg)
	return containsAny(m,
		"quota exceeded", "insufficient_quota", "insufficient quota",
		"credit balance is too low", "out of credits", "exceeded your current quota",
		"billing_error", "insufficient balance", "astron points exhausted",
		"free tier quota exceeded", "额度不足", "余额不足",
	)
}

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

// Detects error envelopes returned with HTTP 200; caller must clear(body) on non-nil error.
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

func isInferencePath(proto wire.Protocol, method, path string) bool {
	if method != "" && method != http.MethodPost {
		return false
	}
	return translate.IsInferencePath(proto, path)
}

// Fail-open (returns false) for non-JSON or unrecognized shapes to avoid rejecting valid non-standard replies.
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
	case wire.Gemini:
		var v struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text                string          `json:"text"`
						FunctionCall        json.RawMessage `json:"functionCall"`
						InlineData          json.RawMessage `json:"inlineData"`
						FileData            json.RawMessage `json:"fileData"`
						ExecutableCode      json.RawMessage `json:"executableCode"`
						CodeExecutionResult json.RawMessage `json:"codeExecutionResult"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(trimmed, &v) != nil {
			return false
		}
		if len(v.Candidates) == 0 {
			return true
		}
		for _, c := range v.Candidates {
			for _, pt := range c.Content.Parts {
				if strings.TrimSpace(pt.Text) != "" ||
					hasJSONValue(pt.FunctionCall) || hasJSONValue(pt.InlineData) ||
					hasJSONValue(pt.FileData) || hasJSONValue(pt.ExecutableCode) ||
					hasJSONValue(pt.CodeExecutionResult) {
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

type sseDecision uint8

const (
	sseDecisionContinue sseDecision = iota
	sseDecisionDeliver
	sseDecisionEmpty
	sseDecisionError
)

// Incremental O(N) brace tracker avoiding quadratic json.Valid rescans on fragmented first SSE events.
type jsonObjTracker struct {
	started   bool
	done      bool
	malformed bool
	depth     int
	inString  bool
	escaped   bool
}

func (t *jsonObjTracker) reset() { *t = jsonObjTracker{} }

func (t *jsonObjTracker) feed(b []byte) {
	if t.malformed {
		return
	}
	for _, c := range b {
		if !t.started {
			switch c {
			case ' ', '\t', '\r', '\n':
				continue
			case '{':
				t.started = true
				t.depth = 1
			default:
				t.malformed = true
				return
			}
			continue
		}
		if t.done {
			switch c {
			case ' ', '\t', '\r', '\n':
				continue
			default:
				t.malformed = true
				return
			}
		}
		if t.inString {
			if t.escaped {
				t.escaped = false
				continue
			}
			switch c {
			case '\\':
				t.escaped = true
			case '"':
				t.inString = false
			}
			continue
		}
		switch c {
		case '"':
			t.inString = true
		case '{':
			t.depth++
		case '}':
			t.depth--
			if t.depth == 0 {
				t.done = true
			} else if t.depth < 0 {
				t.malformed = true
				return
			}
		}
	}
}

type sseTrailKind uint8

const (
	sseTrailUnknown sseTrailKind = iota
	sseTrailData
	sseTrailOther
)

// Incremental O(N) parser for the first SSE event supporting LF, CRLF, and standalone CR line endings.
type ssePeekParser struct {
	scanPos      int
	searchPos    int
	skipLF       bool
	eventName    string
	data         bytes.Buffer
	hasData      bool
	dataTracker  jsonObjTracker
	trailKind    sseTrailKind
	trailStart   int
	trailPos     int
	trailTracker jsonObjTracker
}

func nonNilCopy(b []byte) []byte {
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func indexSSEBreak(b []byte) int {
	for i, c := range b {
		if c == '\n' || c == '\r' {
			return i
		}
	}
	return -1
}

func (p *ssePeekParser) resetEvent() {
	p.eventName = ""
	p.data.Reset()
	p.hasData = false
	p.dataTracker.reset()
}

func (p *ssePeekParser) resetTrail() {
	p.trailKind = sseTrailUnknown
	p.trailStart = 0
	p.trailPos = 0
	p.trailTracker.reset()
}

func (p *ssePeekParser) classifyPayload(payload []byte) (sseDecision, []byte) {
	if isSSEErrorPayload(p.eventName, payload) {
		return sseDecisionError, nonNilCopy(payload)
	}
	if bytes.Equal(payload, []byte("[DONE]")) || isEmptyFirstChatChunk(payload) {
		return sseDecisionEmpty, nil
	}
	return sseDecisionDeliver, nil
}

func (p *ssePeekParser) processLine(line []byte, terminated bool) (sseDecision, []byte) {
	switch {
	case len(line) == 0:
		if p.hasData {
			payload := bytes.TrimSpace(p.data.Bytes())
			if isSSEErrorPayload(p.eventName, payload) {
				return sseDecisionError, nonNilCopy(payload)
			}
			if len(payload) == 0 {
				// Empty data: carries no payload; wait for a real event (or fail over on EOF).
				p.resetEvent()
				return sseDecisionContinue, nil
			}
			return p.classifyPayload(payload)
		}
		p.eventName = ""
	case line[0] == ':':
		// Flush keepalive only when newline-terminated; unterminated partial comment at EOF must fail over.
		if terminated {
			return sseDecisionDeliver, nil
		}
	case bytes.HasPrefix(line, []byte("event:")):
		p.eventName = strings.TrimSpace(string(line[6:]))
		if p.eventName == "message_stop" {
			return sseDecisionEmpty, nil
		}
	case bytes.HasPrefix(line, []byte("data:")):
		part := bytes.TrimPrefix(line[5:], []byte(" "))
		if p.hasData {
			p.data.WriteByte('\n')
			p.dataTracker.feed([]byte{'\n'})
		}
		p.data.Write(part)
		p.dataTracker.feed(part)
		p.hasData = true
		if payload := bytes.TrimSpace(p.data.Bytes()); bytes.Equal(payload, []byte("[DONE]")) || (p.dataTracker.done && !p.dataTracker.malformed && json.Valid(payload)) {
			return p.classifyPayload(payload)
		}
		if p.dataTracker.malformed {
			if payload := bytes.TrimSpace(p.data.Bytes()); len(payload) > 0 && json.Valid(payload) {
				return p.classifyPayload(payload)
			}
		}
	default:
		// Bare JSON error line without data: prefix.
		if !p.hasData {
			t := bytes.TrimSpace(line)
			if len(t) > 0 && t[0] == '{' && bytes.Contains(t, []byte(`"error"`)) && json.Valid(t) && isSSEErrorPayload("error", t) {
				return sseDecisionError, nonNilCopy(t)
			}
		}
	}
	return sseDecisionContinue, nil
}

// Monotonic searchPos avoids O(N^2) scans; tracks trailing unterminated data: so flushed JSON delivers without '\n'.
func (p *ssePeekParser) advance(buf []byte, final bool) (sseDecision, []byte) {
	if p.skipLF && p.scanPos < len(buf) {
		p.skipLF = false
		if buf[p.scanPos] == '\n' {
			p.scanPos++
			if p.searchPos < p.scanPos {
				p.searchPos = p.scanPos
			}
		}
	}
	for p.scanPos < len(buf) {
		if p.searchPos < p.scanPos {
			p.searchPos = p.scanPos
		}
		if p.searchPos >= len(buf) {
			break
		}
		idx := indexSSEBreak(buf[p.searchPos:])
		if idx < 0 {
			p.searchPos = len(buf)
			break
		}
		termPos := p.searchPos + idx
		nextPos := termPos + 1
		if buf[termPos] == '\r' {
			if termPos+1 < len(buf) {
				if buf[termPos+1] == '\n' {
					nextPos = termPos + 2
				}
			} else {
				// Emit CR lines immediately to avoid FirstTokenTimeout stall; skipLF absorbs split CRLF.
				p.skipLF = true
			}
		}
		line := buf[p.scanPos:termPos]
		p.scanPos = nextPos
		p.searchPos = nextPos
		p.resetTrail()
		if dec, ep := p.processLine(line, true); dec != sseDecisionContinue {
			return dec, ep
		}
	}

	if p.scanPos >= len(buf) {
		return sseDecisionContinue, nil
	}
	if final {
		line := bytes.TrimSuffix(buf[p.scanPos:], []byte("\r"))
		p.scanPos = len(buf)
		p.searchPos = len(buf)
		p.resetTrail()
		return p.processLine(line, false)
	}

	rem := buf[p.scanPos:]
	if p.trailKind == sseTrailUnknown {
		if len(rem) < 6 {
			return sseDecisionContinue, nil
		}
		if bytes.HasPrefix(rem, []byte("data:")) {
			p.trailKind = sseTrailData
			start := p.scanPos + 5
			if buf[start] == ' ' {
				start++
			}
			p.trailStart = start
			p.trailPos = start
			if p.hasData {
				p.trailTracker = p.dataTracker
				p.trailTracker.feed([]byte{'\n'})
			} else {
				p.trailTracker.reset()
			}
		} else {
			p.trailKind = sseTrailOther
			return sseDecisionContinue, nil
		}
	}
	if p.trailKind == sseTrailData {
		feedEnd := len(buf)
		if feedEnd > p.trailPos && buf[feedEnd-1] == '\r' {
			feedEnd--
		}
		if feedEnd > p.trailPos {
			p.trailTracker.feed(buf[p.trailPos:feedEnd])
			p.trailPos = feedEnd
		}
		if p.trailTracker.done && !p.trailTracker.malformed {
			part := buf[p.trailStart:feedEnd]
			var payload []byte
			if p.hasData {
				payload = make([]byte, 0, p.data.Len()+1+len(part))
				payload = append(payload, p.data.Bytes()...)
				payload = append(payload, '\n')
				payload = append(payload, part...)
			} else {
				payload = part
			}
			payload = bytes.TrimSpace(payload)
			if len(payload) > 0 && payload[0] == '{' && json.Valid(payload) {
				return p.classifyPayload(payload)
			}
			// Balanced {...} failed json.Valid; do not re-validate on trailing whitespace chunks.
			p.trailTracker.malformed = true
		}
	}
	return sseDecisionContinue, nil
}

// Buffers only the first non-comment SSE event (<=maxErrorBody) so pseudo-200/empty streams fail over with Wrote=false.
func peekSSEFirstEvent(r io.Reader) (buffered []byte, errPayload []byte, empty bool, readErr error) {
	var raw bytes.Buffer
	var parser ssePeekParser
	tmp := make([]byte, 4096)

	for raw.Len() < maxErrorBody {
		readCap := min(len(tmp), maxErrorBody-raw.Len())
		n, err := r.Read(tmp[:readCap])
		if n > 0 {
			raw.Write(tmp[:n])
		}
		atEOF := errors.Is(err, io.EOF)
		hasReadErr := err != nil && !atEOF

		// Inspect bytes read alongside err first so a complete error event before a truncated gzip trailer keeps its classification/Retry-After.
		if n > 0 || atEOF {
			dec, errPay := parser.advance(raw.Bytes(), atEOF || hasReadErr)
			switch dec {
			case sseDecisionError:
				return raw.Bytes(), errPay, false, nil
			case sseDecisionEmpty:
				if hasReadErr {
					return raw.Bytes(), nil, false, err
				}
				return raw.Bytes(), nil, true, nil
			case sseDecisionDeliver:
				if hasReadErr {
					return raw.Bytes(), nil, false, err
				}
				return raw.Bytes(), nil, false, nil
			}
		}
		if hasReadErr {
			return raw.Bytes(), nil, false, err
		}
		if atEOF {
			if parser.hasData {
				p := bytes.TrimSpace(parser.data.Bytes())
				if isSSEErrorPayload(parser.eventName, p) {
					return raw.Bytes(), nonNilCopy(p), false, nil
				}
				if bytes.Equal(p, []byte("[DONE]")) || isEmptyFirstChatChunk(p) {
					return raw.Bytes(), nil, true, nil
				}
				return raw.Bytes(), nil, false, io.ErrUnexpectedEOF
			}
			trimmed := bytes.TrimSpace(raw.Bytes())
			if len(trimmed) == 0 {
				return raw.Bytes(), nil, true, nil
			}
			if trimmed[0] == '{' && json.Valid(trimmed) && isSSEErrorPayload("error", trimmed) {
				return raw.Bytes(), nonNilCopy(trimmed), false, nil
			}
			return raw.Bytes(), nil, false, io.ErrUnexpectedEOF
		}
		if n == 0 {
			return raw.Bytes(), nil, false, io.ErrUnexpectedEOF
		}
	}
	return raw.Bytes(), nil, false, nil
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

// Detects Anthropic 400 refusing thinking.type="enabled" on adaptive-only models (e.g. Claude 4.7).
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
			var effort string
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

// Writes fixed protocol error messages for Wrote=false failures; never echoes upstream bodies.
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
	if e != nil && e.Detail != "" {
		msg = msg + ": " + e.Detail
	}
	wire.WriteError(w, proto, status, code, msg)
}
