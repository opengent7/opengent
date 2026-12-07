// 来源：yetone/magpie internal/gateway/gateway.go 的 conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动（D-078 第 2 条）：只返回会话前缀（第一条用户消息）的 SHA-256 摘要，供 route 做会话粘连；会话请求头由
// route.SessionKey 处理；解析失败时返回空串（不粘连），不像上游那样对整个正文求哈希；去掉 Gemini contents。摘要之外的任何
// 内容都不返回、不保存。

package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// PrefixHash 返回请求所属会话的前缀摘要：第一条 role 为 user 的消息（Anthropic / Chat 的 messages，Responses 的 input 数组；
// input 为字符串时取该字符串）原样字节的 SHA-256。之后每一轮请求都会重复这条消息，所以同一会话的摘要不变。没有可用的前缀时
// 返回空串。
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

// IsNewUserTurn 纯内存判断当前请求是否是一个新的用户回合（D-124，用于 turn 粘连与 rotate 轮询）：
// 当最后一条消息/输入项是工具执行结果（Chat 的 role=tool，Anthropic 的 tool_result，Responses 的
// function_call_output / custom_tool_call_output）时返回 false（仍处于同一回合内）；否则返回 true。
// 不返回、不记录任何正文内容。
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
	default: // Anthropic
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
			// Matching Magpie's turnBegun: ANY tool_result block in the trailing user message
			// (even accompanied by text system-reminders as Claude Code appends) is within the same tool loop.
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
