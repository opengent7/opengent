package meter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const secretMarker = "SECRET_"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", name)) //nolint:gosec // 测试夹具，文件名来自用例常量
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("sk-")) {
		t.Fatalf("fixture %s looks like it carries a credential", name)
	}
	return b
}

func feed(s *Sniffer, b []byte, chunk int) {
	for i := 0; i < len(b); i += chunk {
		write(s, b[i:min(i+chunk, len(b))])
	}
}

func assertNoLeak(t *testing.T, values ...any) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	for _, v := range values {
		j, _ := json.Marshal(v)
		logger.Info("model usage", "value", v)
		for _, dump := range []string{fmt.Sprintf("%#v", v), fmt.Sprintf("%+v", v), string(j)} {
			if strings.Contains(dump, secretMarker) {
				t.Fatalf("result leaks content: %s", dump)
			}
		}
	}
	if strings.Contains(logs.String(), secretMarker) {
		t.Fatalf("logs leak content: %s", logs.String())
	}
}

func TestSniffAnthropicFixture(t *testing.T) {
	body := fixture(t, "anthropic_messages.sse")
	for _, chunk := range []int{1, 7, 64, len(body)} {
		s := NewSniffer(wire.Anthropic, "text/event-stream")
		feed(s, body, chunk)
		got := s.Usage()
		want := Usage{
			Input: 1203, Output: 87, CacheRead: 4096, CacheWrite: 512, CacheWrite1h: 256,
			Served: "claude-sonnet-4-5-20250929", ResponseID: "msg_01FAKEFIXTURE", Stop: "tool_use",
		}
		if got != want {
			t.Fatalf("chunk %d: got %+v want %+v", chunk, got, want)
		}
		if !s.Whole() || s.Failed() {
			t.Fatalf("chunk %d: whole %v failed %v", chunk, s.Whole(), s.Failed())
		}
		assertNoLeak(t, got)
	}
}

func TestSniffChatFixture(t *testing.T) {
	body := fixture(t, "openai_chat_completions.sse")
	for _, chunk := range []int{1, 13, len(body)} {
		s := NewSniffer(wire.Chat, "text/event-stream")
		feed(s, body, chunk)
		got := s.Usage()
		want := Usage{
			Input: 1024, Output: 64, CacheRead: 1024, Reasoning: 32,
			Served: "gpt-5-2025-08-07", ResponseID: "chatcmpl-FAKEFIXTURE", Stop: "tool_calls",
		}
		if got != want {
			t.Fatalf("chunk %d: got %+v want %+v", chunk, got, want)
		}
		if !s.Whole() || s.Failed() {
			t.Fatalf("chunk %d: whole %v failed %v", chunk, s.Whole(), s.Failed())
		}
		assertNoLeak(t, got)
	}
}

func TestUsageFieldsAreAllowListed(t *testing.T) {
	allowed := []string{"Input", "Output", "CacheRead", "CacheWrite", "CacheWrite1h", "Reasoning", "WebSearchRequests", "Served", "ResponseID", "Stop"}
	for _, typ := range []reflect.Type{reflect.TypeFor[Usage](), reflect.TypeFor[RequestMeta]()} {
		for f := range typ.Fields() {
			if !slices.Contains(append(allowed, "Model", "Stream"), f.Name) {
				t.Errorf("%s.%s is not in the D-076 allow-list", typ.Name(), f.Name)
			}
		}
	}
	for f := range reflect.TypeFor[Sniffer]().Fields() {
		if !slices.Contains([]string{"proto", "sse", "buf", "scan", "skipLF", "data", "end", "over", "u", "prompt", "served", "ended", "failed", "final", "closing", "metered", "firstContent"}, f.Name) {
			t.Errorf("Sniffer.%s is new: check it keeps only allow-listed values", f.Name)
		}
	}
}

func TestSniffErrorEventsOnlyFlagFailure(t *testing.T) {
	cases := []struct {
		proto  wire.Protocol
		stream string
	}{
		{wire.Anthropic, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"m\",\"usage\":{\"input_tokens\":5}}}\n\n" +
			"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"SECRET_overloaded\",\"message\":\"SECRET_ERROR_TEXT\"}}\n\n"},
		{wire.Chat, "data: {\"id\":\"c1\",\"model\":\"m\",\"provider\":\"SECRET_PROVIDER\",\"choices\":[]}\n\n" +
			"data: {\"error\":{\"message\":\"SECRET_ERROR_TEXT\",\"type\":\"SECRET_TYPE\",\"metadata\":{\"provider_name\":\"SECRET_PROVIDER\"}}}\n\n"},
		{wire.Responses, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"SECRET_STATUS\"," +
			"\"incomplete_details\":{\"reason\":\"SECRET_REASON\"},\"error\":{\"code\":\"SECRET_CODE\",\"message\":\"SECRET_ERROR_TEXT\"}}}\n\n"},
	}
	for _, tc := range cases {
		s := NewSniffer(tc.proto, "text/event-stream")
		write(s, []byte(tc.stream))
		u := s.Usage()
		if !s.Failed() || !s.Whole() {
			t.Fatalf("%s: failed %v whole %v", tc.proto, s.Failed(), s.Whole())
		}
		if u.Stop != "" {
			t.Fatalf("%s: stop %q (status / incomplete_details are not allow-listed)", tc.proto, u.Stop)
		}
		assertNoLeak(t, u, s.Failed())
	}
}

func TestSniffJSONBodyIgnoresContent(t *testing.T) {
	cases := []struct {
		proto wire.Protocol
		body  string
		want  Usage
	}{
		{
			wire.Anthropic, `{"id":"msg_2","model":"claude-x","content":[{"type":"text","text":"SECRET_ANSWER"},{"type":"tool_use","name":"SECRET_TOOL","input":{"q":"SECRET_ARG"}}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}}`,
			Usage{Input: 3, Output: 4, Served: "claude-x", ResponseID: "msg_2", Stop: "end_turn"},
		},
		{
			wire.Chat, `{"id":"c2","model":"gpt-x","provider":"SECRET_PROVIDER","choices":[{"message":{"content":"SECRET_ANSWER"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`,
			Usage{Input: 10, Output: 2, Served: "gpt-x", ResponseID: "c2", Stop: "stop"},
		},
		{
			wire.Responses, `{"id":"resp_2","model":"gpt-y","status":"SECRET_STATUS","output":[{"type":"message","content":[{"type":"output_text","text":"SECRET_ANSWER"}]}],"usage":{"input_tokens":8,"output_tokens":1}}`,
			Usage{Input: 8, Output: 1, Served: "gpt-y", ResponseID: "resp_2"},
		},
	}
	for _, tc := range cases {
		s := NewSniffer(tc.proto, "application/json")
		feed(s, []byte(tc.body), 5)
		if got := s.Usage(); got != tc.want {
			t.Fatalf("%s: got %+v want %+v", tc.proto, got, tc.want)
		}
		assertNoLeak(t, s.Usage())
	}
}

func TestSniffOversizedJSONIsDropped(t *testing.T) {
	s := NewSniffer(wire.Chat, "application/json")
	write(s, []byte(`{"usage":{"prompt_tokens":1},"x":"`))
	write(s, bytes.Repeat([]byte("a"), maxJSONBody))
	write(s, []byte(`"}`))
	if got := s.Usage(); got != (Usage{}) || s.buf != nil {
		t.Fatalf("oversized body still parsed: %+v", got)
	}
}

func TestReadRequestMeta(t *testing.T) {
	body := `{"model":"claude-sonnet-4-5","stream":true,"system":"SECRET_SYSTEM","metadata":{"user_id":"SECRET_USER"},` +
		`"messages":[{"role":"user","content":"SECRET_PROMPT"}],"tools":[{"name":"SECRET_TOOL","input_schema":{}}]}`
	m, err := ReadRequestMeta([]byte(body))
	if err != nil || m != (RequestMeta{Model: "claude-sonnet-4-5", Stream: true}) {
		t.Fatalf("meta %+v, %v", m, err)
	}
	assertNoLeak(t, m)
	if m, err := ReadRequestMeta([]byte(`{"messages":[]}`)); err != nil || m != (RequestMeta{}) {
		t.Fatalf("meta without model %+v, %v", m, err)
	}
	for _, bad := range []string{
		`{"model":"m","messages":[{"content":"SECRET_PROMPT"`,
		`{"model":["SECRET_PROMPT"]}`,
		`{"model":"m","stream":"SECRET_PROMPT"}`,
		`["SECRET_PROMPT"]`,
		`SECRET_PROMPT`,
	} {
		_, err := ReadRequestMeta([]byte(bad))
		if !errors.Is(err, ErrInvalidRequest) || strings.Contains(err.Error(), secretMarker) {
			t.Fatalf("error for %q: %v", bad, err)
		}
		assertNoLeak(t, err.Error())
	}
}

func TestSniffTruncated(t *testing.T) {
	const (
		aStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{\"input_tokens\":12,\"output_tokens\":1}}}\n\n"
		aDelta = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"SECRET_ANSWER\"}}\n\n"
		aStop  = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n"
		aEnd   = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		aErr   = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"SECRET_ERROR_TEXT\"}}\n\n"
		rStart = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n"
		rDelta = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_ANSWER\"}\n\n"
		rDone  = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}\n\n"
		rInc   = "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r\"}}\n\n"
		cDelta = "data: {\"id\":\"c\",\"choices\":[{\"delta\":{\"content\":\"SECRET_ANSWER\"}}]}\n\n"
		cStop  = "data: {\"id\":\"c\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n"
		cDone  = "data: [DONE]\n\n"
	)
	cases := []struct {
		name          string
		proto         wire.Protocol
		contentType   string
		stream        string
		truncated     bool
		failed, whole bool
		output        int
	}{
		{"anthropic whole", wire.Anthropic, "text/event-stream", aStart + aDelta + aStop + aEnd, false, false, true, 9},
		{"anthropic without message_stop", wire.Anthropic, "text/event-stream", aStart + aDelta + aStop, true, false, false, 9},
		{"anthropic cut mid-answer", wire.Anthropic, "text/event-stream", aStart + aDelta, true, false, false, 1},
		{"anthropic error event", wire.Anthropic, "text/event-stream", aStart + aDelta + aErr, false, true, true, 1},
		{"anthropic message_stop without newline", wire.Anthropic, "text/event-stream", aStart + aStop + strings.TrimSuffix(aEnd, "\n\n"), false, false, true, 9},
		{"responses completed", wire.Responses, "text/event-stream", rStart + rDelta + rDone, false, false, true, 3},
		{"responses incomplete", wire.Responses, "text/event-stream", rStart + rDelta + rInc, false, false, true, 0},
		{"responses without terminal", wire.Responses, "text/event-stream", rStart + rDelta, true, false, false, 0},
		{"chat whole", wire.Chat, "text/event-stream", cDelta + cStop + cDone, false, false, true, 2},
		{"chat without [DONE]", wire.Chat, "text/event-stream", cDelta + cStop, false, false, false, 2},
		{"chat cut mid-answer", wire.Chat, "text/event-stream", cDelta, false, false, false, 0},
		{"anthropic JSON body", wire.Anthropic, "application/json", `{"id":"m","usage":{"input_tokens":1,"output_tokens":2}}`, false, false, false, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSniffer(tc.proto, tc.contentType)
			write(s, []byte(tc.stream))
			u := s.Usage()
			if s.Truncated() != tc.truncated || s.Failed() != tc.failed || s.Whole() != tc.whole || u.Output != tc.output {
				t.Fatalf("truncated %v failed %v whole %v usage %+v", s.Truncated(), s.Failed(), s.Whole(), u)
			}
			assertNoLeak(t, u, s.Truncated())
		})
	}
}

func TestReadResponsesState(t *testing.T) {
	readState := func(body []byte) (ResponsesState, error) {
		var backing [32]wire.TopLevelField
		fields, ok := scanTopFields(body, backing[:])
		if !ok {
			return ResponsesState{}, ErrInvalidRequest
		}
		return ReadResponsesStateFromFields(body, fields)
	}
	stored := true
	off := false
	for _, tc := range []struct {
		body       string
		want       ResponsesState
		willBeKept bool
	}{
		{`{"model":"m","input":"SECRET_PROMPT"}`, ResponsesState{}, true},
		{`{"model":"m","previous_response_id":"resp_1","input":"SECRET_PROMPT"}`, ResponsesState{PreviousResponseID: "resp_1"}, true},
		{`{"model":"m","previous_response_id":null,"store":true}`, ResponsesState{Store: &stored}, true},
		{`{"model":"m","store":false,"input":[{"role":"user","content":"SECRET_PROMPT"}]}`, ResponsesState{Store: &off}, false},
		{`{"model":"m","conversation":{"id":"SECRET_CONV"}}`, ResponsesState{Conversation: true}, true},
		{`{"model":"m","conversation":"SECRET_CONV"}`, ResponsesState{Conversation: true}, true},
		{`{"model":"m","conversation":null}`, ResponsesState{}, true},
	} {
		got, err := readState([]byte(tc.body))
		if err != nil || !reflect.DeepEqual(got, tc.want) || got.Stored() != tc.willBeKept {
			t.Fatalf("%s: %+v (stored %v), %v", tc.body, got, got.Stored(), err)
		}
		assertNoLeak(t, got)
	}
	for _, bad := range []string{`{"previous_response_id":["SECRET_PROMPT"]}`, `{"store":"SECRET_PROMPT"}`, `SECRET_PROMPT`} {
		_, err := readState([]byte(bad))
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("error for %q: %v", bad, err)
		}
		assertNoLeak(t, err.Error())
	}
}

func TestSniffEnded(t *testing.T) {
	created := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_7\",\"model\":\"m\"}}\n\n"
	for _, tc := range []struct {
		name, last string
		ok         bool
	}{
		{"completed", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_7\"}}\n\n", true},
		{"incomplete", "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_7\"}}\n\n", true},
		{"failed", "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_7\"}}\n\n", false},
		{"error", "event: error\ndata: {\"type\":\"error\",\"message\":\"SECRET_ERROR\"}\n\n", false},
	} {
		s := NewSniffer(wire.Responses, "text/event-stream")
		_, _ = s.Write([]byte(created + "data: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_"))
		if id, ok := s.Ended(); ok || id != "resp_7" {
			t.Fatalf("%s: ended early %q %v", tc.name, id, ok)
		}
		_, _ = s.Write([]byte("ANSWER\"}\n\n" + tc.last))
		if id, ok := s.Ended(); ok != tc.ok || id != "resp_7" {
			t.Fatalf("%s: Ended() = %q, %v", tc.name, id, ok)
		}
	}
	j := NewSniffer(wire.Responses, "application/json")
	_, _ = j.Write([]byte(`{"id":"resp_8","object":"response","status":"completed"}`))
	if _, ok := j.Ended(); ok {
		t.Fatal("a JSON body never reports Ended")
	}
}

func TestSniffSettled(t *testing.T) {
	anthropic := string(fixture(t, "anthropic_messages.sse"))
	chat := string(fixture(t, "openai_chat_completions.sse"))
	responses := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n"
	before := func(s, marker string) string { return s[:strings.Index(s, marker)] }
	chatFinish := before(chat, `data: {"id":"chatcmpl-FAKEFIXTURE","object":"chat.completion.chunk","created":1761000000,"model":"gpt-5-2025-08-07","choices":[],"usage"`)
	cases := []struct {
		name   string
		proto  wire.Protocol
		stream string
		want   bool
	}{
		{"anthropic whole", wire.Anthropic, anthropic, true},
		{"anthropic before message_stop", wire.Anthropic, before(anthropic, "event: message_stop"), false},
		{"anthropic message_stop name only", wire.Anthropic, before(anthropic, "event: message_stop") + "event: message_stop\n", false},
		{"anthropic error", wire.Anthropic, before(anthropic, "event: message_delta") + "event: error\ndata: {\"type\":\"error\",\"error\":{}}\n\n", false},
		{"responses completed", wire.Responses, responses, true},
		{"responses incomplete", wire.Responses, strings.ReplaceAll(responses, "response.completed", "response.incomplete"), true},
		{"responses failed", wire.Responses, strings.ReplaceAll(responses, "response.completed", "response.failed"), false},
		{"responses before completed", wire.Responses, before(responses, "event: response.completed"), false},
		{"responses oversized completed", wire.Responses, before(responses, "event: response.completed") +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"pad\":\"" + strings.Repeat("x", maxSSEEvent) + "\"}\n\n", true},
		{"chat whole", wire.Chat, chat, true},
		{"chat finish and usage", wire.Chat, before(chat, "data: [DONE]"), true},
		{"chat finish without usage", wire.Chat, chatFinish, false},
		{"chat error", wire.Chat, "data: {\"error\":{\"message\":\"x\"}}\n\ndata: [DONE]\n\n", false},
	}
	for _, tc := range cases {
		for _, chunk := range []int{1, 13, len(tc.stream)} {
			if chunk == 1 && len(tc.stream) > 1<<16 {
				continue
			}
			s := NewSniffer(tc.proto, "text/event-stream")
			feed(s, []byte(tc.stream), chunk)
			if got := s.Settled(); got != tc.want {
				t.Errorf("%s (chunk %d): Settled %v, want %v", tc.name, chunk, got, tc.want)
			}
		}
	}
	if NewSniffer(wire.Responses, "application/json").Settled() {
		t.Fatal("a JSON body is never Settled")
	}
}

func TestSniffLargeResponsesEventOver1MiB(t *testing.T) {
	pad := strings.Repeat("a", 1500<<10)
	stream := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_big\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"pad\":\"" + pad + "\",\"usage\":{\"input_tokens\":12000,\"output_tokens\":450}}}\n\n"
	s := NewSniffer(wire.Responses, "text/event-stream")
	feed(s, []byte(stream), 32<<10)
	u := s.Usage()
	if u.Input != 12000 || u.Output != 450 {
		t.Fatalf("expected usage from >1 MiB SSE event, got %+v", u)
	}
	if !s.Whole() || !s.Settled() {
		t.Fatalf("expected whole=true settled=true, got whole=%v settled=%v", s.Whole(), s.Settled())
	}
}

func TestSniffGeminiMultiLineSSE(t *testing.T) {
	stream := "data: {\"meta\": {}\ndata: ,\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5}}\n\n"
	for _, chunk := range []int{1, 13, len(stream)} {
		s := NewSniffer(wire.Gemini, "text/event-stream")
		feed(s, []byte(stream), chunk)
		u := s.Usage()
		if u.Input != 10 || u.Output != 5 {
			t.Fatalf("chunk %d: expected Input=10 Output=5, got %+v", chunk, u)
		}
	}
}

func TestSniffStreamedPromptCachedReplacesInput(t *testing.T) {
	cases := []struct {
		name      string
		proto     wire.Protocol
		stream    string
		wantInput int
		wantRead  int
		wantOut   int
	}{
		{
			name:  "chat repeated prompt_tokens with full cache",
			proto: wire.Chat,
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1}}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name:  "chat zero prompt_tokens with full cache",
			proto: wire.Chat,
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1}}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name:  "gemini repeated promptTokenCount with full cache",
			proto: wire.Gemini,
			stream: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000,\"candidatesTokenCount\":1}}\n\n" +
				"data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1000,\"candidatesTokenCount\":5,\"cachedContentTokenCount\":1000}}\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name:  "gemini zero promptTokenCount with full cache",
			proto: wire.Gemini,
			stream: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":1000,\"candidatesTokenCount\":1}}\n\n" +
				"data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":0,\"candidatesTokenCount\":5,\"cachedContentTokenCount\":1000}}\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name:  "chat anthropic-style non-whole preserves input when prompt omitted later",
			proto: wire.Chat,
			stream: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":1,\"cache_read_input_tokens\":500}}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":5}}\n\n",
			wantInput: 100, wantRead: 500, wantOut: 5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSniffer(tc.proto, "text/event-stream")
			feed(s, []byte(tc.stream), len(tc.stream))
			u := s.Usage()
			if u.Input != tc.wantInput || u.CacheRead != tc.wantRead || u.Output != tc.wantOut {
				t.Fatalf("got Input=%d CacheRead=%d Output=%d, want %d/%d/%d",
					u.Input, u.CacheRead, u.Output, tc.wantInput, tc.wantRead, tc.wantOut)
			}
		})
	}
}
