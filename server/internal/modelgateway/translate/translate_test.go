package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const secretMarker = "SECRET_"

func TestOversizedSSEEvent(t *testing.T) {
	stream := "data: {\"padding\":\"SECRET_EVENT_CONTENT\",\n" +
		strings.Repeat("data: "+strings.Repeat(" ", 1<<20)+"\n", 32) +
		"data: \"choices\":[]}\n\n"
	for _, client := range []wire.Protocol{wire.Anthropic, wire.Chat, wire.Responses} {
		t.Run(string(client), func(t *testing.T) {
			r := &Request{Model: "client-model"}
			rec := httptest.NewRecorder()
			_, err := Stream(client, wire.Chat, r, strings.NewReader(stream), rec, Options{})
			if !errors.Is(err, wire.ErrSSEEventTooLarge) {
				t.Fatalf("stream error: %v", err)
			}
			if !strings.Contains(rec.Body.String(), "error") || strings.Contains(rec.Body.String(), secretMarker) {
				t.Fatal("stream must emit a content-free error event")
			}
			body, _, err := Collect(client, wire.Chat, r, strings.NewReader(stream), Options{})
			if !errors.Is(err, wire.ErrSSEEventTooLarge) || body != nil {
				t.Fatalf("collect error: %v, rendered %d bytes", err, len(body))
			}
		})
	}
}

var clientRequests = map[wire.Protocol]string{
	wire.Chat: `{"model":"client-model","stream":true,"max_tokens":512,"messages":[
		{"role":"system","content":"SECRET_SYSTEM"},
		{"role":"user","content":"SECRET_QUESTION"},
		{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"SECRET_PATH\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"SECRET_TOOL_OUTPUT"}],
		"tools":[{"type":"function","function":{"name":"read_file","description":"SECRET_DESC","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}],
		"tool_choice":"auto"}`,
	wire.Anthropic: `{"model":"client-model","stream":true,"max_tokens":512,"system":"SECRET_SYSTEM","messages":[
		{"role":"user","content":"SECRET_QUESTION"},
		{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"read_file","input":{"path":"SECRET_PATH"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"SECRET_TOOL_OUTPUT"}]}],
		"tools":[{"name":"read_file","description":"SECRET_DESC","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"tool_choice":{"type":"auto"}}`,
	wire.Responses: `{"model":"client-model","stream":true,"max_output_tokens":512,"instructions":"SECRET_SYSTEM","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"SECRET_QUESTION"}]},
		{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"SECRET_PATH\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"SECRET_TOOL_OUTPUT"}],
		"tools":[{"type":"function","name":"read_file","description":"SECRET_DESC","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"tool_choice":"auto"}`,
	wire.Gemini: `{"model":"client-model","stream":true,"systemInstruction":{"parts":[{"text":"SECRET_SYSTEM"}]},"generationConfig":{"maxOutputTokens":512},"contents":[
		{"role":"user","parts":[{"text":"SECRET_QUESTION"}]},
		{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"read_file","args":{"path":"SECRET_PATH"}}}]},
		{"role":"user","parts":[{"functionResponse":{"id":"call_1","name":"read_file","response":{"output":"SECRET_TOOL_OUTPUT"}}}]}],
		"tools":[{"functionDeclarations":[{"name":"read_file","description":"SECRET_DESC","parametersJsonSchema":{"type":"object","properties":{"path":{"type":"string"}}}}]}],
		"toolConfig":{"functionCallingConfig":{"mode":"AUTO"}}}`,
}

type shape struct {
	model, system string
	stream        bool
	tools         []string
	call          string
	callID        string
	result        string
	question      string
}

func shapeOf(t *testing.T, p wire.Protocol, body []byte) shape {
	t.Helper()
	r, err := ParseRequest(p, body)
	if err != nil {
		t.Fatalf("%s: built request does not parse: %v\n%s", p, err, body)
	}
	s := shape{model: r.Model, system: r.System, stream: r.Stream}
	for _, tool := range r.Tools {
		s.tools = append(s.tools, tool.Name)
	}
	for _, m := range r.Messages {
		for _, part := range m.Parts {
			switch part.Kind {
			case ToolCall:
				var args map[string]any
				_ = json.Unmarshal(part.Args, &args)
				s.call, s.callID = fmt.Sprintf("%s(%v)", part.Name, args["path"]), part.ID
			case ToolResult:
				s.result = part.CallID + "=" + part.Text
			case Text:
				if m.Role == "user" && s.question == "" {
					s.question = part.Text
				}
			}
		}
	}
	return s
}

func TestBuildRequestAcrossProtocols(t *testing.T) {
	want := shape{
		model: "upstream-model", system: "SECRET_SYSTEM", stream: true, tools: []string{"read_file"},
		call: "read_file(SECRET_PATH)", callID: "call_1", result: "call_1=SECRET_TOOL_OUTPUT", question: "SECRET_QUESTION",
	}
	for client, body := range clientRequests {
		for _, up := range wire.Protocols() {
			if !Supported(client, up) {
				continue
			}
			t.Run(string(client)+"->"+string(up), func(t *testing.T) {
				r, err := ParseRequest(client, []byte(body))
				if err != nil {
					t.Fatal(err)
				}
				built, err := BuildRequest(up, r, "upstream-model", "api.example.com")
				if err != nil {
					t.Fatal(err)
				}
				got := shapeOf(t, up, built)
				wantShape := want
				if up == wire.Gemini {
					wantShape.model = ""
					wantShape.stream = false
				}
				if fmt.Sprint(got) != fmt.Sprint(wantShape) {
					t.Fatalf("built %s request reads as %+v, want %+v\n%s", up, got, wantShape, built)
				}
				if up == wire.Chat && !bytes.Contains(built, []byte(`"include_usage":true`)) {
					t.Fatalf("a streamed Chat request must ask for usage: %s", built)
				}
			})
		}
	}
}

func TestSupported(t *testing.T) {
	for _, tc := range []struct {
		client, up wire.Protocol
		want       bool
	}{
		{wire.Chat, wire.Anthropic, true},
		{wire.Anthropic, wire.Chat, true},
		{wire.Responses, wire.Chat, true},
		{wire.Chat, wire.Responses, true},
		{wire.Anthropic, wire.Responses, true},
		{wire.Responses, wire.Anthropic, true},
		{wire.Chat, wire.Chat, false},
		{wire.Gemini, wire.Chat, true},
		{wire.Chat, wire.Gemini, true},
		{wire.Gemini, wire.Anthropic, true},
		{wire.Anthropic, wire.Gemini, true},
		{wire.Gemini, wire.Responses, true},
		{wire.Responses, wire.Gemini, true},
		{wire.Gemini, wire.Gemini, false},
		{"cohere", wire.Chat, false},
		{wire.Chat, "cohere", false},
	} {
		if got := Supported(tc.client, tc.up); got != tc.want {
			t.Errorf("Supported(%s, %s) = %v", tc.client, tc.up, got)
		}
	}
}

var upstreamReplies = map[wire.Protocol]string{
	wire.Anthropic: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_up\",\"model\":\"served-model\",\"usage\":{\"input_tokens\":100,\"cache_read_input_tokens\":20,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"SECRET_THOUGHT\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"SECRET_\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"ANSWER\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_9\",\"name\":\"read_file\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"SECRET_ARG\\\"}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":42}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	wire.Chat: "data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"reasoning_content\":\"SECRET_THOUGHT\"}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"SECRET_\"}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ANSWER\"}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"toolu_9\",\"type\":\"function\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"SECRET_ARG\\\"}\"}}]}}]}\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		": keepalive\n\n" +
		"data: {\"id\":\"chatcmpl-up\",\"model\":\"served-model\",\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":42,\"prompt_tokens_details\":{\"cached_tokens\":20}}}\n\n" +
		"data: [DONE]\n\n",
	wire.Responses: "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_up\",\"model\":\"served-model\"}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"reasoning\",\"id\":\"rs_1\"}}\n\n" +
		"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"SECRET_THOUGHT\"}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"SECRET_\"}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ANSWER\"}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"call_id\":\"toolu_9\",\"name\":\"read_file\"}}\n\n" +
		"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"{\\\"path\\\":\\\"SECRET_ARG\\\"}\"}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"call_id\":\"toolu_9\",\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"SECRET_ARG\\\"}\"}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_up\",\"status\":\"completed\",\"usage\":{\"input_tokens\":120,\"output_tokens\":42,\"input_tokens_details\":{\"cached_tokens\":20}}}}\n\n",
	wire.Gemini: "data: {\"responseId\":\"gem_up\",\"modelVersion\":\"served-model\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"SECRET_THOUGHT\",\"thought\":true}]},\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":120,\"cachedContentTokenCount\":20}}\n\n" +
		"data: {\"responseId\":\"gem_up\",\"modelVersion\":\"served-model\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"SECRET_\"}]},\"index\":0}]}\n\n" +
		"data: {\"responseId\":\"gem_up\",\"modelVersion\":\"served-model\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ANSWER\"}]},\"index\":0}]}\n\n" +
		"data: {\"responseId\":\"gem_up\",\"modelVersion\":\"served-model\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":\"toolu_9\",\"name\":\"read_file\",\"args\":{\"path\":\"SECRET_ARG\"}}}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":120,\"candidatesTokenCount\":42,\"cachedContentTokenCount\":20}}\n\n",
}

func reread(t *testing.T, p wire.Protocol, sse string) Result {
	t.Helper()
	dec := decoderFor(p)
	var col collector
	if err := wire.ReadSSE(strings.NewReader(sse), func(_, data string) error { return dec(data, col.add) }); err != nil {
		t.Fatal(err)
	}
	return col.finish()
}

func summary(res Result) string {
	var b strings.Builder
	for _, p := range res.Parts {
		switch p.Kind {
		case Thinking:
			fmt.Fprintf(&b, "think(%s) ", p.Text)
		case Text:
			fmt.Fprintf(&b, "text(%s) ", p.Text)
		case ToolCall:
			fmt.Fprintf(&b, "call(%s %s %s) ", p.ID, p.Name, p.Args)
		}
	}
	fmt.Fprintf(&b, "stop=%s in=%d read=%d out=%d", res.Stop, res.Usage.Input, res.Usage.CacheRead, res.Usage.Output)
	return b.String()
}

func TestStreamAcrossProtocols(t *testing.T) {
	want := `think(SECRET_THOUGHT) text(SECRET_ANSWER) call(toolu_9 read_file {"path":"SECRET_ARG"}) stop=tool in=100 read=20 out=42`
	for _, tc := range []struct{ client, up wire.Protocol }{
		{wire.Chat, wire.Anthropic},
		{wire.Anthropic, wire.Chat},
		{wire.Responses, wire.Chat},
		{wire.Chat, wire.Responses},
		{wire.Anthropic, wire.Responses},
		{wire.Responses, wire.Anthropic},
		{wire.Gemini, wire.Anthropic},
		{wire.Anthropic, wire.Gemini},
		{wire.Gemini, wire.Chat},
		{wire.Chat, wire.Gemini},
		{wire.Gemini, wire.Responses},
		{wire.Responses, wire.Gemini},
	} {
		name := string(tc.client) + "<-" + string(tc.up)
		r, err := ParseRequest(tc.client, []byte(clientRequests[tc.client]))
		if err != nil {
			t.Fatal(err)
		}
		t.Run(name+"/stream", func(t *testing.T) {
			rec := httptest.NewRecorder()
			out, err := Stream(tc.client, tc.up, r, strings.NewReader(upstreamReplies[tc.up]), rec, Options{})
			if err != nil || !out.Ended || out.Failed || !out.Said {
				t.Fatalf("outcome %+v, %v", out, err)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
				t.Fatalf("content type %q", ct)
			}
			res := reread(t, tc.client, rec.Body.String())
			got := summary(res)
			if got != want {
				t.Fatalf("client reads\n%s\nwant\n%s\nfrom\n%s", got, want, rec.Body.String())
			}
			if res.Model != "served-model" {
				t.Fatalf("model %q", res.Model)
			}
			assertNoLeak(t, out, err)
		})
		t.Run(name+"/collect", func(t *testing.T) {
			body, out, err := Collect(tc.client, tc.up, r, strings.NewReader(upstreamReplies[tc.up]), Options{})
			if err != nil || !out.Ended {
				t.Fatalf("outcome %+v, %v", out, err)
			}
			if !json.Valid(body) {
				t.Fatalf("not JSON: %s", body)
			}
			for _, s := range []string{"SECRET_ANSWER", "SECRET_ARG", "read_file", "served-model"} {
				if !bytes.Contains(body, []byte(s)) {
					t.Fatalf("reply lacks %s: %s", s, body)
				}
			}
			stop := map[wire.Protocol]string{
				wire.Chat:      `"finish_reason":"tool_calls"`,
				wire.Anthropic: `"stop_reason":"tool_use"`,
				wire.Responses: `"type":"function_call"`,
				wire.Gemini:    `"finishReason":"STOP"`,
			}[tc.client]
			if !bytes.Contains(body, []byte(stop)) {
				t.Fatalf("reply lacks %s: %s", stop, body)
			}
			assertNoLeak(t, out, err)
		})
	}
}

func TestStreamUpstreamErrorEvent(t *testing.T) {
	errBodies := map[wire.Protocol]string{
		wire.Anthropic: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\"}}\n\n" +
			"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"SECRET_TYPE\",\"message\":\"SECRET_ERROR_TEXT\"}}\n\n",
		wire.Chat: "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"data: {\"error\":{\"message\":\"SECRET_ERROR_TEXT\",\"type\":\"SECRET_TYPE\",\"code\":\"SECRET_CODE\"}}\n\n",
		wire.Responses: "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n" +
			"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"r\",\"error\":{\"code\":\"SECRET_CODE\",\"message\":\"SECRET_ERROR_TEXT\"}}}\n\n",
		wire.Gemini: "data: {\"error\":{\"code\":500,\"message\":\"SECRET_ERROR_TEXT\",\"status\":\"INTERNAL\"}}\n\n",
	}
	for _, up := range wire.Protocols() {
		for _, client := range wire.Protocols() {
			if !Supported(client, up) {
				continue
			}
			r, _ := ParseRequest(client, []byte(clientRequests[client]))
			rec := httptest.NewRecorder()
			out, err := Stream(client, up, r, strings.NewReader(errBodies[up]), rec, Options{})
			if !errors.Is(err, ErrUpstreamFailed) || !out.Failed {
				t.Fatalf("%s<-%s: %+v, %v", client, up, out, err)
			}
			if strings.Contains(rec.Body.String(), secretMarker) || !strings.Contains(rec.Body.String(), failedText) {
				t.Fatalf("%s<-%s: client got %s", client, up, rec.Body.String())
			}
			if body, _, err := Collect(client, up, r, strings.NewReader(errBodies[up]), Options{}); up != wire.Chat && (err == nil || body != nil) {
				t.Fatalf("%s<-%s: collected a failed reply: %s %v", client, up, body, err)
			}
			assertNoLeak(t, out, err)
		}
	}
}

func TestStreamEndedShort(t *testing.T) {
	cut := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"SECRET_HALF\"}}\n\n"
	r, _ := ParseRequest(wire.Chat, []byte(clientRequests[wire.Chat]))
	rec := httptest.NewRecorder()
	out, err := Stream(wire.Chat, wire.Anthropic, r, strings.NewReader(cut), rec, Options{})
	if !errors.Is(err, ErrEndedShort) || out.Ended {
		t.Fatalf("%+v, %v", out, err)
	}
	if !strings.Contains(rec.Body.String(), failedText) || strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("client got %s", rec.Body.String())
	}
	if _, _, err := Collect(wire.Chat, wire.Anthropic, r, strings.NewReader(cut), Options{}); !errors.Is(err, ErrEndedShort) {
		t.Fatalf("collect: %v", err)
	}
}

func TestStreamTerminalByUpstreamProtocol(t *testing.T) {
	cut := func(up wire.Protocol, marker string) string {
		reply := upstreamReplies[up]
		i := strings.Index(reply, marker)
		if i < 0 {
			t.Fatalf("no %q in the %s reply", marker, up)
		}
		return reply[:i]
	}
	cases := []struct {
		name  string
		up    wire.Protocol
		reply string
		short bool
	}{
		{"anthropic whole", wire.Anthropic, upstreamReplies[wire.Anthropic], false},
		{"anthropic without message_stop", wire.Anthropic, cut(wire.Anthropic, "event: message_stop"), true},
		{"anthropic cut mid-answer", wire.Anthropic, cut(wire.Anthropic, "event: message_delta"), true},
		{"responses whole", wire.Responses, upstreamReplies[wire.Responses], false},
		{"responses without terminal", wire.Responses, cut(wire.Responses, "event: response.completed"), true},
		{"chat whole", wire.Chat, upstreamReplies[wire.Chat], false},
		{"chat without [DONE]", wire.Chat, cut(wire.Chat, "data: [DONE]"), false},
		{"chat cut before finish_reason", wire.Chat, cut(wire.Chat, `data: {"id":"chatcmpl-up","model":"served-model","choices":[{"index":0,"delta":{},"finish_reason"`), true},
	}
	for _, tc := range cases {
		for _, client := range wire.Protocols() {
			if client == tc.up || !Supported(client, tc.up) {
				continue
			}
			t.Run(tc.name+"/"+string(client), func(t *testing.T) {
				r, _ := ParseRequest(client, []byte(clientRequests[client]))
				rec := httptest.NewRecorder()
				out, err := Stream(client, tc.up, r, strings.NewReader(tc.reply), rec, Options{})
				if tc.short != errors.Is(err, ErrEndedShort) || !tc.short && err != nil || out.Ended == tc.short {
					t.Fatalf("stream: %+v, %v", out, err)
				}
				if tc.short != strings.Contains(rec.Body.String(), failedText) {
					t.Fatalf("client got %s", rec.Body.String())
				}
				body, out, err := Collect(client, tc.up, r, strings.NewReader(tc.reply), Options{})
				if tc.short != errors.Is(err, ErrEndedShort) || !tc.short && err != nil || tc.short && body != nil {
					t.Fatalf("collect: %+v, %v", out, err)
				}
				assertNoLeak(t, out, err)
			})
		}
	}
}

func TestStreamKeepalive(t *testing.T) {
	r, _ := ParseRequest(wire.Anthropic, []byte(clientRequests[wire.Anthropic]))
	rec := httptest.NewRecorder()
	body := "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n: ping\n\n: ping\n\n" +
		"data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	if _, err := Stream(wire.Anthropic, wire.Chat, r, strings.NewReader(body), rec, Options{KeepaliveGap: time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), "event: ping") {
		t.Fatalf("no keepalive: %s", rec.Body.String())
	}
}

func TestParseErrorsCarryNoContent(t *testing.T) {
	for _, p := range wire.Protocols() {
		for _, body := range []string{`{"model":"SECRET_MODEL","messages":"SECRET_NOT_A_LIST"`, `{"messages":[{"role":"user","content":[{"type":1,"text":"SECRET_X"}]}],"input":[1]}`} {
			_, err := ParseRequest(p, []byte(body))
			if err == nil {
				continue
			}
			if !errors.Is(err, ErrInvalidRequest) || strings.Contains(err.Error(), secretMarker) {
				t.Fatalf("%s: %v", p, err)
			}
		}
	}
	if _, err := ParseRequest("cohere", []byte(`{}`)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cohere: %v", err)
	}
}

func TestNamespacedToolsGoBackToCodex(t *testing.T) {
	body := `{"model":"m","input":"hi","tools":[{"type":"namespace","name":"collab","tools":[{"type":"function","name":"spawn","parameters":{"type":"object"}}]},
		{"type":"custom","name":"apply_patch","description":"patch"}]}`
	r, err := ParseRequest(wire.Responses, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	built, _ := BuildRequest(wire.Chat, r, "m", "api.example.com")
	if !bytes.Contains(built, []byte(`"name":"collab__spawn"`)) || !bytes.Contains(built, []byte(`"name":"apply_patch"`)) {
		t.Fatalf("tools offered as %s", built)
	}
	up := "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"collab__spawn\",\"arguments\":\"{}\"}}," +
		"{\"index\":1,\"id\":\"c2\",\"function\":{\"name\":\"apply_patch\",\"arguments\":\"{\\\"input\\\":\\\"*** patch\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
	rec := httptest.NewRecorder()
	if _, err := Stream(wire.Responses, wire.Chat, r, strings.NewReader(up), rec, Options{}); err != nil {
		t.Fatal(err)
	}
	out := rec.Body.String()
	for _, s := range []string{`"namespace":"collab"`, `"name":"spawn"`, `"type":"custom_tool_call"`, `"input":"*** patch"`} {
		if !strings.Contains(out, s) {
			t.Fatalf("missing %s in %s", s, out)
		}
	}
}

func TestToolCallIDsSafeForAnthropic(t *testing.T) {
	id := "Bash:0#a65b"
	out := anthropicOutID(id)
	if !safeIDChars.MatchString(out) || anthropicInID(out) != id || anthropicOutID("toolu_1") != "toolu_1" {
		t.Fatalf("%q -> %q -> %q", id, out, anthropicInID(out))
	}
}

func TestCollectorLinearAndContinuationBufferCap(t *testing.T) {
	var col collector
	const n = 5000
	for range n {
		col.add(Event{Kind: KText, Text: "ab"})
	}
	res := col.finish()
	if len(res.Parts) != 1 || len(res.Parts[0].Text) != 2*n {
		t.Fatalf("unexpected collected parts: len=%d textLen=%d", len(res.Parts), len(res.Parts[0].Text))
	}

	chunk := strings.Repeat("a", 64<<10)
	var sse strings.Builder
	sse.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"claude\",\"usage\":{\"input_tokens\":1}}}\n\n")
	for range 10 {
		sse.WriteString("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + chunk + "\"}}\n\n")
	}
	resumed := false
	rec := httptest.NewRecorder()
	_, _ = StreamContinued(wire.Chat, wire.Anthropic, &Request{Model: "claude"}, strings.NewReader(sse.String()), rec, Options{}, func(string) (io.Reader, error) {
		resumed = true
		return nil, errors.New("should not resume")
	})
	if resumed {
		t.Fatalf("StreamContinued must not resume after exceeding maxContinuationAccBytes")
	}
}

func TestSupportsPrefillRejectsClaude46AndNewer(t *testing.T) {
	cases := []struct {
		model string
		want  bool
	}{
		{"claude-opus-4-5", true},
		{"claude-3-7-sonnet-20250219", true},
		{"claude-opus-4-6", false},
		{"claude-sonnet-4.6", false},
		{"claude-opus-4-7", false},
		{"claude-sonnet-5", false},
		{"claude-haiku-5-1", false},
		{"claude-4-6", false},
		{"claude-4.6", false},
		{"anthropic/claude-opus-4-7", false},
		{"gpt-5", false},
	}
	for _, tc := range cases {
		if got := SupportsPrefill(wire.Anthropic, tc.model, "api.anthropic.com"); got != tc.want {
			t.Errorf("SupportsPrefill(anthropic, %q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestBuildChatThinkOffOverridesEffort(t *testing.T) {
	r, err := ParseRequest(wire.Gemini, []byte(`{
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"thinkingConfig":{"thinkingLevel":"high","thinkingBudget":0}}
	}`))
	if err != nil {
		t.Fatalf("ParseRequest(gemini): %v", err)
	}
	if !r.ThinkOff || r.Effort != "high" {
		t.Fatalf("unexpected parsed request flags: thinkOff=%v effort=%q", r.ThinkOff, r.Effort)
	}
	body, err := BuildRequest(wire.Chat, r, "gpt-5.2", "api.openai.com")
	if err != nil {
		t.Fatalf("BuildRequest(chat): %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := out["reasoning_effort"]; got != "none" {
		t.Fatalf("reasoning_effort = %v, want none in %s", got, body)
	}
}

func assertNoLeak(t *testing.T, values ...any) {
	t.Helper()
	for _, v := range values {
		j, _ := json.Marshal(v)
		for _, dump := range []string{fmt.Sprintf("%#v", v), fmt.Sprintf("%+v", v), fmt.Sprint(v), string(j)} {
			if strings.Contains(dump, secretMarker) {
				t.Fatalf("result leaks content: %s", dump)
			}
		}
	}
}
