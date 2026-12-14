package modelgateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// 协议级错误分类，与 domain.LLMError* 对齐，不含正文/头/上游详情。
type ErrorClass string

const (
	ErrorBadRequest          ErrorClass = "bad_request"
	ErrorAuth                ErrorClass = "auth"
	ErrorRateLimited         ErrorClass = "rate_limited"
	ErrorUpstreamHTTP        ErrorClass = "upstream_http"
	ErrorUpstreamUnreachable ErrorClass = "upstream_unreachable"
	ErrorUpstreamStream      ErrorClass = "upstream_stream"
	ErrorLoopDetected        ErrorClass = "loop_detected"
	ErrorClientAborted       ErrorClass = "client_aborted"
	// 能力不支持时必须显式返回，不得以空结果伪装成功。
	ErrorUnsupported ErrorClass = "unsupported"
	ErrorInternal    ErrorClass = "internal"
	// D-144: 确定性 Replay 插件失配，绝不重试或回退真实模型。
	ErrorReplayUnmatched ErrorClass = "replay_unmatched"

	// 管理通道专用错误分类，从不用于推理失败切换。

	ErrorManagementNotConfigured ErrorClass = "management_not_configured"
	// 后端拒绝管理凭据（401/403），Host 对该凭据熔断直到更新。
	ErrorManagementForbidden ErrorClass = "management_forbidden"
	ErrorIsolationRequired   ErrorClass = "isolation_required"
	ErrorBackendPrecondition ErrorClass = "backend_precondition"
)

func (c ErrorClass) Retryable() bool {
	switch c {
	case ErrorAuth, ErrorRateLimited, ErrorUpstreamHTTP, ErrorUpstreamUnreachable:
		return true
	}
	return false
}

// Error() 仅输出分类与状态码；cause 仅供 errors.Is/As 判断，避免上游地址或正文片段进入日志。
type Error struct {
	Class      ErrorClass
	StatusCode int
	RetryAfter time.Duration
	// 仅冷却（账户 × 模型），不影响同账户其他模型。
	ModelScoped bool
	// 永久额度耗尽：推进 drain 游标并排除出 patience 重试。
	QuotaExhausted bool
	// 流式首内容超时放弃；单次不冷却，连续两次按模型冷却。
	SlowStart bool
	// 原生订阅 OAuth access token 已提前失效（401 token_expired），Gateway 可单次强制刷新后重试。
	TokenExpired bool
	// 原生订阅 OAuth 凭据已被上游吊销（401 token_revoked / refresh_token_invalidated），需标记账户 error，不重试。
	TokenRevoked bool
	// 上游按条款或频控临时限制该订阅账户（如 GitHub Copilot 403 ToS），冷却账户而不标记签出。
	Restricted bool
	// D-129 双层开启 upstream_error_echo 时附加的脱敏有界上游错误摘要；Error() 绝不输出该字段。
	Detail string
	cause  error
}

func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return "model gateway: " + string(e.Class) + " (upstream status " + strconv.Itoa(e.StatusCode) + ")"
	}
	return "model gateway: " + string(e.Class)
}

// 仅供 errors.Is/As 检查，调用方不得直接记录底层原因。
func (e *Error) Unwrap() error { return e.cause }

func NewError(class ErrorClass, statusCode int, cause error) *Error {
	return &Error{Class: class, StatusCode: statusCode, cause: cause}
}

var ErrUnsupported = &Error{Class: ErrorUnsupported}

func ClassifyStatus(status int) ErrorClass {
	switch {
	case status < http.StatusBadRequest:
		return ""
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ErrorAuth
	case status == http.StatusTooManyRequests:
		return ErrorRateLimited
	case status < http.StatusInternalServerError:
		return ErrorBadRequest
	default:
		return ErrorUpstreamHTTP
	}
}

func Classify(err error) ErrorClass {
	var e *Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &e):
		return e.Class
	case errors.Is(err, context.Canceled):
		return ErrorClientAborted
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorUpstreamUnreachable
	default:
		return ErrorInternal
	}
}

func IsQuotaExhausted(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.QuotaExhausted
}

func IsSlowStart(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.SlowStart
}

func IsTokenExpired(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.TokenExpired
}

func IsTokenRevoked(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.TokenRevoked
}

func IsRestricted(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Restricted
}
