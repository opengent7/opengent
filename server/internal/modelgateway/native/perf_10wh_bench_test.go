package native

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func buildPerf10WHBedrockConverseChatRequest() []byte {
	var b bytes.Buffer
	b.Grow(2200 << 10)

	codeChunk := strings.Repeat(
		`func executePlan(ctx context.Context, input map[string]any) (string, error) { return runStep(ctx, input) }\n`,
		480,
	)

	b.WriteString(`{"model":"anthropic.claude-sonnet-4-5-v1:0","max_completion_tokens":8192,"temperature":0.2,"tools":[`)
	for i := range 50 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b,
			`{"type":"function","function":{"name":"bedrock_tool_%02d","description":"Bedrock MCP tool %02d","parameters":{"type":"object","properties":{"file_path":{"type":"string","description":"Target path %02d"},"patch":{"type":"object","properties":{"before":{"type":"string"},"after":{"type":"string"},"line":{"type":"integer"}},"required":["before","after"]},"flags":{"type":"array","items":{"type":"string"}},"mode":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["file_path"],"additionalProperties":false}}}`,
			i, i, i,
		)
	}
	b.WriteString(`],"messages":[{"role":"system","content":"You are an autonomous coding assistant running on Bedrock Converse."},`)

	for i := range 80 {
		if i > 0 {
			b.WriteByte(',')
		}
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, `{"role":"user","content":"Review module %d:\n%s"}`, i, codeChunk)
		case 1:
			fmt.Fprintf(&b, `{"role":"assistant","content":"Calling tool for module %d.","tool_calls":[{"id":"call_%d","type":"function","function":{"name":"bedrock_tool_%02d","arguments":"{\"file_path\":\"src/mod_%d.go\",\"patch\":{\"before\":\"old_%d\",\"after\":\"new_%d\",\"line\":%d},\"flags\":[\"strict\",\"verify\"]}"}}]}`,
				i, i, i%50, i, i, i, i+10)
		case 2:
			fmt.Fprintf(&b, `{"role":"tool","tool_call_id":"call_%d","content":"Applied update for module %d:\n%s"}`,
				i-1, i, codeChunk[:len(codeChunk)/2])
		default:
			fmt.Fprintf(&b, `{"role":"assistant","content":"Verified module %d:\n%s"}`, i, codeChunk[:len(codeChunk)/2])
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkPerf10WHBedrockConverse_2MB_50Tools(b *testing.B) {
	payload := buildPerf10WHBedrockConverseChatRequest()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, err := transformChatToBedrockConverse(payload)
		if err != nil || len(out) == 0 {
			b.Fatalf("transformChatToBedrockConverse: len=%d err=%v", len(out), err)
		}
	}
}
