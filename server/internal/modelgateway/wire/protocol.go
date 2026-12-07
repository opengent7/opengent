// 来源：Protocol 常量取自 yetone/magpie internal/provider/provider.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与
// ../UPSTREAM.md）。
package wire

type Protocol string

const (
	Chat      Protocol = "chat"
	Responses Protocol = "responses"
	Anthropic Protocol = "anthropic"
)

func Protocols() []Protocol { return []Protocol{Anthropic, Chat, Responses} }

func ParseProtocol(s string) (Protocol, bool) {
	switch p := Protocol(s); p {
	case Chat, Responses, Anthropic:
		return p, true
	}
	return "", false
}

// Chat's [DONE] is unreliable (relays like New API append it to cut streams, others omit it), so only Anthropic/Responses detect truncation.
func (p Protocol) EndsWithEvent() bool {
	return p == Anthropic || p == Responses
}

// Security red line: only model-routed POST inference/count_tokens allowed; Batches/Files/Fine-tuning/stored Responses would leak across tenant members.
var inferenceEndpoints = map[Protocol][]string{
	Anthropic: {"v1/messages", "v1/messages/count_tokens"},
	Chat:      {"v1/chat/completions"},
	Responses: {"v1/responses", "v1/responses/compact"},
}

func InferenceEndpoints(p Protocol) []string { return append([]string(nil), inferenceEndpoints[p]...) }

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
