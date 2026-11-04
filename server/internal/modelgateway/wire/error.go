// 来源：yetone/magpie internal/gateway/gateway.go 的 writeError / writeJSON@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：只写 OpenGent 自己的文案与错误码（errs.Code），不拼接上游错误正文；去掉按上游文案判断"上下文过长"的
// 改写（tooLong）与 413 的提示；去掉 gemini 格式。

package wire

import (
	"encoding/json"
	"net/http"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// errorType 按状态码给出协议约定的错误类型（Agent 按它决定是否重试）。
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

// WriteError 按协议的错误格式写出网关自己的错误：Anthropic 为 `{"type":"error","error":{"type","message","code"}}`，
// OpenAI 兼容协议为 `{"error":{"message","type","code","param"}}`。message 必须是 OpenGent 的固定文案，不得包含
// 请求或上游响应的内容；code 是 errs 中登记的错误码（客户端按它判断，不解析 message）。
func WriteError(w http.ResponseWriter, proto Protocol, status int, code errs.Code, message string) {
	typ := errorType(proto, status)
	var v any
	switch proto {
	case Anthropic:
		v = map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": message, "code": code}}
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
