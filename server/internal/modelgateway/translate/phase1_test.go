package translate

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestPhase1BlocksCallsLastAnthropic(t *testing.T) {
	// Assistant message with text after tool_use (e.g. from Responses translation)
	// must reorder non-thinking text before tool_use and drop whitespace-only trailing text (91e814672).
	msgs := []aMessage{
		{
			Role: "assistant",
			Content: []aBlock{
				{Type: "thinking", Thinking: "plan", Signature: "sig_1"},
				{Type: "tool_use", ID: "call_1", Name: "read", Input: json.RawMessage(`{}`)},
				{Type: "text", Text: "trailing note"},
				{Type: "text", Text: "   "},
			},
		},
		{
			Role:    "user",
			Content: []aBlock{{Type: "tool_result", ToolUseID: "call_1", Content: json.RawMessage(`"ok"`)}},
		},
	}
	got := pairToolBlocks(msgs)
	if len(got) != 2 {
		t.Fatalf("messages = %d, want 2", len(got))
	}
	wantTypes := []string{"thinking", "text", "tool_use"}
	if len(got[0].Content) != len(wantTypes) {
		t.Fatalf("assistant blocks = %+v, want %v", got[0].Content, wantTypes)
	}
	for i, wt := range wantTypes {
		if got[0].Content[i].Type != wt {
			t.Fatalf("block %d = %q, want %q", i, got[0].Content[i].Type, wt)
		}
	}
	if got[0].Content[1].Text != "trailing note" {
		t.Fatalf("moved text = %q", got[0].Content[1].Text)
	}
}

func TestPhase1JoinResponsesToolRuns(t *testing.T) {
	// A steer/system message inserted between function_call and function_call_output
	// must move after the tool run (9698622e0).
	r := &Request{
		Model: "gpt-5",
		Messages: []Message{
			{Role: "user", Parts: []Part{{Kind: Text, Text: "go"}}},
			{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: "call_a", Name: "bash", Args: json.RawMessage(`{}`)}}},
			{Role: "system", Parts: []Part{{Kind: Text, Text: "steer reminder"}}},
			{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: "call_a", Text: "done"}}},
		},
	}
	built := buildResponses(r, "gpt-5", "api.openai.com", false)
	var out struct {
		Input []struct {
			Type   string `json:"type"`
			Role   string `json:"role"`
			CallID string `json:"call_id"`
		} `json:"input"`
	}
	if err := json.Unmarshal(built, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Input) != 4 {
		t.Fatalf("input len = %d, want 4: %s", len(out.Input), built)
	}
	if out.Input[1].Type != "function_call" || out.Input[2].Type != "function_call_output" || out.Input[3].Type != "message" || out.Input[3].Role != "system" {
		t.Fatalf("unexpected input order: %+v", out.Input)
	}
}

func TestPhase1SearchCallArgsNormalizesWholeFloats(t *testing.T) {
	// Whole-number float 8.0 becomes integer 8; string "8.0" and 2.5 stay intact (a0ff869ba).
	got := searchCallArgs(`{"query":"8.0","limit":8.0,"ratio":2.5,"nested":{"max":3.0}}`)
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(got))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m["query"] != "8.0" {
		t.Fatalf("query = %v", m["query"])
	}
	if m["limit"].(json.Number).String() != "8" {
		t.Fatalf("limit = %v, want 8", m["limit"])
	}
	if m["ratio"].(json.Number).String() != "2.5" {
		t.Fatalf("ratio = %v, want 2.5", m["ratio"])
	}
	nested := m["nested"].(map[string]any)
	if nested["max"].(json.Number).String() != "3" {
		t.Fatalf("nested.max = %v, want 3", nested["max"])
	}
}

func TestPhase1ChatCompatFixes(t *testing.T) {
	t.Run("late system message stays in place and defers past tool run", func(t *testing.T) {
		body := `{
			"model": "m",
			"messages": [
				{"role": "system", "content": "sys0"},
				{"role": "user", "content": "hi"},
				{"role": "assistant", "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": "{}"}}]},
				{"role": "system", "content": "reminder"},
				{"role": "tool", "tool_call_id": "c1", "content": "res"}
			]
		}`
		r, err := ParseRequest(wire.Chat, []byte(body))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if r.System != "sys0" {
			t.Fatalf("System = %q, want sys0 (late reminder must not rewrite system prompt)", r.System)
		}
		built := buildChat(r, "gpt-5", "api.openai.com", false)
		var q struct {
			Messages []struct {
				Role       string `json:"role"`
				ToolCallID string `json:"tool_call_id"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(built, &q); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		// Order must be: system(sys0), user(hi), assistant(call), tool(c1), system(reminder)
		wantRoles := []string{"system", "user", "assistant", "tool", "system"}
		if len(q.Messages) != len(wantRoles) {
			t.Fatalf("messages = %+v, want roles %v", q.Messages, wantRoles)
		}
		for i, wr := range wantRoles {
			if q.Messages[i].Role != wr {
				t.Fatalf("msg %d role = %q, want %q", i, q.Messages[i].Role, wr)
			}
		}
	})

	t.Run("official Moonshot and Kimi hosts replay reasoning on tool turns", func(t *testing.T) {
		for _, host := range []string{"api.moonshot.cn", "api.moonshot.ai", "api.kimi.com", "api.kimi.ai", "API.MOONSHOT.CN:443"} {
			if !chatReplaysReasoning(host, "kimi-k2.5") {
				t.Fatalf("host %q should replay reasoning", host)
			}
		}
		if chatReplaysReasoning("moonshot-relay.example.com", "kimi-k2.5") {
			t.Fatalf("non-official host should not match kimiOfficialHost")
		}
	})

	t.Run("chatDecoder handles <thinking>, reasoning_text, repeated tool id across index, and promptCount", func(t *testing.T) {
		stream := strings.Join([]string{
			`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"reasoning_text":"r1"}}]}`,
			`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"  <thinking>r2</thinking>hello"}}]}`,
			`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"a\":"}}]}}]}`,
			`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"read","arguments":"1}"}}]}}],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}}`,
			`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":10}}`,
			`data: [DONE]`,
		}, "\n\n") + "\n\n"
		req := &Request{Model: "m", Stream: true}
		rec := httptest.NewRecorder()
		out, err := Stream(wire.Anthropic, wire.Chat, req, strings.NewReader(stream), rec, Options{})
		if err != nil || !out.Ended || out.Failed {
			t.Fatalf("stream outcome = %+v err = %v", out, err)
		}
		body := rec.Body.String()
		if strings.Count(body, `"type":"tool_use"`) != 1 {
			t.Fatalf("expected 1 tool_use block (same id/name across index continued), got:\n%s", body)
		}
		if !strings.Contains(body, "r1") || !strings.Contains(body, "r2") {
			t.Fatalf("expected both reasoning_text and <thinking> content:\n%s", body)
		}
		// Prompt count must not double-count cache: input_tokens should be 20, cache_read 80.
		if !strings.Contains(body, `"input_tokens":20`) || !strings.Contains(body, `"cache_read_input_tokens":80`) {
			t.Fatalf("expected promptCount input=20 cache_read=80, got:\n%s", body)
		}
	})
}

func TestPhase1PDFRoundtrip(t *testing.T) {
	// Anthropic PDF document -> Responses input_file -> Anthropic PDF document (fee33668d / 7a9c40413).
	anthReq := `{
		"model": "claude-sonnet-4-5",
		"messages": [{
			"role": "user",
			"content": [
				{"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "JVBERi0x"}},
				{"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "plain doc"}}
			]
		}]
	}`
	r, err := ParseRequest(wire.Anthropic, []byte(anthReq))
	if err != nil {
		t.Fatalf("parse anthropic: %v", err)
	}
	respBody, err := BuildRequest(wire.Responses, r, "gpt-5", "api.openai.com")
	if err != nil {
		t.Fatalf("build responses: %v", err)
	}
	if !bytes.Contains(respBody, []byte(`"type":"input_file"`)) || !bytes.Contains(respBody, []byte(`"filename":"document.pdf"`)) || !bytes.Contains(respBody, []byte(`plain doc`)) {
		t.Fatalf("responses body missing pdf input_file or plain text: %s", respBody)
	}
	r2, err := ParseRequest(wire.Responses, respBody)
	if err != nil {
		t.Fatalf("parse responses: %v", err)
	}
	anthOut, err := BuildRequest(wire.Anthropic, r2, "claude-sonnet-4-5", "api.anthropic.com")
	if err != nil {
		t.Fatalf("build anthropic: %v", err)
	}
	if !bytes.Contains(anthOut, []byte(`"type":"document"`)) || !bytes.Contains(anthOut, []byte(`"data":"JVBERi0x"`)) {
		t.Fatalf("anthropic output missing pdf document: %s", anthOut)
	}
}
