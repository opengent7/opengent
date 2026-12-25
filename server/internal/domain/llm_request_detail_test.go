package domain

import "testing"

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
