package native

import (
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
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// maxErrorBody 是在内存中分类上游错误时最多读取的字节数（新写，D-078）。
const maxErrorBody = 64 << 10

// upstreamError classifies a failed upstream reply (status ≥ 400): by its status (modelgateway.ClassifyStatus),
// refined in memory by the error type the body names — only `type` / `code` of the error object, never its
// message — and its Retry-After header. The body is read up to maxErrorBody, kept nowhere, and never passed
// to the client or into the error.
func upstreamError(res *http.Response, clk clock.Clock) *modelgateway.Error {
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
	e := modelgateway.NewError(classifyError(res.StatusCode, body), res.StatusCode, nil)
	e.RetryAfter = retryAfter(res.Header.Get("Retry-After"), clk)
	clear(body)
	return e
}

// classifyError is the class of a failed reply: a type that names the credential refused is auth, one that
// names a limit is rate_limited, an overload is upstream_http (retryable); otherwise the status decides.
func classifyError(status int, body []byte) modelgateway.ErrorClass {
	class := modelgateway.ClassifyStatus(status)
	if class == "" {
		return modelgateway.ErrorUpstreamHTTP
	}
	for _, t := range errorTypes(body) {
		switch strings.ToLower(t) {
		case "authentication_error", "permission_error", "invalid_api_key", "invalid_authentication", "unauthorized":
			return modelgateway.ErrorAuth
		case "rate_limit_error", "rate_limit_exceeded", "insufficient_quota", "quota_exceeded", "billing_error":
			return modelgateway.ErrorRateLimited
		case "overloaded_error", "server_error", "api_error":
			if class == modelgateway.ErrorBadRequest {
				return modelgateway.ErrorUpstreamHTTP
			}
		}
	}
	return class
}

// errorTypes reads only the type and code of an error body: Anthropic's {"type":"error","error":{"type"}},
// OpenAI's {"error":{"type","code"}}. Nothing else of the body is decoded.
func errorTypes(body []byte) []string {
	if !bytes.Contains(body, []byte(`"error"`)) {
		return nil
	}
	var v struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	var inner struct {
		Type string `json:"type"`
		Code any    `json:"code"`
	}
	if json.Unmarshal(v.Error, &inner) != nil {
		return nil
	}
	out := []string{inner.Type}
	if s, ok := inner.Code.(string); ok {
		out = append(out, s)
	}
	return out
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
	case modelgateway.ErrorInternal:
		code, msg, fallback = errs.CodeInternal, "the model gateway failed", http.StatusInternalServerError
	}
	if status < http.StatusBadRequest {
		status = fallback
	}
	wire.WriteError(w, proto, status, code, msg)
}
