package domain

// 实例内 Agent 使用的客户端协议（llm_usage_events.client_protocol）：模型网关路径取自 `/m/{protocol}`，代换路径按请求路径归类。
const (
	// LLMClientAnthropic 标记 Anthropic Messages 客户端协议。
	LLMClientAnthropic = "anthropic"
	// LLMClientResponses 标记 OpenAI Responses 客户端协议。
	LLMClientResponses = "responses"
	// LLMClientChat 标记 OpenAI Chat Completions 客户端协议。
	LLMClientChat = "chat"
)

// 请求明细的"应用"（调用方 Agent）。平台不读取请求头与正文，应用由客户端协议推断：Runtime 中只有 Claude Code 使用 Anthropic
// Messages，只有 Codex 使用 OpenAI Responses，OpenAI Chat 是 Qwen Code 等 OpenAI 兼容的 ACP Agent。
const (
	// LLMAppClaudeCode 表示由协议推断的 Claude Code 调用方。
	LLMAppClaudeCode = "claude_code"
	// LLMAppCodex 表示由协议推断的 Codex 调用方。
	LLMAppCodex = "codex"
	// LLMAppQwenCode 表示由协议推断的 Qwen Code 调用方。
	LLMAppQwenCode = "qwen_code"
)

// LLMClientProtocolForPath 是代换路径（`/p/`）请求的客户端协议：按协议路径类别归类，models、embeddings 等无法判断时为空。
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

// ValidLLMClientProtocol 判断事件的客户端协议是否合法（空表示无法判断）。
func ValidLLMClientProtocol(p string) bool {
	switch p {
	case "", LLMClientAnthropic, LLMClientResponses, LLMClientChat:
		return true
	}
	return false
}

// LLMRequestProtocol 是一条事件的客户端协议：优先取事件记录的值，旧事件（没有该列）按协议路径推断。
func LLMRequestProtocol(clientProtocol, protocolPath string) string {
	if clientProtocol != "" {
		return clientProtocol
	}
	return LLMClientProtocolForPath(protocolPath)
}

// LLMRequestApp 推断调用方应用：按客户端协议；协议无法判断时（代换路径的 models 等请求）按单连接模型供应商的类型推断——
// anthropic 类型只供 Claude Code 使用；openai 类型 Codex 与 Qwen Code 都会使用，无法判断，返回空（界面显示协议路径）。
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

// LLMTokensPerSecond 是一条请求的输出速度（tokens/s）：输出 Token 除以首字节之后的耗时（latency_ms - first_byte_ms）。
// 没有报告输出 Token、没有首字节耗时或首字节之后没有耗时时无法计算（ok 为 false）。
func LLMTokensPerSecond(outputTokens int64, hasOutput bool, latencyMS, firstByteMS int64, hasFirstByte bool) (float64, bool) {
	if !hasOutput || !hasFirstByte || outputTokens <= 0 {
		return 0, false
	}
	gen := latencyMS - firstByteMS
	if gen <= 0 {
		return 0, false
	}
	return float64(outputTokens) * 1000 / float64(gen), true
}
