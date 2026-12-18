package domain

const (
	LLMClientAnthropic = "anthropic"
	LLMClientResponses = "responses"
	LLMClientChat      = "chat"
	LLMClientGemini    = "gemini"
)

const (
	LLMAppClaudeCode = "claude_code"
	LLMAppCodex      = "codex"
	LLMAppQwenCode   = "qwen_code"
)

func LLMClientProtocolForPath(protocolPath string) string {
	switch protocolPath {
	case LLMPathMessages:
		return LLMClientAnthropic
	case LLMPathResponses:
		return LLMClientResponses
	case LLMPathChatCompletions:
		return LLMClientChat
	}
	return ""
}

func ValidLLMClientProtocol(p string) bool {
	switch p {
	case "", LLMClientAnthropic, LLMClientResponses, LLMClientChat, LLMClientGemini:
		return true
	}
	return false
}

func LLMRequestProtocol(clientProtocol, protocolPath string) string {
	if clientProtocol != "" {
		return clientProtocol
	}
	return LLMClientProtocolForPath(protocolPath)
}

func LLMRequestApp(protocol, providerType string) string {
	switch protocol {
	case LLMClientAnthropic:
		return LLMAppClaudeCode
	case LLMClientResponses:
		return LLMAppCodex
	case LLMClientChat:
		return LLMAppQwenCode
	}
	if providerType == "anthropic" {
		return LLMAppClaudeCode
	}
	return ""
}

const MinLLMGenerationWindowMS int64 = 50

func LLMTokensPerSecond(outputTokens int64, hasOutput bool, latencyMS, firstByteMS int64, hasFirstByte bool) (float64, bool) {
	if !hasOutput || !hasFirstByte || outputTokens <= 0 {
		return 0, false
	}
	gen := latencyMS - firstByteMS
	if gen <= MinLLMGenerationWindowMS {
		return 0, false
	}
	return float64(outputTokens) * 1000 / float64(gen), true
}
