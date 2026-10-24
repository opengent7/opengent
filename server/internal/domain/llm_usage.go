package domain

import (
	"errors"
	"net/http"
	"slices"
	"strings"
)

// 模型请求账本（M6 L 阶段 0）的终态。代换路径（`/p/`）不读取正文，Token 与费用留空（usage_status = unknown）。
const (
	LLMStatusSucceeded = "succeeded"
	LLMStatusFailed    = "failed"
	LLMStatusDenied    = "denied"
	LLMStatusAborted   = "aborted"
)

// 模型请求的错误分类：只是协议层面的类别，不携带正文、请求头或上游错误详情。
const (
	LLMErrorNone                = "none"
	LLMErrorDenied              = "denied"
	LLMErrorBadRequest          = "bad_request"
	LLMErrorUpstreamHTTP        = "upstream_http"
	LLMErrorUpstreamUnreachable = "upstream_unreachable"
	LLMErrorUpstreamStream      = "upstream_stream"
	LLMErrorClientAborted       = "client_aborted"
	LLMErrorInternal            = "internal"
	// LLMErrorPluginDisabled：路由组的成员都因插件对租户不可用（租户未启用或平台禁止）被跳过，请求被拒绝（status=denied），
	// 不调用上游、没有尝试记录。
	LLMErrorPluginDisabled = "plugin_disabled"
)

// 模型请求的协议路径类别：只按路径归类，不记录完整路径（路径中可能带有资源 ID）。
const (
	LLMPathMessages        = "messages"
	LLMPathChatCompletions = "chat_completions"
	LLMPathResponses       = "responses"
	LLMPathModels          = "models"
	LLMPathEmbeddings      = "embeddings"
	LLMPathOther           = "other"
	// LLMPathModelGateway 是模型网关路径（`/m/{protocol}/…`，D-077）的请求；阶段 1 骨架只记这一类。
	LLMPathModelGateway = "model_gateway"
)

// 用量状态（usage_status）：complete 为上游报告了用量且回复完整结束；partial 为报告了部分用量但回复中途结束；unknown 为没有
// 报告用量（代换路径不读正文，一律 unknown）。unknown 时 Token 列为空，不能当作 0。
const (
	LLMUsageUnknown  = "unknown"
	LLMUsagePartial  = "partial"
	LLMUsageComplete = "complete"
)

// 调用方（caller_kind）：instance 为实例证书（实例内的 Agent），virtual_key 为实例外调用方的虚拟 Key（P1）。
const (
	LLMCallerInstance   = "instance"
	LLMCallerVirtualKey = "virtual_key"
)

// 执行目标作用域（与 usage_records.target_scope 同义）：资源池实例为 platform。
const (
	LLMTargetTenant   = "tenant"
	LLMTargetPlatform = "platform"
	llmMethodOther    = "other"
)

var (
	llmStatuses     = []string{LLMStatusSucceeded, LLMStatusFailed, LLMStatusDenied, LLMStatusAborted}
	llmErrorClasses = []string{
		LLMErrorNone, LLMErrorDenied, LLMErrorBadRequest, LLMErrorUpstreamHTTP, LLMErrorUpstreamUnreachable,
		LLMErrorUpstreamStream, LLMErrorClientAborted, LLMErrorInternal, LLMErrorPluginDisabled,
	}
	llmMethods = []string{
		http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions,
	}
	llmPaths = []string{
		LLMPathMessages, LLMPathChatCompletions, LLMPathResponses, LLMPathModels, LLMPathEmbeddings, LLMPathOther,
		LLMPathModelGateway,
	}
)

// ErrInvalidLLMRequest 表示模型请求事件的取值不合法。
var ErrInvalidLLMRequest = errors.New("invalid model request event")

// LLMMethod 把 HTTP 方法归一为账本允许的取值，其余方法记为 other。
func LLMMethod(method string) string {
	if slices.Contains(llmMethods, method) {
		return method
	}
	return llmMethodOther
}

// LLMProtocolPath 按供应商地址之后的路径归类（例如 `v1/messages`、`chat/completions`）。按最后的有意义片段匹配，
// 避免路径中的资源 ID 影响归类。
func LLMProtocolPath(rest string) string {
	p := "/" + strings.Trim(rest, "/")
	switch {
	case strings.HasSuffix(p, "/chat/completions"):
		return LLMPathChatCompletions
	case strings.HasSuffix(p, "/messages"), strings.HasSuffix(p, "/messages/count_tokens"):
		return LLMPathMessages
	case strings.HasSuffix(p, "/responses"), strings.Contains(p, "/responses/"):
		return LLMPathResponses
	case strings.HasSuffix(p, "/embeddings"):
		return LLMPathEmbeddings
	case strings.HasSuffix(p, "/models"), strings.Contains(p, "/models/"):
		return LLMPathModels
	default:
		return LLMPathOther
	}
}

// LLMOutcome 按代换结果归类终态：clientGone 表示客户端在响应结束前断开；proxyFailed 表示没有拿到上游响应（不可达、
// 超时）；streamBroken 表示响应已开始但中途中断；status 是写给实例的状态码。
func LLMOutcome(status int, proxyFailed, streamBroken, clientGone bool) (outcome, errorClass string) {
	switch {
	case clientGone && (proxyFailed || streamBroken):
		return LLMStatusAborted, LLMErrorClientAborted
	case proxyFailed:
		return LLMStatusFailed, LLMErrorUpstreamUnreachable
	case streamBroken:
		return LLMStatusFailed, LLMErrorUpstreamStream
	case status >= http.StatusBadRequest:
		return LLMStatusFailed, LLMErrorUpstreamHTTP
	default:
		return LLMStatusSucceeded, LLMErrorNone
	}
}

// ValidateLLMUsage 校验用量状态与 Token：unknown 时 Token 必须为 0（写入为空），其余状态 Token 不能为负。
func ValidateLLMUsage(status string, tokens ...int64) error {
	switch status {
	case "", LLMUsageUnknown:
		for _, n := range tokens {
			if n != 0 {
				return ErrInvalidLLMRequest
			}
		}
	case LLMUsagePartial, LLMUsageComplete:
		for _, n := range tokens {
			if n < 0 {
				return ErrInvalidLLMRequest
			}
		}
	default:
		return ErrInvalidLLMRequest
	}
	return nil
}

// ValidateLLMRequest 校验写入只追加账本的取值。
func ValidateLLMRequest(status, errorClass, method, protocolPath, targetScope string, statusCode int32) error {
	switch {
	case !slices.Contains(llmStatuses, status), !slices.Contains(llmErrorClasses, errorClass),
		method != llmMethodOther && !slices.Contains(llmMethods, method), !slices.Contains(llmPaths, protocolPath),
		targetScope != LLMTargetTenant && targetScope != LLMTargetPlatform, statusCode < 100 || statusCode > 599,
		(status == LLMStatusSucceeded) != (errorClass == LLMErrorNone):
		return ErrInvalidLLMRequest
	}
	return nil
}

// 模型网关尝试记录（llm_attempts，M6 L 阶段 1）的状态：调用上游之前写入 dispatching，结束后改为 succeeded / failed /
// aborted；进程崩溃或终态没有写入、超过阈值仍为 dispatching 的由周期任务标为 unknown（待对账，不重放、不当作未消费）。
const (
	LLMAttemptDispatching = "dispatching"
	LLMAttemptUnknown     = "unknown"
)

// ValidateLLMAttemptResult 校验尝试的终态：只能是 succeeded / failed / aborted（denied 与 plugin_disabled 只出现在请求终态上：
// 被拒绝的请求不调用上游，没有尝试），成功与错误类别 none 互为充要，状态码为 0（没有上游响应）或 100–599，耗时不能为负。
func ValidateLLMAttemptResult(status, errorClass string, statusCode int32, latencyMS, firstByteMS int64) error {
	switch {
	case status != LLMStatusSucceeded && status != LLMStatusFailed && status != LLMStatusAborted,
		!slices.Contains(llmErrorClasses, errorClass), errorClass == LLMErrorDenied, errorClass == LLMErrorPluginDisabled,
		(status == LLMStatusSucceeded) != (errorClass == LLMErrorNone),
		statusCode != 0 && (statusCode < 100 || statusCode > 599), latencyMS < 0, firstByteMS < 0:
		return ErrInvalidLLMRequest
	}
	return nil
}
