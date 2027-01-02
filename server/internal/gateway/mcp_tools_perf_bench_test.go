package gateway

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func buildBenchDisabledTools(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("disabled_tool_%03d", i)
	}
	return out
}

func buildBenchToolCallBody(toolName string, argBytes int) []byte {
	var buf bytes.Buffer
	buf.Grow(argBytes + 256)
	buf.WriteString(`{"jsonrpc":"2.0","id":"req-10wh-42","method":"tools/call","params":{"name":"`)
	buf.WriteString(toolName)
	buf.WriteString(`","arguments":{"payload":"`)
	chunk := strings.Repeat("abcdefgh01234567", 64)
	for buf.Len() < argBytes {
		buf.WriteString(chunk)
	}
	buf.WriteString(`","nested":{"flag":true,"count":42,"tags":["alpha","beta","gamma"]}}}}`)
	return buf.Bytes()
}

func buildBenchToolsListJSON(toolCount int, targetTotalBytes int) []byte {
	perToolPad := max((targetTotalBytes/toolCount)-220, 64)
	pad := strings.Repeat("x", perToolPad)
	var buf bytes.Buffer
	buf.Grow(targetTotalBytes + 4096)
	buf.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"tools":[`)
	for i := range toolCount {
		if i > 0 {
			buf.WriteByte(',')
		}
		name := fmt.Sprintf("allowed_tool_%03d", i)
		if i < 20 {
			name = fmt.Sprintf("disabled_tool_%03d", i)
		}
		fmt.Fprintf(&buf, `{"name":%q,"description":"Tool description %d %s","inputSchema":{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer"}}}}`, name, i, pad)
	}
	buf.WriteString(`],"nextCursor":"cursor-page-2"}}`)
	return buf.Bytes()
}

func BenchmarkPerf10WHInspectMCPRequestBody_1MB_ToolCall(b *testing.B) {
	disabled := buildBenchDisabledTools(20)
	allowed1MB := buildBenchToolCallBody("allowed_tool_050", 1<<20)
	denied1MB := buildBenchToolCallBody("disabled_tool_019", 1<<20)
	huge2MB := buildBenchToolCallBody("allowed_tool_099", 2<<20)

	var batchBuf bytes.Buffer
	batchBuf.WriteByte('[')
	batchBuf.Write(buildBenchToolCallBody("allowed_tool_001", 256<<10))
	batchBuf.WriteByte(',')
	batchBuf.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	batchBuf.WriteByte(',')
	batchBuf.Write(buildBenchToolCallBody("allowed_tool_002", 256<<10))
	batchBuf.WriteByte(']')
	batchBody := batchBuf.Bytes()

	b.Run("Allowed_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(allowed1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			blocked, _, isList, invalid := inspectMCPRequestBody(allowed1MB, disabled)
			if blocked || isList || invalid {
				b.Fatalf("unexpected result: blocked=%v isList=%v invalid=%v", blocked, isList, invalid)
			}
		}
	})

	b.Run("Denied_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(denied1MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			blocked, id, isList, invalid := inspectMCPRequestBody(denied1MB, disabled)
			if !blocked || len(id) == 0 || isList || invalid {
				b.Fatalf("unexpected result: blocked=%v id=%q isList=%v invalid=%v", blocked, id, isList, invalid)
			}
		}
	})

	b.Run("Huge_2MB_Allowed", func(b *testing.B) {
		b.SetBytes(int64(len(huge2MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			blocked, _, isList, invalid := inspectMCPRequestBody(huge2MB, disabled)
			if blocked || isList || invalid {
				b.Fatalf("unexpected result: blocked=%v isList=%v invalid=%v", blocked, isList, invalid)
			}
		}
	})

	b.Run("Batch_512KB", func(b *testing.B) {
		b.SetBytes(int64(len(batchBody)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			blocked, _, isList, invalid := inspectMCPRequestBody(batchBody, disabled)
			if blocked || !isList || invalid {
				b.Fatalf("unexpected result: blocked=%v isList=%v invalid=%v", blocked, isList, invalid)
			}
		}
	})
}

func BenchmarkPerf10WHFilterMCPToolsListJSON_200Tools_2MB(b *testing.B) {
	disabled := buildBenchDisabledTools(20)
	payload2MB := buildBenchToolsListJSON(200, 2<<20)
	noMatchDisabled := []string{"nonexistent_tool_1", "nonexistent_tool_2", "nonexistent_tool_3", "nonexistent_tool_4", "nonexistent_tool_5", "nonexistent_tool_6", "nonexistent_tool_7", "nonexistent_tool_8", "nonexistent_tool_9", "nonexistent_tool_10"}

	var batchBuf bytes.Buffer
	batchBuf.WriteByte('[')
	batchBuf.Write(payload2MB)
	batchBuf.WriteByte(',')
	batchBuf.WriteString(`{"jsonrpc":"2.0","id":3,"result":{"ok":true}}`)
	batchBuf.WriteByte(']')
	batchPayload := batchBuf.Bytes()

	b.Run("Match20Disabled_2MB", func(b *testing.B) {
		b.SetBytes(int64(len(payload2MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, changed := filterMCPToolsListJSON(payload2MB, disabled)
			if !changed || len(out) >= len(payload2MB) {
				b.Fatalf("unexpected filter result: changed=%v len=%d orig=%d", changed, len(out), len(payload2MB))
			}
		}
	})

	b.Run("NoMatch_2MB", func(b *testing.B) {
		b.SetBytes(int64(len(payload2MB)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, changed := filterMCPToolsListJSON(payload2MB, noMatchDisabled)
			if changed || len(out) != len(payload2MB) {
				b.Fatalf("unexpected no-match result: changed=%v len=%d orig=%d", changed, len(out), len(payload2MB))
			}
		}
	})

	b.Run("Batch_2MB", func(b *testing.B) {
		b.SetBytes(int64(len(batchPayload)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			out, changed := filterMCPToolsListJSON(batchPayload, disabled)
			if !changed || len(out) >= len(batchPayload) {
				b.Fatalf("unexpected batch filter result: changed=%v len=%d orig=%d", changed, len(out), len(batchPayload))
			}
		}
	})
}
