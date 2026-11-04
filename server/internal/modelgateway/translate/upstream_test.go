// 来源：yetone/magpie internal/gateway 的 translate_stream_test.go、chat_tool_pairing_test.go、split_calls_test.go、
// anthropic_schema_test.go、stop_context_test.go、tool_strict_test.go、anthropic_ids_test.go、thinking_block_test.go、
// responses_allowed_tools_test.go@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：合并为一个文件并改包名；SSE 写入器换为 wire.SSEWriter，render* 增加时钟参数；去掉 Cursor / Devin /
// Code Assist 与网页搜索相关的用例与断言（这些路径未迁入）。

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

// ---- translate_stream_test.go ----

// chatToResponses runs Chat Completions stream chunks through the decoder and
// the Responses encoder and returns every event written.
func chatToResponses(t *testing.T, chunks ...string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	enc := &responsesEncoder{w: wire.NewSSEWriter(rec, nil), model: "m"}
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

// The translated reply has just one choice. Interleaved choices must not
// mix text, thinking, tool calls, or a finish reason into the first choice.
func TestChatTranslationKeepsFirstChoice(t *testing.T) {
	var d chatDecoder
	var got []Event
	for _, chunk := range []string{
		`{"id":"x","choices":[{"index":0,"delta":{"reasoning_content":"First thought","content":"Alpha","tool_calls":[{"index":0,"id":"first","function":{"name":"right","arguments":"{\"ok\":true}"}}]}},{"index":1,"delta":{"reasoning_content":"Other thought","content":"Beta","tool_calls":[{"index":0,"id":"other","function":{"name":"wrong","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","choices":[{"index":1,"delta":{"content":" again","tool_calls":[{"index":0,"function":{"arguments":"not mine"}}]},"finish_reason":"stop"},{"index":0,"delta":{"content":" done","tool_calls":[{"index":0,"function":{"arguments":" more"}}]},"finish_reason":"tool_calls"}]}`,
		// An omitted index continues the choice already selected.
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

// A relay can number its only choice 1. Translation must keep that reply,
// including on later chunks, instead of returning a successful empty answer.
func TestChatTranslationKeepsOnlyChoiceIndexedOne(t *testing.T) {
	out := chatToResponses(t,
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

// Some relays spell the choice index as a string. Decoding the rest of the
// chunk must not fail or silently drop content on these responses.
func TestChatTranslationAcceptsStringChoiceIndex(t *testing.T) {
	out := chatToResponses(t,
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

// A usage-only chunk cannot choose which answer is kept. An unindexed
// one-choice relay continues to work when index is omitted or null.
func TestChatTranslationUsageBeforeUnindexedChoice(t *testing.T) {
	out := chatToResponses(t,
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

// A role-only chunk with no index must not select index 0 before the relay
// sends the actual answer under its sole indexed choice.
func TestChatTranslationUnindexedRoleBeforeIndexedChoice(t *testing.T) {
	out := chatToResponses(t,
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

// Missing and null indexes after an indexed first chunk continue that
// choice; malformed indexes should not turn an ordinary reply into a 200/empty.
func TestChatTranslationUnindexedChunksContinueIndexedChoice(t *testing.T) {
	out := chatToResponses(t,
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

// JSON numeric 1.0 and 1 name the same upstream choice. The normalized
// index must not vary across chunks of that one answer.
func TestChatTranslationEquivalentNumericIndexes(t *testing.T) {
	out := chatToResponses(t,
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

// #18: with parallel tool calls each function_call item kept the next call's
// id, and the last two shared one — upstreams then refused the history.
func TestParallelToolCallIDs(t *testing.T) {
	var chunks []string
	for i, id := range []string{"call_00", "call_01", "call_02"} {
		chunks = append(chunks, `{"id":"x","choices":[{"delta":{"tool_calls":[{"index":`+string(rune('0'+i))+`,"id":"`+id+`","type":"function","function":{"name":"run","arguments":""}}]}}]}`,
			`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":`+string(rune('0'+i))+`,"function":{"arguments":"{\"cmd\":\"`+id+`\"}"}}]}}]}`)
	}
	chunks = append(chunks, `{"id":"x","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`)
	var got []string
	for _, ev := range chatToResponses(t, chunks...) {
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

// Some relays put the same thought under reasoning_content and reasoning;
// it must come out once, not "TheThe user user".
func TestReasoningSentUnderBothNames(t *testing.T) {
	var think strings.Builder
	for _, ev := range chatToResponses(t,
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

// The ChatGPT backend's completed response lists no output, so a streamed
// function call alone says the turn stopped for a tool.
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

// A relay can repeat a tool call's id on every fragment of it, where the
// spec sends the id only on the first. Each such fragment must continue
// the call already open: only a new id, a new name or a new index starts
// the next one. Read as a fresh call every time, one tool call came out as
// several, each holding a piece of the arguments.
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

// chatToAnthropic runs Chat Completions stream chunks through the decoder
// and the Anthropic encoder, giving back what an Anthropic client — Claude
// Code among them — is answered for a relay that only speaks Chat.
func chatToAnthropic(t *testing.T, chunks ...string) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	enc := &anthropicEncoder{w: wire.NewSSEWriter(rec, nil), model: "m"}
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

// The same repeated id, seen by an Anthropic client: one content block
// holding the whole call, not one block per fragment with the arguments
// split between them, none of them valid JSON.
func TestRepeatedToolCallIDOpensOneBlock(t *testing.T) {
	out := chatToAnthropic(t,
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

// Two calls in one reply are still two, whatever a relay repeats: the
// second index opens the second call, and its own fragments continue it.
func TestRepeatedToolCallIDKeepsParallelCalls(t *testing.T) {
	out := chatToResponses(t,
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

// ---- chat_tool_pairing_test.go ----

// chatTrace renders the message sequence of a Chat request built for an
// upstream: roles with tool call ids, e.g.
// "user assistant(A,B) tool(A) tool(B) user".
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

// kimiValid reports whether a built message sequence passes what Kimi
// validates: every tool message answers a call of the assistant message
// it follows, with only tool messages between.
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

// idsUsedOnce reports whether every tool_call_id takes part in one
// exchange only: one assistant call, one tool answer at most. A strict
// upstream can turn away an id called or answered twice.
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

// Claude Code makes parallel calls in one turn and the results come back
// out of order, beside the turn's own text (an attachment's reminder):
// the tool messages must lead, in the calls' order, the text after.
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

// Results split over consecutive user messages (Claude Code logs one per
// message) still gather behind their assistant message, in call order.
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

// A result whose call is gone (compaction cut it, or a client sends
// results alone) goes to the model as a user message, the way the
// Responses path's orphanedToolOutputs delivers it: no made-up call, no
// id used twice.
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

// A late result — its call's exchange is closed already (assistant(a),
// user text, user(tool_result a); Codex sends function_call, message,
// function_call_output) — must not reuse the id in a second exchange: it
// joins the user message its exchange closed with.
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

// Two results for the same call: the first answer stands, the second is
// dropped — a strict upstream refuses an id answered twice.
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

// A result with an empty tool_call_id is an orphan too: it becomes a
// user message, never a call with id "".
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

// An interrupted turn leaves a call unanswered: it gets a synthetic error
// result so the next turn can start.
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

// A thinking-only assistant turn (what an aborted stream leaves behind)
// inside a pending exchange is dropped before it can sit between the
// calls and their answers — and the exchange stays open, so the real
// result still answers its call instead of a synthetic "interrupted".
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

// Outside an exchange a thinking-only turn passes through, as on main:
// dropping it would leave two user messages in a row, which some models'
// chat templates refuse.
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

// The shape a real Claude Code session replays to (97 clean exchanges in
// the session this was taken from), as a fixed fixture: parallel calls
// answered out of order across user messages, an interrupted turn whose
// late result follows its own text, and a clean turn — all in one
// request, valid and byte-stable for the clean parts.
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

// A clean exchange goes through untouched.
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

// ---- split_calls_test.go ----

// splitCalls is #1275's request as an agent sent it: one turn's parallel
// tool_use blocks split over two consecutive assistant messages, answered
// by one user message carrying both results.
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

// The two calls are one exchange on Chat: both answered by their real
// results, none marked interrupted, nothing left as a stray user message.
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

// A call of the split turn that really went unanswered still gets the
// synthetic result, after the real ones as in a turn sent whole, and the
// answered one keeps its own.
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

// Text the turn said after its call, in a message of its own, joins the
// turn too, so the call is still answered by its result.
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

// Two assistant messages with no calls are left as they were.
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

// Responses carries calls as items of their own, so the split turn's
// results follow their calls there already.
func TestResponsesSplitParallelCallsKeepTheirResults(t *testing.T) {
	var q struct {
		Input []map[string]any `json:"input"`
	}
	if err := json.Unmarshal(buildResponses(parseSplit(t, splitCalls), "gpt-5.4", "api.openai.com", false), &q); err != nil {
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

// ---- anthropic_schema_test.go ----

// A tool offered to an Anthropic-protocol vendor never has anyOf, oneOf or
// allOf at its input_schema's root, which Anthropic refuses: Codex's
// codex_app automation_update has an anyOf of objects (#646).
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

// ---- stop_context_test.go ----

// Claude 4.5 and later stop with model_context_window_exceeded when the
// reply runs into the context window: the reply is cut short, as with
// max_tokens, and a Chat Completions or Responses client must be told so.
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

// ---- tool_strict_test.go ----

// TestResponsesToolStrict: a tool sent on to a Responses API says strict, as
// Codex says it. Left out, the ChatGPT backend held MiniMax Code's tools to
// strict mode and refused a path pattern with a lookaround ("regex lookaround
// is not supported", #383); a client asking for strict still gets it.
func TestResponsesToolStrict(t *testing.T) {
	schema := `{"type":"object","properties":{"path":{"type":"string","pattern":"^(?!.*\\.\\.).+$"}}}`
	strictOf := func(r *Request) map[string]any {
		var out struct {
			Tools []map[string]any `json:"tools"`
		}
		if err := json.Unmarshal(buildResponses(r, "gpt-6.1-sol", "chatgpt.com", false), &out); err != nil {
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

// ---- anthropic_ids_test.go ----

// A reply on /v1/messages has an Anthropic id, msg_…, whoever served it: a
// plugin's provider (OpenAI-shaped, chatcmpl-…) as a built-in does.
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

// ---- thinking_block_test.go ----

// A signed thinking block with no text goes with "thinking": "", the
// field Messages requires. Without it OpenCode Go's Claude models answer
// "messages.1.content.0.thinking.thinking: Field required" (#1447).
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
	// Other blocks keep leaving their empty fields out.
	if text := out.Messages[1].Content[1]; len(text) != 2 || text["text"] != "hello" {
		t.Fatalf("text block = %v", text)
	}
	if strings.Count(string(body), `"thinking":`) != 1 {
		t.Fatalf("only the thinking block names thinking: %s", body)
	}
}

// ---- responses_allowed_tools_test.go ----

func TestParseResponsesAllowedTools(t *testing.T) {
	cases := []struct {
		name   string
		choice any
		want   []string
		mode   string
		web    bool
	}{
		{"required subset", map[string]any{"type": "allowed_tools", "mode": "required", "tools": []any{map[string]any{"type": "function", "name": "safeA"}, map[string]any{"type": "function", "name": "safeB"}}}, []string{"safeA", "safeB"}, "required", false},
		{"auto one", map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{map[string]any{"type": "function", "name": "safeB"}}}, []string{"safeB"}, "auto", false},
		{"required empty", map[string]any{"type": "allowed_tools", "mode": "required", "tools": []any{}}, nil, "required", false},
		{"allowed web search", map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{map[string]any{"type": "web_search_preview"}}}, nil, "auto", true},
		{"string control", "required", []string{"safeA", "forbidden", "safeB"}, "required", true},
		{"named control", map[string]any{"type": "function", "name": "safeA"}, []string{"safeA", "forbidden", "safeB"}, "name:safeA", true},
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
				{"responses", buildResponses(r, "upstream", "example.com", false)},
				{"anthropic", buildAnthropic(r, "upstream")},
			} {
				t.Run(path.name, func(t *testing.T) {
					var raw map[string]any
					if err := json.Unmarshal(path.body, &raw); err != nil {
						t.Fatal(err)
					}
					if nested, ok := raw["request"].(map[string]any); ok {
						raw = nested
					}
					var forwarded []string
					if tools, ok := raw["tools"].([]any); ok {
						for _, item := range tools {
							tool := item.(map[string]any)
							if decls, ok := tool["functionDeclarations"].([]any); ok {
								for _, d := range decls {
									forwarded = append(forwarded, d.(map[string]any)["name"].(string))
								}
							} else if f, ok := tool["function"].(map[string]any); ok {
								forwarded = append(forwarded, f["name"].(string))
							} else if tool["input_schema"] != nil || tool["type"] == "function" {
								forwarded = append(forwarded, tool["name"].(string))
							}
						}
					}
					want := tc.want
					if path.name == "codeassist" && tc.mode == "none" {
						want = nil
					}
					if !reflect.DeepEqual(forwarded, want) {
						t.Fatalf("forwarded = %v, want %v in %s", forwarded, want, path.body)
					}
				})
			}
		})
	}
}
