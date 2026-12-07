// 来源：yetone/magpie internal/gateway/gateway.go 的 conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// 仅在内存中提取前缀摘要与回合标志（解析失败返回空串，不对整段正文求哈希），不保存或返回任何正文。

package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 对首条 user 消息原样字节做 SHA-256 作为会话粘连前缀摘要（后续轮次不变）；无可用前缀返空串。
func PrefixHash(p wire.Protocol, body []byte) string {
	var m struct {
		Messages []json.RawMessage `json:"messages"`
		Input    json.RawMessage   `json:"input"`
	}
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	items := m.Messages
	var first []byte
	if p == wire.Responses {
		in := bytes.TrimSpace(m.Input)
		switch {
		case len(in) > 0 && in[0] == '[':
			if json.Unmarshal(in, &items) != nil {
				return ""
			}
		case len(in) > 0 && in[0] == '"':
			first = in
		}
	}
	for _, it := range items {
		var r struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(it, &r) == nil && r.Role == "user" {
			first = it
			break
		}
	}
	if len(first) == 0 {
		return ""
	}
	sum := sha256.Sum256(first)
	return hex.EncodeToString(sum[:])
}

func IsNewUserTurn(p wire.Protocol, body []byte) bool {
	var m struct {
		Messages []json.RawMessage `json:"messages"`
		Input    json.RawMessage   `json:"input"`
	}
	if json.Unmarshal(body, &m) != nil {
		return true
	}
	switch p {
	case wire.Responses:
		in := bytes.TrimSpace(m.Input)
		if len(in) == 0 || in[0] != '[' {
			return true
		}
		var items []json.RawMessage
		if json.Unmarshal(in, &items) != nil || len(items) == 0 {
			return true
		}
		for i := len(items) - 1; i >= 0; i-- {
			var item struct {
				Type string `json:"type"`
				Role string `json:"role"`
			}
			if json.Unmarshal(items[i], &item) != nil {
				return true
			}
			if item.Role == "system" || item.Role == "developer" {
				continue
			}
			if item.Type == "function_call_output" || item.Type == "custom_tool_call_output" || item.Type == "computer_call_output" {
				return false
			}
			return true
		}
		return true
	case wire.Chat:
		if len(m.Messages) == 0 {
			return true
		}
		for i := len(m.Messages) - 1; i >= 0; i-- {
			var msg struct {
				Role string `json:"role"`
			}
			if json.Unmarshal(m.Messages[i], &msg) != nil {
				return true
			}
			if msg.Role == "system" || msg.Role == "developer" {
				continue
			}
			return msg.Role != "tool" && msg.Role != "function"
		}
		return true
	default:
		if len(m.Messages) == 0 {
			return true
		}
		for i := len(m.Messages) - 1; i >= 0; i-- {
			var msg struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(m.Messages[i], &msg) != nil {
				return true
			}
			if msg.Role == "system" {
				continue
			}
			if msg.Role != "user" {
				return true
			}
			c := bytes.TrimSpace(msg.Content)
			if len(c) == 0 || c[0] != '[' {
				return true
			}
			var blocks []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(c, &blocks) != nil || len(blocks) == 0 {
				return true
			}
			// 末条 user 消息只要含任意 tool_result（即使附带 Claude Code 追加的文本提醒）即属同一工具循环。
			for _, b := range blocks {
				if b.Type == "tool_result" {
					return false
				}
			}
			return true
		}
		return true
	}
}
