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
