package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const maxFeatureWalkDepth = 16

// Features 是一次模型网关请求在纯内存中提取的瞬态结构特征（仅用于声明式策略条件匹配，绝不记录或落盘）。
type Features struct {
	HasTools     bool
	HasImages    bool
	MessageChars int
}

// ExtractFeatures 直接在原始 JSON 树上提取策略条件所需的结构特征（使用 json.Decoder + UseNumber，避免浮点数/科学计数法
// 触发强类型 int 解码失败，同时覆盖 Anthropic 服务端工具与 Responses 内置工具）。若请求体不是合法的单个 JSON 对象则返回 false，
// 由调用方按 fail-closed 拒绝，绝不把解析失败伪装成全零特征。
func ExtractFeatures(proto wire.Protocol, body []byte) (Features, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Features{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return Features{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Features{}, false
	}

	var f Features
	if tools, ok := obj["tools"].([]any); ok && len(tools) > 0 {
		f.HasTools = true
	}
	if proto == wire.Chat {
		if fns, ok := obj["functions"].([]any); ok && len(fns) > 0 {
			f.HasTools = true
		}
	}

	switch proto {
	case wire.Anthropic:
		walkContentValue(obj["system"], &f, 0)
		walkMessages(obj["messages"], &f, 0)
	case wire.Responses:
		walkContentValue(obj["instructions"], &f, 0)
		walkResponsesInput(obj["input"], &f, 0)
	default: // wire.Chat
		walkMessages(obj["messages"], &f, 0)
	}
	return f, true
}

func walkMessages(v any, f *Features, depth int) {
	if depth >= maxFeatureWalkDepth {
		return
	}
	arr, ok := v.([]any)
	if !ok {
		return
	}
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if content, exists := m["content"]; exists {
			walkContentValue(content, f, depth+1)
		}
	}
}

func walkResponsesInput(v any, f *Features, depth int) {
	if depth >= maxFeatureWalkDepth {
		return
	}
	switch x := v.(type) {
	case string:
		f.MessageChars += len(x)
	case []any:
		for _, item := range x {
			walkContentValue(item, f, depth+1)
		}
	case map[string]any:
		walkContentValue(x, f, depth+1)
	}
}

func walkContentValue(v any, f *Features, depth int) {
	if depth >= maxFeatureWalkDepth || v == nil {
		return
	}
	switch x := v.(type) {
	case string:
		f.MessageChars += len(x)
	case []any:
		for _, el := range x {
			walkContentValue(el, f, depth+1)
		}
	case map[string]any:
		typ, _ := x["type"].(string)
		switch typ {
		case "image", "image_url", "input_image", "file", "input_file", "document", "input_audio":
			f.HasImages = true
		}
		if imgURL, exists := x["image_url"]; exists && imgURL != nil {
			f.HasImages = true
		}
		if txt, ok := x["text"].(string); ok {
			f.MessageChars += len(txt)
		}
		if content, exists := x["content"]; exists {
			walkContentValue(content, f, depth+1)
		}
		if out, exists := x["output"]; exists {
			walkContentValue(out, f, depth+1)
		}
	}
}
