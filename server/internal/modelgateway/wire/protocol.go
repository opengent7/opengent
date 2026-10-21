// Package wire 是模型网关（M6 L，D-077）的协议层：协议常量、SSE 读写、请求体大小与读取时限，以及按协议格式写出
// OpenGent 自己的错误。它不读取请求或响应正文中的任何业务字段；D-076 白名单内的元数据提取只在 modelgateway/meter 中。
//
// 来源：Protocol 常量取自 yetone/magpie internal/provider/provider.go@48e59c5b8908（MIT，见 ../LICENSE.magpie 与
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
