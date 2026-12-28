package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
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

var secretScrubExtraRE = regexp.MustCompile(`(?i)(?:og-ph-[0-9a-f]{16,}|ogps2\.[A-Za-z0-9._-]{12,}|ya29\.[A-Za-z0-9._-]{16,}|sk-[a-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,}|gh[pousr]_[0-9A-Za-z]{20,}|github_pat_[0-9A-Za-z_]{20,}|og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_-]{12,}|ogvk\.[A-Za-z0-9._-]{12,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|[?&;](?:key|api_key|access_token|client_secret|refresh_token)=[^\s&;"',}]+|(?:x-api-key|api-key|api_key|authorization|x-goog-api-key|x-amz-security-token|aws_secret_access_key|secret_access_key|client_secret|refresh_token|access_token|password)["']?\s*[:=]\s*["']?(?:(?:bearer|basic)\s+)?[^\s"',}\[]+)`)

func scrubSecretsText(text string) string {
	lines := strings.Split(text, "\n")
	domain.RedactLines(lines)
	text = strings.Join(lines, "\n")
	return secretScrubExtraRE.ReplaceAllString(text, domain.RedactedMarker)
}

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

func ScrubErrorDetail(body []byte) string {
	return ScrubErrorDetailWithSecrets(body)
}

const minExactSecretLen = 8

func CredentialSecrets(values ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) < minExactSecretLen || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	var walk func(any)
	walk = func(n any) {
		switch t := n.(type) {
		case string:
			add(t)
		case map[string]any:
			for k, c := range t {
				if !nonSecretCredentialKeys[strings.ToLower(k)] {
					walk(c)
				}
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		add(v)
		var parsed any
		if (strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[")) && json.Unmarshal([]byte(v), &parsed) == nil {
			walk(parsed)
			continue
		}
		for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ':' || r == ' ' || r == '\t' || r == '\n' }) {
			add(part)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

var nonSecretCredentialKeys = map[string]bool{
	"type": true, "project_id": true, "client_email": true, "client_id": true, "auth_uri": true,
	"token_uri": true, "auth_provider_x509_cert_url": true, "client_x509_cert_url": true,
	"universe_domain": true, "region": true, "expires_at": true, "expiry": true, "token_type": true,
}

func scrubExactSecrets(text string, secrets []string) string {
	for _, s := range secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, domain.RedactedMarker)
		}
	}
	return text
}

func ScrubErrorDetailWithSecrets(body []byte, secrets ...string) string {
	var text string
	if parsed, ok := parseUpstreamError(body); ok && strings.TrimSpace(parsed.message) != "" {
		text = strings.TrimSpace(parsed.message)
	} else {
		text = strings.TrimSpace(string(body))
	}
	if text == "" {
		return ""
	}
	text = scrubExactSecrets(text, secrets)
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
	return classifyBodyErrorWithEcho(status, body, retryHdr, clk, false, "")
}

func classifyBodyErrorWithEcho(status int, body []byte, retryHdr string, clk clock.Clock, echo bool, credential string) *modelgateway.Error {
	defer clear(body)
	res := classifyError(status, body)
	effStatus := status
	if effStatus < http.StatusBadRequest && res.namedStatus >= http.StatusBadRequest {
		effStatus = res.namedStatus
	}
	e := modelgateway.NewError(res.class, effStatus, nil)
	e.ModelScoped = res.modelScoped
	e.QuotaExhausted = res.quotaExhausted
	e.NoRest = res.noRest
	e.Restricted = res.restricted
	e.RetryAfter = retryAfter(retryHdr, clk)
	if echo {
		e.Detail = ScrubErrorDetailWithSecrets(body, CredentialSecrets(credential)...)
	}
	return e
}

type classifiedError struct {
	class          modelgateway.ErrorClass
	modelScoped    bool
	quotaExhausted bool
	noRest         bool
	restricted     bool
	namedStatus    int
}

type decodedUpstreamError struct {
	types       []string
	errorType   string
	message     string
	namedStatus int
}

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
		Type      string `json:"type"`
		ErrorType string `json:"error_type"`
		Code      any    `json:"code"`
		Status    any    `json:"status"`
		Message   string `json:"message"`
		Metadata  struct {
			ErrorType string `json:"error_type"`
		} `json:"metadata"`
	}
	if json.Unmarshal(rawErr, &inner) != nil {
		return decodedUpstreamError{}, false
	}
	if inner.Type != "" {
		out.types = append(out.types, inner.Type)
	}
	if et := strings.ToLower(strings.TrimSpace(inner.ErrorType)); et != "" {
		out.errorType = et
	} else if et := strings.ToLower(strings.TrimSpace(inner.Metadata.ErrorType)); et != "" {
		out.errorType = et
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

func classifyError(status int, body []byte) classifiedError {
	parsed, hasErr := parseUpstreamError(body)
	namedStatus := parsed.namedStatus
	effStatus := status
	if effStatus < http.StatusBadRequest && namedStatus >= http.StatusBadRequest {
		effStatus = namedStatus
	}
	class := modelgateway.ClassifyStatus(effStatus)
	if class == "" {
		class = modelgateway.ErrorUpstreamHTTP
	}
	quotaExhausted := false
	if effStatus == http.StatusPaymentRequired {
		class, quotaExhausted = modelgateway.ErrorRateLimited, true
	}
	if !hasErr {
		return classifiedError{class: class, quotaExhausted: quotaExhausted, namedStatus: namedStatus}
	}

	// external: OpenRouter reports coarse protocol error types and puts canonical reason in error.error_type (Magpie d582d073e).
	switch parsed.errorType {
	case "context_length_exceeded", "max_tokens_exceeded", "token_limit_exceeded", "string_too_long",
		"invalid_request", "invalid_prompt", "not_found":
		return classifiedError{class: modelgateway.ErrorBadRequest, namedStatus: http.StatusBadRequest}
	case "authentication":
		return classifiedError{class: modelgateway.ErrorAuth, namedStatus: http.StatusUnauthorized}
	case "permission_denied":
		return classifiedError{class: modelgateway.ErrorAuth, namedStatus: http.StatusForbidden}
	case "payment_required":
		return classifiedError{class: modelgateway.ErrorRateLimited, quotaExhausted: true, namedStatus: http.StatusPaymentRequired}
	case "rate_limit_exceeded":
		return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: isModelScopedMessage(parsed.message), namedStatus: http.StatusTooManyRequests}
	case "provider_overloaded":
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: isModelScopedMessage(parsed.message), namedStatus: http.StatusServiceUnavailable}
	case "provider_unavailable":
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: isModelScopedMessage(parsed.message), namedStatus: http.StatusBadGateway}
	case "content_policy_violation", "refusal":
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, noRest: true, namedStatus: effStatus}
	}

	for _, t := range parsed.types {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "account_inactive":
			if !isQuotaExhaustedMessage(parsed.message) && !containsAny(strings.ToLower(parsed.message), "rate limit", "billing") {
				return classifiedError{class: modelgateway.ErrorAuth, restricted: true, namedStatus: namedStatus}
			}
		case "authentication_error", "permission_error", "invalid_api_key", "api_key_invalid", "invalid_authentication", "unauthorized", "account_deactivated", "account_suspended":
			return classifiedError{class: modelgateway.ErrorAuth, namedStatus: namedStatus}
		case "insufficient_quota", "quota_exceeded", "billing_error", "insufficient_balance":
			return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: isModelScopedMessage(parsed.message), quotaExhausted: true, namedStatus: namedStatus}
		case "rate_limit_error", "rate_limit_exceeded", "resource_exhausted", "1302", "1308", "1310":
			return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: isModelScopedMessage(parsed.message), quotaExhausted: isQuotaExhaustedMessage(parsed.message), namedStatus: namedStatus}
		case "model_rate_limit":
			return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: true, namedStatus: namedStatus}
		case "model_quota_exceeded":
			return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: true, quotaExhausted: true, namedStatus: namedStatus}
		case "model_overloaded", "model_unavailable", "no_available_channel":
			return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: true, namedStatus: namedStatus}
		case "overloaded_error", "server_error", "api_error", "service_unavailable", "unavailable", "100041":
			if isQuotaExhaustedMessage(parsed.message) {
				return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: isModelScopedMessage(parsed.message), quotaExhausted: true, namedStatus: namedStatus}
			}
			if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
				return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: isModelScopedMessage(parsed.message), namedStatus: namedStatus}
			}
			return classifiedError{class: class, modelScoped: isModelScopedMessage(parsed.message), namedStatus: namedStatus}
		}
	}

	msg := strings.ToLower(strings.TrimSpace(parsed.message))
	if msg == "" {
		return classifiedError{class: class, quotaExhausted: quotaExhausted, namedStatus: namedStatus}
	}
	modelScoped := isModelScopedMessage(msg)

	if effStatus == http.StatusForbidden && isInactiveAccountMessage(msg) {
		return classifiedError{class: modelgateway.ErrorAuth, restricted: true, namedStatus: namedStatus}
	}
	if isBedrockDataRetentionRefusal(effStatus, msg) {
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: true, noRest: true, namedStatus: namedStatus}
	}

	switch {
	case containsAny(msg,
		"account suspended", "account has been suspended", "account deactivated",
		"account disabled", "account restricted", "organization has been disabled",
		"invalid api key", "incorrect api key", "api key not valid", "api_key_invalid",
		"api key expired", "api key has expired", "authentication failed",
		"token_revoked", "invalidated oauth token", "refresh_token_reused",
	):
		return classifiedError{class: modelgateway.ErrorAuth, namedStatus: namedStatus}
	case isConcurrentLimitMessage(msg):
		return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: modelScoped, namedStatus: namedStatus}
	case isHighDemandMessage(msg) && !isQuotaExhaustedMessage(msg):
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: modelScoped, namedStatus: namedStatus}
	case isQuotaExhaustedMessage(msg):
		return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: modelScoped, quotaExhausted: true, namedStatus: namedStatus}
	case containsAny(msg,
		"rate limit", "too many requests", "usage limit", "当前并发过高",
	):
		return classifiedError{class: modelgateway.ErrorRateLimited, modelScoped: modelScoped, namedStatus: namedStatus}
	case containsAny(msg,
		"no available channel for model", "no available channels for model",
		"model is currently overloaded", "model overloaded", "model is temporarily unavailable",
		"当前分组上游负载已饱和", "无可用渠道",
	):
		return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: true, namedStatus: namedStatus}
	case containsAny(msg,
		"overloaded", "temporarily unavailable", "service unavailable",
		"bad gateway", "try again later", "upstream timed out",
		"content safety", "safety screening",
	):
		if class == modelgateway.ErrorBadRequest || effStatus < http.StatusBadRequest {
			return classifiedError{class: modelgateway.ErrorUpstreamHTTP, modelScoped: modelScoped, namedStatus: namedStatus}
		}
	}
	return classifiedError{class: class, modelScoped: modelScoped, quotaExhausted: quotaExhausted, namedStatus: namedStatus}
}

func isInactiveAccountMessage(msg string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(msg), ".!")
	if trimmed != "account is not active" && trimmed != "account not active" {
		return false
	}
	return !containsAny(msg, "credit", "quota", "billing", "rate")
}

func isBedrockDataRetentionRefusal(status int, msg string) bool {
	if status != http.StatusForbidden && status != http.StatusBadRequest {
		return false
	}
	return containsAny(msg,
		"data retention",
		"aws review",
		"use case details have not been submitted",
	)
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

func lookupFoldFieldRaw(src []byte, fields []wire.TopLevelField, lowerTarget string) []byte {
	var exact, alias []byte
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(src, lowerTarget) {
			continue
		}
		if f.KeyEquals(src, lowerTarget) {
			exact = f.ValRaw(src)
		} else {
			alias = f.ValRaw(src)
		}
	}
	if exact != nil {
		return exact
	}
	return alias
}

func jsonStringHasNonSpace(raw []byte) bool {
	if len(raw) <= 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	hasEsc := false
	for i := 0; i < len(inner); {
		c := inner[i]
		if c == '\\' {
			hasEsc = true
			break
		}
		if c < utf8.RuneSelf {
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\v' && c != '\f' {
				return true
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(inner[i:])
		if !unicode.IsSpace(r) {
			return true
		}
		i += sz
	}
	if !hasEsc {
		return false
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != ""
}

func jsonArrayHasElements(raw []byte) bool {
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false
	}
	for _, c := range raw[1 : len(raw)-1] {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return true
		}
	}
	return false
}

func hasNonEmptyContentFast(raw []byte) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return false
	}
	switch b[0] {
	case '"':
		return jsonStringHasNonSpace(b)
	case '[':
		return jsonArrayHasElements(b)
	default:
		return true
	}
}

func isEmptyReplyJSON(proto wire.Protocol, body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	if trimmed[0] != '{' {
		return false
	}
	var topBuf [16]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(trimmed, topBuf[:])
	if !ok {
		return false
	}
	var fields []wire.TopLevelField
	if !overflow {
		fields = topBuf[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(trimmed)
		if !ok {
			return false
		}
		fields = obj.Fields
	}

	switch proto {
	case wire.Anthropic:
		rawContent := lookupFoldFieldRaw(trimmed, fields, "content")
		if len(rawContent) >= 2 && rawContent[0] == '[' {
			nonEmpty := false
			wire.VisitArraySpans(rawContent, func(start, end int) bool {
				blk := rawContent[start:end]
				if len(blk) < 2 || blk[0] != '{' {
					nonEmpty = true
					return false
				}
				var typExact, typAlias, txtExact, txtAlias, thkExact, thkAlias []byte
				wire.VisitObjectFields(blk, func(f wire.TopLevelField) bool {
					v := f.ValRaw(blk)
					switch {
					case f.KeyEqualFold(blk, "type"):
						if f.KeyEquals(blk, "type") {
							typExact = v
						} else {
							typAlias = v
						}
					case f.KeyEqualFold(blk, "text"):
						if f.KeyEquals(blk, "text") {
							txtExact = v
						} else {
							txtAlias = v
						}
					case f.KeyEqualFold(blk, "thinking"):
						if f.KeyEquals(blk, "thinking") {
							thkExact = v
						} else {
							thkAlias = v
						}
					}
					return true
				})
				rawType := typExact
				if rawType == nil {
					rawType = typAlias
				}
				rawText := txtExact
				if rawText == nil {
					rawText = txtAlias
				}
				rawThink := thkExact
				if rawThink == nil {
					rawThink = thkAlias
				}
				switch {
				case wire.JSONStringEquals(rawType, "text"):
					if jsonStringHasNonSpace(rawText) {
						nonEmpty = true
						return false
					}
				case wire.JSONStringEquals(rawType, "thinking"):
					if jsonStringHasNonSpace(rawThink) {
						nonEmpty = true
						return false
					}
				default:
					nonEmpty = true
					return false
				}
				return true
			})
			if nonEmpty {
				return false
			}
		}
	case wire.Chat:
		rawChoices := lookupFoldFieldRaw(trimmed, fields, "choices")
		if len(rawChoices) >= 2 && rawChoices[0] == '[' {
			nonEmpty := false
			wire.VisitArraySpans(rawChoices, func(start, end int) bool {
				ch := rawChoices[start:end]
				if len(ch) < 2 || ch[0] != '{' {
					return true
				}
				var msgExact, msgAlias []byte
				wire.VisitObjectFields(ch, func(f wire.TopLevelField) bool {
					if !f.KeyEqualFold(ch, "message") {
						return true
					}
					if f.KeyEquals(ch, "message") {
						msgExact = f.ValRaw(ch)
					} else {
						msgAlias = f.ValRaw(ch)
					}
					return true
				})
				msg := msgExact
				if msg == nil {
					msg = msgAlias
				}
				if len(msg) < 2 || msg[0] != '{' {
					return true
				}
				var (
					cExact, cAlias   []byte
					tcExact, tcAlias []byte
					fcExact, fcAlias []byte
					rcExact, rcAlias []byte
					rExact, rAlias   []byte
				)
				wire.VisitObjectFields(msg, func(f wire.TopLevelField) bool {
					v := f.ValRaw(msg)
					switch {
					case f.KeyEqualFold(msg, "content"):
						if f.KeyEquals(msg, "content") {
							cExact = v
						} else {
							cAlias = v
						}
					case f.KeyEqualFold(msg, "tool_calls"):
						if f.KeyEquals(msg, "tool_calls") {
							tcExact = v
						} else {
							tcAlias = v
						}
					case f.KeyEqualFold(msg, "function_call"):
						if f.KeyEquals(msg, "function_call") {
							fcExact = v
						} else {
							fcAlias = v
						}
					case f.KeyEqualFold(msg, "reasoning_content"):
						if f.KeyEquals(msg, "reasoning_content") {
							rcExact = v
						} else {
							rcAlias = v
						}
					case f.KeyEqualFold(msg, "reasoning"):
						if f.KeyEquals(msg, "reasoning") {
							rExact = v
						} else {
							rAlias = v
						}
					}
					return true
				})
				cRaw := cExact
				if cRaw == nil {
					cRaw = cAlias
				}
				tcRaw := tcExact
				if tcRaw == nil {
					tcRaw = tcAlias
				}
				fcRaw := fcExact
				if fcRaw == nil {
					fcRaw = fcAlias
				}
				rcRaw := rcExact
				if rcRaw == nil {
					rcRaw = rcAlias
				}
				rRaw := rExact
				if rRaw == nil {
					rRaw = rAlias
				}
				if jsonArrayHasElements(tcRaw) || hasJSONValue(fcRaw) ||
					jsonStringHasNonSpace(rcRaw) || jsonStringHasNonSpace(rRaw) ||
					hasNonEmptyContentFast(cRaw) {
					nonEmpty = true
					return false
				}
				return true
			})
			if nonEmpty {
				return false
			}
		}
	case wire.Responses:
		if jsonStringHasNonSpace(lookupFoldFieldRaw(trimmed, fields, "output_text")) {
			return false
		}
		rawOutput := lookupFoldFieldRaw(trimmed, fields, "output")
		if len(rawOutput) >= 2 && rawOutput[0] == '[' {
			nonEmpty := false
			wire.VisitArraySpans(rawOutput, func(start, end int) bool {
				item := rawOutput[start:end]
				if len(item) < 2 || item[0] != '{' {
					nonEmpty = true
					return false
				}
				var typExact, typAlias, cntExact, cntAlias []byte
				wire.VisitObjectFields(item, func(f wire.TopLevelField) bool {
					v := f.ValRaw(item)
					switch {
					case f.KeyEqualFold(item, "type"):
						if f.KeyEquals(item, "type") {
							typExact = v
						} else {
							typAlias = v
						}
					case f.KeyEqualFold(item, "content"):
						if f.KeyEquals(item, "content") {
							cntExact = v
						} else {
							cntAlias = v
						}
					}
					return true
				})
				rawType := typExact
				if rawType == nil {
					rawType = typAlias
				}
				if !wire.JSONStringEquals(rawType, "message") {
					nonEmpty = true
					return false
				}
				rawContent := cntExact
				if rawContent == nil {
					rawContent = cntAlias
				}
				if len(rawContent) >= 2 && rawContent[0] == '[' {
					wire.VisitArraySpans(rawContent, func(ps, pe int) bool {
						part := rawContent[ps:pe]
						if len(part) < 2 || part[0] != '{' {
							nonEmpty = true
							return false
						}
						var ptExact, ptAlias, pxExact, pxAlias []byte
						wire.VisitObjectFields(part, func(f wire.TopLevelField) bool {
							v := f.ValRaw(part)
							switch {
							case f.KeyEqualFold(part, "type"):
								if f.KeyEquals(part, "type") {
									ptExact = v
								} else {
									ptAlias = v
								}
							case f.KeyEqualFold(part, "text"):
								if f.KeyEquals(part, "text") {
									pxExact = v
								} else {
									pxAlias = v
								}
							}
							return true
						})
						pType := ptExact
						if pType == nil {
							pType = ptAlias
						}
						pText := pxExact
						if pText == nil {
							pText = pxAlias
						}
						if !wire.JSONStringEquals(pType, "output_text") || jsonStringHasNonSpace(pText) {
							nonEmpty = true
							return false
						}
						return true
					})
					if nonEmpty {
						return false
					}
				}
				return true
			})
			if nonEmpty {
				return false
			}
		}
	case wire.Gemini:
		rawCands := lookupFoldFieldRaw(trimmed, fields, "candidates")
		if len(rawCands) >= 2 && rawCands[0] == '[' {
			nonEmpty := false
			wire.VisitArraySpans(rawCands, func(start, end int) bool {
				cand := rawCands[start:end]
				if len(cand) < 2 || cand[0] != '{' {
					return true
				}
				var cntExact, cntAlias []byte
				wire.VisitObjectFields(cand, func(f wire.TopLevelField) bool {
					if !f.KeyEqualFold(cand, "content") {
						return true
					}
					if f.KeyEquals(cand, "content") {
						cntExact = f.ValRaw(cand)
					} else {
						cntAlias = f.ValRaw(cand)
					}
					return true
				})
				cnt := cntExact
				if cnt == nil {
					cnt = cntAlias
				}
				if len(cnt) < 2 || cnt[0] != '{' {
					return true
				}
				var partsExact, partsAlias []byte
				wire.VisitObjectFields(cnt, func(f wire.TopLevelField) bool {
					if !f.KeyEqualFold(cnt, "parts") {
						return true
					}
					if f.KeyEquals(cnt, "parts") {
						partsExact = f.ValRaw(cnt)
					} else {
						partsAlias = f.ValRaw(cnt)
					}
					return true
				})
				rawParts := partsExact
				if rawParts == nil {
					rawParts = partsAlias
				}
				if len(rawParts) < 2 || rawParts[0] != '[' {
					return true
				}
				wire.VisitArraySpans(rawParts, func(ps, pe int) bool {
					pt := rawParts[ps:pe]
					if len(pt) < 2 || pt[0] != '{' {
						return true
					}
					var (
						tExact, tAlias   []byte
						fcExact, fcAlias []byte
						idExact, idAlias []byte
						fdExact, fdAlias []byte
						ecExact, ecAlias []byte
						crExact, crAlias []byte
					)
					wire.VisitObjectFields(pt, func(f wire.TopLevelField) bool {
						v := f.ValRaw(pt)
						switch {
						case f.KeyEqualFold(pt, "text"):
							if f.KeyEquals(pt, "text") {
								tExact = v
							} else {
								tAlias = v
							}
						case f.KeyEqualFold(pt, "functionCall"):
							if f.KeyEquals(pt, "functionCall") {
								fcExact = v
							} else {
								fcAlias = v
							}
						case f.KeyEqualFold(pt, "inlineData"):
							if f.KeyEquals(pt, "inlineData") {
								idExact = v
							} else {
								idAlias = v
							}
						case f.KeyEqualFold(pt, "fileData"):
							if f.KeyEquals(pt, "fileData") {
								fdExact = v
							} else {
								fdAlias = v
							}
						case f.KeyEqualFold(pt, "executableCode"):
							if f.KeyEquals(pt, "executableCode") {
								ecExact = v
							} else {
								ecAlias = v
							}
						case f.KeyEqualFold(pt, "codeExecutionResult"):
							if f.KeyEquals(pt, "codeExecutionResult") {
								crExact = v
							} else {
								crAlias = v
							}
						}
						return true
					})
					tRaw := tExact
					if tRaw == nil {
						tRaw = tAlias
					}
					fcRaw := fcExact
					if fcRaw == nil {
						fcRaw = fcAlias
					}
					idRaw := idExact
					if idRaw == nil {
						idRaw = idAlias
					}
					fdRaw := fdExact
					if fdRaw == nil {
						fdRaw = fdAlias
					}
					ecRaw := ecExact
					if ecRaw == nil {
						ecRaw = ecAlias
					}
					crRaw := crExact
					if crRaw == nil {
						crRaw = crAlias
					}
					if jsonStringHasNonSpace(tRaw) ||
						hasJSONValue(fcRaw) || hasJSONValue(idRaw) ||
						hasJSONValue(fdRaw) || hasJSONValue(ecRaw) ||
						hasJSONValue(crRaw) {
						nonEmpty = true
						return false
					}
					return true
				})
				return !nonEmpty
			})
			if nonEmpty {
				return false
			}
		}
	default:
		return false
	}

	return isEmptyReplyJSONSlow(proto, trimmed)
}

func isEmptyReplyJSONSlow(proto wire.Protocol, trimmed []byte) bool {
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
				p.resetEvent()
				return sseDecisionContinue, nil
			}
			return p.classifyPayload(payload)
		}
		p.eventName = ""
	case line[0] == ':':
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
		if !p.hasData {
			t := bytes.TrimSpace(line)
			if len(t) > 0 && t[0] == '{' && bytes.Contains(t, []byte(`"error"`)) && json.Valid(t) && isSSEErrorPayload("error", t) {
				return sseDecisionError, nonNilCopy(t)
			}
		}
	}
	return sseDecisionContinue, nil
}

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
			p.trailTracker.malformed = true
		}
	}
	return sseDecisionContinue, nil
}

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

// external: Anthropic returns 400 rejecting thinking.type="enabled" on adaptive-only models (e.g. Claude 4.7).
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

var (
	adaptiveThinkingDefaultRaw = []byte(`{"display":"summarized","type":"adaptive"}`)
	effortLowObjRaw            = []byte(`{"effort":"low"}`)
	effortMediumObjRaw         = []byte(`{"effort":"medium"}`)
	effortHighObjRaw           = []byte(`{"effort":"high"}`)
	effortMaxObjRaw            = []byte(`{"effort":"max"}`)
	effortLowValRaw            = []byte(`"low"`)
	effortMediumValRaw         = []byte(`"medium"`)
	effortHighValRaw           = []byte(`"high"`)
	effortMaxValRaw            = []byte(`"max"`)
)

func rewriteThinkingAdaptive(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte(`"thinking"`)) {
		return nil, false
	}
	var topBuf [16]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, topBuf[:])
	if !ok {
		return nil, false
	}
	var fields []wire.TopLevelField
	if !overflow {
		fields = topBuf[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return nil, false
		}
		fields = obj.Fields
	}
	var rawThinking, rawOutputConfig []byte
	for i := range fields {
		f := &fields[i]
		switch {
		case f.KeyEquals(body, "thinking"):
			rawThinking = f.ValRaw(body)
		case f.KeyEquals(body, "output_config"):
			rawOutputConfig = f.ValRaw(body)
		}
	}
	if len(rawThinking) < 2 || rawThinking[0] != '{' {
		return nil, false
	}
	var thBuf [8]wire.TopLevelField
	tn, tOver, ok := wire.ScanTopLevelFields(rawThinking, thBuf[:])
	if !ok {
		return nil, false
	}
	var thFields []wire.TopLevelField
	if !tOver {
		thFields = thBuf[:tn]
	} else {
		obj, ok := wire.ParseTopLevelObject(rawThinking)
		if !ok {
			return nil, false
		}
		thFields = obj.Fields
	}
	var rawType, rawBudget, rawDisplay []byte
	for i := range thFields {
		f := &thFields[i]
		switch {
		case f.KeyEquals(rawThinking, "type"):
			rawType = f.ValRaw(rawThinking)
		case f.KeyEquals(rawThinking, "budget_tokens"):
			rawBudget = f.ValRaw(rawThinking)
		case f.KeyEquals(rawThinking, "display"):
			rawDisplay = f.ValRaw(rawThinking)
		}
	}
	if !wire.JSONStringEquals(rawType, "enabled") {
		return nil, false
	}

	budget := int64(0)
	if len(rawBudget) > 0 && (rawBudget[0] == '-' || (rawBudget[0] >= '0' && rawBudget[0] <= '9')) {
		if v, ok := parseJSONInt(rawBudget); ok {
			budget = int64(v)
		} else if parsed, err := strconv.ParseInt(string(rawBudget), 10, 64); err == nil {
			budget = parsed
		}
	}

	nextThinking := adaptiveThinkingDefaultRaw
	if len(rawDisplay) > 2 && rawDisplay[0] == '"' && rawDisplay[len(rawDisplay)-1] == '"' {
		var dispBuf [96]byte
		b := append(dispBuf[:0], `{"display":`...)
		b = append(b, rawDisplay...)
		b = append(b, `,"type":"adaptive"}`...)
		nextThinking = b
	}

	var ops [2]wire.SpliceOp
	ops[0] = wire.SpliceOp{
		Kind:     wire.SpliceSetExact,
		Key:      "thinking",
		RawValue: nextThinking,
	}
	nOps := 1

	if budget > 0 {
		var effortObj, effortVal []byte
		switch {
		case budget <= 4096:
			effortObj, effortVal = effortLowObjRaw, effortLowValRaw
		case budget <= 12000:
			effortObj, effortVal = effortMediumObjRaw, effortMediumValRaw
		case budget <= 24000:
			effortObj, effortVal = effortHighObjRaw, effortHighValRaw
		default:
			effortObj, effortVal = effortMaxObjRaw, effortMaxValRaw
		}

		hasEffort := false
		var ocFields []wire.TopLevelField
		ocValidObj := false
		if len(rawOutputConfig) >= 2 && rawOutputConfig[0] == '{' {
			var ocBuf [8]wire.TopLevelField
			on, oOver, ok := wire.ScanTopLevelFields(rawOutputConfig, ocBuf[:])
			if ok {
				ocValidObj = true
				if !oOver {
					ocFields = ocBuf[:on]
				} else if obj, ok := wire.ParseTopLevelObject(rawOutputConfig); ok {
					ocFields = obj.Fields
				}
				var rawEffort []byte
				for i := range ocFields {
					if ocFields[i].KeyEquals(rawOutputConfig, "effort") {
						rawEffort = ocFields[i].ValRaw(rawOutputConfig)
					}
				}
				if len(rawEffort) > 2 && rawEffort[0] == '"' && rawEffort[len(rawEffort)-1] == '"' {
					hasEffort = true
				}
			}
		}
		if !hasEffort {
			nextOC := effortObj
			if ocValidObj {
				nextOC = wire.TopLevelObject{Src: rawOutputConfig, Fields: ocFields}.Splice(wire.SpliceOp{
					Kind:     wire.SpliceSetExact,
					Key:      "effort",
					RawValue: effortVal,
				})
			}
			ops[nOps] = wire.SpliceOp{
				Kind:     wire.SpliceSetExact,
				Key:      "output_config",
				RawValue: nextOC,
			}
			nOps++
		}
	}

	return wire.TopLevelObject{Src: body, Fields: fields}.Splice(ops[:nOps]...), true
}

func retryAfter(v string, clk clock.Clock) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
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
