package copilot

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestLastRoleBoundaryMatrixParity(t *testing.T) {
	largeBody := buildBenchCopilotMessagesPayload(2<<20, false)
	largeTool := buildBenchCopilotMessagesPayload(2<<20, true)

	cases := []struct {
		name string
		body []byte
	}{
		{"empty_object", []byte(`{}`)},
		{"malformed_json", []byte(`{"messages":[{"role":"user"}`)},
		{"non_object", []byte(`[{"role":"user"}]`)},
		{"null_body", []byte(`null`)},
		{"messages_null", []byte(`{"messages":null}`)},
		{"messages_empty", []byte(`{"messages":[]}`)},
		{"messages_non_array", []byte(`{"messages":"bad"}`)},
		{"messages_bad_elem", []byte(`{"messages":[123,{"role":"user"}]}`)},
		{"messages_last_null", []byte(`{"messages":[{"role":"user"},null]}`)},
		{"messages_last_user", []byte(`{"messages":[{"role":"assistant","content":"hi"},{"role":"user","content":"next"}]}`)},
		{"messages_last_assistant", []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok"}]}`)},
		{"messages_tool_result_all", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","content":"a"},{"type":"tool_result","content":"b"}]}]}`)},
		{"messages_tool_result_mixed", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","content":"a"},{"type":"text","text":"follow up"}]}]}`)},
		{"messages_tool_result_empty_blocks", []byte(`{"messages":[{"role":"user","content":[]}]}`)},
		{"messages_tool_result_non_object_block", []byte(`{"messages":[{"role":"user","content":["str"]}]}`)},
		{"messages_tool_result_null_block", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result"},null]}]}`)},
		{"messages_escaped_key", []byte(`{"\u006dessages":[{"\u0072ole":"user"}]}`)},
		{"messages_escaped_role_val", []byte(`{"messages":[{"role":"\u0075ser"}]}`)},
		{"messages_case_folded_keys", []byte(`{"MESSAGES":[{"ROLE":"user","CONTENT":[{"TYPE":"tool_result"}]}]}`)},
		{"messages_duplicate_keys_last_wins", []byte(`{"messages":[{"role":"assistant"}],"messages":[{"role":"user"}]}`)},
		{"messages_duplicate_role_last_wins", []byte(`{"messages":[{"role":"assistant","role":"user"}]}`)},
		{"messages_duplicate_role_then_null", []byte(`{"messages":[{"role":"user","role":null}]}`)},
		{"messages_earlier_invalid_role_type", []byte(`{"messages":[{"role":123},{"role":"user"}]}`)},
		{"messages_earlier_duplicate_role_null", []byte(`{"messages":[{"role":"assistant","role":null},{"role":"user"}]}`)},
		{"messages_tool_result_duplicate_type_null", []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","type":null}]}]}`)},
		{"input_earlier_invalid_role_type", []byte(`{"input":[{"role":123},{"role":"user"}]}`)},
		{"input_duplicate_role_then_null", []byte(`{"input":[{"role":"user","role":null}]}`)},
		{"messages_unicode_content", []byte(`{"messages":[{"role":"user","content":"你好世界 🚀"}]}`)},
		{"messages_non_string_role", []byte(`{"messages":[{"role":123}]}`)},
		{"input_string", []byte(`{"input":"hello world"}`)},
		{"input_string_escaped", []byte(`{"\u0069nput":"hello"}`)},
		{"input_array_user", []byte(`{"input":[{"role":"assistant"},{"role":"user"}]}`)},
		{"input_array_empty", []byte(`{"input":[]}`)},
		{"input_array_null_last", []byte(`{"input":[{"role":"user"},null]}`)},
		{"input_array_bad_elem", []byte(`{"input":[123]}`)},
		{"input_null", []byte(`{"input":null}`)},
		{"input_number", []byte(`{"input":42}`)},
		{"input_case_folded", []byte(`{"INPUT":[{"ROLE":"user"}]}`)},
		{"messages_empty_falls_back_to_input", []byte(`{"messages":[],"input":"hello"}`)},
		{"large_2mb_user", largeBody},
		{"large_2mb_tool", largeTool},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := lastRole(tc.body)
			want := lastRoleSlow(tc.body)
			if got != want {
				t.Fatalf("lastRole = %q, want %q (slow parity)", got, want)
			}
			gotHdr := http.Header{}
			ApplyRequestHeaders(gotHdr, "tok", tc.body)
			wantInitiator := "agent"
			if want == "user" {
				wantInitiator = "user"
			}
			if gotHdr.Get("X-Initiator") != wantInitiator {
				t.Fatalf("X-Initiator = %q, want %q", gotHdr.Get("X-Initiator"), wantInitiator)
			}
		})
	}
}

func backfillSlowReference(line []byte) []byte {
	if !bytes.Contains(line, choicesBytes) {
		return line
	}
	body := bytes.TrimRight(line, "\r\n")
	ending := line[len(body):]
	data, ok := bytes.CutPrefix(body, []byte("data:"))
	if !ok {
		return line
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return line
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
		return line
	}
	if _, hasObj := obj["object"]; hasObj {
		return line
	}
	choicesRaw := bytes.TrimSpace(obj["choices"])
	if len(choicesRaw) == 0 || choicesRaw[0] != '[' {
		return line
	}
	out := make([]byte, 0, len(line)+len(`"object":"chat.completion.chunk",`))
	out = append(out, "data: "...)
	out = append(out, '{')
	out = append(out, `"object":"chat.completion.chunk",`...)
	out = append(out, trimmed[1:]...)
	out = append(out, ending...)
	return out
}

func TestBackfillChatSSEChunkObjectBoundaryMatrix(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{"missing_object_lf", "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n"},
		{"missing_object_crlf", "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\r\n"},
		{"missing_object_no_space", "data:{\"id\":\"1\",\"choices\":[]}\n"},
		{"present_object", "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[]}\n"},
		{"escaped_object_key_present", "data: {\"id\":\"1\",\"\\u006fbject\":\"chat.completion.chunk\",\"choices\":[]}\n"},
		{"escaped_choices_key", "data: {\"id\":\"1\",\"choices\":null,\"\\u0063hoices\":[]}\n"},
		{"duplicate_choices_last_array", "data: {\"id\":\"1\",\"choices\":null,\"choices\":[]}\n"},
		{"duplicate_choices_last_null", "data: {\"id\":\"1\",\"choices\":[],\"choices\":null}\n"},
		{"uppercase_object_not_same_key", "data: {\"id\":\"1\",\"OBJECT\":\"x\",\"choices\":[]}\n"},
		{"choices_not_array", "data: {\"id\":\"1\",\"choices\":{}}\n"},
		{"unicode_payload", "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"你好 🚀\"}}]}\n"},
		{"many_fields_gt16", "data: {\"a\":1,\"b\":2,\"c\":3,\"d\":4,\"e\":5,\"f\":6,\"g\":7,\"h\":8,\"i\":9,\"j\":10,\"k\":11,\"l\":12,\"m\":13,\"n\":14,\"o\":15,\"p\":16,\"q\":17,\"choices\":[]}\n"},
		{"malformed_json", "data: {\"id\":\"1\",\"choices\":[}\n"},
		{"comment_line_with_choices", ": \"choices\"\n"},
		{"done_marker", "data: [DONE]\n"},
		{"empty_line", "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.line)
			got := appendBackfilledChatSSELine(nil, in)
			want := backfillSlowReference(in)
			if !bytes.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

type chunkedReader struct {
	data      []byte
	chunkSize int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.chunkSize, len(r.data))
	copy(p[:n], r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

func TestChatObjectBackfillReaderArbitraryChunkSplitsAndLargeLine(t *testing.T) {
	bigText := strings.Repeat("abcdefghij", 10000)
	stream := strings.Join([]string{
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"` + bigText + `"}}]}`,
		``,
		`data: {"id":"c2","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"ok"}}]}`,
		``,
		"data: {\"id\":\"c3\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"crlf\"}}]}\r",
		``,
		`data: {"id":"malformed","choices":[`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	want, err := io.ReadAll(NewChatObjectBackfillReader(strings.NewReader(stream)))
	if err != nil {
		t.Fatalf("reference read: %v", err)
	}
	for _, chunk := range []int{1, 3, 7, 19, 64, 4096} {
		for _, readBuf := range []int{1, 13, 128, 32768} {
			if chunk == 1 && readBuf == 1 {
				continue
			}
			rd := NewChatObjectBackfillReader(&chunkedReader{data: []byte(stream), chunkSize: chunk})
			var out bytes.Buffer
			buf := make([]byte, readBuf)
			for {
				n, rerr := rd.Read(buf)
				if n > 0 {
					out.Write(buf[:n])
				}
				if rerr == io.EOF {
					break
				}
				if rerr != nil {
					t.Fatalf("chunk=%d readBuf=%d err=%v", chunk, readBuf, rerr)
				}
			}
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("chunk=%d readBuf=%d mismatch (got %d bytes, want %d bytes)", chunk, readBuf, out.Len(), len(want))
			}
		}
	}
}

func TestChatObjectBackfillReaderOversizedLineBoundedPassthroughAndRecovery(t *testing.T) {
	bigPayload := "data: {\"id\":\"huge\",\"choices\":[{\"delta\":{\"content\":\"" + strings.Repeat("Z", maxBackfillLineBytes+64*1024) + "\"}}]}"
	follow := "data: {\"id\":\"next\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"
	wantTail := "data: {\"object\":\"chat.completion.chunk\",\"id\":\"next\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"

	for _, tc := range []struct {
		name      string
		stream    string
		want      string
		chunkSize int
		readBuf   int
	}{
		{"lf_16kb_chunks", bigPayload + "\n" + follow, bigPayload + "\n" + wantTail, 16 << 10, 32 << 10},
		{"lf_2mb_single_read", bigPayload + "\n" + follow, bigPayload + "\n" + wantTail, 2 << 20, 2 << 20},
		{"crlf_16kb_chunks", bigPayload + "\r\n" + follow, bigPayload + "\r\n" + wantTail, 16 << 10, 32 << 10},
		{"crlf_2mb_single_read", bigPayload + "\r\n" + follow, bigPayload + "\r\n" + wantTail, 2 << 20, 2 << 20},
		{"eof_no_newline_16kb", bigPayload, bigPayload, 16 << 10, 32 << 10},
		{"eof_no_newline_2mb", bigPayload, bigPayload, 2 << 20, 2 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rd := NewChatObjectBackfillReader(&chunkedReader{data: []byte(tc.stream), chunkSize: tc.chunkSize})
			var out bytes.Buffer
			buf := make([]byte, tc.readBuf)
			for {
				n, err := rd.Read(buf)
				if n > 0 {
					out.Write(buf[:n])
				}
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
			}
			if !bytes.Equal(out.Bytes(), []byte(tc.want)) {
				t.Fatalf("mismatch: got len=%d want len=%d", out.Len(), len(tc.want))
			}
		})
	}
}
