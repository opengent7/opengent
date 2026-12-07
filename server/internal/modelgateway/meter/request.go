package meter

import (
	"encoding/json"
	"errors"
)

// 固定哨兵错误，绝不包装 JSON 解码错误以免泄露请求片段。
var ErrInvalidRequest = errors.New("request body is not a valid model request")

type RequestMeta struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

func ReadRequestMeta(body []byte) (RequestMeta, error) {
	var m RequestMeta
	if err := json.Unmarshal(body, &m); err != nil {
		return RequestMeta{}, ErrInvalidRequest
	}
	return m, nil
}

type ResponsesState struct {
	PreviousResponseID string
	// 仅判断字段是否存在，不读取其内容。
	Conversation bool
	// Store 为 nil 时上游默认保存回复。
	Store *bool
}

func (s ResponsesState) Stored() bool {
	return s.Store == nil || *s.Store
}

func (s ResponsesState) Stateful() bool {
	return s.PreviousResponseID != "" || s.Conversation
}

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
