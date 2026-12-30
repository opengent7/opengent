package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func stdJSONStringNoEscapeHTML(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func TestAppendJSONStringMatchesStdlib(t *testing.T) {
	var allASCII strings.Builder
	for b := range 128 {
		allASCII.WriteByte(byte(b))
	}
	inputs := []string{
		"",
		"hello world",
		`quotes " and \ backslashes \\ \"`,
		"controls \x00\x01\x08\t\n\x0b\x0c\r\x1f",
		"<html>&amp;>\"'</html>",
		"line\u2028sep\u2029para",
		"literal replacement \ufffd rune",
		"UTF-8 中文 日本語 한국어 🚀🎉 café naïve",
		allASCII.String(),
		"invalid utf8: \xff\xfe\x80\xc0\xaf\xe0\x80\xaf\xf0\x90\x80",
		"mixed " + string([]byte{0xc3, 0x28}) + " middle " + string([]byte{0xe2, 0x28, 0xa1}) + " end",
		strings.Repeat("code <T> && \"quoted\"\n", 32),
	}
	for i, s := range inputs {
		want := stdJSONStringNoEscapeHTML(s)
		gotStr := appendJSONString(nil, s)
		gotBytes := appendJSONStringBytes(nil, []byte(s))
		if !bytes.Equal(gotStr, want) {
			t.Errorf("case %d appendJSONString mismatch:\n got:  %s\n want: %s", i, gotStr, want)
		}
		if !bytes.Equal(gotBytes, want) {
			t.Errorf("case %d appendJSONStringBytes mismatch:\n got:  %s\n want: %s", i, gotBytes, want)
		}
	}
}

func TestJSONCompleteTrackerMatchesJSONValid(t *testing.T) {
	inputs := []string{
		"",
		"   \t\r\n  ",
		"{}",
		"[]",
		`{"a":1}`,
		`{"a":1,"b":{"c":[1,2,{"d":"hello } ] world"}]}}`,
		`{"s":"escaped \" } quote","bs":"backslash \\","odd":"three \\\" }","even":"four \\\\"}`,
		`{"u":"\u007d \ud83d\ude00 中文🚀"}`,
		`  { "nested" : [ true , false , null , -123.45e+6 ] }  `,
		"true",
		"false",
		"null",
		"12345",
		"-0.5e-2",
		`"plain string \" with \\ escapes"`,
		"{bad}",
		`{"a":1,}`,
		`{"a":}`,
		"{]",
		"[}",
		"{[}]",
		"{\"a\":\"raw\nnewline\"}",
		`{"a":"\u12"}`,
		`{"a":1} trailing`,
		`{"a":1}{"b":2}`,
		"{\"a\":1}\x00",
		"{\"a\":1}\v",
		"{\"a\":1}\vgarbage",
		"\u00a0{\"a\":1}\u00a0",
		`{"a":1}}`,
		`[1,2]]`,
		`tru`,
		`1.`,
		`-`,
		`{"a":"unclosed`,
	}

	chunkSizes := []int{1, 2, 3, 7, 19}
	for _, in := range inputs {
		for _, cs := range chunkSizes {
			var tr jsonCompleteTracker
			var buf []byte
			for off := 0; off < len(in); off += cs {
				end := min(off+cs, len(in))
				chunk := in[off:end]
				buf = append(buf, chunk...)
				tr.feed(chunk)
				got := tr.complete(buf)
				trimmed := bytes.TrimSpace(buf)
				want := len(trimmed) > 0 && json.Valid(trimmed)
				if got != want {
					t.Fatalf("input=%q chunkSize=%d prefix=%q: tracker.complete=%v, want json.Valid=%v",
						in, cs, string(buf), got, want)
				}
				if got2 := tr.complete(buf); got2 != got {
					t.Fatalf("input=%q prefix=%q: non-idempotent complete: %v then %v", in, string(buf), got, got2)
				}
				gotContainer := tr.completeContainer(buf)
				wantContainer := want && (trimmed[0] == '{' || trimmed[0] == '[') && !bytes.HasPrefix(buf, []byte("\u00a0"))
				if gotContainer != wantContainer {
					t.Fatalf("input=%q chunkSize=%d prefix=%q: tracker.completeContainer=%v, want %v",
						in, cs, string(buf), gotContainer, wantContainer)
				}
			}
			if len(in) == 0 && (tr.complete(nil) || tr.completeContainer(nil)) {
				t.Fatal("empty buffer must not be complete")
			}
		}
	}
}

func TestCrossProtocolStreamParityRichContent(t *testing.T) {
	richText1 := "Code: if a < b && c > d { fmt.Println(\"hi\\n中文🚀\") }\u2028"
	richText2 := "line2\twith \"quotes\" and \\backslash\\ and controls \x08\x0c"
	richThink := "Thinking <step> & \"plan\" 中文"
	richArg1 := `{"path":"src/a\"b\\c.go","content":"fmt.Println(\"{brace} 中文🚀\")`
	richArg2 := `\nline2"}`
	wantArg := richArg1 + richArg2

	mustJSON := func(s string) string { return string(stdJSONStringNoEscapeHTML(s)) }

	upstreams := map[wire.Protocol]string{
		wire.Anthropic: strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_rich","model":"rich-model","usage":{"input_tokens":80,"cache_read_input_tokens":20,"output_tokens":1}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			``,
			`event: content_block_delta`,
			`data: { "delta": { "thinking": ` + mustJSON(richThink) + `, "type": "thinking_delta" }, "index": 0, "type": "content_block_delta" }`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":` + mustJSON(richText1) + `}}`,
			``,
			`event: content_block_delta`,
			`data: {"Type":"content_block_delta","Index":1,"Delta":{"Type":"text_delta","Text":` + mustJSON(richText2) + `}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":1}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_rich","name":"write_file","input":{}}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":` + mustJSON(richArg1) + `}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":` + mustJSON(richArg2) + `}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":2}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":33}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
			``,
		}, "\n"),

		wire.Chat: strings.Join([]string{
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":` + mustJSON(richThink) + `}}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{"content":` + mustJSON(richText1) + `}}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{"content":` + mustJSON(richText2) + `}}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"toolu_rich","type":"function","function":{"name":"write_file","arguments":` + mustJSON(richArg1) + `}}]}}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":` + mustJSON(richArg2) + `}}]}}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			``,
			`data: {"id":"chatcmpl-rich","model":"rich-model","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":33,"prompt_tokens_details":{"cached_tokens":20}}}`,
			``,
			`data: [DONE]`,
			``,
			``,
		}, "\n"),

		wire.Responses: strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","response":{"id":"resp_rich","model":"rich-model"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
			``,
			`event: response.reasoning_summary_text.delta`,
			`data: {"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"delta":` + mustJSON(richThink) + `}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"delta":` + mustJSON(richText1) + `}`,
			``,
			`event: response.output_text.delta`,
			`data: {"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"delta":` + mustJSON(richText2) + `}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"toolu_rich","name":"write_file"}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":2,"delta":` + mustJSON(richArg1) + `}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":2,"delta":` + mustJSON(richArg2) + `}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"toolu_rich","name":"write_file","arguments":` + mustJSON(wantArg) + `}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"resp_rich","model":"rich-model","status":"completed","usage":{"input_tokens":100,"output_tokens":33,"input_tokens_details":{"cached_tokens":20}}}}`,
			``,
			``,
		}, "\n"),

		wire.Gemini: strings.Join([]string{
			`data: {"responseId":"gem_rich","modelVersion":"rich-model","candidates":[{"content":{"role":"model","parts":[{"text":` + mustJSON(richThink) + `,"thought":true}]},"index":0}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20}}`,
			``,
			`data: {"responseId":"gem_rich","modelVersion":"rich-model","candidates":[{"content":{"role":"model","parts":[{"text":` + mustJSON(richText1) + `}]},"index":0}]}`,
			``,
			`data: {"responseId":"gem_rich","modelVersion":"rich-model","candidates":[{"content":{"role":"model","parts":[{"text":` + mustJSON(richText2) + `}]},"index":0}]}`,
			``,
			`data: {"responseId":"gem_rich","modelVersion":"rich-model","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"toolu_rich","name":"write_file","args":` + wantArg + `}}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":33,"cachedContentTokenCount":20}}`,
			``,
			``,
		}, "\n"),
	}

	wantText := richText1 + richText2
	for _, up := range wire.Protocols() {
		for _, client := range wire.Protocols() {
			if !Supported(client, up) {
				continue
			}
			t.Run(string(up)+"->"+string(client), func(t *testing.T) {
				req := &Request{Model: "client-model", Stream: true}
				rec := httptest.NewRecorder()
				out, err := Stream(client, up, req, strings.NewReader(upstreams[up]), rec, Options{})
				if err != nil || !out.Ended || out.Failed || !out.Said {
					t.Fatalf("Stream failed: out=%+v err=%v", out, err)
				}
				if err := wire.ReadSSE(strings.NewReader(rec.Body.String()), func(_, data string) error {
					if client == wire.Chat && data == "[DONE]" {
						return nil
					}
					if !json.Valid([]byte(data)) {
						return fmt.Errorf("invalid JSON SSE frame: %q", data)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				res := reread(t, client, rec.Body.String())
				var gotThink, gotText, gotCallID, gotCallName string
				var gotCallArgs json.RawMessage
				for _, p := range res.Parts {
					switch p.Kind {
					case Thinking:
						gotThink += p.Text
					case Text:
						gotText += p.Text
					case ToolCall:
						gotCallID, gotCallName, gotCallArgs = p.ID, p.Name, p.Args
					}
				}
				if gotThink != richThink {
					t.Errorf("think mismatch:\n got:  %q\n want: %q", gotThink, richThink)
				}
				if gotText != wantText {
					t.Errorf("text mismatch:\n got:  %q\n want: %q", gotText, wantText)
				}
				if gotCallID != "toolu_rich" || gotCallName != "write_file" {
					t.Errorf("call mismatch: id=%q name=%q", gotCallID, gotCallName)
				}
				var gotArgObj, wantArgObj map[string]any
				if err := json.Unmarshal(gotCallArgs, &gotArgObj); err != nil {
					t.Fatalf("invalid tool args JSON %q: %v", string(gotCallArgs), err)
				}
				_ = json.Unmarshal([]byte(wantArg), &wantArgObj)
				if gotArgObj["path"] != wantArgObj["path"] || gotArgObj["content"] != wantArgObj["content"] {
					t.Errorf("tool args mismatch:\n got:  %#v\n want: %#v", gotArgObj, wantArgObj)
				}
				if res.Stop != "tool" || res.Usage.Input != 80 || res.Usage.CacheRead != 20 || res.Usage.Output != 33 {
					t.Errorf("meta mismatch: stop=%q usage=%+v", res.Stop, res.Usage)
				}

				body, colOut, colErr := Collect(client, up, req, strings.NewReader(upstreams[up]), Options{})
				if colErr != nil || colOut != out || !json.Valid(body) {
					t.Fatalf("Collect mismatch: colOut=%+v streamOut=%+v err=%v", colOut, out, colErr)
				}
			})
		}
	}
}

type countingReader struct {
	r         io.Reader
	bytesRead int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.bytesRead += n
	return n, err
}

func TestStreamBrokenPipeAbortsImmediately(t *testing.T) {
	anthSSE := buildAnthropicSSE5000()
	chatSSE := buildChatSSE5000()
	clk := benchClock{t: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)}
	req := &Request{Model: "m", Stream: true}

	pairs := []struct {
		name     string
		client   wire.Protocol
		upstream wire.Protocol
		payload  []byte
	}{
		{"Anthropic->Chat", wire.Chat, wire.Anthropic, anthSSE},
		{"Anthropic->Responses", wire.Responses, wire.Anthropic, anthSSE},
		{"Anthropic->Gemini", wire.Gemini, wire.Anthropic, anthSSE},
		{"Chat->Anthropic", wire.Anthropic, wire.Chat, chatSSE},
	}

	for _, tc := range pairs {
		for _, werr := range []error{io.ErrClosedPipe, syscall.EPIPE} {
			t.Run(tc.name+"/"+werr.Error(), func(t *testing.T) {
				fw := &failingResponseWriter{
					hdr:       make(http.Header, 4),
					failAfter: 10,
					err:       werr,
				}
				cr := &countingReader{r: bytes.NewReader(tc.payload)}
				_, err := Stream(tc.client, tc.upstream, req, cr, fw, Options{Clock: clk})
				if !errors.Is(err, werr) {
					t.Fatalf("Stream got err=%v, want %v", err, werr)
				}
				if fw.writes != 11 {
					t.Fatalf("writes=%d, want 11 (must stop on first write failure)", fw.writes)
				}
				if cr.bytesRead >= len(tc.payload)/2 {
					t.Fatalf("read %d of %d upstream bytes; expected early abort on broken pipe", cr.bytesRead, len(tc.payload))
				}
			})
		}
	}

	t.Run("StreamContinued aborts without calling resume on broken pipe", func(t *testing.T) {
		fw := &failingResponseWriter{
			hdr:       make(http.Header, 4),
			failAfter: 10,
			err:       syscall.EPIPE,
		}
		resumed := false
		_, err := StreamContinued(wire.Chat, wire.Anthropic, req, bytes.NewReader(anthSSE), fw, Options{Clock: clk}, func(string) (io.Reader, error) {
			resumed = true
			return nil, errors.New("resume must not be called")
		})
		if !errors.Is(err, syscall.EPIPE) {
			t.Fatalf("StreamContinued err=%v, want EPIPE", err)
		}
		if resumed {
			t.Fatal("StreamContinued must not invoke resume after downstream write failure")
		}
		if fw.writes != 11 {
			t.Fatalf("writes=%d, want 11", fw.writes)
		}
	})
}

func TestResponsesDecoderInterleavedToolArgsEdgeCases(t *testing.T) {
	t.Run("100KB escaped tool args interleaved with 1000 reasoning deltas", func(t *testing.T) {
		var d responsesDecoder
		var events []Event
		emit := func(ev Event) { events = append(events, ev) }

		mustFeed := func(line string) {
			t.Helper()
			if err := d.decode(line, emit); err != nil {
				t.Fatalf("decode(%q): %v", line, err)
			}
		}
		mustFeed(`{"type":"response.created","response":{"id":"resp_1","model":"gpt-5"}}`)
		mustFeed(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_1","name":"write"}}`)
		mustFeed(`{"type":"response.function_call_arguments.delta","delta":"{\"code\":\""}`)

		piece := `if x == \"}\" { /* \\中文🚀 */ }\n`
		pieceJSON := string(stdJSONStringNoEscapeHTML(piece))
		argLine := `{"type":"response.function_call_arguments.delta","delta":` + pieceJSON + `}`
		var expectedArgs strings.Builder
		expectedArgs.WriteString(`{"code":"`)
		for i := range 500 {
			mustFeed(argLine)
			expectedArgs.WriteString(piece)
			mustFeed(fmt.Sprintf(`{"type":"response.reasoning_summary_text.delta","delta":"r%d "}`, i))
			mustFeed(fmt.Sprintf(`{"type":"response.reasoning_summary_text.delta","delta":"s%d "}`, i))
		}
		mustFeed(`{"type":"response.function_call_arguments.delta","delta":"\"}"}`)
		expectedArgs.WriteString(`"}`)
		mustFeed(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_1","name":"write"}}`)
		mustFeed(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5","status":"completed"}}`)

		var gotArgs string
		var thinkCount int
		sawToolArgsBeforeThink := false
		for _, ev := range events {
			switch ev.Kind {
			case KToolArgs:
				gotArgs += ev.Text
				if thinkCount == 0 {
					sawToolArgsBeforeThink = true
				}
			case KThink:
				thinkCount++
			}
		}
		if !sawToolArgsBeforeThink {
			t.Fatal("deferred reasoning deltas must flush AFTER tool arguments complete")
		}
		if thinkCount != 1000 {
			t.Fatalf("thinkCount=%d want 1000", thinkCount)
		}
		if gotArgs != expectedArgs.String() {
			t.Fatalf("tool args length=%d want %d", len(gotArgs), expectedArgs.Len())
		}
	})

	t.Run("trailing garbage in tool args stays incomplete until done", func(t *testing.T) {
		var d responsesDecoder
		var kinds []EventKind
		emit := func(ev Event) { kinds = append(kinds, ev.Kind) }
		_ = d.decode(`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"c1","name":"f"}}`, emit)
		_ = d.decode(`{"type":"response.function_call_arguments.delta","delta":"{\"a\":1} garbage"}`, emit)
		if !d.callIncomplete() {
			t.Fatal("args with trailing garbage must remain incomplete")
		}
		_ = d.decode(`{"type":"response.output_text.delta","delta":"deferred"}`, emit)
		if len(d.deferred) != 1 {
			t.Fatalf("expected text delta to be deferred while args invalid, got deferred=%d", len(d.deferred))
		}
		_ = d.decode(`{"type":"response.output_item.done","item":{"type":"function_call","call_id":"c1","name":"f","arguments":"{\"a\":1}"}}`, emit)
		if len(d.deferred) != 0 {
			t.Fatal("deferred deltas should flush on output_item.done")
		}
	})

	t.Run("waiting call with anonymous scalar prefix waits for explicit completion", func(t *testing.T) {
		type call struct{ id, name, args string }
		cases := []struct {
			name   string
			chunks []string
			want   []call
		}{
			{
				name: "split numeric scalar 1 then 2 interleaved with anonymous call",
				chunks: []string{
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
					`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"1"}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"2"}`,
					`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"12"}}`,
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
				},
				want: []call{
					{id: "call_a", name: "tool_a", args: `{"a":1}`},
					{id: "call_c", name: "tool_c", args: `{"c":3}`},
					{id: "call_b", name: "tool_b", args: `12`},
				},
			},
			{
				name: "boolean scalar prefix true then trailing x interleaved with anonymous call",
				chunks: []string{
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
					`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"true"}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_b","output_index":1,"delta":"x"}`,
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
				},
				want: []call{
					{id: "call_a", name: "tool_a", args: `{"a":1}`},
					{id: "call_c", name: "tool_c", args: `{"c":3}`},
					{id: "call_b", name: "tool_b", args: `truex`},
				},
			},
			{
				name: "string scalar prefix quoted x waits until explicit arguments.done",
				chunks: []string{
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
					`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"\"x\""}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
					`{"type":"response.function_call_arguments.done","item_id":"fc_b","output_index":1,"arguments":"\"xy\""}`,
					`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b","arguments":"\"xy\""}}`,
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
				},
				want: []call{
					{id: "call_a", name: "tool_a", args: `{"a":1}`},
					{id: "call_c", name: "tool_c", args: `{"c":3}`},
					{id: "call_b", name: "tool_b", args: `"xy"`},
				},
			},
			{
				name: "scalar with explicit arguments.done before anonymous call is released in order",
				chunks: []string{
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
					`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"42"}`,
					`{"type":"response.function_call_arguments.done","item_id":"fc_b","output_index":1,"arguments":"42"}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
				},
				want: []call{
					{id: "call_a", name: "tool_a", args: `{"a":1}`},
					{id: "call_b", name: "tool_b", args: `42`},
					{id: "call_c", name: "tool_c", args: `{"c":3}`},
				},
			},
			{
				name: "complete JSON array container root with anonymous delta is released in order",
				chunks: []string{
					`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"tool_a"}}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"a\":1}"}`,
					`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"tool_b"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"[1,2]"}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_c","name":"tool_c"}}`,
					`{"type":"response.function_call_arguments.delta","delta":"{\"c\":3}"}`,
					`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[]}}`,
				},
				want: []call{
					{id: "call_a", name: "tool_a", args: `{"a":1}`},
					{id: "call_b", name: "tool_b", args: `[1,2]`},
					{id: "call_c", name: "tool_c", args: `{"c":3}`},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var d responsesDecoder
				var got []call
				emit := func(ev Event) {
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
				for _, ch := range tc.chunks {
					if err := d.decode(ch, emit); err != nil {
						t.Fatalf("decode(%q): %v", ch, err)
					}
				}
				if len(got) != len(tc.want) {
					t.Fatalf("got calls=%+v, want %+v", got, tc.want)
				}
				for i := range tc.want {
					if got[i] != tc.want[i] {
						t.Fatalf("call[%d]=%+v, want %+v (all=%+v)", i, got[i], tc.want[i], got)
					}
				}
			})
		}
	})
}

func TestStreamMalformedAndFallbackEdgeCases(t *testing.T) {
	cases := []struct {
		name     string
		upstream wire.Protocol
		stream   string
		wantEnd  bool
		wantFail bool
	}{
		{
			name:     "anthropic duplicate type key last-wins message_stop",
			upstream: wire.Anthropic,
			stream:   "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"c\"}}\n\ndata: {\"type\":\"ping\",\"type\":\"message_stop\"}\n\n",
			wantEnd:  true,
		},
		{
			name:     "anthropic wrong sibling type on message_stop still ends",
			upstream: wire.Anthropic,
			stream:   "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"c\"}}\n\ndata: {\"type\":\"message_stop\",\"index\":\"bad\"}\n\n",
			wantEnd:  true,
		},
		{
			name:     "anthropic overflow >12 top-level keys fallback",
			upstream: wire.Anthropic,
			stream: "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"c\"}}\n\n" +
				"data: {\"k1\":1,\"k2\":2,\"k3\":3,\"k4\":4,\"k5\":5,\"k6\":6,\"k7\":7,\"k8\":8,\"k9\":9,\"k10\":10,\"k11\":11,\"k12\":12,\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			wantEnd: true,
		},
		{
			name:     "chat invalid delta field type ignored cleanly",
			upstream: wire.Chat,
			stream: "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n" +
				"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":123,\"reasoning_content\":{}}}]}\n\n" +
				"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
			wantEnd: true,
		},
		{
			name:     "anthropic bare multiline JSON error mid-stream triggers upstream failure",
			upstream: wire.Anthropic,
			stream: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"c\"}}\n\n" +
				"{\n  \"type\": \"error\",\n  \"error\": {\"type\": \"overloaded\", \"message\": \"SECRET_UPSTREAM_MSG {retry}\"}\n}\n",
			wantEnd:  true,
			wantFail: true,
		},
		{
			name:     "anthropic overflow int index on delta rejected cleanly",
			upstream: wire.Anthropic,
			stream: "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"model\":\"c\"}}\n\n" +
				"data: {\"type\":\"content_block_delta\",\"index\":999999999999999999999999,\"delta\":{\"type\":\"text_delta\",\"text\":\"drop\"}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
			wantEnd: true,
		},
		{
			name:     "gemini mixed-case finishreason folded key ends stream",
			upstream: wire.Gemini,
			stream: "data: {\"responseId\":\"g1\",\"modelVersion\":\"gemini\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}]}\n\n" +
				"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"!\"}]},\"finishreason\":\"STOP\"}]}\n\n",
			wantEnd: true,
		},
		{
			name:     "chat bare multiline JSON error mid-stream triggers upstream failure",
			upstream: wire.Chat,
			stream: "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
				"{\n  \"error\": {\"type\": \"overloaded\", \"message\": \"SECRET_UPSTREAM_MSG {retry}\"}\n}\n",
			wantEnd:  true,
			wantFail: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := wire.Chat
			if tc.upstream == wire.Chat {
				client = wire.Anthropic
			}
			req := &Request{Model: "m", Stream: true}
			rec := httptest.NewRecorder()
			out, err := Stream(client, tc.upstream, req, strings.NewReader(tc.stream), rec, Options{})
			if out.Ended != tc.wantEnd || out.Failed != tc.wantFail {
				t.Fatalf("Stream out=%+v err=%v, want ended=%v failed=%v", out, err, tc.wantEnd, tc.wantFail)
			}
			if strings.Contains(rec.Body.String(), "SECRET_UPSTREAM_MSG") {
				t.Fatalf("leaked upstream error text: %s", rec.Body.String())
			}
			_, colOut, _ := Collect(client, tc.upstream, req, strings.NewReader(tc.stream), Options{})
			if colOut != out {
				t.Fatalf("Collect outcome %+v != Stream outcome %+v", colOut, out)
			}
		})
	}
}
