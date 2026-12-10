// 来源：yetone/magpie internal/gateway/gateway.go 的 conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// 仅在内存中提取前缀摘要与回合标志（解析失败返回空串，不对整段正文求哈希），不保存或返回任何正文。

package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var nullLiteral = []byte("null")

func scanObjectFields(src []byte, backing []wire.TopLevelField) ([]wire.TopLevelField, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(src, backing)
	if !ok {
		return nil, false
	}
	if !overflow {
		return backing[:n], true
	}
	obj, ok := wire.ParseTopLevelObject(src)
	if !ok {
		return nil, false
	}
	return obj.Fields, true
}

// lookupField matches encoding/json struct field precedence: exact match wins over folded match, last wins.
func lookupField(src []byte, fields []wire.TopLevelField, target string) ([]byte, bool) {
	var exact, alias []byte
	hasExact, hasAlias := false, false
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(src, target) {
			continue
		}
		if f.KeyEquals(src, target) {
			exact = src[f.ValStart:f.ValEnd]
			hasExact = true
		} else {
			alias = src[f.ValStart:f.ValEnd]
			hasAlias = true
		}
	}
	if hasExact {
		return exact, true
	}
	if hasAlias {
		return alias, true
	}
	return nil, false
}

func isNullOrString(raw []byte) bool {
	return len(raw) == 0 || bytes.Equal(raw, nullLiteral) || raw[0] == '"'
}

// 对首条 user 消息原样字节做 SHA-256 作为会话粘连前缀摘要（后续轮次不变）；无可用前缀返空串。
func PrefixHash(p wire.Protocol, body []byte) string {
	var fieldBuf [16]wire.TopLevelField
	fields, ok := scanObjectFields(body, fieldBuf[:])
	if !ok {
		return ""
	}
	rawMessages, hasMessages := lookupField(body, fields, "messages")
	if hasMessages && !bytes.Equal(rawMessages, nullLiteral) && (len(rawMessages) == 0 || rawMessages[0] != '[') {
		return ""
	}
	itemsRaw := rawMessages
	var first []byte
	switch p {
	case wire.Gemini:
		if rawContents, hasContents := lookupField(body, fields, "contents"); hasContents && len(rawContents) > 0 && rawContents[0] == '[' {
			itemsRaw = rawContents
		}
	case wire.Responses:
		if rawInput, hasInput := lookupField(body, fields, "input"); hasInput && len(rawInput) > 0 && !bytes.Equal(rawInput, nullLiteral) {
			switch rawInput[0] {
			case '[':
				itemsRaw = rawInput
			case '"':
				first = rawInput
			}
		}
	}
	if len(first) == 0 && len(itemsRaw) > 0 && itemsRaw[0] == '[' {
		wire.ForEachArrayElement(itemsRaw, func(elem []byte) bool {
			if len(elem) == 0 || elem[0] != '{' {
				return false
			}
			var msgBuf [12]wire.TopLevelField
			msgFields, mok := scanObjectFields(elem, msgBuf[:])
			if !mok {
				return false
			}
			if roleRaw, hasRole := lookupField(elem, msgFields, "role"); hasRole {
				if wire.JSONStringEquals(roleRaw, "user") {
					first = elem
					return true
				}
			} else if p == wire.Gemini {
				// Gemini contents entries without explicit role default to user.
				first = elem
				return true
			}
			return false
		})
	}
	if len(first) == 0 {
		return ""
	}
	sum := sha256.Sum256(first)
	return hex.EncodeToString(sum[:])
}

func IsNewUserTurn(p wire.Protocol, body []byte) bool {
	var fieldBuf [16]wire.TopLevelField
	fields, ok := scanObjectFields(body, fieldBuf[:])
	if !ok {
		return true
	}
	rawMessages, hasMessages := lookupField(body, fields, "messages")
	if hasMessages && !bytes.Equal(rawMessages, nullLiteral) && (len(rawMessages) == 0 || rawMessages[0] != '[') {
		return true
	}

	var arrRaw []byte
	switch p {
	case wire.Gemini:
		rawContents, hasContents := lookupField(body, fields, "contents")
		if !hasContents || len(rawContents) == 0 || rawContents[0] != '[' {
			return true
		}
		arrRaw = rawContents
	case wire.Responses:
		rawInput, hasInput := lookupField(body, fields, "input")
		if !hasInput || len(rawInput) == 0 || rawInput[0] != '[' {
			return true
		}
		arrRaw = rawInput
	default:
		if !hasMessages || len(rawMessages) == 0 || rawMessages[0] != '[' {
			return true
		}
		arrRaw = rawMessages
	}

	var spanBuf [256]wire.Span
	sn, sOver, sok := wire.ScanArraySpans(arrRaw, spanBuf[:])
	if !sok {
		return true
	}
	spans := spanBuf[:sn]
	if sOver {
		var ok2 bool
		spans, ok2 = wire.ScanArraySpansBuf(arrRaw, make([]wire.Span, 0, 512))
		if !ok2 {
			return true
		}
	}
	if len(spans) == 0 {
		return true
	}

	switch p {
	case wire.Gemini:
		last := spans[len(spans)-1]
		elem := arrRaw[last.Start:last.End]
		if bytes.Equal(elem, nullLiteral) {
			return true
		}
		var msgBuf [12]wire.TopLevelField
		msgFields, mok := scanObjectFields(elem, msgBuf[:])
		if !mok {
			return true
		}
		partsRaw, hasParts := lookupField(elem, msgFields, "parts")
		if !hasParts || len(partsRaw) == 0 || partsRaw[0] != '[' {
			return true
		}
		hasFuncResp := false
		wire.ForEachArrayElement(partsRaw, func(blk []byte) bool {
			var bBuf [8]wire.TopLevelField
			bFields, bok := scanObjectFields(blk, bBuf[:])
			if !bok {
				return false
			}
			if _, ok := lookupField(blk, bFields, "functionResponse"); ok {
				hasFuncResp = true
				return true
			}
			if _, ok := lookupField(blk, bFields, "function_response"); ok {
				hasFuncResp = true
				return true
			}
			return false
		})
		return !hasFuncResp

	case wire.Responses:
		for i := len(spans) - 1; i >= 0; i-- {
			elem := arrRaw[spans[i].Start:spans[i].End]
			if bytes.Equal(elem, nullLiteral) {
				return true
			}
			var msgBuf [12]wire.TopLevelField
			msgFields, mok := scanObjectFields(elem, msgBuf[:])
			if !mok {
				return true
			}
			roleRaw, _ := lookupField(elem, msgFields, "role")
			typeRaw, _ := lookupField(elem, msgFields, "type")
			if !isNullOrString(roleRaw) || !isNullOrString(typeRaw) {
				return true
			}
			if wire.JSONStringEquals(roleRaw, "system") || wire.JSONStringEquals(roleRaw, "developer") {
				continue
			}
			if wire.JSONStringEquals(typeRaw, "function_call_output") ||
				wire.JSONStringEquals(typeRaw, "custom_tool_call_output") ||
				wire.JSONStringEquals(typeRaw, "computer_call_output") {
				return false
			}
			return true
		}
		return true

	case wire.Chat:
		for i := len(spans) - 1; i >= 0; i-- {
			elem := arrRaw[spans[i].Start:spans[i].End]
			if bytes.Equal(elem, nullLiteral) {
				return true
			}
			var msgBuf [12]wire.TopLevelField
			msgFields, mok := scanObjectFields(elem, msgBuf[:])
			if !mok {
				return true
			}
			roleRaw, _ := lookupField(elem, msgFields, "role")
			if !isNullOrString(roleRaw) {
				return true
			}
			if wire.JSONStringEquals(roleRaw, "system") || wire.JSONStringEquals(roleRaw, "developer") {
				continue
			}
			return !wire.JSONStringEquals(roleRaw, "tool") && !wire.JSONStringEquals(roleRaw, "function")
		}
		return true

	default:
		for i := len(spans) - 1; i >= 0; i-- {
			elem := arrRaw[spans[i].Start:spans[i].End]
			if bytes.Equal(elem, nullLiteral) {
				return true
			}
			var msgBuf [12]wire.TopLevelField
			msgFields, mok := scanObjectFields(elem, msgBuf[:])
			if !mok {
				return true
			}
			roleRaw, _ := lookupField(elem, msgFields, "role")
			if !isNullOrString(roleRaw) {
				return true
			}
			if wire.JSONStringEquals(roleRaw, "system") {
				continue
			}
			if !wire.JSONStringEquals(roleRaw, "user") {
				return true
			}
			contentRaw, hasContent := lookupField(elem, msgFields, "content")
			if !hasContent || len(contentRaw) == 0 || contentRaw[0] != '[' {
				return true
			}
			blockCount := 0
			badBlock := false
			hasToolResult := false
			wire.ForEachArrayElement(contentRaw, func(blk []byte) bool {
				blockCount++
				if bytes.Equal(blk, nullLiteral) {
					return false
				}
				var bBuf [12]wire.TopLevelField
				bFields, bok := scanObjectFields(blk, bBuf[:])
				if !bok {
					badBlock = true
					return true
				}
				typeRaw, _ := lookupField(blk, bFields, "type")
				if !isNullOrString(typeRaw) {
					badBlock = true
					return true
				}
				if wire.JSONStringEquals(typeRaw, "tool_result") {
					hasToolResult = true
				}
				return false
			})
			if badBlock || blockCount == 0 {
				return true
			}
			// 末条 user 消息只要含任意 tool_result（即使附带 Claude Code 追加的文本提醒）即属同一工具循环。
			return !hasToolResult
		}
		return true
	}
}
