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
