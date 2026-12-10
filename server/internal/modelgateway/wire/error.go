// 来源：yetone/magpie internal/gateway/gateway.go 的 writeError / writeJSON@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package wire

import (
	"encoding/json"
	"net/http"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func errorType(proto Protocol, status int) string {
	switch {
	case status == http.StatusBadRequest:
		return "invalid_request_error"
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusNotFound:
		return "not_found_error"
	case status == http.StatusRequestEntityTooLarge && proto == Anthropic:
		return "request_too_large"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == 529:
		return "overloaded_error"
	}
	return "api_error"
}

func geminiStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	default:
		if status >= 500 {
			return "INTERNAL"
		}
		return "INVALID_ARGUMENT"
	}
}

// message 须为固定文案（绝不含请求或上游内容）；客户端按 errs.Code 判定。
func WriteError(w http.ResponseWriter, proto Protocol, status int, code errs.Code, message string) {
	typ := errorType(proto, status)
	var v any
	switch proto {
	case Anthropic:
		v = map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": message, "code": code}}
	case Gemini:
		v = map[string]any{"error": map[string]any{"code": status, "message": message, "status": geminiStatus(status)}}
	default:
		v = map[string]any{"error": map[string]any{"message": message, "type": typ, "code": code, "param": nil}}
	}
	writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}
