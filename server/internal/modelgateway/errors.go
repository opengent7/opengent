package modelgateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// ErrorClass 是插件错误的分类：只有协议层面的类别，不携带正文、请求头或上游错误详情。取值与请求账本的错误分类
// （domain.LLMError*）对齐，另加 Host 判断能力与重试所需的类别。
type ErrorClass string

const (
	// ErrorBadRequest 表示请求不合法（上游 400 / 404 / 413 / 422，或 Host 校验失败）。不切换上游。
	ErrorBadRequest ErrorClass = "bad_request"
	// ErrorAuth 表示上游拒绝凭据（401 / 403）。切换上游，账户需要管理员处理。
	ErrorAuth ErrorClass = "auth"
	// ErrorRateLimited 表示上游限流或额度用尽（429）。可在首字节前切换上游。
	ErrorRateLimited ErrorClass = "rate_limited"
	// ErrorUpstreamHTTP 表示上游 5xx 等其他失败状态。可在首字节前切换上游。
	ErrorUpstreamHTTP ErrorClass = "upstream_http"
	// ErrorUpstreamUnreachable 表示没有拿到上游响应（连接失败、超时）。可在首字节前切换上游。
	ErrorUpstreamUnreachable ErrorClass = "upstream_unreachable"
	// ErrorUpstreamStream 表示响应已开始但中途中断，或流内出现错误事件。不再切换。
	ErrorUpstreamStream ErrorClass = "upstream_stream"
	// ErrorLoopDetected 表示租户开启 loop_guard 后检测到模型回复陷入死循环，网关主动中止流（D-122）。不再切换。
	ErrorLoopDetected ErrorClass = "loop_detected"
	// ErrorClientAborted 表示客户端断开或 ctx 取消。
	ErrorClientAborted ErrorClass = "client_aborted"
	// ErrorUnsupported 表示插件或上游不具备所需能力（契约要求明确返回，不以空结果伪装成功）。
	ErrorUnsupported ErrorClass = "unsupported"
	// ErrorInternal 表示插件内部错误。
	ErrorInternal ErrorClass = "internal"

	// 管理通道（plan §6.1.1）的分类，只出现在管理读取 / 写入中，从不用于推理的失败切换。

	// ErrorManagementNotConfigured 表示能力需要管理凭据，而连接没有配置。
	ErrorManagementNotConfigured ErrorClass = "management_not_configured"
	// ErrorManagementForbidden 表示后端拒绝了管理请求的凭据（401 / 403）；Host 随即对该凭据熔断，直到凭据被更新。
	ErrorManagementForbidden ErrorClass = "management_forbidden"
	// ErrorIsolationRequired 表示能力需要 self / dedicated 级别，而连接不满足对应的隔离条件。
	ErrorIsolationRequired ErrorClass = "isolation_required"
	// ErrorBackendPrecondition 表示后端的前置条件未满足（如 Sub2API 423 合规确认、412 ETag 漂移、409）。
	ErrorBackendPrecondition ErrorClass = "backend_precondition"
)

// Retryable 表示首字节之前可以换一个上游重试。
func (c ErrorClass) Retryable() bool {
	switch c {
	case ErrorAuth, ErrorRateLimited, ErrorUpstreamHTTP, ErrorUpstreamUnreachable:
		return true
	}
	return false
}

// Error 是插件返回的错误。Error() 只由分类与状态码组成，cause 只供 errors.Is / As 判断，不出现在文本中（上游错误里
// 可能带有地址或正文片段）。
type Error struct {
	Class ErrorClass
	// StatusCode 是上游的 HTTP 状态码；没有上游响应时为 0。
	StatusCode int
	// RetryAfter 取自上游的 Retry-After 头；没有时为 0。
	RetryAfter time.Duration
	// ModelScoped 为 true 表示该错误仅针对当前模型（如多模型池中单模型限流/过载/暂不可用），
	// 调度器只冷却“账户 × 模型”，不影响同一账户下的其他模型（D-122）。
	ModelScoped bool
	// QuotaExhausted 为 true 表示上游明确返回额度/余额耗尽（insufficient_quota、billing_error、余额不足等），
	// 用于 drain 策略推进到下一个候选，以及 patience 重试排除永久性额度耗尽（D-124）。
	QuotaExhausted bool
	// SlowStart 为 true 表示流式请求在首内容超时内未收到任何内容事件而主动放弃（D-124）：
	// 单次慢启动不立即冷却，连续两次才按模型冷却（与 Magpie restSlow 对齐）。
	SlowStart bool
	cause     error
}

// Error 只输出错误分类与状态码，避免底层错误中的地址、凭据或正文进入日志。
func (e *Error) Error() string {
	if e.StatusCode != 0 {
		return "model gateway: " + string(e.Class) + " (upstream status " + strconv.Itoa(e.StatusCode) + ")"
	}
	return "model gateway: " + string(e.Class)
}

// Unwrap 供 errors.Is / As 检查底层原因；调用方不得将该原因直接记录到日志。
func (e *Error) Unwrap() error { return e.cause }

// NewError 创建错误；cause 可为 nil。
func NewError(class ErrorClass, statusCode int, cause error) *Error {
	return &Error{Class: class, StatusCode: statusCode, cause: cause}
}

// ErrUnsupported 表示插件不具备所需能力。
var ErrUnsupported = &Error{Class: ErrorUnsupported}

// ClassifyStatus 只按上游 HTTP 状态码分类（plan §6.3.2：失败分类只看状态码与响应头，不读错误正文）。2xx / 3xx 返回 ""。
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

// Classify 返回错误的分类：*Error 取其 Class；ctx 取消视为客户端中止；期限到达视为上游不可达；其余为 internal。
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

// IsQuotaExhausted 报告错误是否表示额度/余额耗尽（D-124）。
func IsQuotaExhausted(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.QuotaExhausted
}

// IsSlowStart 报告错误是否由流式首内容超时触发（D-124）。
func IsSlowStart(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.SlowStart
}
