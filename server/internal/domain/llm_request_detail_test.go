package domain

import "testing"

func TestLLMRequestApp(t *testing.T) {
	cases := []struct {
		client, path, providerType string
		protocol, app              string
	}{
		{client: LLMClientAnthropic, path: LLMPathModelGateway, protocol: LLMClientAnthropic, app: LLMAppClaudeCode},
		{client: LLMClientResponses, path: LLMPathModelGateway, protocol: LLMClientResponses, app: LLMAppCodex},
		{client: LLMClientChat, path: LLMPathModelGateway, protocol: LLMClientChat, app: LLMAppQwenCode},
		// 旧事件没有 client_protocol：代换路径按协议路径推断
		{path: LLMPathMessages, protocol: LLMClientAnthropic, app: LLMAppClaudeCode},
		{path: LLMPathResponses, protocol: LLMClientResponses, app: LLMAppCodex},
		{path: LLMPathChatCompletions, protocol: LLMClientChat, app: LLMAppQwenCode},
		// 协议无法判断：anthropic 供应商只有 Claude Code 使用；openai 供应商无法区分 Codex 与 Qwen Code
		{path: LLMPathModels, providerType: "anthropic", app: LLMAppClaudeCode},
		{path: LLMPathModels, providerType: "openai"},
		{path: LLMPathOther},
		// 模型网关的旧事件（没有记录协议）
		{path: LLMPathModelGateway},
	}
	for _, c := range cases {
		protocol := LLMRequestProtocol(c.client, c.path)
		if protocol != c.protocol {
			t.Errorf("LLMRequestProtocol(%q, %q) = %q, want %q", c.client, c.path, protocol, c.protocol)
		}
		if got := LLMRequestApp(protocol, c.providerType); got != c.app {
			t.Errorf("LLMRequestApp(%q, %q) = %q, want %q", protocol, c.providerType, got, c.app)
		}
	}
}

func TestLLMTokensPerSecond(t *testing.T) {
	cases := []struct {
		name           string
		out            int64
		hasOut         bool
		latency, first int64
		hasFirst       bool
		want           float64
		ok             bool
	}{
		{name: "streamed", out: 500, hasOut: true, latency: 3000, first: 500, hasFirst: true, want: 200, ok: true},
		{name: "unknown usage", out: 0, hasOut: false, latency: 3000, first: 500, hasFirst: true},
		{name: "no output", out: 0, hasOut: true, latency: 3000, first: 500, hasFirst: true},
		{name: "no first byte", out: 100, hasOut: true, latency: 3000},
		{name: "everything at once", out: 100, hasOut: true, latency: 800, first: 800, hasFirst: true},
	}
	for _, c := range cases {
		got, ok := LLMTokensPerSecond(c.out, c.hasOut, c.latency, c.first, c.hasFirst)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	if !ValidLLMClientProtocol("") || !ValidLLMClientProtocol(LLMClientChat) || ValidLLMClientProtocol("gemini") {
		t.Error("ValidLLMClientProtocol")
	}
}
