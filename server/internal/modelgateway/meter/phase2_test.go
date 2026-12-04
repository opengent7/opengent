package meter

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestSniffWebSearchRequests(t *testing.T) {
	t.Run("anthropic stream", func(t *testing.T) {
		stream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ws_1\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":100}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"server_tool_use\",\"id\":\"srvtoolu_1\",\"name\":\"web_search\",\"input\":{\"query\":\"SECRET_SEARCH_QUERY\"}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"web_search_tool_result\",\"tool_use_id\":\"srvtoolu_1\",\"content\":[{\"type\":\"web_search_result\",\"title\":\"SECRET_TITLE\",\"url\":\"https://example.com/SECRET_PATH\"}]}}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":42,\"server_tool_use\":{\"web_search_requests\":3}}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		for _, chunk := range []int{1, 17, len(stream)} {
			s := NewSniffer(wire.Anthropic, "text/event-stream")
			feed(s, []byte(stream), chunk)
			got := s.Usage()
			if got.WebSearchRequests != 3 || got.Input != 100 || got.Output != 42 || got.Stop != "end_turn" {
				t.Fatalf("chunk %d: got %+v", chunk, got)
			}
			assertNoLeak(t, got)
		}
	})

	t.Run("anthropic json", func(t *testing.T) {
		body := `{"id":"msg_ws_2","model":"claude-sonnet-4-5","content":[{"type":"text","text":"SECRET_BODY"}],"stop_reason":"end_turn","usage":{"input_tokens":50,"output_tokens":20,"server_tool_use":{"web_search_requests":2}}}`
		s := NewSniffer(wire.Anthropic, "application/json")
		write(s, []byte(body))
		got := s.Usage()
		if got.WebSearchRequests != 2 || got.Input != 50 || got.Output != 20 {
			t.Fatalf("got %+v", got)
		}
		assertNoLeak(t, got)
	})

	t.Run("chat json with server_tool_use", func(t *testing.T) {
		body := `{"id":"chat_ws_1","model":"gpt-5","choices":[{"message":{"content":"SECRET_BODY"},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":10,"server_tool_use":{"web_search_requests":1}}}`
		s := NewSniffer(wire.Chat, "application/json")
		write(s, []byte(body))
		got := s.Usage()
		if got.WebSearchRequests != 1 || got.Input != 30 || got.Output != 10 {
			t.Fatalf("got %+v", got)
		}
		assertNoLeak(t, got)
	})

	t.Run("responses json with server_tool_use", func(t *testing.T) {
		body := `{"id":"resp_ws_1","model":"gpt-5","output":[{"type":"message","content":[{"type":"output_text","text":"SECRET_BODY"}]}],"usage":{"input_tokens":40,"output_tokens":15,"server_tool_use":{"web_search_requests":4}}}`
		s := NewSniffer(wire.Responses, "application/json")
		write(s, []byte(body))
		got := s.Usage()
		if got.WebSearchRequests != 4 || got.Input != 40 || got.Output != 15 {
			t.Fatalf("got %+v", got)
		}
		assertNoLeak(t, got)
	})
}
