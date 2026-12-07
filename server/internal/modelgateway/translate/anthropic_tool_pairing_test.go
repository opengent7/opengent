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

func TestPairToolBlocksDeduplicatesDuplicateToolUseIDs(t *testing.T) {
	t.Run("interrupted turn with duplicate tool_use IDs emits single tool_result per ID", func(t *testing.T) {
		r := &Request{Model: "claude-test", Messages: []Message{
			{Role: "assistant", Parts: []Part{
				{Kind: ToolCall, ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"a"}`)},
				{Kind: ToolCall, ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"b"}`)},
				{Kind: ToolCall, ID: "call_2", Name: "list", Args: json.RawMessage(`{}`)},
			}},
			{Role: "user", Parts: []Part{{Kind: Text, Text: "continue"}}},
		}}
		var body struct {
			Messages []struct {
				Role    string   `json:"role"`
				Content []aBlock `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(buildAnthropic(r, r.Model), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Messages) != 2 {
			t.Fatalf("expected 2 messages, got %d: %+v", len(body.Messages), body.Messages)
		}
		// Assistant message must have deduplicated tool_use IDs.
		var useIDs []string
		for _, b := range body.Messages[0].Content {
			if b.Type == "tool_use" {
				useIDs = append(useIDs, b.ID)
			}
		}
		if len(useIDs) != 2 || useIDs[0] != "call_1" || useIDs[1] != "call_2" {
			t.Fatalf("expected unique tool_use IDs [call_1 call_2], got %v", useIDs)
		}
		// User message must have exactly one synthetic tool_result per unique tool_use ID, plus the text block.
		var resIDs []string
		for _, b := range body.Messages[1].Content {
			if b.Type == "tool_result" {
				resIDs = append(resIDs, b.ToolUseID)
			}
		}
		if len(resIDs) != 2 || resIDs[0] != "call_1" || resIDs[1] != "call_2" {
			t.Fatalf("expected unique tool_result IDs [call_1 call_2], got %v", resIDs)
		}
	})

	t.Run("trailing assistant duplicate tool_use IDs closed at end of conversation", func(t *testing.T) {
		msgs := pairToolBlocks([]aMessage{
			{Role: "assistant", Content: []aBlock{
				{Type: "tool_use", ID: "dup_1", Name: "a"},
				{Type: "tool_use", ID: "dup_1", Name: "b"},
			}},
		})
		if len(msgs) != 2 {
			t.Fatalf("expected 2 messages (assistant + synthetic user), got %+v", msgs)
		}
		if len(msgs[0].Content) != 1 || msgs[0].Content[0].ID != "dup_1" {
			t.Fatalf("assistant content not deduplicated: %+v", msgs[0].Content)
		}
		if len(msgs[1].Content) != 1 || msgs[1].Content[0].ToolUseID != "dup_1" {
			t.Fatalf("synthetic tool_result not deduplicated: %+v", msgs[1].Content)
		}
	})
}
