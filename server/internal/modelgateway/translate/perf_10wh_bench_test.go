package translate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildPerf10WHGeminiPayload(outerSnake bool) []byte {
	var b bytes.Buffer
	b.Grow(2200 << 10)

	codeBlock := strings.Repeat(
		`func process_user_request(ctx context.Context, user_id string, max_retry_count int) (response_payload, error) {\n`+
			`    raw_input_data := fetch_session_state(ctx, user_id)\n`+
			`    if raw_input_data.is_expired_token || max_retry_count <= 0 {\n`+
			`        return response_payload{}, err_invalid_session_state\n`+
			`    }\n`+
			`    return merge_delta_records(raw_input_data.current_items, raw_input_data.pending_updates), nil\n`+
			`}\n`,
		130,
	)

	sysKey := "systemInstruction"
	genKey := "generationConfig"
	maxTokKey := "maxOutputTokens"
	thinkCfgKey := "thinkingConfig"
	thinkBudgetKey := "thinkingBudget"
	inclThoughtsKey := "includeThoughts"
	fnDeclsKey := "functionDeclarations"
	paramsKey := "parameters"
	fnCallKey := "functionCall"
	fnRespKey := "functionResponse"
	sigKey := "thoughtSignature"
	serviceTierKey := "serviceTier"
	if outerSnake {
		sysKey = "system_instruction"
		genKey = "generation_config"
		maxTokKey = "max_output_tokens"
		thinkCfgKey = "thinking_config"
		thinkBudgetKey = "thinking_budget"
		inclThoughtsKey = "include_thoughts"
		fnDeclsKey = "function_declarations"
		paramsKey = "parameters_json_schema"
		fnCallKey = "function_call"
		fnRespKey = "function_response"
		sigKey = "thought_signature"
		serviceTierKey = "service_tier"
	}

	fmt.Fprintf(&b, `{"model":"gemini-2.5-pro","stream":true,%q:"priority",%q:{"parts":[{"text":"You are a coding assistant working on snake_case_modules."}]},`,
		serviceTierKey, sysKey)
	fmt.Fprintf(&b, `%q:{%q:8192,"temperature":0.2,%q:{%q:4096,%q:true}},`,
		genKey, maxTokKey, thinkCfgKey, thinkBudgetKey, inclThoughtsKey)

	fmt.Fprintf(&b, `"tools":[{%q:[`, fnDeclsKey)
	for i := range 40 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"mcp_tool_%02d","description":"Execute tool_%02d with structured_args",%q:{"type":"object","properties":{"file_path":{"type":"string","description":"target_file_path"},"line_range":{"type":"object","properties":{"start_line":{"type":"integer"},"end_line":{"type":"integer"}}},"patch_mode":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["file_path"]}}`,
			i, i, paramsKey)
	}
	b.WriteString(`]}],"contents":[`)

	for i := range 80 {
		if i > 0 {
			b.WriteByte(',')
		}
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, `{"role":"user","parts":[{"text":"Turn %d inspect_code_file:\n%s"}]}`, i, codeBlock)
		case 1:
			fmt.Fprintf(&b, `{"role":"model","parts":[{"thought":true,"text":"analyzing_turn_%d_symbols",%q:"sig_turn_%d"},{%q:{"id":"call_%d","name":"mcp_tool_%02d","args":{"file_path":"src/handler_%d.go","dry_run":true}}}]}`,
				i, sigKey, i, fnCallKey, i, i%40, i)
		case 2:
			fmt.Fprintf(&b, `{"role":"user","parts":[{%q:{"id":"call_%d","name":"mcp_tool_%02d","response":{"output":"tool_result_%d:\n%s"}}}]}`,
				fnRespKey, i-1, (i-1)%40, i, codeBlock[:len(codeBlock)/2])
		default:
			fmt.Fprintf(&b, `{"role":"model","parts":[{"text":"Updated_implementation_for_turn_%d:\n%s"}]}`, i, codeBlock[:len(codeBlock)/2])
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func buildPerf10WH40ToolSchemas() []json.RawMessage {
	schemas := make([]json.RawMessage, 40)
	for i := range 40 {
		schemas[i] = json.RawMessage(fmt.Sprintf(
			`{"type":"object","properties":{"file_path":{"type":"string","description":"Absolute path for tool %02d"},"encoding":{"type":"string","enum":["utf-8","latin-1"]},"options":{"type":"object","properties":{"max_lines":{"type":"integer","default":200},"include_hidden":{"type":"boolean","default":false},"filters":{"type":"array","items":{"type":"string"}}}},"mode":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["file_path"],"additionalProperties":false}`,
			i,
		))
	}
	return schemas
}

func buildPerf10WH50MCPToolSchemasNestedAnyOf() []json.RawMessage {
	schemas := make([]json.RawMessage, 50)
	for i := range 50 {
		schemas[i] = json.RawMessage(fmt.Sprintf(
			`{"type":"object","description":"MCP tool %02d schema","properties":{"target":{"anyOf":[{"type":"string"},{"type":"object","properties":{"id":{"type":"string"},"namespace":{"type":"string"}},"required":["id"]}]},"filter":{"oneOf":[{"type":"object","properties":{"prefix":{"type":"string"}}},{"type":"object","properties":{"glob":{"type":"string"}}}]},"options":{"allOf":[{"type":"object","properties":{"timeout_ms":{"type":"integer"}}},{"type":"object","properties":{"retries":{"type":"integer"}}}]},"items":{"type":"array","items":{"anyOf":[{"type":"string"},{"type":"integer"},{"type":"null"}]}}},"required":["target"],"additionalProperties":false}`,
			i,
		))
	}
	return schemas
}

func buildPerf10WH2MBChatRequest() []byte {
	var b bytes.Buffer
	b.Grow(2200 << 10)

	codeChunk := strings.Repeat(
		`func handleModelRequest(ctx context.Context, req *Request) (*Response, error) { return dispatch(ctx, req) }\n`,
		480,
	)

	b.WriteString(`{"model":"gpt-5","max_completion_tokens":8192,"temperature":0.2,"stream":true,"reasoning_effort":"high","tools":[`)
	toolSchemas := buildPerf10WH50MCPToolSchemasNestedAnyOf()
	for i, sc := range toolSchemas {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"function","function":{"name":"mcp_tool_%02d","description":"Run MCP tool %02d","parameters":%s}}`, i, i, sc)
	}
	b.WriteString(`],"messages":[{"role":"system","content":"You are a senior systems engineer assisting with Go backend code."},`)

	for i := range 80 {
		if i > 0 {
			b.WriteByte(',')
		}
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Inspect module %d:\n%s"}]}`, i, codeChunk)
		case 1:
			fmt.Fprintf(&b, `{"role":"assistant","reasoning_content":"Checking module %d dependencies.","content":"Let me inspect the file.","tool_calls":[{"id":"call_%d","type":"function","function":{"name":"mcp_tool_%02d","arguments":"{\"target\":\"pkg/mod_%d.go\"}"}}]}`,
				i, i, i%50, i)
		case 2:
			fmt.Fprintf(&b, `{"role":"tool","tool_call_id":"call_%d","content":[{"type":"text","text":"Result for module %d:\n%s"}]}`,
				i-1, i, codeChunk[:len(codeChunk)/2])
		default:
			fmt.Fprintf(&b, `{"role":"assistant","content":"Completed analysis of module %d:\n%s"}`, i, codeChunk[:len(codeChunk)/2])
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkPerf10WHGeminiCamel_2MB_CamelCaseWithCode(b *testing.B) {
	payload := buildPerf10WHGeminiPayload(false)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := GeminiCamel(payload)
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkPerf10WHGeminiCamel_2MB_OuterSnakeKeys(b *testing.B) {
	payload := buildPerf10WHGeminiPayload(true)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := GeminiCamel(payload)
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkPerf10WHGeminiOpenAPIToJSONSchema_40Tools(b *testing.B) {
	schemas := buildPerf10WH40ToolSchemas()
	var totalBytes int64
	for _, s := range schemas {
		totalBytes += int64(len(s))
	}
	b.SetBytes(totalBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for _, s := range schemas {
			out := geminiOpenAPIToJSONSchema(s)
			if len(out) == 0 {
				b.Fatal("empty schema")
			}
		}
	}
}

func BenchmarkPerf10WHObjectSchema_50MCPToolsNestedAnyOf(b *testing.B) {
	schemas := buildPerf10WH50MCPToolSchemasNestedAnyOf()
	var totalBytes int64
	for _, s := range schemas {
		totalBytes += int64(len(s))
	}
	b.SetBytes(totalBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		for _, s := range schemas {
			out := objectSchema(s)
			if len(out) == 0 {
				b.Fatal("empty schema")
			}
		}
	}
}

func BenchmarkPerf10WHTranslate_2MB_ChatToAnthropic(b *testing.B) {
	payload := buildPerf10WH2MBChatRequest()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		req, err := ParseRequest(wire.Chat, payload)
		if err != nil {
			b.Fatalf("ParseRequest: %v", err)
		}
		out, err := BuildRequest(wire.Anthropic, req, "claude-sonnet-4-5", "api.anthropic.com")
		if err != nil || len(out) == 0 {
			b.Fatalf("BuildRequest: len=%d err=%v", len(out), err)
		}
	}
}
