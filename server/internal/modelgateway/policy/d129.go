package policy

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// ExtractPromptText 从请求体纯内存中提取有界文本供 D-129 受限 RE2 策略匹配，严禁日志或落盘。
func ExtractPromptText(proto wire.Protocol, body []byte, maxBytes int) string {
	if len(body) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 10
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return ""
	}
	var b strings.Builder
	writePart := func(s string) {
		if s == "" || b.Len() >= maxBytes {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		rem := maxBytes - b.Len()
		if len(s) > rem {
			s = s[:rem]
		}
		b.WriteString(s)
	}
	var collectContent func(raw json.RawMessage)
	collectContent = func(raw json.RawMessage) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || b.Len() >= maxBytes {
			return
		}
		switch raw[0] {
		case '"':
			var s string
			if json.Unmarshal(raw, &s) == nil {
				writePart(s)
			}
		case '[':
			var arr []json.RawMessage
			if json.Unmarshal(raw, &arr) == nil {
				for _, elem := range arr {
					collectContent(elem)
					if b.Len() >= maxBytes {
						break
					}
				}
			}
		case '{':
			var obj map[string]json.RawMessage
			if json.Unmarshal(raw, &obj) == nil {
				for _, key := range []string{"text", "content", "input", "parts"} {
					if v, ok := obj[key]; ok {
						collectContent(v)
					}
				}
			}
		}
	}
	switch proto {
	case wire.Anthropic:
		if sys, ok := root["system"]; ok {
			collectContent(sys)
		}
		if msgs, ok := root["messages"]; ok {
			collectContent(msgs)
		}
	case wire.Responses:
		if inst, ok := root["instructions"]; ok {
			collectContent(inst)
		}
		if input, ok := root["input"]; ok {
			collectContent(input)
		}
	case wire.Gemini:
		for _, k := range []string{"systemInstruction", "system_instruction", "contents"} {
			if v, ok := root[k]; ok {
				collectContent(v)
			}
		}
	default:
		if msgs, ok := root["messages"]; ok {
			collectContent(msgs)
		}
	}
	return b.String()
}

// ApplySystemPrompt 按协议在纯内存中向请求体注入系统提示词（仅 D-129 双层开启时调用）。
func ApplySystemPrompt(proto wire.Protocol, body []byte, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	if action == nil || strings.TrimSpace(action.Content) == "" || len(body) == 0 {
		return body, false
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return body, false
	}
	switch proto {
	case wire.Anthropic:
		applyAnthropicSystem(root, action)
	case wire.Responses:
		applyResponsesSystem(root, action)
	case wire.Chat:
		applyChatSystem(root, action)
	case wire.Gemini:
		applyGeminiSystem(root, action)
	default:
		return body, false
	}
	out, err := json.Marshal(root)
	if err != nil {
		return body, false
	}
	return out, true
}

func mergeSystemText(existing, addition, mode string) string {
	switch mode {
	case domain.PolicySystemPromptReplace:
		return addition
	case domain.PolicySystemPromptAppend:
		if strings.TrimSpace(existing) == "" {
			return addition
		}
		return existing + "\n\n" + addition
	default: // prepend
		if strings.TrimSpace(existing) == "" {
			return addition
		}
		return addition + "\n\n" + existing
	}
}

func applyAnthropicSystem(root map[string]json.RawMessage, action *domain.PolicySystemPromptAction) {
	raw, exists := root["system"]
	trimmed := bytes.TrimSpace(raw)
	if !exists || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		encoded, _ := json.Marshal(action.Content)
		root["system"] = encoded
		return
	}
	if trimmed[0] == '"' {
		var cur string
		if json.Unmarshal(trimmed, &cur) == nil {
			encoded, _ := json.Marshal(mergeSystemText(cur, action.Content, action.Mode))
			root["system"] = encoded
			return
		}
	}
	if trimmed[0] == '[' {
		var blocks []json.RawMessage
		if json.Unmarshal(trimmed, &blocks) == nil {
			newBlock, _ := json.Marshal(map[string]string{"type": "text", "text": action.Content})
			switch action.Mode {
			case domain.PolicySystemPromptReplace:
				blocks = []json.RawMessage{newBlock}
			case domain.PolicySystemPromptAppend:
				blocks = append(blocks, newBlock)
			default:
				blocks = append([]json.RawMessage{newBlock}, blocks...)
			}
			encoded, _ := json.Marshal(blocks)
			root["system"] = encoded
			return
		}
	}
	encoded, _ := json.Marshal(action.Content)
	root["system"] = encoded
}

func applyResponsesSystem(root map[string]json.RawMessage, action *domain.PolicySystemPromptAction) {
	var cur string
	if raw, ok := root["instructions"]; ok {
		_ = json.Unmarshal(raw, &cur)
	}
	encoded, _ := json.Marshal(mergeSystemText(cur, action.Content, action.Mode))
	root["instructions"] = encoded
}

func applyChatSystem(root map[string]json.RawMessage, action *domain.PolicySystemPromptAction) {
	var msgs []json.RawMessage
	if raw, ok := root["messages"]; ok {
		if err := json.Unmarshal(raw, &msgs); err != nil {
			return
		}
	}
	sysMsg, _ := json.Marshal(map[string]string{"role": "system", "content": action.Content})
	if action.Mode == domain.PolicySystemPromptReplace {
		filtered := make([]json.RawMessage, 0, len(msgs)+1)
		filtered = append(filtered, sysMsg)
		for _, m := range msgs {
			var probe struct {
				Role string `json:"role"`
			}
			if json.Unmarshal(m, &probe) == nil && (probe.Role == "system" || probe.Role == "developer") {
				continue
			}
			filtered = append(filtered, m)
		}
		encoded, _ := json.Marshal(filtered)
		root["messages"] = encoded
		return
	}
	for i, m := range msgs {
		var obj map[string]json.RawMessage
		if json.Unmarshal(m, &obj) != nil {
			continue
		}
		var role string
		if json.Unmarshal(obj["role"], &role) != nil || (role != "system" && role != "developer") {
			continue
		}
		var cur string
		if json.Unmarshal(obj["content"], &cur) == nil {
			obj["content"], _ = json.Marshal(mergeSystemText(cur, action.Content, action.Mode))
			updated, _ := json.Marshal(obj)
			msgs[i] = updated
			encoded, _ := json.Marshal(msgs)
			root["messages"] = encoded
			return
		}
	}
	msgs = append([]json.RawMessage{sysMsg}, msgs...)
	encoded, _ := json.Marshal(msgs)
	root["messages"] = encoded
}

func applyGeminiSystem(root map[string]json.RawMessage, action *domain.PolicySystemPromptAction) {
	key := "systemInstruction"
	raw, exists := root[key]
	if !exists {
		if snakeRaw, ok := root["system_instruction"]; ok {
			raw, exists = snakeRaw, true
			delete(root, "system_instruction")
		}
	}
	var existing string
	if exists {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			if trimmed[0] == '"' {
				_ = json.Unmarshal(trimmed, &existing)
			} else {
				var c struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				}
				if json.Unmarshal(trimmed, &c) == nil {
					var sb strings.Builder
					for _, p := range c.Parts {
						if p.Text != "" {
							if sb.Len() > 0 {
								sb.WriteString("\n\n")
							}
							sb.WriteString(p.Text)
						}
					}
					existing = sb.String()
				}
			}
		}
	}
	merged := mergeSystemText(existing, action.Content, action.Mode)
	encoded, _ := json.Marshal(map[string]any{
		"parts": []map[string]string{{"text": merged}},
	})
	root[key] = encoded
}
