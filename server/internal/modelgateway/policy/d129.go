package policy

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func ExtractPromptText(proto wire.Protocol, body []byte, maxBytes int) string {
	if len(body) == 0 {
		return ""
	}
	var fieldBuf [32]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, fieldBuf[:])
	if !ok {
		return ""
	}
	var fields []wire.TopLevelField
	if !overflow {
		fields = fieldBuf[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return ""
		}
		fields = obj.Fields
	}
	return ExtractPromptTextFromFields(proto, body, fields, maxBytes)
}

func ExtractPromptTextFromFields(proto wire.Protocol, src []byte, fields []wire.TopLevelField, maxBytes int) string {
	if len(src) == 0 || len(fields) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 10
	}

	var (
		systemRaw       []byte
		messagesRaw     []byte
		instructionsRaw []byte
		inputRaw        []byte
		sysInstCamelRaw []byte
		sysInstSnakeRaw []byte
		contentsRaw     []byte
	)
	for i := range fields {
		f := &fields[i]
		switch proto {
		case wire.Anthropic:
			if f.KeyEquals(src, "system") {
				systemRaw = f.ValRaw(src)
			} else if f.KeyEquals(src, "messages") {
				messagesRaw = f.ValRaw(src)
			}
		case wire.Responses:
			if f.KeyEquals(src, "instructions") {
				instructionsRaw = f.ValRaw(src)
			} else if f.KeyEquals(src, "input") {
				inputRaw = f.ValRaw(src)
			}
		case wire.Gemini:
			if f.KeyEquals(src, "systemInstruction") {
				sysInstCamelRaw = f.ValRaw(src)
			} else if f.KeyEquals(src, "system_instruction") {
				sysInstSnakeRaw = f.ValRaw(src)
			} else if f.KeyEquals(src, "contents") {
				contentsRaw = f.ValRaw(src)
			}
		default:
			if f.KeyEquals(src, "messages") {
				messagesRaw = f.ValRaw(src)
			}
		}
	}

	est := len(systemRaw) + len(messagesRaw) + len(instructionsRaw) + len(inputRaw) +
		len(sysInstCamelRaw) + len(sysInstSnakeRaw) + len(contentsRaw)
	if est == 0 {
		return ""
	}

	var b strings.Builder
	b.Grow(min(maxBytes, est))

	var collectContent func(raw []byte)
	collectContent = func(raw []byte) {
		if len(raw) == 0 || b.Len() >= maxBytes {
			return
		}
		pos := wire.SkipJSONSpace(raw, 0)
		if pos >= len(raw) {
			return
		}
		raw = raw[pos:]
		switch raw[0] {
		case '"':
			if len(raw) <= 2 {
				return
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
				if b.Len() >= maxBytes {
					return
				}
			}
			appendUnescapedToBuilder(&b, raw, maxBytes)
		case '[':
			wire.VisitArraySpans(raw, func(start, end int) bool {
				collectContent(raw[start:end])
				return b.Len() < maxBytes
			})
		case '{':
			var textRaw, contentRaw, inRaw, partsRaw []byte
			wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
				switch {
				case f.KeyEquals(raw, "text"):
					textRaw = f.ValRaw(raw)
				case f.KeyEquals(raw, "content"):
					contentRaw = f.ValRaw(raw)
				case f.KeyEquals(raw, "input"):
					inRaw = f.ValRaw(raw)
				case f.KeyEquals(raw, "parts"):
					partsRaw = f.ValRaw(raw)
				}
				return true
			})
			if len(textRaw) > 0 {
				collectContent(textRaw)
			}
			if len(contentRaw) > 0 && b.Len() < maxBytes {
				collectContent(contentRaw)
			}
			if len(inRaw) > 0 && b.Len() < maxBytes {
				collectContent(inRaw)
			}
			if len(partsRaw) > 0 && b.Len() < maxBytes {
				collectContent(partsRaw)
			}
		}
	}

	switch proto {
	case wire.Anthropic:
		if len(systemRaw) > 0 {
			collectContent(systemRaw)
		}
		if len(messagesRaw) > 0 {
			collectContent(messagesRaw)
		}
	case wire.Responses:
		if len(instructionsRaw) > 0 {
			collectContent(instructionsRaw)
		}
		if len(inputRaw) > 0 {
			collectContent(inputRaw)
		}
	case wire.Gemini:
		if len(sysInstCamelRaw) > 0 {
			collectContent(sysInstCamelRaw)
		}
		if len(sysInstSnakeRaw) > 0 {
			collectContent(sysInstSnakeRaw)
		}
		if len(contentsRaw) > 0 {
			collectContent(contentsRaw)
		}
	default:
		if len(messagesRaw) > 0 {
			collectContent(messagesRaw)
		}
	}
	return b.String()
}

func ApplySystemPrompt(proto wire.Protocol, body []byte, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	if action == nil || strings.TrimSpace(action.Content) == "" || len(body) == 0 {
		return body, false
	}
	var fieldBuf [32]wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, fieldBuf[:])
	if !ok {
		return body, false
	}
	var obj wire.TopLevelObject
	if !overflow {
		obj = wire.TopLevelObject{Src: body, Fields: fieldBuf[:n]}
	} else {
		obj, ok = wire.ParseTopLevelObject(body)
		if !ok {
			return body, false
		}
	}
	switch proto {
	case wire.Anthropic:
		return applyAnthropicSystemSplice(obj, action)
	case wire.Responses:
		return applyResponsesSystemSplice(obj, action)
	case wire.Chat:
		return applyChatSystemSplice(obj, action)
	case wire.Gemini:
		return applyGeminiSystemSplice(obj, action)
	default:
		return body, false
	}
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
	default:
		if strings.TrimSpace(existing) == "" {
			return addition
		}
		return addition + "\n\n" + existing
	}
}

func findLastExactField(obj wire.TopLevelObject, key string) (field wire.TopLevelField, count int) {
	for i := range obj.Fields {
		if obj.Fields[i].KeyEquals(obj.Src, key) {
			field = obj.Fields[i]
			count++
		}
	}
	return field, count
}

func decodeJSONString(raw []byte) (string, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner), true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func buildTextBlockJSON(text string) []byte {
	dst := make([]byte, 0, len(text)+28)
	dst = append(dst, `{"type":"text","text":`...)
	dst = wire.AppendJSONString(dst, text)
	dst = append(dst, '}')
	return dst
}

func buildChatSystemMsgJSON(content string) []byte {
	dst := make([]byte, 0, len(content)+32)
	dst = append(dst, `{"role":"system","content":`...)
	dst = wire.AppendJSONString(dst, content)
	dst = append(dst, '}')
	return dst
}

func applyAnthropicSystemSplice(obj wire.TopLevelObject, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	field, count := findLastExactField(obj, "system")
	var raw []byte
	if count > 0 {
		raw = bytes.TrimSpace(field.ValRaw(obj.Src))
	}
	var newSys []byte
	switch {
	case count == 0 || len(raw) == 0 || bytes.Equal(raw, nullLiteral):
		newSys = wire.AppendJSONString(nil, action.Content)
	case raw[0] == '"':
		if cur, ok := decodeJSONString(raw); ok {
			newSys = wire.AppendJSONString(nil, mergeSystemText(cur, action.Content, action.Mode))
		} else {
			newSys = wire.AppendJSONString(nil, action.Content)
		}
	case raw[0] == '[':
		newBlock := buildTextBlockJSON(action.Content)
		switch action.Mode {
		case domain.PolicySystemPromptReplace:
			newSys = make([]byte, 0, len(newBlock)+2)
			newSys = append(newSys, '[')
			newSys = append(newSys, newBlock...)
			newSys = append(newSys, ']')
		case domain.PolicySystemPromptAppend:
			if !wire.HasNonEmptyArray(raw) {
				newSys = make([]byte, 0, len(newBlock)+2)
				newSys = append(newSys, '[')
				newSys = append(newSys, newBlock...)
				newSys = append(newSys, ']')
			} else {
				newSys = make([]byte, 0, len(raw)+len(newBlock)+1)
				newSys = append(newSys, raw[:len(raw)-1]...)
				newSys = append(newSys, ',')
				newSys = append(newSys, newBlock...)
				newSys = append(newSys, ']')
			}
		default:
			if !wire.HasNonEmptyArray(raw) {
				newSys = make([]byte, 0, len(newBlock)+2)
				newSys = append(newSys, '[')
				newSys = append(newSys, newBlock...)
				newSys = append(newSys, ']')
			} else {
				newSys = make([]byte, 0, len(raw)+len(newBlock)+1)
				newSys = append(newSys, '[')
				newSys = append(newSys, newBlock...)
				newSys = append(newSys, ',')
				newSys = append(newSys, raw[1:]...)
			}
		}
	default:
		newSys = wire.AppendJSONString(nil, action.Content)
	}
	return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "system", RawValue: newSys}), true
}

func applyResponsesSystemSplice(obj wire.TopLevelObject, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	field, count := findLastExactField(obj, "instructions")
	var cur string
	if count > 0 {
		raw := bytes.TrimSpace(field.ValRaw(obj.Src))
		if s, ok := decodeJSONString(raw); ok {
			cur = s
		}
	}
	newInst := wire.AppendJSONString(nil, mergeSystemText(cur, action.Content, action.Mode))
	return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "instructions", RawValue: newInst}), true
}

func chatMessageIsSystemOrDev(elem []byte) bool {
	if len(elem) < 2 || elem[0] != '{' {
		return false
	}
	isSys := false
	wire.VisitObjectFields(elem, func(f wire.TopLevelField) bool {
		if !f.KeyEquals(elem, "role") {
			return true
		}
		val := f.ValRaw(elem)
		isSys = wire.JSONStringEquals(val, "system") || wire.JSONStringEquals(val, "developer")
		return false
	})
	return isSys
}

func applyChatSystemSplice(obj wire.TopLevelObject, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	field, count := findLastExactField(obj, "messages")
	sysMsg := buildChatSystemMsgJSON(action.Content)

	if count == 0 {
		newMsgs := make([]byte, 0, len(sysMsg)+2)
		newMsgs = append(newMsgs, '[')
		newMsgs = append(newMsgs, sysMsg...)
		newMsgs = append(newMsgs, ']')
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "messages", RawValue: newMsgs}), true
	}

	raw := field.ValRaw(obj.Src)
	if len(raw) == 0 || bytes.Equal(raw, nullLiteral) {
		newMsgs := make([]byte, 0, len(sysMsg)+2)
		newMsgs = append(newMsgs, '[')
		newMsgs = append(newMsgs, sysMsg...)
		newMsgs = append(newMsgs, ']')
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "messages", RawValue: newMsgs}), true
	}
	if raw[0] != '[' {
		return obj.Src, false
	}
	if !wire.HasNonEmptyArray(raw) {
		newMsgs := make([]byte, 0, len(sysMsg)+2)
		newMsgs = append(newMsgs, '[')
		newMsgs = append(newMsgs, sysMsg...)
		newMsgs = append(newMsgs, ']')
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "messages", RawValue: newMsgs}), true
	}

	if action.Mode == domain.PolicySystemPromptReplace {
		newMsgs := make([]byte, 0, len(raw)+len(sysMsg)+4)
		newMsgs = append(newMsgs, '[')
		newMsgs = append(newMsgs, sysMsg...)
		wire.VisitArraySpans(raw, func(start, end int) bool {
			elem := raw[start:end]
			if chatMessageIsSystemOrDev(elem) {
				return true
			}
			newMsgs = append(newMsgs, ',')
			newMsgs = append(newMsgs, elem...)
			return true
		})
		newMsgs = append(newMsgs, ']')
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "messages", RawValue: newMsgs}), true
	}

	foundStart, foundEnd := -1, -1
	var updatedMsg []byte
	wire.VisitArraySpans(raw, func(start, end int) bool {
		elem := raw[start:end]
		if len(elem) < 2 || elem[0] != '{' {
			return true
		}
		var msgBuf [12]wire.TopLevelField
		msgObj, ok := scanTopObject(elem, msgBuf[:])
		if !ok {
			return true
		}
		roleField, roleCount := findLastExactField(msgObj, "role")
		if roleCount == 0 {
			return true
		}
		roleVal := roleField.ValRaw(msgObj.Src)
		if !wire.JSONStringEquals(roleVal, "system") && !wire.JSONStringEquals(roleVal, "developer") {
			return true
		}
		contentField, contentCount := findLastExactField(msgObj, "content")
		if contentCount == 0 {
			return true
		}
		cur, ok := decodeJSONString(contentField.ValRaw(msgObj.Src))
		if !ok {
			return true
		}
		mergedRaw := wire.AppendJSONString(nil, mergeSystemText(cur, action.Content, action.Mode))
		updatedMsg = msgObj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "content", RawValue: mergedRaw})
		foundStart, foundEnd = start, end
		return false
	})

	if count == 1 {
		if foundStart >= 0 {
			absStart := field.ValStart + foundStart
			absEnd := field.ValStart + foundEnd
			out := make([]byte, 0, len(obj.Src)-(absEnd-absStart)+len(updatedMsg))
			out = append(out, obj.Src[:absStart]...)
			out = append(out, updatedMsg...)
			out = append(out, obj.Src[absEnd:]...)
			return out, true
		}
		insertPos := field.ValStart + 1
		out := make([]byte, 0, len(obj.Src)+len(sysMsg)+1)
		out = append(out, obj.Src[:insertPos]...)
		out = append(out, sysMsg...)
		out = append(out, ',')
		out = append(out, obj.Src[insertPos:]...)
		return out, true
	}

	var newMsgs []byte
	if foundStart >= 0 {
		newMsgs = make([]byte, 0, len(raw)-(foundEnd-foundStart)+len(updatedMsg))
		newMsgs = append(newMsgs, raw[:foundStart]...)
		newMsgs = append(newMsgs, updatedMsg...)
		newMsgs = append(newMsgs, raw[foundEnd:]...)
	} else {
		newMsgs = make([]byte, 0, len(raw)+len(sysMsg)+1)
		newMsgs = append(newMsgs, '[')
		newMsgs = append(newMsgs, sysMsg...)
		newMsgs = append(newMsgs, ',')
		newMsgs = append(newMsgs, raw[1:]...)
	}
	return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "messages", RawValue: newMsgs}), true
}

func applyGeminiSystemSplice(obj wire.TopLevelObject, action *domain.PolicySystemPromptAction) ([]byte, bool) {
	field, count := findLastExactField(obj, "systemInstruction")
	snakeField, snakeCount := findLastExactField(obj, "system_instruction")
	var raw []byte
	exists := false
	if count > 0 {
		raw, exists = bytes.TrimSpace(field.ValRaw(obj.Src)), true
	} else if snakeCount > 0 {
		raw, exists = bytes.TrimSpace(snakeField.ValRaw(obj.Src)), true
	}

	var existing string
	if exists && len(raw) > 0 && !bytes.Equal(raw, nullLiteral) {
		switch raw[0] {
		case '"':
			existing, _ = decodeJSONString(raw)
		case '{':
			var sb strings.Builder
			wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
				if !f.KeyEquals(raw, "parts") {
					return true
				}
				partsRaw := f.ValRaw(raw)
				wire.VisitArraySpans(partsRaw, func(start, end int) bool {
					elem := partsRaw[start:end]
					wire.VisitObjectFields(elem, func(pf wire.TopLevelField) bool {
						if !pf.KeyEquals(elem, "text") {
							return true
						}
						if txt, ok := decodeJSONString(pf.ValRaw(elem)); ok && txt != "" {
							if sb.Len() > 0 {
								sb.WriteString("\n\n")
							}
							sb.WriteString(txt)
						}
						return false
					})
					return true
				})
				return false
			})
			existing = sb.String()
		}
	}

	merged := mergeSystemText(existing, action.Content, action.Mode)
	encoded := make([]byte, 0, len(merged)+32)
	encoded = append(encoded, `{"parts":[{"text":`...)
	encoded = wire.AppendJSONString(encoded, merged)
	encoded = append(encoded, `}]}`...)

	if snakeCount > 0 {
		return obj.Splice(
			wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "system_instruction"},
			wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "systemInstruction", RawValue: encoded},
		), true
	}
	return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "systemInstruction", RawValue: encoded}), true
}
