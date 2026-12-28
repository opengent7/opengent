package meter

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestUsageBelievedClampsBounds(t *testing.T) {
	cases := []struct {
		name string
		in   Usage
		want Usage
	}{
		{
			name: "negative counts clamped to zero",
			in: Usage{
				Input:             -1_000_000,
				Output:            -50,
				CacheRead:         -10,
				CacheWrite:        -5,
				CacheWrite1h:      -3,
				Reasoning:         -1,
				WebSearchRequests: -9,
			},
			want: Usage{},
		},
		{
			name: "overflowing counts clamped to MaxTokenCount",
			in: Usage{
				Input:             9_000_000_000_000_000_000,
				Output:            8_000_000_000_000_000_000,
				CacheRead:         7_000_000_000_000_000_000,
				CacheWrite:        6_000_000_000_000_000_000,
				CacheWrite1h:      9_000_000_000_000_000_000,
				Reasoning:         5_000_000_000_000_000_000,
				WebSearchRequests: 9_000_000_000,
			},
			want: Usage{
				Input:             MaxTokenCount,
				Output:            MaxTokenCount,
				CacheRead:         MaxTokenCount,
				CacheWrite:        MaxTokenCount,
				CacheWrite1h:      MaxTokenCount,
				Reasoning:         MaxTokenCount,
				WebSearchRequests: MaxWebSearchRequests,
			},
		},
		{
			name: "cache_write_1h bounded by cache_write",
			in: Usage{
				Input:        100,
				CacheWrite:   200,
				CacheWrite1h: 500,
			},
			want: Usage{
				Input:        100,
				CacheWrite:   200,
				CacheWrite1h: 200,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.Believed(); got != tc.want {
				t.Fatalf("Believed()=%+v want %+v", got, tc.want)
			}
		})
	}

	var acc Usage
	acc.Accumulate(Usage{Input: MaxTokenCount, Output: -500})
	acc.Accumulate(Usage{Input: MaxTokenCount, Output: 25})
	if acc.Input != MaxTokenCount || acc.Output != 25 {
		t.Fatalf("Accumulate()=%+v want Input=%d Output=25", acc, MaxTokenCount)
	}
}

func TestSnifferClampsImpossibleTokensAcrossProtocols(t *testing.T) {
	cases := []struct {
		name  string
		proto wire.Protocol
		ct    string
		body  string
	}{
		{
			name:  "anthropic negative and huge tokens",
			proto: wire.Anthropic,
			ct:    "application/json",
			body:  `{"id":"msg_1","type":"message","model":"claude-sonnet-4-5","usage":{"input_tokens":-1000000,"output_tokens":9000000000000000000,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":999}}}`,
		},
		{
			name:  "chat sse negative and huge tokens",
			proto: wire.Chat,
			ct:    "text/event-stream",
			body:  "data: {\"id\":\"c1\",\"model\":\"gpt-5\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":-1000000,\"completion_tokens\":9000000000000000000}}\n\ndata: [DONE]\n\n",
		},
		{
			name:  "responses json negative and huge tokens",
			proto: wire.Responses,
			ct:    "application/json",
			body:  `{"id":"resp_1","model":"gpt-5","status":"completed","usage":{"input_tokens":-1000000,"output_tokens":9000000000000000000}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSniffer(tc.proto, tc.ct)
			_, _ = s.Write([]byte(tc.body))
			u := s.Usage()
			if u.Input < 0 || u.Input > MaxTokenCount || u.Output < 0 || u.Output > MaxTokenCount || u.CacheWrite1h > u.CacheWrite {
				t.Fatalf("usage out of believed bounds: %+v", u)
			}
			if u.Output != MaxTokenCount {
				t.Fatalf("expected huge output clamped to MaxTokenCount, got %+v", u)
			}
		})
	}
}

func TestAnthropicMessageDeltaReplacesPromptEstimate(t *testing.T) {
	t.Run("delta naming input_tokens replaces message_start estimate", func(t *testing.T) {
		stream := "" +
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":189513,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":0,\"cache_read_input_tokens\":198996,\"cache_creation_input_tokens\":0,\"output_tokens\":42}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		_, _ = s.Write([]byte(stream))
		u := s.Usage()
		if u.Input != 0 || u.CacheRead != 198996 || u.Output != 42 {
			t.Fatalf("got %+v want Input=0 CacheRead=198996 Output=42", u)
		}
	})

	t.Run("delta with output_tokens alone keeps message_start prompt counts", func(t *testing.T) {
		stream := "" +
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":1200,\"cache_read_input_tokens\":4000,\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":88}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		_, _ = s.Write([]byte(stream))
		u := s.Usage()
		if u.Input != 1200 || u.CacheRead != 4000 || u.Output != 88 {
			t.Fatalf("got %+v want Input=1200 CacheRead=4000 Output=88", u)
		}
	})

	t.Run("delta restating cache_creation_input_tokens preserves 1h split from message_start", func(t *testing.T) {
		stream := "" +
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":500,\"cache_creation_input_tokens\":3000,\"cache_creation\":{\"ephemeral_5m_input_tokens\":0,\"ephemeral_1h_input_tokens\":3000},\"output_tokens\":0}}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":500,\"cache_creation_input_tokens\":3000,\"output_tokens\":55}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		_, _ = s.Write([]byte(stream))
		u := s.Usage()
		if u.CacheWrite != 3000 || u.CacheWrite1h != 3000 || u.Output != 55 {
			t.Fatalf("got %+v want CacheWrite=3000 CacheWrite1h=3000 Output=55", u)
		}
	})
}

func TestSnifferOpenResponsesReasoningContentEvent(t *testing.T) {
	for _, evType := range []string{"response.reasoning.delta", "response.reasoning_summary.delta"} {
		t.Run(evType, func(t *testing.T) {
			s := NewSniffer(wire.Responses, "text/event-stream")
			_, _ = s.Write([]byte("data: {\"type\":\"" + evType + "\",\"delta\":\"thinking\"}\n\n"))
			if !s.HasContent() {
				t.Fatalf("expected HasContent()=true for %s", evType)
			}
		})
	}
}

func TestUsagePreArithmeticClampingAndSaturation(t *testing.T) {
	t.Run("responses negative cached_tokens cannot inflate input", func(t *testing.T) {
		s := NewSniffer(wire.Responses, "application/json")
		_, _ = s.Write([]byte(`{"id":"r1","model":"gpt-5","status":"completed","usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":-500,"cache_write_tokens":-200}}}`))
		u := s.Usage()
		if u.Input != 100 || u.CacheRead != 0 || u.CacheWrite != 0 || u.Output != 20 {
			t.Fatalf("got %+v want Input=100 Output=20 CacheRead=0 CacheWrite=0", u)
		}
	})

	t.Run("chat negative cached_tokens cannot inflate input", func(t *testing.T) {
		s := NewSniffer(wire.Chat, "application/json")
		_, _ = s.Write([]byte(`{"id":"c1","model":"gpt-5","choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":15,"prompt_tokens_details":{"cached_tokens":-500}}}`))
		u := s.Usage()
		if u.Input != 100 || u.CacheRead != 0 || u.Output != 15 {
			t.Fatalf("got %+v want Input=100 Output=15 CacheRead=0", u)
		}
	})

	t.Run("gemini huge candidates plus thoughts saturates without overflow", func(t *testing.T) {
		s := NewSniffer(wire.Gemini, "application/json")
		_, _ = s.Write([]byte(`{"responseId":"g1","modelVersion":"gemini-2.5-pro","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":-500,"candidatesTokenCount":9000000000000000000,"thoughtsTokenCount":9000000000000000000}}`))
		u := s.Usage()
		if u.Input != 100 || u.CacheRead != 0 || u.Output != MaxTokenCount || u.Reasoning != MaxTokenCount {
			t.Fatalf("got %+v want Input=100 Output=%d Reasoning=%d", u, MaxTokenCount, MaxTokenCount)
		}
	})

	t.Run("anthropic huge ephemeral 5m plus 1h saturates without overflow", func(t *testing.T) {
		s := NewSniffer(wire.Anthropic, "application/json")
		_, _ = s.Write([]byte(`{"id":"m1","type":"message","model":"claude-sonnet-5","usage":{"input_tokens":50,"output_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":9000000000000000000,"ephemeral_1h_input_tokens":9000000000000000000}}}`))
		u := s.Usage()
		if u.CacheWrite != MaxTokenCount || u.CacheWrite1h != MaxTokenCount {
			t.Fatalf("got %+v want CacheWrite=%d CacheWrite1h=%d", u, MaxTokenCount, MaxTokenCount)
		}
	})
}
