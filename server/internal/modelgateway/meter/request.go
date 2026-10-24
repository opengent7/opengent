package meter

import (
	"encoding/json"
	"errors"
)

// ErrInvalidRequest 表示请求体不是 JSON 对象，或 model / stream 的类型不对。它是固定的哨兵错误，不包装 JSON 解码器的
// 错误（解码器的错误文本可能带有请求内容的片段）。
var ErrInvalidRequest = errors.New("request body is not a valid model request")

// RequestMeta 是请求中 D-076 白名单内的值。
type RequestMeta struct {
	// Model 是客户端请求的模型（路由依据）；为空表示请求没有指定。
	Model string `json:"model"`
	// Stream 表示客户端请求流式响应。
	Stream bool `json:"stream"`
}

// ReadRequestMeta 只从请求体中解码 `model` 与 `stream`（新写，不来自上游）。其余字段只被 JSON 解码器跳过，不进入
// 返回值；错误只返回 ErrInvalidRequest。
func ReadRequestMeta(body []byte) (RequestMeta, error) {
	var m RequestMeta
	if err := json.Unmarshal(body, &m); err != nil {
		return RequestMeta{}, ErrInvalidRequest
	}
	return m, nil
}

// ResponsesState 是 OpenAI Responses 请求中与上游保存状态有关的白名单字段（D-085）：只用于判断请求是否继续上游保存的回复、
// 回复是否会被上游保存，不读取其他内容。
type ResponsesState struct {
	// PreviousResponseID 是 previous_response_id（继续上游保存的一次回复）；没有时为空。
	PreviousResponseID string
	// Conversation 表示请求带有 conversation（上游的会话对象，只判断是否存在，不读取其内容）。
	Conversation bool
	// Store 是 store；没有该字段时为 nil（上游默认保存回复）。
	Store *bool
}

// Stored 报告上游是否会保存这次回复（store 缺省或为 true），即回复的 ID 之后可以作为 previous_response_id。
func (s ResponsesState) Stored() bool {
	return s.Store == nil || *s.Store
}

// Stateful 报告请求是否依赖上游保存的状态（previous_response_id 或 conversation）。
func (s ResponsesState) Stateful() bool {
	return s.PreviousResponseID != "" || s.Conversation
}

// ReadResponsesState 只从 Responses 请求体中解码 previous_response_id、store 与 conversation 是否存在（新写，不来自上游）。
// 其余字段只被 JSON 解码器跳过；conversation 以原始 JSON 判断是否存在（不解码其内容）。类型不对时返回 ErrInvalidRequest。
func ReadResponsesState(body []byte) (ResponsesState, error) {
	var v struct {
		PreviousResponseID *string         `json:"previous_response_id"`
		Store              *bool           `json:"store"`
		Conversation       json.RawMessage `json:"conversation"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return ResponsesState{}, ErrInvalidRequest
	}
	s := ResponsesState{Store: v.Store}
	if v.PreviousResponseID != nil {
		s.PreviousResponseID = *v.PreviousResponseID
	}
	if c := v.Conversation; len(c) > 0 && string(c) != "null" {
		s.Conversation = true
	}
	return s, nil
}
