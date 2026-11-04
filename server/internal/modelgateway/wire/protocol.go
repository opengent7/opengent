// Package wire 是模型网关（M6 L，D-077）的协议层：协议常量、SSE 读写、请求体大小与读取时限，以及按协议格式写出
// OpenGent 自己的错误。它不读取请求或响应正文中的任何业务字段；D-076 白名单内的元数据提取只在 modelgateway/meter 中。
//
// 来源：Protocol 常量取自 yetone/magpie internal/provider/provider.go@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie 与
// ../UPSTREAM.md），只保留 chat / responses / anthropic；gemini 暂不开放。
package wire

// Protocol 是模型网关支持的客户端协议，也是 `/m/{protocol}/…` 路径中的协议段。
type Protocol string

// 首批开放的协议（同协议直通）。取值与 Magpie 上游一致。
const (
	// Chat 是 OpenAI Chat Completions。
	Chat Protocol = "chat"
	// Responses 是 OpenAI Responses。
	Responses Protocol = "responses"
	// Anthropic 是 Anthropic Messages。
	Anthropic Protocol = "anthropic"
)

// Protocols 返回全部已开放的协议。
func Protocols() []Protocol { return []Protocol{Anthropic, Chat, Responses} }

// ParseProtocol 解析路径中的协议段；未开放的协议返回 false。
func ParseProtocol(s string) (Protocol, bool) {
	switch p := Protocol(s); p {
	case Chat, Responses, Anthropic:
		return p, true
	}
	return "", false
}

// EndsWithEvent reports whether a stream of this protocol always ends with its own terminal event: Anthropic's
// message_stop, a Responses response.completed / response.incomplete / response.failed (or an error event). A
// stream that reaches EOF without one was cut short. Chat streams have only `data: [DONE]`, which relays (New
// API among them) add on their own even to a cut stream, and which some upstreams leave out of a whole one:
// its absence is not read as a cut (a known limit).
func (p Protocol) EndsWithEvent() bool {
	return p == Anthropic || p == Responses
}

// inferenceEndpoints 是模型网关 `/m/{protocol}/…` 允许的端点（协议段之后的路径，只允许 POST）：只有推理与计 Token 这类
// 按请求的 model 路由、不读取供应商账户内其他数据的端点。Batches、Files、Fine-tuning、模型列表、已存 Responses 的读取 / 删除
// 等都不开放——上游凭据是租户的共享账户，这些端点会暴露或改动其他成员的数据。Claude Code 只用 messages 与
// messages/count_tokens；Codex 用 responses（远程压缩时 responses/compact）；Qwen Code 等用 chat/completions。
var inferenceEndpoints = map[Protocol][]string{
	Anthropic: {"v1/messages", "v1/messages/count_tokens"},
	Chat:      {"v1/chat/completions"},
	Responses: {"v1/responses", "v1/responses/compact"},
}

// InferenceEndpoints 返回协议允许的端点路径（用于文档与测试）。
func InferenceEndpoints(p Protocol) []string { return append([]string(nil), inferenceEndpoints[p]...) }

// AllowedEndpoint 报告 method + path（协议段之后、已解码的路径，不含查询串）是否是该协议允许的推理端点。路径必须与允许的
// 端点逐字相同（不接受多余的斜杠、`.` / `..`、大小写变化或后缀），其他一律在调用上游之前拒绝。
func AllowedEndpoint(p Protocol, method, path string) bool {
	if method != "POST" {
		return false
	}
	for _, e := range inferenceEndpoints[p] {
		if path == e {
			return true
		}
	}
	return false
}
