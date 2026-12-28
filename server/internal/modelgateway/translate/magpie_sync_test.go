package translate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestAnthropicEffortGLM54AndMiniMaxM4(t *testing.T) {
	for _, model := range []string{"glm-5.4", "minimax-m4", "minimax-m3.1-flash"} {
		t.Run(model, func(t *testing.T) {
			r := &Request{
				Model:    model,
				Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}}},
				Thinking: true,
				Effort:   "low",
			}
			body := buildAnthropic(r, model)
			var parsed struct {
				OutputConfig struct {
					Effort string `json:"effort"`
				} `json:"output_config"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if parsed.OutputConfig.Effort != "low" {
				t.Fatalf("model=%s got output_config.effort=%q want low (body=%s)", model, parsed.OutputConfig.Effort, string(body))
			}
		})
	}
}

func TestChatThinkTagRespectsTildeAndBacktickFences(t *testing.T) {
	d := &chatDecoder{}
	var think, text strings.Builder
	emit := func(ev Event) {
		switch ev.Kind {
		case KThink:
			think.WriteString(ev.Text)
		case KText:
			text.WriteString(ev.Text)
		}
	}
	chunks := []string{
		"<think>Start\n~~~\n</think>\n~~~\n`</think>`\n```\n</think>\n```\nDone",
		"</think>\nFinal answer.",
	}
	for _, ch := range chunks {
		d.text(ch, emit)
	}
	d.end(emit)
	if !strings.Contains(think.String(), "~~~\n</think>\n~~~") {
		t.Fatalf("expected tilde-fenced </think> to stay inside thinking, got think=%q text=%q", think.String(), text.String())
	}
	if text.String() != "Final answer." {
		t.Fatalf("got text=%q want %q", text.String(), "Final answer.")
	}
}

func TestChatLateNamedToolCall(t *testing.T) {
	t.Run("single late-named tool call", func(t *testing.T) {
		d := &chatDecoder{}
		var gotStart Event
		var gotArgs strings.Builder
		emit := func(ev Event) {
			switch ev.Kind {
			case KToolStart:
				gotStart = ev
			case KToolArgs:
				gotArgs.WriteString(ev.Text)
			}
		}
		lines := []string{
			`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"","arguments":"{\"a\":"}}]}}]}`,
			`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"lookup","arguments":"1}"}}]}}]}`,
			`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		}
		for _, l := range lines {
			if err := d.decode(l, emit); err != nil {
				t.Fatalf("decode: %v", err)
			}
		}
		if gotStart.ID != "call_1" || gotStart.Name != "lookup" || gotArgs.String() != `{"a":1}` {
			t.Fatalf("got start=%+v args=%q", gotStart, gotArgs.String())
		}
	})

	t.Run("interleaved late-named tool calls with continued active args preserve both calls", func(t *testing.T) {
		type call struct {
			id, name string
			args     string
		}
		cases := []struct {
			name  string
			lines []string
			want  []call
		}{
			{
				name: "unnamed idx0 then named idx1 then idx0 named then idx1 continued args",
				lines: []string{
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"","arguments":"{\"a\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"second","arguments":"{\"b\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"first","arguments":"1}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				},
				want: []call{
					{id: "call_1", name: "second", args: `{"b":2}`},
					{id: "call_0", name: "first", args: `{"a":1}`},
				},
			},
			{
				name: "two named tools interleaved mid-JSON",
				lines: []string{
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"first","arguments":"{\"a\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"second","arguments":"{\"b\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				},
				want: []call{
					{id: "call_0", name: "first", args: `{"a":1}`},
					{id: "call_1", name: "second", args: `{"b":2}`},
				},
			},
			{
				name: "reverse-order late naming with continued active args",
				lines: []string{
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"","arguments":"{\"a\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"","arguments":"{\"b\":"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"name":"second","arguments":"\"hi"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"first","arguments":"1}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				},
				want: []call{
					{id: "call_1", name: "second", args: `{"b":"hi"}`},
					{id: "call_0", name: "first", args: `{"a":1}`},
				},
			},
			{
				name: "two named tools with empty initial args then interleaved args",
				lines: []string{
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"first","arguments":""}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"second","arguments":"   "}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"b\":2}"}}]}}]}`,
					`{"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				},
				want: []call{
					{id: "call_0", name: "first", args: `{"a":1}`},
					{id: "call_1", name: "second", args: `   {"b":2}`},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d := &chatDecoder{}
				var calls []call
				sawErr := false
				emit := func(ev Event) {
					switch ev.Kind {
					case KToolStart:
						calls = append(calls, call{id: ev.ID, name: ev.Name})
					case KToolArgs:
						if len(calls) > 0 {
							calls[len(calls)-1].args += ev.Text
						}
					case KError:
						sawErr = true
					}
				}
				for _, l := range tc.lines {
					if err := d.decode(l, emit); err != nil {
						t.Fatalf("decode: %v", err)
					}
					sum := 0
					for _, pt := range d.pendingTools {
						sum += pt.byteSize()
					}
					if d.pendingBytes != sum {
						t.Fatalf("pendingBytes invariant violated: got %d want %d", d.pendingBytes, sum)
					}
				}
				if sawErr || len(calls) != len(tc.want) {
					t.Fatalf("sawErr=%v got calls=%+v want %+v", sawErr, calls, tc.want)
				}
				for i := range tc.want {
					if calls[i] != tc.want[i] {
						t.Fatalf("call[%d]=%+v want %+v", i, calls[i], tc.want[i])
					}
				}
			})
		}
	})

	t.Run("oversized pending tool ID and cross-index cumulative buffer caps terminate stream", func(t *testing.T) {
		req := &Request{Model: "m", Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}}}}
		hugeID := strings.Repeat("a", maxPendingChatToolIDBytes+1)
		sseID := `data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"` + hugeID + `","function":{"name":"","arguments":"{"}}]}}]}` + "\n\ndata: [DONE]\n\n"
		if out, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(sseID), httptest.NewRecorder(), Options{}); !errors.Is(err, ErrUpstreamFailed) || !out.Failed {
			t.Fatalf("expected ID cap ErrUpstreamFailed, got out=%+v err=%v", out, err)
		}

		var sseTotal strings.Builder
		chunk := strings.Repeat("y", 56*1024)
		for idx := range 5 {
			sseTotal.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":` + string(rune('0'+idx)) + `,"id":"call_` + string(rune('0'+idx)) + `","function":{"name":"","arguments":"` + chunk + `"}}]}}]} ` + "\n\n")
		}
		sseTotal.WriteString("data: [DONE]\n\n")
		if out, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(sseTotal.String()), httptest.NewRecorder(), Options{}); !errors.Is(err, ErrUpstreamFailed) || !out.Failed {
			t.Fatalf("expected cumulative cap ErrUpstreamFailed, got out=%+v err=%v", out, err)
		}
	})

	t.Run("unnamed pending tool at finish emits KError and fails stream without empty KToolStart", func(t *testing.T) {
		sse := "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_0\",\"function\":{\"name\":\"\",\"arguments\":\"{\\\"a\\\":1}\"}}]}}]}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
			"data: [DONE]\n\n"
		req := &Request{Model: "m", Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}}}}
		rec := httptest.NewRecorder()
		out, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(sse), rec, Options{})
		if !errors.Is(err, ErrUpstreamFailed) || !out.Failed {
			t.Fatalf("expected ErrUpstreamFailed, got out=%+v err=%v", out, err)
		}
		if strings.Contains(rec.Body.String(), `"type":"tool_use"`) {
			t.Fatalf("unnamed tool must not emit tool_use block: %s", rec.Body.String())
		}
	})

	t.Run("unnamed pending tool argument buffer cap terminates stream", func(t *testing.T) {
		var sse strings.Builder
		chunk := strings.Repeat("x", 8192)
		for range 12 {
			sse.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","function":{"name":"","arguments":"` + chunk + `"}}]}}]} ` + "\n\n")
		}
		sse.WriteString("data: [DONE]\n\n")
		req := &Request{Model: "m", Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}}}}
		out, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(sse.String()), httptest.NewRecorder(), Options{})
		if !errors.Is(err, ErrUpstreamFailed) || !out.Failed {
			t.Fatalf("expected buffer cap ErrUpstreamFailed, got out=%+v err=%v", out, err)
		}
	})
}

func TestTranslatedLoopGuardCatchesToolArgumentLoops(t *testing.T) {
	req := &Request{Model: "claude-sonnet-5", Messages: []Message{{Role: "user", Parts: []Part{{Kind: Text, Text: "hi"}}}}}
	var loopSSE strings.Builder
	loopSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"edit","arguments":"{\"content\":\""}}]}}]}` + "\n\n")
	for range 800 {
		loopSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"repeated argument line content value\\n"}}]}}]} ` + "\n\n")
	}
	loopSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"}"}}]}}]}` + "\n\n")
	loopSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n")

	t.Run("Stream catches repeated tool args", func(t *testing.T) {
		_, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(loopSSE.String()), httptest.NewRecorder(), Options{LoopGuard: true})
		if !errors.Is(err, ErrLoopDetected) {
			t.Fatalf("Stream got err=%v want ErrLoopDetected", err)
		}
	})

	t.Run("Collect catches repeated tool args", func(t *testing.T) {
		_, _, err := Collect(wire.Anthropic, wire.Chat, req, strings.NewReader(loopSSE.String()), Options{LoopGuard: true})
		if !errors.Is(err, ErrLoopDetected) {
			t.Fatalf("Collect got err=%v want ErrLoopDetected", err)
		}
	})

	t.Run("StreamContinued catches repeated tool args", func(t *testing.T) {
		_, err := StreamContinued(wire.Anthropic, wire.Chat, req, strings.NewReader(loopSSE.String()), httptest.NewRecorder(), Options{LoopGuard: true}, func(string) (io.Reader, error) {
			return strings.NewReader(""), nil
		})
		if !errors.Is(err, ErrLoopDetected) {
			t.Fatalf("StreamContinued got err=%v want ErrLoopDetected", err)
		}
	})

	t.Run("distinct sequential tool calls reset loop guard without false positive", func(t *testing.T) {
		var okSSE strings.Builder
		for i := range 20 {
			id := "call_" + string(rune('a'+i))
			okSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":` + string(rune('0'+i%10)) + `,"id":"` + id + `","function":{"name":"read","arguments":"{\"path\":\"same_path_ok\"}"}}]}}]}` + "\n\n")
		}
		okSSE.WriteString(`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n")
		if _, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(okSSE.String()), httptest.NewRecorder(), Options{LoopGuard: true}); err != nil {
			t.Fatalf("distinct tool calls falsely tripped loop guard: %v", err)
		}
	})
}

func TestResponsesObjectImageURLOpenResponsesReasoningAndListedOnly(t *testing.T) {
	t.Run("object image_url in input_image", func(t *testing.T) {
		body := `{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":{"url":"https://example.com/a.png","detail":"high"}}]}]}`
		req, err := ParseRequest(wire.Responses, []byte(body))
		if err != nil {
			t.Fatalf("ParseRequest: %v", err)
		}
		if len(req.Messages) != 1 || len(req.Messages[0].Parts) != 1 || req.Messages[0].Parts[0].URL != "https://example.com/a.png" {
			t.Fatalf("unexpected parsed image part: %+v", req.Messages)
		}
	})

	t.Run("OpenResponses response.reasoning.delta decoded", func(t *testing.T) {
		d := &responsesDecoder{}
		var think strings.Builder
		emit := func(ev Event) {
			if ev.Kind == KThink {
				think.WriteString(ev.Text)
			}
		}
		_ = d.decode(`{"type":"response.reasoning.delta","delta":"step 1 "}`, emit)
		_ = d.decode(`{"type":"response.reasoning_summary.delta","delta":"step 2"}`, emit)
		if think.String() != "step 1 step 2" {
			t.Fatalf("got %q want %q", think.String(), "step 1 step 2")
		}
	})

	t.Run("response.completed-only output items emitted", func(t *testing.T) {
		d := &responsesDecoder{}
		var text, think, toolName, toolArgs string
		emit := func(ev Event) {
			switch ev.Kind {
			case KThink:
				think += ev.Text
			case KText:
				text += ev.Text
			case KToolStart:
				toolName = ev.Name
			case KToolArgs:
				toolArgs += ev.Text
			}
		}
		ev := `{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[` +
			`{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"planned"}]},` +
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]},` +
			`{"type":"function_call","call_id":"c1","name":"run","arguments":"{\"ok\":true}","status":"completed"},` +
			`{"type":"function_call","call_id":"c2","name":"bad","arguments":"{","status":"incomplete"}` +
			`]}}`
		if err := d.decode(ev, emit); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if think != "planned" || text != "done" || toolName != "run" || toolArgs != `{"ok":true}` {
			t.Fatalf("got think=%q text=%q tool=%q args=%q", think, text, toolName, toolArgs)
		}
	})

	t.Run("mixed reasoning delta plus final message and function_call does not drop or duplicate", func(t *testing.T) {
		d := &responsesDecoder{}
		var thinks, texts, tools []string
		var stop string
		emit := func(ev Event) {
			switch ev.Kind {
			case KThink:
				thinks = append(thinks, ev.Text)
			case KText:
				texts = append(texts, ev.Text)
			case KToolStart:
				tools = append(tools, ev.Name)
			case KStop:
				stop = ev.Stop
			}
		}
		_ = d.decode(`{"type":"response.reasoning.delta","item_id":"rs_1","output_index":0,"delta":"thinking..."}`, emit)
		_ = d.decode(`{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[`+
			`{"type":"reasoning","id":"rs_1","content":[{"type":"reasoning_text","text":"thinking..."}]},`+
			`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"final text"}]},`+
			`{"type":"function_call","id":"fc_1","call_id":"c1","name":"run","arguments":"{}","status":"completed"}`+
			`]}}`, emit)
		if strings.Join(thinks, "") != "thinking..." || strings.Join(texts, "") != "final text" || len(tools) != 1 || tools[0] != "run" || stop != "tool" {
			t.Fatalf("got thinks=%v texts=%v tools=%v stop=%q", thinks, texts, tools, stop)
		}
	})

	t.Run("empty text delta still allows final listed message and incomplete tool keeps stop=stop", func(t *testing.T) {
		d := &responsesDecoder{}
		var text, stop string
		var tools int
		emit := func(ev Event) {
			switch ev.Kind {
			case KText:
				text += ev.Text
			case KToolStart:
				tools++
			case KStop:
				stop = ev.Stop
			}
		}
		_ = d.decode(`{"type":"response.output_text.delta","delta":""}`, emit)
		_ = d.decode(`{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[`+
			`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"hello"}]},`+
			`{"type":"function_call","id":"fc_bad","call_id":"c_bad","name":"","arguments":"{}","status":"completed"}`+
			`]}}`, emit)
		if text != "hello" || tools != 0 || stop != "stop" {
			t.Fatalf("got text=%q tools=%d stop=%q", text, tools, stop)
		}
	})

	t.Run("full deltas plus identical response.completed output does not duplicate", func(t *testing.T) {
		d := &responsesDecoder{}
		var text string
		var toolCount int
		emit := func(ev Event) {
			switch ev.Kind {
			case KText:
				text += ev.Text
			case KToolStart:
				toolCount++
			}
		}
		_ = d.decode(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"hello"}`, emit)
		_ = d.decode(`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"run"}}`, emit)
		_ = d.decode(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{}"}`, emit)
		_ = d.decode(`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"run","arguments":"{}"}}`, emit)
		_ = d.decode(`{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[`+
			`{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"hello"}]},`+
			`{"type":"function_call","id":"fc_1","call_id":"c1","name":"run","arguments":"{}","status":"completed"}`+
			`]}}`, emit)
		if text != "hello" || toolCount != 1 {
			t.Fatalf("expected no duplication, got text=%q toolCount=%d", text, toolCount)
		}
	})

	t.Run("output_item.added function_call supplemented by response.completed.output arguments", func(t *testing.T) {
		cases := []struct {
			name     string
			deltas   []string
			wantArgs string
		}{
			{
				name:     "no deltas uses completed arguments",
				deltas:   nil,
				wantArgs: `{"cmd":"ls"}`,
			},
			{
				name:     "partial delta upgraded by completed arguments",
				deltas:   []string{`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"cmd\":"}`},
				wantArgs: `{"cmd":"ls"}`,
			},
			{
				name:     "complete delta not duplicated by completed arguments",
				deltas:   []string{`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"cmd\":\"ls\"}"}`},
				wantArgs: `{"cmd":"ls"}`,
			},
			{
				name: "partial delta then interleaved output_text delta then completed upgrades args",
				deltas: []string{
					`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"{\"cmd\":"}`,
					`{"type":"response.output_text.delta","item_id":"msg_1","output_index":1,"delta":"working"}`,
				},
				wantArgs: `{"cmd":"ls"}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				d := &responsesDecoder{}
				var toolCount int
				var gotArgs strings.Builder
				emit := func(ev Event) {
					switch ev.Kind {
					case KToolStart:
						toolCount++
					case KToolArgs:
						gotArgs.WriteString(ev.Text)
					}
				}
				_ = d.decode(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"run"}}`, emit)
				for _, dl := range tc.deltas {
					_ = d.decode(dl, emit)
				}
				_ = d.decode(`{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[`+
					`{"type":"function_call","id":"fc_1","call_id":"c1","name":"run","arguments":"{\"cmd\":\"ls\"}","status":"completed"}`+
					`]}}`, emit)
				if toolCount != 1 || gotArgs.String() != tc.wantArgs {
					t.Fatalf("got toolCount=%d args=%q want toolCount=1 args=%q", toolCount, gotArgs.String(), tc.wantArgs)
				}
			})
		}
	})

	t.Run("multiple ID-less messages and reasonings in response.completed.output are all emitted", func(t *testing.T) {
		d := &responsesDecoder{}
		var thinks, texts []string
		emit := func(ev Event) {
			switch ev.Kind {
			case KThink:
				thinks = append(thinks, ev.Text)
			case KText:
				texts = append(texts, ev.Text)
			}
		}
		_ = d.decode(`{"type":"response.completed","response":{"id":"r1","model":"gpt-5","status":"completed","output":[`+
			`{"type":"reasoning","content":[{"type":"reasoning_text","text":"r1"}]},`+
			`{"type":"reasoning","content":[{"type":"reasoning_text","text":"r2"}]},`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m1"}]},`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m2"}]}`+
			`]}}`, emit)
		if strings.Join(thinks, "|") != "r1|r2" || strings.Join(texts, "|") != "m1|m2" {
			t.Fatalf("got thinks=%v texts=%v", thinks, texts)
		}

		d2 := &responsesDecoder{}
		var texts2 []string
		emit2 := func(ev Event) {
			if ev.Kind == KText {
				texts2 = append(texts2, ev.Text)
			}
		}
		_ = d2.decode(`{"type":"response.output_text.delta","output_index":0,"delta":"m1"}`, emit2)
		_ = d2.decode(`{"type":"response.completed","response":{"id":"r2","model":"gpt-5","status":"completed","output":[`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m1"}]},`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m2"}]}`+
			`]}}`, emit2)
		if strings.Join(texts2, "|") != "m1|m2" {
			t.Fatalf("expected only second ID-less message supplemented, got %v", texts2)
		}

		d3 := &responsesDecoder{}
		var thinks3, texts3 []string
		emit3 := func(ev Event) {
			switch ev.Kind {
			case KThink:
				thinks3 = append(thinks3, ev.Text)
			case KText:
				texts3 = append(texts3, ev.Text)
			}
		}
		_ = d3.decode(`{"type":"response.reasoning.delta","delta":"r1"}`, emit3)
		_ = d3.decode(`{"type":"response.output_text.delta","delta":"m1"}`, emit3)
		_ = d3.decode(`{"type":"response.completed","response":{"id":"r3","model":"gpt-5","status":"completed","output":[`+
			`{"type":"reasoning","content":[{"type":"reasoning_text","text":"r1"}]},`+
			`{"type":"reasoning","content":[{"type":"reasoning_text","text":"r2"}]},`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m1"}]},`+
			`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"m2"}]}`+
			`]}}`, emit3)
		if strings.Join(thinks3, "|") != "r1|r2" || strings.Join(texts3, "|") != "m1|m2" {
			t.Fatalf("anonymous delta must deduplicate only first matching item, got thinks=%v texts=%v", thinks3, texts3)
		}
	})
}

func TestGeminiDeterministicIDsServiceTierAndSchemaBounds(t *testing.T) {
	t.Run("deterministic call_g_N ids skipping explicit ids and preserving serviceTier", func(t *testing.T) {
		raw := `{
			"serviceTier": "priority",
			"contents": [
				{"role": "model", "parts": [
					{"functionCall": {"id": "call_g_1", "name": "a", "args": {}}},
					{"functionCall": {"name": "b", "args": {}}},
					{"functionCall": {"name": "c", "args": {}}}
				]}
			]
		}`
		req, err := parseGemini([]byte(raw))
		if err != nil {
			t.Fatalf("parseGemini: %v", err)
		}
		if req.GeminiServiceTier != "priority" {
			t.Fatalf("got serviceTier=%q want priority", req.GeminiServiceTier)
		}
		if len(req.Messages) != 1 || len(req.Messages[0].Parts) != 3 {
			t.Fatalf("unexpected messages: %+v", req.Messages)
		}
		if got := []string{req.Messages[0].Parts[0].ID, req.Messages[0].Parts[1].ID, req.Messages[0].Parts[2].ID}; got[0] != "call_g_1" || got[1] != "call_g_2" || got[2] != "call_g_3" {
			t.Fatalf("unexpected synthetic IDs: %v", got)
		}
		built := buildGemini(req, "gemini-2.5-pro")
		if !bytes.Contains(built, []byte(`"serviceTier":"priority"`)) {
			t.Fatalf("expected serviceTier preserved in built Gemini request: %s", string(built))
		}
	})

	t.Run("geminiOpenAPIToJSONSchema preserves large ints and bounds depth", func(t *testing.T) {
		in := json.RawMessage(`{"type":"OBJECT","properties":{"id":{"type":"INTEGER","default":9007199254740993}}}`)
		out := geminiOpenAPIToJSONSchema(in)
		if !bytes.Contains(out, []byte("9007199254740993")) {
			t.Fatalf("expected large int preserved, got %s", string(out))
		}
		deep := strings.Repeat(`{"properties":{"a":`, 100) + `{"type":"STRING"}` + strings.Repeat(`}}`, 100)
		gotDeep := geminiOpenAPIToJSONSchema(json.RawMessage(deep))
		if len(gotDeep) == 0 {
			t.Fatal("expected deep schema fallback to non-empty raw schema")
		}
	})

	t.Run("objectSchema bounds exponential $ref DAG", func(t *testing.T) {
		defs := map[string]any{
			"L0": map[string]any{"type": "object", "properties": map[string]any{"v": map[string]any{"type": "string"}}},
		}
		for i := 1; i <= 8; i++ {
			prev := map[string]any{"$ref": "#/$defs/L" + string(rune('0'+i-1))}
			defs["L"+string(rune('0'+i))] = map[string]any{
				"anyOf": []any{prev, prev, prev, prev, prev},
			}
		}
		root := map[string]any{
			"$defs": defs,
			"anyOf": []any{map[string]any{"$ref": "#/$defs/L8"}},
		}
		raw, _ := json.Marshal(root)
		out := objectSchema(raw)
		if len(out) == 0 {
			t.Fatal("expected bounded objectSchema result")
		}
	})
}
