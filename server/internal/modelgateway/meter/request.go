package meter

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 固定哨兵错误，绝不包装 JSON 解码错误以免泄露请求片段。
var ErrInvalidRequest = errors.New("request body is not a valid model request")

type RequestMeta struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

func scanTopFields(body []byte, backing []wire.TopLevelField) ([]wire.TopLevelField, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(body, backing)
	if !ok {
		return nil, false
	}
	if !overflow {
		return backing[:n], true
	}
	obj, ok := wire.ParseTopLevelObject(body)
	if !ok {
		return nil, false
	}
	return obj.Fields, true
}

func ReadRequestMeta(body []byte) (RequestMeta, error) {
	var backing [32]wire.TopLevelField
	fields, ok := scanTopFields(body, backing[:])
	if !ok {
		return RequestMeta{}, ErrInvalidRequest
	}
	return ReadRequestMetaFromFields(body, fields)
}

// ReadRequestMetaFromFields extracts RequestMeta from pre-scanned top-level JSON spans
// without decoding unrelated payload fields (such as messages or tools).
func ReadRequestMetaFromFields(body []byte, fields []wire.TopLevelField) (RequestMeta, error) {
	var m RequestMeta
	var modelExact, streamExact bool
	for i := range fields {
		f := &fields[i]
		switch {
		case f.KeyEquals(body, "model"):
			if err := json.Unmarshal(f.ValRaw(body), &m.Model); err != nil {
				return RequestMeta{}, ErrInvalidRequest
			}
			modelExact = true
		case !modelExact && f.KeyEqualFold(body, "model"):
			if err := json.Unmarshal(f.ValRaw(body), &m.Model); err != nil {
				return RequestMeta{}, ErrInvalidRequest
			}
		case f.KeyEquals(body, "stream"):
			if err := json.Unmarshal(f.ValRaw(body), &m.Stream); err != nil {
				return RequestMeta{}, ErrInvalidRequest
			}
			streamExact = true
		case !streamExact && f.KeyEqualFold(body, "stream"):
			if err := json.Unmarshal(f.ValRaw(body), &m.Stream); err != nil {
				return RequestMeta{}, ErrInvalidRequest
			}
		}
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
	var backing [32]wire.TopLevelField
	fields, ok := scanTopFields(body, backing[:])
	if !ok {
		return ResponsesState{}, ErrInvalidRequest
	}
	return ReadResponsesStateFromFields(body, fields)
}

// ReadResponsesStateFromFields extracts ResponsesState from pre-scanned top-level JSON spans
// without decoding unrelated payload fields.
func ReadResponsesStateFromFields(body []byte, fields []wire.TopLevelField) (ResponsesState, error) {
	var s ResponsesState
	var prevExact, storeExact, convExact bool
	for i := range fields {
		f := &fields[i]
		raw := f.ValRaw(body)
		switch {
		case f.KeyEquals(body, "previous_response_id") || (!prevExact && f.KeyEqualFold(body, "previous_response_id")):
			var prev *string
			if err := json.Unmarshal(raw, &prev); err != nil {
				return ResponsesState{}, ErrInvalidRequest
			}
			if prev != nil {
				s.PreviousResponseID = *prev
			} else {
				s.PreviousResponseID = ""
			}
			if f.KeyEquals(body, "previous_response_id") {
				prevExact = true
			}
		case f.KeyEquals(body, "store") || (!storeExact && f.KeyEqualFold(body, "store")):
			var st *bool
			if err := json.Unmarshal(raw, &st); err != nil {
				return ResponsesState{}, ErrInvalidRequest
			}
			s.Store = st
			if f.KeyEquals(body, "store") {
				storeExact = true
			}
		case f.KeyEquals(body, "conversation") || (!convExact && f.KeyEqualFold(body, "conversation")):
			trimmed := bytes.TrimSpace(raw)
			s.Conversation = len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
			if f.KeyEquals(body, "conversation") {
				convExact = true
			}
		}
	}
	return s, nil
}
