package meter

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestSniffChatPromptCountAndMistralCached(t *testing.T) {
	// First chunk reports prompt_tokens + cached_tokens, second chunk repeats prompt_tokens without cache details (df26923a1).
	stream := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":10,\"num_cached_tokens\":800,\"reasoning_tokens\":4}}\n\n" +
		"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":25}}\n\n" +
		"data: [DONE]\n\n"
	s := NewSniffer(wire.Chat, "text/event-stream")
	_, _ = s.Write([]byte(stream))
	got := s.Usage()
	if got.Input != 200 || got.CacheRead != 800 || got.Output != 25 || got.Reasoning != 4 {
		t.Fatalf("got %+v, want Input=200 CacheRead=800 Output=25 Reasoning=4", got)
	}
}

func TestSniffBareJSONErrorLine(t *testing.T) {
	stream := "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"{\"error\":{\"code\":500,\"message\":\"SECRET_UPSTREAM_ERR\"}}\n"
	s := NewSniffer(wire.Chat, "text/event-stream")
	_, _ = s.Write([]byte(stream))
	if !s.Failed() || !s.Whole() {
		t.Fatalf("expected Failed=true Whole=true, got failed=%v whole=%v", s.Failed(), s.Whole())
	}
	assertNoLeak(t, s.Usage())
}
