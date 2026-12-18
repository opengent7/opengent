package domain

import (
	"errors"
	"slices"
	"strings"
)

const (
	LLMStatusSucceeded = "succeeded"
	LLMStatusFailed    = "failed"
	LLMStatusDenied    = "denied"
	LLMStatusAborted   = "aborted"
)

const (
	LLMErrorNone                = "none"
	LLMErrorDenied              = "denied"
	LLMErrorBadRequest          = "bad_request"
	LLMErrorUpstreamHTTP        = "upstream_http"
	LLMErrorUpstreamUnreachable = "upstream_unreachable"
	LLMErrorUpstreamStream      = "upstream_stream"
	LLMErrorClientAborted       = "client_aborted"
	LLMErrorInternal            = "internal"
	LLMErrorPluginDisabled      = "plugin_disabled"
	LLMErrorLoopDetected        = "loop_detected"
)

const (
	LLMPathMessages        = "messages"
	LLMPathChatCompletions = "chat_completions"
	LLMPathResponses       = "responses"
	LLMPathModels          = "models"
	LLMPathEmbeddings      = "embeddings"
	LLMPathOther           = "other"
	LLMPathModelGateway    = "model_gateway"
)

const (
	LLMUsageUnknown  = "unknown"
	LLMUsagePartial  = "partial"
	LLMUsageComplete = "complete"
)

const (
	LLMCallerInstance   = "instance"
	LLMCallerVirtualKey = "virtual_key"
)

const (
	LLMTargetTenant   = "tenant"
	LLMTargetPlatform = "platform"
	llmMethodOther    = "other"
	llmFailureStatus  = 400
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

var ErrInvalidLLMRequest = errors.New("invalid model request event")

func LLMMethod(method string) string {
	if slices.Contains(llmMethods, method) {
		return method
	}
	return llmMethodOther
}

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

func ValidLLMErrorClass(s string) bool {
	return slices.Contains(llmErrorClasses, s)
}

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

const (
	LLMAttemptDispatching = "dispatching"
	LLMAttemptUnknown     = "unknown"
)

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
