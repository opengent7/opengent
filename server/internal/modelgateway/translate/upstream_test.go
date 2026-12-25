// 来源：yetone/magpie internal/gateway 的 translate_stream_test.go、chat_tool_pairing_test.go、split_calls_test.go、
// anthropic_schema_test.go、stop_context_test.go、tool_strict_test.go、anthropic_ids_test.go、thinking_block_test.go、
// responses_allowed_tools_test.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package translate

import (
	"bufio"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func chatToSSE(t *testing.T, client wire.Protocol, chunks ...string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	enc := encoderFor(client, wire.NewSSEWriter(rec, nil), &Request{Model: "m"}, nil)
	var d chatDecoder
	for _, c := range chunks {
		if err := d.decode(c, enc.event); err != nil {
			t.Fatal(err)
		}
	}
	enc.finish()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var m map[string]any
			if json.Unmarshal([]byte(data), &m) == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

func TestChatTranslationKeepsFirstChoice(t *testing.T) {
	var d chatDecoder
	var got []Event
	for _, chunk := range []string{
		`{"id":"x","choices":[{"index":0,"delta":{"reasoning_content":"First thought","content":"Alpha","tool_calls":[{"index":0,"id":"first","function":{"name":"right","arguments":"{\"ok\":true}"}}]}},{"index":1,"delta":{"reasoning_content":"Other thought","content":"Beta","tool_calls":[{"index":0,"id":"other","function":{"name":"wrong","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":" again","tool_calls":[{"index":0,"function":{"arguments":"not mine"}}]},"finish_reason":"stop"},{"index":0,"delta":{"content":" done","tool_calls":[{"index":0,"function":{"arguments":" more"}}]},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","choices":[{"delta":{"content":"!"}}]}`,
	} {
		if err := d.decode(chunk, func(ev Event) { got = append(got, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	var text, think, toolID, toolName, args, stop string
	for _, ev := range got {
		switch ev.Kind {
		case KText:
			text += ev.Text
		case KThink:
			think += ev.Text
		case KToolStart:
			toolID, toolName = ev.ID, ev.Name
		case KToolArgs:
			args += ev.Text
		case KStop:
			stop = ev.Stop
		}
	}
	if text != "Alpha done!" || think != "First thought" || toolID != "first" || toolName != "right" || args != `{"ok":true} more` || stop != "tool" {
		t.Fatalf("mixed choices: text=%q think=%q tool=%q/%q args=%q stop=%q", text, think, toolID, toolName, args, stop)
	}
}

func TestResponsesBatchedToolCallsKeepTheirArguments(t *testing.T) {
	var d responsesDecoder
	var got []Event
	feed := func(s string) {
		t.Helper()
		if err := d.decode(s, func(ev Event) { got = append(got, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	feed(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read"}}`)
	feed(`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"read"}}`)
	feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"path\":\"a\"}"}`)
	feed(`{"type":"response.function_call_arguments.done","item_id":"fc_1","output_index":0,"arguments":"{\"path\":\"a\"}"}`)
	feed(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"path\":\"a\"}"}}`)
	feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":1,"delta":"{\"path\":\"b\"}"}`)
	feed(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"read","arguments":"{\"path\":\"b\"}"}}`)
	feed(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)

	var calls []string
	for _, ev := range got {
		switch ev.Kind {
		case KToolStart:
			calls = append(calls, ev.ID+":"+ev.Name)
		case KToolArgs:
			calls[len(calls)-1] += ":" + ev.Text
		}
	}
	if want := []string{"call_1:read:{\"path\":\"a\"}", "call_2:read:{\"path\":\"b\"}"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls=%v, want %v", calls, want)
	}
}

func TestResponsesInterleavedToolCallsKeepTheirArguments(t *testing.T) {
	t.Run("first call finishes first", func(t *testing.T) {
		var d responsesDecoder
		var got []Event
		feed := func(s string) {
			t.Helper()
			if err := d.decode(s, func(ev Event) { got = append(got, ev) }); err != nil {
				t.Fatal(err)
			}
		}
		feed(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read"}}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"a\":"}`)
		feed(`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"write"}}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":1,"delta":"{\"b\":1}"}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"1}"}`)
		feed(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"a\":1}"}}`)
		feed(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"write","arguments":"{\"b\":1}"}}`)
		feed(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)

		var calls []string
		for _, ev := range got {
			switch ev.Kind {
			case KToolStart:
				calls = append(calls, ev.ID+":"+ev.Name)
			case KToolArgs:
				calls[len(calls)-1] += ":" + ev.Text
			}
		}
		if want := []string{"call_1:read:{\"a\":1}", "call_2:write:{\"b\":1}"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls=%v, want %v", calls, want)
		}
	})

	t.Run("second call finishes while first call is still streaming", func(t *testing.T) {
		var d responsesDecoder
		var got []Event
		feed := func(s string) {
			t.Helper()
			if err := d.decode(s, func(ev Event) { got = append(got, ev) }); err != nil {
				t.Fatal(err)
			}
		}
		feed(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read"}}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"a\":"}`)
		feed(`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"write"}}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_2","output_index":1,"delta":"{\"b\":1}"}`)
		feed(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"write","arguments":"{\"b\":1}"}}`)
		feed(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"2}"}`)
		feed(`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"a\":2}"}}`)
		feed(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)

		var calls []string
		for _, ev := range got {
			switch ev.Kind {
			case KToolStart:
				calls = append(calls, ev.ID+":"+ev.Name)
			case KToolArgs:
				calls[len(calls)-1] += ":" + ev.Text
			}
		}
		if want := []string{"call_1:read:{\"a\":2}", "call_2:write:{\"b\":1}"}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls=%v, want %v", calls, want)
		}
	})
}

func TestResponsesSequentialUnidentifiableToolCallsKeepOrderAndArgs(t *testing.T) {
	t.Run("omitted item_id output_index and intermediate done", func(t *testing.T) {
		var d responsesDecoder
		var got []Event
		feed := func(s string) {
			t.Helper()
			if err := d.decode(s, func(ev Event) { got = append(got, ev) }); err != nil {
				t.Fatal(err)
			}
		}
		feed(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_a","name":"read"}}`)
		feed(`{"type":"response.function_call_arguments.delta","delta":"{\"path\":"}`)
		feed(`{"type":"response.function_call_arguments.delta","delta":"\"a.txt\"}"}`)
		feed(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_b","name":"write"}}`)
		feed(`{"type":"response.function_call_arguments.delta","delta":"{\"path\":\"b.txt\"}"}`)
		feed(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)

		var calls []string
		for _, ev := range got {
			switch ev.Kind {
			case KToolStart:
				calls = append(calls, ev.ID+":"+ev.Name)
			case KToolArgs:
				calls[len(calls)-1] += ":" + ev.Text
			}
		}
		want := []string{
			`call_a:read:{"path":"a.txt"}`,
			`call_b:write:{"path":"b.txt"}`,
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls=%v, want %v", calls, want)
		}
	})

	t.Run("unidentifiable first call with arguments.done before second call", func(t *testing.T) {
		var d responsesDecoder
		var got []Event
		feed := func(s string) {
			t.Helper()
			if err := d.decode(s, func(ev Event) { got = append(got, ev) }); err != nil {
				t.Fatal(err)
			}
		}
		feed(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_a","name":"read"}}`)
		feed(`{"type":"response.function_call_arguments.delta","delta":"{\"path\":\"a\"}"}`)
		feed(`{"type":"response.function_call_arguments.done","arguments":"{\"path\":\"a.full\"}"}`)
		feed(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_b","name":"bash"}}`)
		feed(`{"type":"response.function_call_arguments.delta","delta":"{\"cmd\":\"ls\"}"}`)
		feed(`{"type":"response.completed","response":{"status":"completed","output":[]}}`)

		var calls []string
		for _, ev := range got {
			switch ev.Kind {
			case KToolStart:
				calls = append(calls, ev.ID+":"+ev.Name)
			case KToolArgs:
				calls[len(calls)-1] += ":" + ev.Text
			}
		}
		want := []string{
			`call_a:read:{"path":"a.full"}`,
			`call_b:bash:{"cmd":"ls"}`,
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls=%v, want %v", calls, want)
		}
	})
}

func TestChatStreamFullCacheReplacesInput(t *testing.T) {
	cases := []struct {
		name      string
		stream    string
		wantInput int
		wantRead  int
		wantOut   int
	}{
		{
			name: "repeated prompt_tokens with full cache",
			stream: "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1}}\n\n" +
				"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n" +
				"data: [DONE]\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name: "zero prompt_tokens with full cache",
			stream: "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1}}\n\n" +
				"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n" +
				"data: [DONE]\n\n",
			wantInput: 0, wantRead: 1000, wantOut: 5,
		},
		{
			name: "non-whole anthropic-style usage preserves input when prompt omitted",
			stream: "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":1,\"cache_read_input_tokens\":500}}\n\n" +
				"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":5}}\n\n" +
				"data: [DONE]\n\n",
			wantInput: 100, wantRead: 500, wantOut: 5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := reread(t, wire.Chat, tc.stream)
			if res.Usage.Input != tc.wantInput || res.Usage.CacheRead != tc.wantRead || res.Usage.Output != tc.wantOut {
				t.Fatalf("got Input=%d CacheRead=%d Output=%d, want %d/%d/%d",
					res.Usage.Input, res.Usage.CacheRead, res.Usage.Output, tc.wantInput, tc.wantRead, tc.wantOut)
			}
		})
	}

	t.Run("translated anthropic SSE reports zero input_tokens on full cache", func(t *testing.T) {
		stream := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":1}}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\n" +
			"data: [DONE]\n\n"
		rec := httptest.NewRecorder()
		out, err := Stream(wire.Anthropic, wire.Chat, &Request{Model: "m", Stream: true}, strings.NewReader(stream), rec, Options{})
		if err != nil || !out.Ended || out.Failed {
			t.Fatalf("stream outcome = %+v err = %v", out, err)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"input_tokens":0`) || !strings.Contains(body, `"cache_read_input_tokens":1000`) {
			t.Fatalf("expected input_tokens:0 and cache_read_input_tokens:1000, got:\n%s", body)
		}
	})
}

func TestResponsesEncoderKeepsToolCallAfterHiddenThinking(t *testing.T) {
	rec := httptest.NewRecorder()
	e := &responsesEncoder{w: wire.NewSSEWriter(rec, nil), model: "m"}
	e.event(Event{Kind: KStart, MsgID: "resp_1", Model: "m"})
	e.event(Event{Kind: KToolStart, ID: "call_1", Name: "read"})
	e.event(Event{Kind: KToolArgs, Text: `{"path":"a"}`})
	e.event(Event{Kind: KThinkStart, ID: "rs_hidden"})
	e.event(Event{Kind: KSig, Text: "sealed"})
	e.event(Event{Kind: KToolStart, ID: "call_2", Name: "read"})
	e.event(Event{Kind: KToolArgs, Text: `{"path":"b"}`})
	e.finish()

	if !strings.Contains(rec.Body.String(), `"call_id":"call_1","item_id"`) || !strings.Contains(rec.Body.String(), `"arguments":"{\"path\":\"a\"}"`) {
		t.Fatalf("first tool call was lost after hidden thinking: %s", rec.Body.String())
	}
}

func TestChatTranslationKeepsOnlyChoiceIndexedOne(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"Hel"}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"content":"not mine"}},{"index":1,"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestChatTranslationAcceptsStringChoiceIndex(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"index":"0","delta":{"content":"Hel"}}]}`,
		`{"id":"x","choices":[{"index":"1","delta":{"content":"not mine"}},{"index":0,"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestChatTranslationUsageBeforeUnindexedChoice(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2}}`,
		`{"id":"x","choices":[{"index":null,"delta":{"content":"Hel"}}]}`,
		`{"id":"x","choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestChatTranslationUnindexedRoleBeforeIndexedChoice(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"delta":{"role":"assistant"}}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"Hel"}}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestChatTranslationUnindexedChunksContinueIndexedChoice(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"H"}}]}`,
		`{"id":"x","choices":[{"delta":{"content":"e"}}]}`,
		`{"id":"x","choices":[{"index":null,"delta":{"content":"l"}}]}`,
		`{"id":"x","choices":[{"index":{},"delta":{"content":"l"}}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"o"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestChatTranslationEquivalentNumericIndexes(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"index":1.0,"delta":{"content":"Hel"}}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
	)
	var text string
	for _, ev := range out {
		if ev["type"] == "response.output_text.delta" {
			text += ev["delta"].(string)
		}
	}
	if text != "Hello" {
		t.Fatalf("translated text = %q; want Hello", text)
	}
}

func TestParallelToolCallIDs(t *testing.T) {
	var chunks []string
	for i, id := range []string{"call_00", "call_01", "call_02"} {
		chunks = append(chunks, `{"id":"x","choices":[{"delta":{"tool_calls":[{"index":`+string(rune('0'+i))+`,"id":"`+id+`","type":"function","function":{"name":"run","arguments":""}}]}}]}`,
			`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":`+string(rune('0'+i))+`,"function":{"arguments":"{\"cmd\":\"`+id+`\"}"}}]}}]}`)
	}
	chunks = append(chunks, `{"id":"x","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	var got []string
	for _, ev := range chatToSSE(t, wire.Responses, chunks...) {
		if ev["type"] != "response.output_item.done" {
			continue
		}
		item := ev["item"].(map[string]any)
		if item["type"] != "function_call" {
			continue
		}
		var args struct{ Cmd string }
		_ = json.Unmarshal([]byte(item["arguments"].(string)), &args)
		if item["call_id"] != args.Cmd {
			t.Errorf("call %s went out with id %v", args.Cmd, item["call_id"])
		}
		got = append(got, item["call_id"].(string))
	}
	if strings.Join(got, ",") != "call_00,call_01,call_02" {
		t.Fatalf("call ids = %v", got)
	}
}

func TestReasoningSentUnderBothNames(t *testing.T) {
	var think strings.Builder
	for _, ev := range chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"delta":{"reasoning_content":"The ","reasoning":"The "}}]}`,
		`{"id":"x","choices":[{"delta":{"reasoning_content":"user","reasoning":"user"}}]}`,
		`{"id":"x","choices":[{"delta":{"reasoning":" wants"}}]}`,
		`{"id":"x","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`) {
		if ev["type"] == "response.reasoning_summary_text.delta" {
			think.WriteString(ev["delta"].(string))
		}
	}
	if think.String() != "The user wants" {
		t.Fatalf("thinking = %q", think.String())
	}
}

func TestStreamedCallStopsForTool(t *testing.T) {
	var d responsesDecoder
	var stop string
	for _, c := range []string{
		`{"type":"response.created","response":{"id":"r1"}}`,
		`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"c1","name":"get_weather"}}`,
		`{"type":"response.function_call_arguments.delta","delta":"{\"city\":\"Paris\"}"}`,
		`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
	} {
		_ = d.decode(c, func(e Event) {
			if e.Kind == KStop {
				stop = e.Stop
			}
		})
	}
	if stop != "tool" {
		t.Fatalf("stop %q", stop)
	}
}

func TestChatTranslationToolCallIDRepeated(t *testing.T) {
	var d chatDecoder
	var got []Event
	for _, chunk := range []string{
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{\"ci"}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"ty\":\"SF\"}"}}]}}]}`,
		`{"id":"x","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	} {
		if err := d.decode(chunk, func(ev Event) { got = append(got, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	var starts []Event
	var args, stop string
	for _, ev := range got {
		switch ev.Kind {
		case KToolStart:
			starts = append(starts, ev)
		case KToolArgs:
			args += ev.Text
		case KStop:
			stop = ev.Stop
		}
	}
	if len(starts) != 1 {
		t.Fatalf("a repeated id started %d calls, want 1: %+v", len(starts), starts)
	}
	if starts[0].ID != "call_1" || starts[0].Name != "get_weather" {
		t.Fatalf("call = %q %q", starts[0].ID, starts[0].Name)
	}
	if args != `{"city":"SF"}` {
		t.Fatalf("arguments = %q", args)
	}
	if stop != "tool" {
		t.Fatalf("stop = %q, want tool", stop)
	}
}

func TestRepeatedToolCallIDOpensOneBlock(t *testing.T) {
	out := chatToSSE(t, wire.Anthropic,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{\"city\":"}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"\"SF\"}"}}]}}]}`,
		`{"id":"x","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	)
	var blocks []map[string]any
	var input string
	for _, ev := range out {
		switch ev["type"] {
		case "content_block_start":
			if b, ok := ev["content_block"].(map[string]any); ok && b["type"] == "tool_use" {
				blocks = append(blocks, b)
			}
		case "content_block_delta":
			if d, ok := ev["delta"].(map[string]any); ok && d["type"] == "input_json_delta" {
				input += d["partial_json"].(string)
			}
		}
	}
	if len(blocks) != 1 {
		t.Fatalf("%d tool_use blocks, want 1: %+v", len(blocks), blocks)
	}
	if blocks[0]["id"] != "call_1" || blocks[0]["name"] != "get_weather" {
		t.Fatalf("block = %v", blocks[0])
	}
	var args map[string]any
	if json.Unmarshal([]byte(input), &args) != nil {
		t.Fatalf("arguments %q are not one whole JSON object", input)
	}
	if args["city"] != "SF" {
		t.Fatalf("arguments = %v", args)
	}
}

func TestRepeatedToolCallIDKeepsParallelCalls(t *testing.T) {
	out := chatToSSE(t, wire.Responses,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"one","arguments":""}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"{\"n\":1}"}}]}}]}`,
		`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"two","arguments":"{\"n\":2}"}}]}}]}`,
		`{"id":"x","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	)
	var calls []string
	for _, ev := range out {
		if ev["type"] != "response.output_item.done" {
			continue
		}
		item, _ := ev["item"].(map[string]any)
		if item["type"] != "function_call" {
			continue
		}
		calls = append(calls, item["call_id"].(string)+"="+item["arguments"].(string))
	}
	if strings.Join(calls, " ") != `call_a={"n":1} call_b={"n":2}` {
		t.Fatalf("calls = %v", calls)
	}
}

func chatTrace(t *testing.T, r *Request) (string, []map[string]any) {
	t.Helper()
	body := buildChat(r, "kimi-k3", "api.moonshot.cn", false)
	var q struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(body, &q); err != nil {
		t.Fatalf("built request does not parse: %v", err)
	}
	var b strings.Builder
	for _, m := range q.Messages {
		role, _ := m["role"].(string)
		b.WriteString(" " + role)
		if calls, ok := m["tool_calls"].([]any); ok {
			var ids []string
			for _, c := range calls {
				id, _ := c.(map[string]any)["id"].(string)
				ids = append(ids, id)
			}
			b.WriteString("(" + strings.Join(ids, ",") + ")")
		}
		if id, ok := m["tool_call_id"].(string); ok {
			b.WriteString("(" + id + ")")
		}
	}
	return strings.TrimSpace(b.String()), q.Messages
}

func kimiValid(msgs []map[string]any) bool {
	var pending map[string]bool
	for _, m := range msgs {
		switch m["role"] {
		case "assistant":
			pending = nil
			if calls, ok := m["tool_calls"].([]any); ok {
				pending = map[string]bool{}
				for _, c := range calls {
					id, _ := c.(map[string]any)["id"].(string)
					pending[id] = true
				}
			}
		case "tool":
			id, _ := m["tool_call_id"].(string)
			if !pending[id] {
				return false
			}
		default:
			pending = nil
		}
	}
	return true
}

func idsUsedOnce(msgs []map[string]any) bool {
	calls, answers := map[string]int{}, map[string]int{}
	for _, m := range msgs {
		if cs, ok := m["tool_calls"].([]any); ok {
			for _, c := range cs {
				id, _ := c.(map[string]any)["id"].(string)
				calls[id]++
			}
		}
		if m["role"] == "tool" {
			id, _ := m["tool_call_id"].(string)
			answers[id]++
		}
	}
	for id, n := range calls {
		if id == "" || n > 1 {
			return false
		}
	}
	for id, n := range answers {
		if id == "" || n > 1 {
			return false
		}
	}
	return true
}

func call(id string) Part {
	return Part{Kind: ToolCall, ID: id, Name: "run", Args: json.RawMessage(`{}`)}
}

func result(id, out string) Part {
	return Part{Kind: ToolResult, CallID: id, Text: out}
}

func TestChatToolResultsLeadInCallOrder(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "run them"}}},
		{Role: "assistant", Parts: []Part{call("A"), call("B"), call("C"), call("D")}},
		{Role: "user", Parts: []Part{
			{Kind: Text, Text: "note from an attachment"},
			result("C", "3"), result("A", "1"), result("D", "4"), result("B", "2"),
		}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "user assistant(A,B,C,D) tool(A) tool(B) tool(C) tool(D) user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if !kimiValid(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatToolResultsGatherAcrossUserMessages(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "assistant", Parts: []Part{call("A"), call("B")}},
		{Role: "user", Parts: []Part{result("B", "2")}},
		{Role: "user", Parts: []Part{result("A", "1")}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "assistant(A,B) tool(A) tool(B)"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if !kimiValid(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatOrphanToolResultBecomesUserMessage(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{result("X", "kept")}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "go on"}}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "user user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if c, _ := msgs[0]["content"].(string); c != "kept" {
		t.Fatalf("orphan result content = %q", c)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatLateToolResultJoinsUserMessage(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "assistant", Parts: []Part{call("A")}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "note"}}},
		{Role: "user", Parts: []Part{result("A", "real result")}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "assistant(A) tool(A) user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if c, _ := msgs[1]["content"].(string); !strings.Contains(c, "unavailable") {
		t.Fatalf("closed exchange's synthetic result = %q", c)
	}
	c, _ := msgs[2]["content"].(string)
	if !strings.Contains(c, "note") || !strings.Contains(c, "real result") {
		t.Fatalf("user message = %q", c)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatDuplicateToolResultsKeepFirst(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "assistant", Parts: []Part{call("A")}},
		{Role: "user", Parts: []Part{result("A", "1"), result("A", "1 again")}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "assistant(A) tool(A)"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if c, _ := msgs[1]["content"].(string); c != "1" {
		t.Fatalf("answer = %q, want the first", c)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatEmptyToolCallIDBecomesUserMessage(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{result("", "no call")}},
	}}
	trace, msgs := chatTrace(t, r)
	if trace != "user" {
		t.Fatalf("trace = %q, want %q", trace, "user")
	}
	if c, _ := msgs[0]["content"].(string); c != "no call" {
		t.Fatalf("content = %q", c)
	}
	if !idsUsedOnce(msgs) {
		t.Fatal("an empty tool_call_id leaked into the exchange")
	}
}

func TestChatUnansweredCallGetsSyntheticResult(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "assistant", Parts: []Part{call("A")}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "继续"}}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "assistant(A) tool(A) user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if c, _ := msgs[1]["content"].(string); !strings.Contains(c, "unavailable") {
		t.Fatalf("synthetic result content = %q", c)
	}
	if !kimiValid(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatThinkingOnlyAssistantDroppedInsideExchange(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "assistant", Parts: []Part{call("A")}},
		{Role: "assistant", Parts: []Part{{Kind: Thinking, Text: "hmm", Signature: "sig"}}},
		{Role: "user", Parts: []Part{result("A", "1")}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "assistant(A) tool(A)"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if c, _ := msgs[1]["content"].(string); c != "1" {
		t.Fatalf("answer = %q, want the real result", c)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatThinkingOnlyAssistantKeptOutsideExchange(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}},
		{Role: "assistant", Parts: []Part{{Kind: Thinking, Text: "hmm", Signature: "sig"}}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "继续"}}},
	}}
	trace, _ := chatTrace(t, r)
	want := "user assistant user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
}

func TestChatSessionShapeStaysValid(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "look into it"}}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "on it"}}},
		{Role: "assistant", Parts: []Part{call("A"), call("B")}},
		{Role: "user", Parts: []Part{result("B", "2")}},
		{Role: "user", Parts: []Part{result("A", "1")}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "one more"}}},
		{Role: "assistant", Parts: []Part{call("C")}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "interrupted"}}},
		{Role: "user", Parts: []Part{result("C", "late")}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "done"}}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "thanks"}}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "user assistant assistant(A,B) tool(A) tool(B) assistant assistant(C) tool(C) user assistant user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

func TestChatCleanExchangeUntouched(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "hello"}}},
		{Role: "assistant", Parts: []Part{call("A"), call("B")}},
		{Role: "user", Parts: []Part{result("A", "1"), result("B", "2")}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "thanks"}}},
	}}
	trace, msgs := chatTrace(t, r)
	want := "user assistant assistant(A,B) tool(A) tool(B) user"
	if trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if !kimiValid(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
}

const splitCalls = `{"model":"m","max_tokens":1024,"messages":[
 {"role":"user","content":"read a and b"},
 {"role":"assistant","content":[{"type":"tool_use","id":"toolu_a","name":"read","input":{"path":"a"}}]},
 {"role":"assistant","content":[{"type":"tool_use","id":"toolu_b","name":"read","input":{"path":"b"}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_a","content":"A!"},
                           {"type":"tool_result","tool_use_id":"toolu_b","content":"B!"}]}]}`

func parseSplit(t *testing.T, body string) *Request {
	t.Helper()
	r, err := parseAnthropic([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChatSplitParallelCallsKeepTheirResults(t *testing.T) {
	r := parseSplit(t, splitCalls)
	trace, msgs := chatTrace(t, r)
	if want := "user assistant(toolu_a,toolu_b) tool(toolu_a) tool(toolu_b)"; trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if a, b := msgs[2]["content"], msgs[3]["content"]; a != "A!" || b != "B!" {
		t.Fatalf("results = %q, %q, want the real ones", a, b)
	}
	if !kimiValid(msgs) || !idsUsedOnce(msgs) {
		t.Fatal("sequence fails Kimi's tool exchange validation")
	}
	if len(r.Messages) != 4 {
		t.Fatalf("the request's own messages changed: %d", len(r.Messages))
	}
}

func TestChatSplitCallsUnansweredStillSynthetic(t *testing.T) {
	r := parseSplit(t, strings.Replace(splitCalls,
		`{"type":"tool_result","tool_use_id":"toolu_a","content":"A!"},`, "", 1))
	trace, msgs := chatTrace(t, r)
	if want := "user assistant(toolu_a,toolu_b) tool(toolu_b) tool(toolu_a)"; trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if a, _ := msgs[3]["content"].(string); !strings.Contains(a, "unavailable") {
		t.Fatalf("unanswered toolu_a = %q, want the synthetic result", a)
	}
	if b := msgs[2]["content"]; b != "B!" {
		t.Fatalf("toolu_b = %q, want B!", b)
	}
}

func TestChatSplitTextAfterCallKeepsResult(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "read a"}}},
		{Role: "assistant", Parts: []Part{call("A")}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "reading"}}},
		{Role: "user", Parts: []Part{result("A", "1")}},
	}}
	trace, msgs := chatTrace(t, r)
	if want := "user assistant(A) tool(A)"; trace != want {
		t.Fatalf("trace = %q, want %q", trace, want)
	}
	if msgs[1]["content"] != "reading" || msgs[2]["content"] != "1" {
		t.Fatalf("assistant %q, answer %q", msgs[1]["content"], msgs[2]["content"])
	}
}

func TestChatConsecutiveTextAssistantsUnchanged(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "one"}}},
		{Role: "assistant", Parts: []Part{{Kind: Text, Text: "two"}}},
	}}
	if trace, _ := chatTrace(t, r); trace != "user assistant assistant" {
		t.Fatalf("trace = %q", trace)
	}
}

func TestResponsesSplitParallelCallsKeepTheirResults(t *testing.T) {
	var q struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(buildResponses(parseSplit(t, splitCalls), "gpt-5.4"), &q); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range q.Input {
		s, _ := it["type"].(string)
		if id, ok := it["call_id"].(string); ok {
			s += "(" + id
			if out, ok := it["output"].(string); ok {
				s += "=" + out
			}
			s += ")"
		}
		got = append(got, s)
	}
	want := "message function_call(toolu_a) function_call(toolu_b) function_call_output(toolu_a=A!) function_call_output(toolu_b=B!)"
	if strings.Join(got, " ") != want {
		t.Fatalf("input = %s\nwant    %s", strings.Join(got, " "), want)
	}
}

func TestAnthropicToolSchemaRoot(t *testing.T) {
	for name, schema := range map[string]string{
		"anyOf": `{"anyOf":[{"type":"object","properties":{"mode":{"const":"create"},"name":{"type":"string"}},"required":["mode","name"]},{"type":"object","properties":{"mode":{"const":"delete"},"id":{"type":"string"}},"required":["mode","id"]}]}`,
		"oneOf": `{"type":"object","oneOf":[{"$ref":"#/$defs/a"}],"$defs":{"a":{"type":"object","properties":{"mode":{"type":"string"}},"required":["mode"]}}}`,
		"allOf": `{"allOf":[{"type":"object","properties":{"a":{"type":"string"}},"required":["a"]},{"type":"object","properties":{"b":{"type":"number"}},"required":["b"]}]}`,
	} {
		r := &Request{Tools: []Tool{{Name: "automation_update", Schema: json.RawMessage(schema)}}}
		var out struct {
			Tools []struct {
				InputSchema map[string]any `json:"input_schema"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(buildAnthropic(r, "claude-opus-5-5"), &out); err != nil || len(out.Tools) != 1 {
			t.Fatalf("%s: %v %+v", name, err, out)
		}
		s := out.Tools[0].InputSchema
		for _, k := range []string{"anyOf", "oneOf", "allOf"} {
			if _, ok := s[k]; ok {
				t.Fatalf("%s: %s still at the root: %v", name, k, s)
			}
		}
		props, _ := s["properties"].(map[string]any)
		if s["type"] != "object" || len(props) == 0 {
			t.Fatalf("%s: root %v", name, s)
		}
		req, _ := s["required"].([]any)
		switch name {
		case "anyOf":
			if len(props) != 3 || len(req) != 1 || req[0] != "mode" {
				t.Fatalf("anyOf merged as %v", s)
			}
		case "allOf":
			if len(props) != 2 || len(req) != 2 {
				t.Fatalf("allOf merged as %v", s)
			}
		}
	}
	plain := `{"type":"object","properties":{"x":{"anyOf":[{"type":"string"},{"type":"null"}]}}}`
	r := &Request{Tools: []Tool{{Name: "t", Schema: json.RawMessage(plain)}}}
	var out struct {
		Tools []struct {
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(buildAnthropic(r, "claude-opus-5-5"), &out)
	if string(out.Tools[0].InputSchema) != plain {
		t.Fatalf("a nested anyOf was changed: %s", out.Tools[0].InputSchema)
	}
}

func TestAnthropicToolSchemaInvalidRequired(t *testing.T) {
	for _, union := range []string{"anyOf", "oneOf"} {
		for _, invalid := range []string{`{}`, `[]`} {
			t.Run(union+invalid, func(t *testing.T) {
				body := `{"model":"m","messages":[],"tools":[{"type":"function","function":{"name":"tool","parameters":{"` + union + `":[` +
					`{"type":"object","properties":{"name":{"type":"string"}},"required":["name",` + invalid + `]},` +
					`{"type":"object","properties":{"name":{"type":"string"}},"required":["name",` + invalid + `]}]}}}]}`
				r, err := ParseRequest(wire.Chat, []byte(body))
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := BuildRequest(wire.Anthropic, r, "claude-opus-5-5", "")
				if err != nil {
					t.Fatal(err)
				}
				var out struct {
					Tools []struct {
						InputSchema struct {
							Required []string `json:"required"`
						} `json:"input_schema"`
					} `json:"tools"`
				}
				if err := json.Unmarshal(encoded, &out); err != nil {
					t.Fatal(err)
				}
				if len(out.Tools) != 1 || len(out.Tools[0].InputSchema.Required) != 1 || out.Tools[0].InputSchema.Required[0] != "name" {
					t.Fatalf("required properties = %+v", out.Tools)
				}
			})
		}
	}
}

func TestContextWindowStopIsTruncation(t *testing.T) {
	var col collector
	for _, c := range []string{
		`{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-5","usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Half an ans"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"model_context_window_exceeded"},"usage":{"output_tokens":5}}`,
	} {
		_ = decodeAnthropic(c, col.add)
	}
	res := col.finish()
	var chat struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(renderChat(res, "m", nil), &chat)
	if got := chat.Choices[0].FinishReason; got != "length" {
		t.Errorf("chat finish_reason = %q, want length", got)
	}
	var resp struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(renderResponses(res, "m", nil, nil), &resp)
	if resp.Status != "incomplete" {
		t.Errorf("responses status = %q, want incomplete", resp.Status)
	}
}

func TestResponsesToolStrict(t *testing.T) {
	schema := `{"type":"object","properties":{"path":{"type":"string","pattern":"^(?!.*\\.\\.).+$"}}}`
	strictOf := func(r *Request) map[string]any {
		var out struct {
			Tools []map[string]any `json:"tools"`
		}
		if err := json.Unmarshal(buildResponses(r, "gpt-6.1-sol"), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]any{}
		for _, tool := range out.Tools {
			v, ok := tool["strict"]
			if !ok {
				t.Fatalf("tool %v has no strict", tool["name"])
			}
			got[tool["name"].(string)] = v
		}
		return got
	}

	r, err := parseAnthropic([]byte(`{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"hi"}],
		"tools":[{"name":"read","description":"Read a file","input_schema":` + schema + `}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strictOf(r); got["read"] != false {
		t.Fatalf("Anthropic tool: strict %v", got)
	}

	r, err = parseResponses([]byte(`{"model":"m","input":"hi","tools":[
		{"type":"function","name":"loose","parameters":` + schema + `},
		{"type":"function","name":"held","strict":true,"parameters":{"type":"object","properties":{},"required":[],"additionalProperties":false}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strictOf(r); got["loose"] != false || got["held"] != true {
		t.Fatalf("Responses tools: strict %v", got)
	}

	r, err = parseChat([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[
		{"type":"function","function":{"name":"held","strict":true,"parameters":{"type":"object","properties":{},"required":[],"additionalProperties":false}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strictOf(r); got["held"] != true {
		t.Fatalf("Chat tool: strict %v", got)
	}
}

func TestAnthropicReplyID(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"chatcmpl-741847094e3edb3348a12c45", "msg_741847094e3edb3348a12c45"},
		{"msg_01abc", "msg_01abc"},
		{"c", "msg_c"},
	} {
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(renderAnthropic(Result{ID: c.in}, "m"), &out)
		if out.ID != c.want {
			t.Fatalf("%q replied as %q, want %q", c.in, out.ID, c.want)
		}
		rec := httptest.NewRecorder()
		e := &anthropicEncoder{w: wire.NewSSEWriter(rec, nil), model: "m"}
		e.event(Event{Kind: KStart, MsgID: c.in, Model: "m"})
		e.finish()
		if !strings.Contains(rec.Body.String(), `"id":"`+c.want+`"`) {
			t.Fatalf("%q streamed as %s", c.in, rec.Body.String())
		}
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(renderAnthropic(Result{}, "m"), &out)
	if !strings.HasPrefix(out.ID, "msg_") {
		t.Fatalf("no id replied as %q", out.ID)
	}
}

func TestSignedThinkingWithNoTextKeepsTheField(t *testing.T) {
	r := &Request{Messages: []Message{
		{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}},
		{Role: "assistant", Parts: []Part{{Kind: Thinking, Signature: "abc123"}, {Kind: Text, Text: "hello"}}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "go on"}}},
	}}
	var out struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	body := buildAnthropic(r, "claude-haiku-5-5")
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	think := out.Messages[1].Content[0]
	if v, ok := think["thinking"]; !ok || v != "" || think["signature"] != "abc123" {
		t.Fatalf("thinking block = %v: a signed block with no text must carry \"thinking\": \"\"", think)
	}
	if text := out.Messages[1].Content[1]; len(text) != 2 || text["text"] != "hello" {
		t.Fatalf("text block = %v", text)
	}
	if strings.Count(string(body), `"thinking":`) != 1 {
		t.Fatalf("only the thinking block names thinking: %s", body)
	}
}

func TestParseResponsesAllowedTools(t *testing.T) {
	cases := []struct {
		name   string
		choice any
		want   []string
		mode   string
	}{
		{"required subset", map[string]any{"type": "allowed_tools", "mode": "required", "tools": []any{map[string]any{"type": "function", "name": "safeA"}, map[string]any{"type": "function", "name": "safeB"}}}, []string{"safeA", "safeB"}, "required"},
		{"auto one", map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{map[string]any{"type": "function", "name": "safeB"}}}, []string{"safeB"}, "auto"},
		{"required empty", map[string]any{"type": "allowed_tools", "mode": "required", "tools": []any{}}, nil, "required"},
		{"allowed web search", map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{map[string]any{"type": "web_search_preview"}}}, nil, "auto"},
		{"string control", "required", []string{"safeA", "forbidden", "safeB"}, "required"},
		{"named control", map[string]any{"type": "function", "name": "safeA"}, []string{"safeA", "forbidden", "safeB"}, "name:safeA"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"model": "m", "input": "hello",
				"tools": []any{
					map[string]any{"type": "function", "name": "safeA"},
					map[string]any{"type": "function", "name": "forbidden"},
					map[string]any{"type": "function", "name": "safeB"},
					map[string]any{"type": "web_search_preview"},
				},
				"tool_choice": tc.choice,
			})
			if err != nil {
				t.Fatal(err)
			}
			r, err := parseResponses(body)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range r.Tools {
				names = append(names, tool.Name)
			}
			if !reflect.DeepEqual(names, tc.want) || r.ToolChoice != tc.mode {
				t.Fatalf("tools = %v, choice = %q; want %v, %q", names, r.ToolChoice, tc.want, tc.mode)
			}
			for _, path := range []struct {
				name string
				body []byte
			}{
				{"chat", buildChat(r, "upstream", "example.com", false)},
				{"responses", buildResponses(r, "upstream")},
				{"anthropic", buildAnthropic(r, "upstream")},
			} {
				t.Run(path.name, func(t *testing.T) {
					var raw map[string]any
					if err := json.Unmarshal(path.body, &raw); err != nil {
						t.Fatal(err)
					}
					var forwarded []string
					if tools, ok := raw["tools"].([]any); ok {
						for _, item := range tools {
							tool := item.(map[string]any)
							if f, ok := tool["function"].(map[string]any); ok {
								forwarded = append(forwarded, f["name"].(string))
							} else if tool["input_schema"] != nil || tool["type"] == "function" {
								forwarded = append(forwarded, tool["name"].(string))
							}
						}
					}
					if !reflect.DeepEqual(forwarded, tc.want) {
						t.Fatalf("forwarded = %v, want %v in %s", forwarded, tc.want, path.body)
					}
				})
			}
		})
	}
}

func TestResponsesMixedIdentifiableThenUnidentifiableToolCallsKeepOrder(t *testing.T) {
	type call struct{ id, name, args string }
	tests := []struct {
		name   string
		chunks []string
		want   []call
	}{
		{
			name: "identifiable done only then anonymous call",
			chunks: []string{
				`{"type":"response.created","response":{"id":"r1","model":"m"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_a","output_index":0,"arguments":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"b\":2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "two identifiable calls where second delta omits id and index",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"b\":2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "three sequential identifiable calls with anonymous deltas and no intermediate done",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"b\":"}`,
				`{"type":"response.function_call_arguments.delta","delta":"2}"}`,
				`{"type":"response.output_item.added","output_index":2,"item":{"id":"fc_c","type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
			},
		},
		{
			name: "identifiable active call then identifiable waiting with anonymous delta then anonymous call",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"b\":2}"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
			},
		},
		{
			name: "identifiable active call then identifiable waiting with anonymous done",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.done","arguments":"{\"b\":2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "waiting call ends before active call receives anonymous trailing delta",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":2}"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"b\":2}"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"1}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "anonymous call does not prematurely release streaming identifiable call",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2}"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"b\":2}"}}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "anonymous call keeps streaming identifiable call isolated without output_item.done",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"{\"b\":"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "partial anonymous delta followed by anonymous call and explicit tail delta",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"b\":"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "late output_item.done for already released call does not clobber active anonymous call",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_b","output_index":1,"arguments":"{\"long_b\":2}"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"long_b\":2}"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"3}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"long_b":2}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
			},
		},
		{
			name: "waiting call without output_index does not steal zero-index active call delta",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":"}`,
				`{"type":"response.output_item.added","item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"1}"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","delta":"{\"b\":2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
		{
			name: "late output_item.done with id filled after added is ignored",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_b","output_index":1,"arguments":"{\"long_b\":2}"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"long_b\":2}"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"3}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"long_b":2}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
			},
		},
		{
			name: "late output_item.done with index only filled after added is ignored",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_b","output_index":1,"arguments":"{\"long_b\":2}"}`,
				`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"{\"c\":"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"call_b","name":"tool_b","arguments":"{\"long_b\":2}"}}`,
				`{"type":"response.function_call_arguments.delta","delta":"3}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"long_b":2}`},
				{id: "call_c", name: "tool_c", args: `{"c":3}`},
			},
		},
		{
			name: "unmatched explicit arguments.done does not overwrite active call args",
			chunks: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_b","arguments":"{\"long_b\":2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: ``},
			},
		},
		{
			name: "new active call reusing released index keeps its own index-only deltas",
			chunks: []string{
				`{"type":"response.output_item.added","item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a","arguments":"{\"a\":1}"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":0,"delta":"{\"b\":"}`,
				`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"2}"}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
			},
			want: []call{
				{id: "call_a", name: "tool_a", args: `{"a":1}`},
				{id: "call_b", name: "tool_b", args: `{"b":2}`},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var d responsesDecoder
			var events []Event
			emit := func(ev Event) { events = append(events, ev) }
			for _, chunk := range tc.chunks {
				if err := d.decode(chunk, emit); err != nil {
					t.Fatal(err)
				}
			}
			var got []call
			for _, ev := range events {
				switch ev.Kind {
				case KToolStart:
					got = append(got, call{id: ev.ID, name: ev.Name})
				case KToolArgs:
					if len(got) == 0 {
						t.Fatalf("unexpected KToolArgs %q before KToolStart", ev.Text)
					}
					got[len(got)-1].args += ev.Text
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("calls = %+v, want %+v", got, tc.want)
			}
		})
	}
}
