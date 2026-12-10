package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const maxFeatureWalkDepth = 16

type Features struct {
	HasTools     bool
	HasImages    bool
	MessageChars int
}

// 使用 UseNumber + EqualFold 遍历顶层所有重复键防绕过；非单个合法 JSON 对象返回 false（fail-closed）。
func ExtractFeatures(proto wire.Protocol, body []byte) (Features, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Features{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return Features{}, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return Features{}, false
	}

	var f Features
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return Features{}, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return Features{}, false
		}
		var val any
		if err := dec.Decode(&val); err != nil {
			return Features{}, false
		}
		switch {
		case strings.EqualFold(key, "tools"):
			if tools, ok := val.([]any); ok && len(tools) > 0 {
				f.HasTools = true
			}
		case proto == wire.Chat && strings.EqualFold(key, "functions"):
			if fns, ok := val.([]any); ok && len(fns) > 0 {
				f.HasTools = true
			}
		case proto == wire.Anthropic && strings.EqualFold(key, "system"):
			walkContentValue(val, &f, 0)
		case (proto == wire.Anthropic || proto == wire.Chat) && strings.EqualFold(key, "messages"):
			walkMessages(val, &f, 0)
		case proto == wire.Responses && strings.EqualFold(key, "instructions"):
			walkContentValue(val, &f, 0)
		case proto == wire.Responses && strings.EqualFold(key, "input"):
			walkResponsesInput(val, &f, 0)
		case proto == wire.Gemini && (strings.EqualFold(key, "systemInstruction") || strings.EqualFold(key, "system_instruction")):
			walkGeminiContent(val, &f, 0)
		case proto == wire.Gemini && strings.EqualFold(key, "contents"):
			walkGeminiContent(val, &f, 0)
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return Features{}, false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return Features{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Features{}, false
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
		for k, val := range m {
			if strings.EqualFold(k, "content") {
				walkContentValue(val, f, depth+1)
			}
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
			checkResponsesInputToolSearch(item, f)
			walkContentValue(item, f, depth+1)
		}
	case map[string]any:
		checkResponsesInputToolSearch(x, f)
		walkContentValue(x, f, depth+1)
	}
}

// translate/responses.go 会展开 tool_search_output.tools，须同样计入 HasTools。
func checkResponsesInputToolSearch(item any, f *Features) {
	m, ok := item.(map[string]any)
	if !ok {
		return
	}
	isToolSearch := false
	hasNonEmptyTools := false
	for k, val := range m {
		if strings.EqualFold(k, "type") {
			if s, ok := val.(string); ok && strings.EqualFold(s, "tool_search_output") {
				isToolSearch = true
			}
		} else if strings.EqualFold(k, "tools") {
			if arr, ok := val.([]any); ok && len(arr) > 0 {
				hasNonEmptyTools = true
			}
		}
	}
	if isToolSearch && hasNonEmptyTools {
		f.HasTools = true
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
		for k, val := range x {
			switch {
			case strings.EqualFold(k, "type"):
				if typ, ok := val.(string); ok {
					switch strings.ToLower(typ) {
					case "image", "image_url", "input_image", "file", "input_file", "document", "input_audio":
						f.HasImages = true
					}
				}
			case strings.EqualFold(k, "image_url"):
				if val != nil {
					f.HasImages = true
				}
			case strings.EqualFold(k, "text"):
				if txt, ok := val.(string); ok {
					f.MessageChars += len(txt)
				}
			case strings.EqualFold(k, "source"):
				walkSourceValue(val, f, depth+1)
			case strings.EqualFold(k, "content"), strings.EqualFold(k, "output"):
				walkContentValue(val, f, depth+1)
			}
		}
	}
}

// 遍历 Anthropic document/content 的 source 块：非 base64/url 时计入文本长度并递归 content，防绕过消息长度特征提取。
func walkSourceValue(v any, f *Features, depth int) {
	if depth >= maxFeatureWalkDepth {
		return
	}
	src, ok := v.(map[string]any)
	if !ok {
		return
	}
	srcType := ""
	for k, val := range src {
		if strings.EqualFold(k, "type") {
			if s, ok := val.(string); ok {
				srcType = strings.ToLower(s)
			}
		}
	}
	skipData := srcType == "base64" || srcType == "url"
	for k, val := range src {
		switch {
		case strings.EqualFold(k, "data"):
			if !skipData {
				if s, ok := val.(string); ok {
					f.MessageChars += len(s)
				}
			}
		case strings.EqualFold(k, "text"):
			if s, ok := val.(string); ok {
				f.MessageChars += len(s)
			}
		case strings.EqualFold(k, "content"):
			walkContentValue(val, f, depth+1)
		}
	}
}

func walkGeminiContent(v any, f *Features, depth int) {
	if depth >= maxFeatureWalkDepth || v == nil {
		return
	}
	switch x := v.(type) {
	case string:
		f.MessageChars += len(x)
	case []any:
		for _, el := range x {
			walkGeminiContent(el, f, depth+1)
		}
	case map[string]any:
		for k, val := range x {
			switch {
			case strings.EqualFold(k, "inlineData"), strings.EqualFold(k, "inline_data"),
				strings.EqualFold(k, "fileData"), strings.EqualFold(k, "file_data"):
				if val != nil {
					f.HasImages = true
				}
			case strings.EqualFold(k, "text"):
				if txt, ok := val.(string); ok {
					f.MessageChars += len(txt)
				}
			case strings.EqualFold(k, "parts"):
				walkGeminiContent(val, f, depth+1)
			case strings.EqualFold(k, "functionResponse"), strings.EqualFold(k, "function_response"):
				walkGeminiContent(val, f, depth+1)
			}
		}
	}
}
