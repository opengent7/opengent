package opengent

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// APIError 是平台 API 返回的错误（AGENTS.md §7）。以 Code 判断错误类型（CodeXxx 常量），不要解析 Message。
type APIError struct {
	// Status 是 HTTP 状态码。
	Status int
	// Code 是错误码；可能是更新版本服务端新增的错误码。
	Code string
	// Message 是服务端按请求语言返回的错误说明，不用于程序判断。
	Message string
	// Details 是错误码对应的结构化补充信息。
	Details map[string]any
	// RequestID 用于关联服务端日志，优先取响应体，其次取 X-Request-Id。
	RequestID string
}

// Error 返回包含 HTTP 状态、错误码与请求标识（若有）的错误说明。
func (e *APIError) Error() string {
	if e.RequestID != "" {
		return fmt.Sprintf("opengent: %d %s: %s (request %s)", e.Status, e.Code, e.Message, e.RequestID)
	}
	return fmt.Sprintf("opengent: %d %s: %s", e.Status, e.Code, e.Message)
}

func newAPIError(resp *http.Response, body []byte) *APIError {
	var payload struct {
		Error *struct {
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			Details   map[string]any `json:"details"`
			RequestID string         `json:"request_id"`
		} `json:"error"`
	}
	e := &APIError{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id"), Details: map[string]any{}}
	if json.Unmarshal(body, &payload) == nil && payload.Error != nil && payload.Error.Code != "" {
		e.Code, e.Message = payload.Error.Code, payload.Error.Message
		if payload.Error.Details != nil {
			e.Details = payload.Error.Details
		}
		if payload.Error.RequestID != "" {
			e.RequestID = payload.Error.RequestID
		}
		return e
	}
	e.Code = "UNKNOWN"
	if resp.StatusCode >= 500 {
		e.Code = CodeInternal
	}
	e.Message = http.StatusText(resp.StatusCode)
	return e
}

// OperationError 表示等待的异步操作失败。
type OperationError struct {
	// OperationID 是失败操作的标识，用于查询与排障。
	OperationID string
	// Code 是失败原因码（例如 NO_CAPACITY）。
	Code string
	// Message 是服务端提供的失败说明；未提供时使用默认说明。
	Message string
}

// Error 返回操作标识及其失败原因。
func (e *OperationError) Error() string {
	return fmt.Sprintf("opengent: operation %s failed: %s: %s", e.OperationID, e.Code, e.Message)
}
