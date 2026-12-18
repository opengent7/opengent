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
		{path: LLMPathMessages, protocol: LLMClientAnthropic, app: LLMAppClaudeCode},
		{path: LLMPathResponses, protocol: LLMClientResponses, app: LLMAppCodex},
		{path: LLMPathChatCompletions, protocol: LLMClientChat, app: LLMAppQwenCode},
		{path: LLMPathModels, providerType: "anthropic", app: LLMAppClaudeCode},
		{path: LLMPathModels, providerType: "openai"},
		{path: LLMPathOther},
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
		{name: "single-chunk 1ms tail omitted", out: 61, hasOut: true, latency: 8991, first: 8990, hasFirst: true},
		{name: "at 50ms boundary omitted", out: 100, hasOut: true, latency: 850, first: 800, hasFirst: true},
		{name: "above 50ms boundary reported", out: 51, hasOut: true, latency: 851, first: 800, hasFirst: true, want: 1000, ok: true},
	}
	for _, c := range cases {
		got, ok := LLMTokensPerSecond(c.out, c.hasOut, c.latency, c.first, c.hasFirst)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	if !ValidLLMClientProtocol("") || !ValidLLMClientProtocol(LLMClientChat) || !ValidLLMClientProtocol(LLMClientGemini) || ValidLLMClientProtocol("cohere") {
		t.Error("ValidLLMClientProtocol")
	}
}
