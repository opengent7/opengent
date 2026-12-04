package domain

import (
	"errors"
	"slices"
	"strings"
)

// 模型请求账本（M6 L 阶段 0）的终态。代换路径（`/p/`）不读取正文，Token 与费用留空（usage_status = unknown）。
const (
	// LLMStatusSucceeded 表示模型请求正常完成。
	LLMStatusSucceeded = "succeeded"
	// LLMStatusFailed 表示模型请求执行失败。
	LLMStatusFailed = "failed"
	// LLMStatusDenied 表示模型请求在调用上游前被拒绝。
	LLMStatusDenied = "denied"
	// LLMStatusAborted 表示模型请求因客户端断开而中止。
	LLMStatusAborted = "aborted"
)

// 模型请求的错误分类：只是协议层面的类别，不携带正文、请求头或上游错误详情。
const (
	// LLMErrorNone 表示模型请求没有错误。
	LLMErrorNone = "none"
	// LLMErrorDenied 表示模型请求被访问规则拒绝。
	LLMErrorDenied = "denied"
	// LLMErrorBadRequest 表示模型请求参数不合法。
	LLMErrorBadRequest = "bad_request"
	// LLMErrorUpstreamHTTP 表示上游返回失败的 HTTP 状态。
	LLMErrorUpstreamHTTP = "upstream_http"
	// LLMErrorUpstreamUnreachable 表示无法连接上游或取得响应。
	LLMErrorUpstreamUnreachable = "upstream_unreachable"
	// LLMErrorUpstreamStream 表示上游响应流中途失败。
	LLMErrorUpstreamStream = "upstream_stream"
	// LLMErrorClientAborted 表示客户端在请求完成前断开。
	LLMErrorClientAborted = "client_aborted"
	// LLMErrorInternal 表示模型请求处理遇到内部错误。
	LLMErrorInternal = "internal"
	// LLMErrorPluginDisabled：路由组的成员都因插件对租户不可用（租户未启用或平台禁止）被跳过，请求被拒绝（status=denied），
	// 不调用上游、没有尝试记录。
	LLMErrorPluginDisabled = "plugin_disabled"
	// LLMErrorLoopDetected：租户开启 model_gateway_loop_guard 后检测到模型回复陷入死循环，网关主动中止回复（D-122）。
	LLMErrorLoopDetected = "loop_detected"
)

// 模型请求的协议路径类别：只按路径归类，不记录完整路径（路径中可能带有资源 ID）。
const (
	// LLMPathMessages 归类 Messages 推理及 Token 计数路径。
	LLMPathMessages = "messages"
	// LLMPathChatCompletions 归类 Chat Completions 推理路径。
	LLMPathChatCompletions = "chat_completions"
	// LLMPathResponses 归类 Responses 推理及其子资源路径。
	LLMPathResponses = "responses"
	// LLMPathModels 归类模型列表及模型子资源路径。
	LLMPathModels = "models"
	// LLMPathEmbeddings 归类嵌入向量请求路径。
	LLMPathEmbeddings = "embeddings"
	// LLMPathOther 归类未被识别的协议路径，避免保存完整 URL。
	LLMPathOther = "other"
	// LLMPathModelGateway 是模型网关路径（`/m/{protocol}/…`，D-077）的请求；阶段 1 骨架只记这一类。
	LLMPathModelGateway = "model_gateway"
)

// 用量状态（usage_status）：complete 为上游报告了用量且回复完整结束；partial 为报告了部分用量但回复中途结束；unknown 为没有
// 报告用量（代换路径不读正文，一律 unknown）。unknown 时 Token 列为空，不能当作 0。
const (
	// LLMUsageUnknown 表示未获得 Token 用量，存储时不能当作零。
	LLMUsageUnknown = "unknown"
	// LLMUsagePartial 表示响应未完整结束，但已取得部分 Token 用量。
	LLMUsagePartial = "partial"
	// LLMUsageComplete 表示已取得 Token 用量且响应完整结束。
	LLMUsageComplete = "complete"
)

// 调用方（caller_kind）：instance 为实例证书（实例内的 Agent），virtual_key 为实例外调用方的虚拟 Key（P1）。
const (
	// LLMCallerInstance 表示调用方由实例证书认证。
	LLMCallerInstance = "instance"
	// LLMCallerVirtualKey 表示调用方由实例外虚拟 Key 认证。
	LLMCallerVirtualKey = "virtual_key"
)

// 执行目标作用域（与 usage_records.target_scope 同义）：资源池实例为 platform。
const (
	// LLMTargetTenant 标记租户执行目标的模型用量。
	LLMTargetTenant = "tenant"
	// LLMTargetPlatform 标记平台资源池实例的模型用量。
	LLMTargetPlatform = "platform"
	llmMethodOther    = "other"
	// 账本把 400 及以上的响应状态归为上游错误。
	llmFailureStatus = 400
)

var (
	llmStatuses     = []string{LLMStatusSucceeded, LLMStatusFailed, LLMStatusDenied, LLMStatusAborted}
	llmErrorClasses = []string{
		LLMErrorNone, LLMErrorDenied, LLMErrorBadRequest, LLMErrorUpstreamHTTP, LLMErrorUpstreamUnreachable,
		LLMErrorUpstreamStream, LLMErrorClientAborted, LLMErrorInternal, LLMErrorPluginDisabled, LLMErrorLoopDetected,
	}
	llmMethods = []string{
		"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS",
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
	case status >= llmFailureStatus:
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
	// LLMAttemptDispatching 表示上游调用已开始、尚未记录终态。
	LLMAttemptDispatching = "dispatching"
	// LLMAttemptUnknown 表示遗留尝试无法确认最终结果，需对账而不能直接重放。
	LLMAttemptUnknown = "unknown"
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
