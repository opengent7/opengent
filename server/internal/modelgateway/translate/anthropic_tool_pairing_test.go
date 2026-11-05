package translate

import (
	"encoding/json"
	"testing"
)

func TestBuildAnthropicRepairsInterruptedToolCall(t *testing.T) {
	r := &Request{Model: "claude-test", Messages: []Message{
		{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"x"}`)}}},
		{Role: "user", Parts: []Part{{Kind: Text, Text: "continue"}}},
	}}
	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(buildAnthropic(r, r.Model), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 2 || body.Messages[1].Role != "user" {
		t.Fatalf("messages=%+v", body.Messages)
	}
	var blocks []aBlock
	if err := json.Unmarshal(body.Messages[1].Content, &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[0].Type != "tool_result" || blocks[0].ToolUseID != "call_1" || !blocks[0].IsError {
		t.Fatalf("repair=%+v", blocks)
	}
}

func TestBuildAnthropicPreservesOrphanToolOutputAsText(t *testing.T) {
	r := &Request{Model: "claude-test", Messages: []Message{{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: "missing", Text: "orphan output"}}}}}
	var body struct {
		Messages []struct {
			Content []aBlock `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(buildAnthropic(r, r.Model), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 1 || len(body.Messages[0].Content) != 1 || body.Messages[0].Content[0].Type != "text" || body.Messages[0].Content[0].Text != "orphan output" {
		t.Fatalf("messages=%+v", body.Messages)
	}
}
