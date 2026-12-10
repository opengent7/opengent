// 来源：Protocol 常量取自 yetone/magpie internal/provider/provider.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与
// ../UPSTREAM.md）。
package wire

import "strings"

type Protocol string

const (
	Chat      Protocol = "chat"
	Responses Protocol = "responses"
	Anthropic Protocol = "anthropic"
	Gemini    Protocol = "gemini"
)

func Protocols() []Protocol { return []Protocol{Anthropic, Chat, Responses, Gemini} }

func ParseProtocol(s string) (Protocol, bool) {
	switch p := Protocol(s); p {
	case Chat, Responses, Anthropic, Gemini:
		return p, true
	}
	return "", false
}

// Chat's [DONE] is unreliable (relays like New API append it to cut streams, others omit it), so Anthropic/Responses/Gemini detect truncation.
func (p Protocol) EndsWithEvent() bool {
	return p == Anthropic || p == Responses || p == Gemini
}

// Security red line: only model-routed POST inference/count_tokens allowed; Batches/Files/Fine-tuning/stored Responses would leak across tenant members.
var inferenceEndpoints = map[Protocol][]string{
	Anthropic: {"v1/messages", "v1/messages/count_tokens"},
	Chat:      {"v1/chat/completions"},
	Responses: {"v1/responses", "v1/responses/compact"},
}

func InferenceEndpoints(p Protocol) []string { return append([]string(nil), inferenceEndpoints[p]...) }

// ParseGeminiAction parses Google Gemini API paths of the form
// v1beta/models/{model}:generateContent, :streamGenerateContent, or :countTokens
// (and v1/models/...). Splits on the LAST ':' so model slugs containing ':' work cleanly.
func ParseGeminiAction(path string) (model, action string, ok bool) {
	p := strings.Trim(path, "/")
	var rest string
	switch {
	case strings.HasPrefix(p, "v1beta/models/"):
		rest = strings.TrimPrefix(p, "v1beta/models/")
	case strings.HasPrefix(p, "v1/models/"):
		rest = strings.TrimPrefix(p, "v1/models/")
	default:
		return "", "", false
	}
	colon := strings.LastIndexByte(rest, ':')
	if colon <= 0 || colon == len(rest)-1 {
		return "", "", false
	}
	model = rest[:colon]
	action = rest[colon+1:]
	if model == "." || model == ".." || strings.ContainsAny(model, "/\\\x00") {
		return "", "", false
	}
	switch action {
	case "generateContent", "streamGenerateContent", "countTokens":
		return model, action, true
	}
	return "", "", false
}

func AllowedEndpoint(p Protocol, method, path string) bool {
	if method != "POST" {
		return false
	}
	if p == Gemini {
		_, _, ok := ParseGeminiAction(path)
		return ok
	}
	for _, e := range inferenceEndpoints[p] {
		if path == e {
			return true
		}
	}
	return false
}
