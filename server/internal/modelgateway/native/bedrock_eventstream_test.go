package native

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type rawEventStreamHeader struct {
	name    string
	valType byte
	rawVal  []byte
}

func buildCustomEventStreamFrame(t *testing.T, hdrs []rawEventStreamHeader, payload []byte) []byte {
	t.Helper()
	var hdr bytes.Buffer
	for _, h := range hdrs {
		hdr.WriteByte(byte(len(h.name))) //nolint:gosec // test fixture header name < 255
		hdr.WriteString(h.name)
		hdr.WriteByte(h.valType)
		hdr.Write(h.rawVal)
	}
	return wrapEventStreamFrame(hdr.Bytes(), payload)
}

func wrapEventStreamFrame(hdrBytes, payload []byte) []byte {
	totalLen := uint32(12 + len(hdrBytes) + len(payload) + 4) //nolint:gosec // test fixture frame size
	var out bytes.Buffer
	out.Grow(int(totalLen))
	_ = binary.Write(&out, binary.BigEndian, totalLen)
	_ = binary.Write(&out, binary.BigEndian, uint32(len(hdrBytes))) //nolint:gosec // test fixture header size
	preludeCRC := crc32.ChecksumIEEE(out.Bytes()[:8])
	_ = binary.Write(&out, binary.BigEndian, preludeCRC)
	out.Write(hdrBytes)
	out.Write(payload)
	msgCRC := crc32.ChecksumIEEE(out.Bytes())
	_ = binary.Write(&out, binary.BigEndian, msgCRC)
	return out.Bytes()
}

func strHeaderVal(s string) []byte {
	b := make([]byte, 2+len(s))
	binary.BigEndian.PutUint16(b[:2], uint16(len(s))) //nolint:gosec // test fixture value < 65535
	copy(b[2:], s)
	return b
}

func TestScanEventStreamHeadersAllValueTypesAndBounds(t *testing.T) {
	allTypes := []rawEventStreamHeader{
		{name: "h_bool_t", valType: 0},
		{name: "h_bool_f", valType: 1},
		{name: "h_byte", valType: 2, rawVal: []byte{0x7f}},
		{name: "h_short", valType: 3, rawVal: []byte{0x12, 0x34}},
		{name: "h_int", valType: 4, rawVal: []byte{0x01, 0x02, 0x03, 0x04}},
		{name: "h_long", valType: 5, rawVal: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{name: "h_bytes", valType: 6, rawVal: strHeaderVal("raw\x00bytes")},
		{name: ":message-type", valType: 4, rawVal: []byte{0, 0, 0, 9}},
		{name: ":message-type", valType: 7, rawVal: strHeaderVal("event")},
		{name: "h_ts", valType: 8, rawVal: []byte{0, 0, 1, 2, 3, 4, 5, 6}},
		{name: "h_uuid", valType: 9, rawVal: make([]byte, 16)},
		{name: ":event-type", valType: 7, rawVal: strHeaderVal("firstEvent")},
		{name: ":event-type", valType: 7, rawVal: strHeaderVal("contentBlockDelta")},
		{name: ":exception-type", valType: 7, rawVal: strHeaderVal("throttlingException")},
	}
	frame := buildCustomEventStreamFrame(t, allTypes, []byte(`{"contentBlockIndex":0,"delta":{"text":"ok"}}`))
	r := newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(frame)), "test-model")
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close error: %v", err)
	}
	if !strings.Contains(string(got), `"content":"ok"`) {
		t.Fatalf("expected parsed contentBlockDelta after skipping all header types, got: %s", got)
	}

	hdrBytes := frame[12 : 12+int(binary.BigEndian.Uint32(frame[4:8]))]
	scanned := scanEventStreamHeaders(hdrBytes)
	if string(scanned.messageType) != "event" || string(scanned.eventType) != "contentBlockDelta" || string(scanned.exceptionType) != "throttlingException" {
		t.Fatalf("unexpected headers: msg=%q ev=%q exc=%q", scanned.messageType, scanned.eventType, scanned.exceptionType)
	}

	truncatedCases := [][]byte{
		{5, 'a', 'b'},
		{1, 'a', 2},
		{1, 'a', 3, 0},
		{1, 'a', 4, 0, 1, 2},
		{1, 'a', 5, 0, 1, 2, 3, 4, 5, 6},
		{1, 'a', 6, 0},
		{1, 'a', 6, 0, 5, 'a', 'b'},
		{1, 'a', 7, 0},
		{1, 'a', 7, 0, 5, 'a', 'b'},
		{1, 'a', 8, 0, 1, 2},
		{1, 'a', 9, 0, 1, 2, 3, 4, 5, 6, 7},
		{1, 'a', 10, 0, 1},
	}
	for i, tc := range truncatedCases {
		_ = scanEventStreamHeaders(tc)
		f := wrapEventStreamFrame(tc, nil)
		rd := newBedrockEventStreamSSEReader(io.NopCloser(bytes.NewReader(f)))
		out, err := io.ReadAll(rd)
		_ = rd.Close()
		if err != nil || len(out) != 0 {
			t.Fatalf("truncated header case %d: out=%q err=%v", i, out, err)
		}
	}
}

func TestEventStreamFramingErrorsAndBoundaries(t *testing.T) {
	validFrame := buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`))

	makeBadPreludeLen := func(totalLen, headersLen uint32) []byte {
		var p [16]byte
		binary.BigEndian.PutUint32(p[0:4], totalLen)
		binary.BigEndian.PutUint32(p[4:8], headersLen)
		binary.BigEndian.PutUint32(p[8:12], crc32.ChecksumIEEE(p[0:8]))
		return p[:]
	}

	badPreludeCRC := append([]byte(nil), validFrame...)
	badPreludeCRC[11] ^= 0x01

	badMsgCRC := append([]byte(nil), validFrame...)
	badMsgCRC[len(badMsgCRC)-1] ^= 0x80

	largeBadCRC := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"`+strings.Repeat("a", 70<<10)+`"}}`))
	largeBadCRC[len(largeBadCRC)-1] ^= 0x40

	cases := []struct {
		name    string
		data    []byte
		wantSub string
		wantErr error
	}{
		{"totalLen_zero", makeBadPreludeLen(0, 0), "frame length", nil},
		{"totalLen_under_min", makeBadPreludeLen(15, 0), "frame length", nil},
		{"totalLen_over_16MiB", makeBadPreludeLen((16<<20)+1, 0), "frame length", nil},
		{"headersLen_exceeds_body", makeBadPreludeLen(20, 5), "frame length", nil},
		{"bad_prelude_crc", badPreludeCRC, "prelude crc mismatch", nil},
		{"bad_message_crc", badMsgCRC, "message crc mismatch", nil},
		{"bad_large_message_crc", largeBadCRC, "message crc mismatch", nil},
		{"truncated_prelude_1b", validFrame[:1], "", io.ErrUnexpectedEOF},
		{"truncated_prelude_11b", validFrame[:11], "", io.ErrUnexpectedEOF},
		{"truncated_after_prelude_12b", validFrame[:12], "", io.ErrUnexpectedEOF},
		{"truncated_mid_body", validFrame[:len(validFrame)-5], "", io.ErrUnexpectedEOF},
		{"truncated_missing_crc_byte", validFrame[:len(validFrame)-1], "", io.ErrUnexpectedEOF},
		{"truncated_large_frame", largeBadCRC[:5000], "", io.ErrUnexpectedEOF},
	}

	for _, tc := range cases {
		for _, mode := range []string{"whole", "split_7b"} {
			t.Run("converse/"+tc.name+"/"+mode, func(t *testing.T) {
				var src io.ReadCloser
				if mode == "whole" {
					src = io.NopCloser(bytes.NewReader(tc.data))
				} else {
					src = io.NopCloser(&esChunkedReader{data: tc.data, chunk: 7})
				}
				r := newBedrockConverseSSEReader(src, "amazon.nova-pro-v1:0")
				_, err := io.ReadAll(r)
				_ = r.Close()
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v, want %v", err, tc.wantErr)
				}
				if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("err=%q, want substring %q", err.Error(), tc.wantSub)
				}
			})
			t.Run("anthropic/"+tc.name+"/"+mode, func(t *testing.T) {
				var src io.ReadCloser
				if mode == "whole" {
					src = io.NopCloser(bytes.NewReader(tc.data))
				} else {
					src = io.NopCloser(&esChunkedReader{data: tc.data, chunk: 7})
				}
				r := newBedrockEventStreamSSEReader(src)
				_, err := io.ReadAll(r)
				_ = r.Close()
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v, want %v", err, tc.wantErr)
				}
				if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("err=%q, want substring %q", err.Error(), tc.wantSub)
				}
			})
		}
	}

	minFrame := wrapEventStreamFrame(nil, nil)
	r := newBedrockEventStreamSSEReader(io.NopCloser(bytes.NewReader(minFrame)))
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || len(got) != 0 {
		t.Fatalf("minimum 16-byte valid frame: got=%q err=%v", got, err)
	}
}

type esChunkedReader struct {
	data  []byte
	pos   int
	chunk int
}

func (r *esChunkedReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := min(len(p), r.chunk, len(r.data)-r.pos)
	copy(p, r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

type dataWithErrReader struct {
	data []byte
	err  error
	done bool
}

func (r *dataWithErrReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		r.done = true
		return n, r.err
	}
	return n, nil
}

func (r *dataWithErrReader) Close() error { return nil }

type emptySpinReader struct{}

func (emptySpinReader) Read([]byte) (int, error) { return 0, nil }
func (emptySpinReader) Close() error             { return nil }

func TestEventStreamReaderEdgeUpstreamContracts(t *testing.T) {
	t.Run("data_and_eof_same_read_small_and_large", func(t *testing.T) {
		for _, textLen := range []int{16, 12 << 10, 72 << 10} {
			text := strings.Repeat("z", textLen)
			frame := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"`+text+`"}}`))
			r := newBedrockConverseSSEReader(&dataWithErrReader{data: frame, err: io.EOF}, "nova")
			out, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil {
				t.Fatalf("textLen=%d: unexpected err=%v", textLen, err)
			}
			if !strings.Contains(string(out), text) || !strings.Contains(string(out), "data: [DONE]\n\n") {
				t.Fatalf("textLen=%d: missing payload or DONE", textLen)
			}
		}
	})

	t.Run("data_and_custom_err_same_read", func(t *testing.T) {
		sentinel := errors.New("upstream reset")
		frame := buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`))
		r := newBedrockConverseSSEReader(&dataWithErrReader{data: frame, err: sentinel}, "nova")
		var buf [4096]byte
		n, err := r.Read(buf[:])
		if err != nil || !strings.Contains(string(buf[:n]), `"role":"assistant"`) {
			t.Fatalf("expected first frame before error: n=%d err=%v out=%q", n, err, buf[:n])
		}
		_, err = r.Read(buf[:])
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected sentinel error on second read, got %v", err)
		}
		_, err2 := r.Read(buf[:])
		if !errors.Is(err2, sentinel) {
			t.Fatalf("expected sticky sentinel error, got %v", err2)
		}
		_ = r.Close()
	})

	t.Run("empty_spin_reader_returns_ErrNoProgress", func(t *testing.T) {
		r := newBedrockConverseSSEReader(emptySpinReader{}, "nova")
		_, err := io.ReadAll(r)
		_ = r.Close()
		if !errors.Is(err, io.ErrNoProgress) {
			t.Fatalf("expected io.ErrNoProgress, got %v", err)
		}
	})

	t.Run("empty_stream_eof_semantics", func(t *testing.T) {
		rc := newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(nil)), "nova")
		out, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("empty converse stream err: %v", err)
		}
		if !strings.Contains(string(out), `"finish_reason":"stop"`) || !strings.HasSuffix(string(out), "data: [DONE]\n\n") {
			t.Fatalf("unexpected empty converse output: %q", out)
		}

		ra := newBedrockEventStreamSSEReader(io.NopCloser(bytes.NewReader(nil)))
		outA, err := io.ReadAll(ra)
		_ = ra.Close()
		if err != nil || len(outA) != 0 {
			t.Fatalf("empty anthropic stream: out=%q err=%v", outA, err)
		}
	})
}

func referenceBedrockConverseSSE(t *testing.T, frames [][]byte, modelID string) string {
	t.Helper()
	var out strings.Builder
	finishReason := "stop"
	nextToolIdx := 0
	blockToToolIdx := map[int]int{}
	sentFinal := false

	writeChunk := func(delta map[string]any, finish *string, usage map[string]any) {
		choice := map[string]any{
			"index":         0,
			"delta":         delta,
			"finish_reason": finish,
		}
		chunk := map[string]any{
			"id":      "chatcmpl-bedrock-converse",
			"object":  "chat.completion.chunk",
			"model":   modelID,
			"choices": []map[string]any{choice},
		}
		if usage != nil {
			chunk["usage"] = usage
		}
		b, err := json.Marshal(chunk)
		if err != nil {
			t.Fatalf("reference marshal failed: %v", err)
		}
		out.WriteString("data: ")
		out.Write(b)
		out.WriteString("\n\n")
	}

	for _, f := range frames {
		hdrLen := int(binary.BigEndian.Uint32(f[4:8]))
		hdrs := scanEventStreamHeaders(f[12 : 12+hdrLen])
		payload := f[12+hdrLen : len(f)-4]
		msgType := string(hdrs.messageType)
		if msgType == "exception" || msgType == "error" {
			out.WriteString("data: {\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n")
			return out.String()
		}
		if msgType != "event" {
			continue
		}
		switch string(hdrs.eventType) {
		case "messageStart":
			writeChunk(map[string]any{"role": "assistant"}, nil, nil)
		case "contentBlockStart":
			var ev struct {
				ContentBlockIndex int `json:"contentBlockIndex"`
				Start             struct {
					ToolUse *struct {
						ToolUseID string `json:"toolUseId"`
						Name      string `json:"name"`
					} `json:"toolUse"`
				} `json:"start"`
			}
			if json.Unmarshal(payload, &ev) == nil && ev.Start.ToolUse != nil {
				tIdx := nextToolIdx
				nextToolIdx++
				blockToToolIdx[ev.ContentBlockIndex] = tIdx
				writeChunk(map[string]any{
					"tool_calls": []map[string]any{{
						"index": tIdx,
						"id":    ev.Start.ToolUse.ToolUseID,
						"type":  "function",
						"function": map[string]any{
							"name":      ev.Start.ToolUse.Name,
							"arguments": "",
						},
					}},
				}, nil, nil)
			}
		case "contentBlockDelta":
			var ev struct {
				ContentBlockIndex int `json:"contentBlockIndex"`
				Delta             struct {
					Text             string `json:"text"`
					ReasoningContent *struct {
						Text string `json:"text"`
					} `json:"reasoningContent"`
					ToolUse *struct {
						Input string `json:"input"`
					} `json:"toolUse"`
				} `json:"delta"`
			}
			if json.Unmarshal(payload, &ev) != nil {
				continue
			}
			if ev.Delta.Text != "" {
				writeChunk(map[string]any{"content": ev.Delta.Text}, nil, nil)
			}
			if ev.Delta.ReasoningContent != nil && ev.Delta.ReasoningContent.Text != "" {
				writeChunk(map[string]any{"reasoning_content": ev.Delta.ReasoningContent.Text}, nil, nil)
			}
			if ev.Delta.ToolUse != nil && ev.Delta.ToolUse.Input != "" {
				tIdx := blockToToolIdx[ev.ContentBlockIndex]
				writeChunk(map[string]any{
					"tool_calls": []map[string]any{{
						"index": tIdx,
						"function": map[string]any{
							"arguments": ev.Delta.ToolUse.Input,
						},
					}},
				}, nil, nil)
			}
		case "messageStop":
			var ev struct {
				StopReason string `json:"stopReason"`
			}
			if json.Unmarshal(payload, &ev) == nil && ev.StopReason != "" {
				finishReason = mapConverseStopReason(ev.StopReason)
			}
		case "metadata":
			var ev struct {
				Usage struct {
					InputTokens          int64 `json:"inputTokens"`
					OutputTokens         int64 `json:"outputTokens"`
					CacheReadInputTokens int64 `json:"cacheReadInputTokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(payload, &ev) == nil {
				promptTokens := ev.Usage.InputTokens + ev.Usage.CacheReadInputTokens
				usage := map[string]any{
					"prompt_tokens":     promptTokens,
					"completion_tokens": ev.Usage.OutputTokens,
					"total_tokens":      promptTokens + ev.Usage.OutputTokens,
				}
				if ev.Usage.CacheReadInputTokens > 0 {
					usage["prompt_tokens_details"] = map[string]any{
						"cached_tokens": ev.Usage.CacheReadInputTokens,
					}
				}
				fr := finishReason
				writeChunk(map[string]any{}, &fr, usage)
				sentFinal = true
			}
		}
	}
	if !sentFinal {
		fr := finishReason
		writeChunk(map[string]any{}, &fr, nil)
	}
	out.WriteString("data: [DONE]\n\n")
	return out.String()
}

func assertSSEBlocksSemanticEqual(t *testing.T, got, want string) {
	t.Helper()
	gotBlocks := strings.Split(strings.TrimSuffix(got, "\n\n"), "\n\n")
	wantBlocks := strings.Split(strings.TrimSuffix(want, "\n\n"), "\n\n")
	if got == "" {
		gotBlocks = nil
	}
	if want == "" {
		wantBlocks = nil
	}
	if len(gotBlocks) != len(wantBlocks) {
		t.Fatalf("SSE event count mismatch: got %d, want %d\ngot:\n%s\nwant:\n%s", len(gotBlocks), len(wantBlocks), got, want)
	}
	for i := range gotBlocks {
		if gotBlocks[i] == wantBlocks[i] {
			continue
		}
		if strings.HasPrefix(gotBlocks[i], "data: {") && strings.HasPrefix(wantBlocks[i], "data: {") {
			var gObj, wObj any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(gotBlocks[i], "data: ")), &gObj); err != nil {
				t.Fatalf("block %d invalid got JSON %q: %v", i, gotBlocks[i], err)
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(wantBlocks[i], "data: ")), &wObj); err != nil {
				t.Fatalf("block %d invalid want JSON %q: %v", i, wantBlocks[i], err)
			}
			if !reflect.DeepEqual(gObj, wObj) {
				t.Fatalf("block %d semantic mismatch:\n got:  %s\n want: %s", i, gotBlocks[i], wantBlocks[i])
			}
			continue
		}
		t.Fatalf("block %d mismatch:\n got:  %q\n want: %q", i, gotBlocks[i], wantBlocks[i])
	}
}

func TestBedrockConverseSSEParityBoundaryMatrix(t *testing.T) {
	frames := [][]byte{
		buildEventStreamFrame(t, "keepalive", "ping", []byte(`{}`)),
		buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`)),
		buildEventStreamFrame(t, "event", "contentBlockStart", []byte(`{"contentBlockIndex":0,"start":{}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"step 1"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"reasoningContent":{"redactedContent":"opaque"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"reasoningContent":null}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"hello \"world\"\nline2\t<tag>&🚀"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"escaped \u0041 \uD83D\uDE80 \uD800 \\u0042"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":""}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":null}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":null}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"a\/b"},"p":"padding"}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"ContentBlockIndex":0,"Delta":{"TEXT":"case-folded"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"\u0064elta":{"\u0074ext":"escaped-keys"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"delta":{"text":"first"},"delta":{"reasoningContent":{"text":"merged"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"delta":{"text":"dup1","text":"dup2"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"delta":{"text":"gt8-fields"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"valid","toolUse":{"input":123}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":"0","delta":{"text":"bad-idx-str"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":1.5,"delta":{"text":"bad-idx-float"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":99999999999999999999999,"delta":{"text":"bad-idx-overflow"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":-0,"delta":{"text":"neg-zero"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":-1,"delta":{"text":"neg-one"}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`null`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`[]`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{broken`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"delta":{"text":"trailing"}} garbage`)),
		buildEventStreamFrame(t, "event", "contentBlockStop", []byte(`{"contentBlockIndex":0}`)),
		buildEventStreamFrame(t, "event", "contentBlockStart", []byte(`{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"call_a","name":"read_file"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":2,"delta":{"toolUse":{"input":"{\"path\":\"a.go\"}"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockStart", []byte(`{"contentBlockIndex":5,"start":{"toolUse":{"toolUseId":"call_b","name":"grep"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":5,"delta":{"text":"combo-t","reasoningContent":{"text":"combo-r"},"toolUse":{"input":"{\"q\":\"x\"}"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":99,"delta":{"toolUse":{"input":"{\"unmapped\":true}"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"`+strings.Repeat("L", 70<<10)+`"}}`)),
		buildEventStreamFrame(t, "event", "messageStop", []byte(`{"stopReason":"tool_use"}`)),
		buildEventStreamFrame(t, "event", "metadata", []byte(`{"usage":{"inputTokens":100,"outputTokens":42,"cacheReadInputTokens":15}}`)),
	}
	var flat bytes.Buffer
	for _, f := range frames {
		flat.Write(f)
	}
	modelID := `amazon.nova-"pro"/v1:0&<x>`
	want := referenceBedrockConverseSSE(t, frames, modelID)

	var baselineOut string
	for _, bufSize := range []int{1, 7, 64, 256, 32 << 10} {
		r := newBedrockConverseSSEReader(io.NopCloser(&esChunkedReader{data: flat.Bytes(), chunk: 13}), modelID)
		var out bytes.Buffer
		buf := make([]byte, bufSize)
		for i := 0; ; i++ {
			if i%5 == 0 {
				n0, err0 := r.Read(nil)
				if errors.Is(err0, io.EOF) {
					break
				}
				if n0 != 0 || err0 != nil {
					t.Fatalf("bufSize=%d zero-len Read: n=%d err=%v", bufSize, n0, err0)
				}
			}
			n, err := r.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("bufSize=%d read failed: %v", bufSize, err)
			}
		}
		_ = r.Close()
		assertSSEBlocksSemanticEqual(t, out.String(), want)
		if baselineOut == "" {
			baselineOut = out.String()
		} else if out.String() != baselineOut {
			t.Fatalf("bufSize=%d output differed from bufSize=1", bufSize)
		}
	}

	t.Run("stop_reasons_without_metadata_and_without_cache", func(t *testing.T) {
		for _, tc := range []struct {
			reason string
			want   string
		}{
			{"end_turn", "stop"},
			{"tool_use", "tool_calls"},
			{"max_tokens", "length"},
			{"content_filtered", "content_filter"},
			{"guardrail_intervened", "content_filter"},
			{"other", "stop"},
		} {
			fs := [][]byte{
				buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`)),
				buildEventStreamFrame(t, "event", "messageStop", []byte(`{"stopReason":"`+tc.reason+`"}`)),
			}
			var b bytes.Buffer
			for _, f := range fs {
				b.Write(f)
			}
			r := newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(b.Bytes())), "nova")
			got, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil {
				t.Fatalf("reason=%s err=%v", tc.reason, err)
			}
			wantNoMeta := referenceBedrockConverseSSE(t, fs, "nova")
			if string(got) != wantNoMeta {
				t.Fatalf("reason=%s byte mismatch:\ngot:  %s\nwant: %s", tc.reason, got, wantNoMeta)
			}
			if !strings.Contains(string(got), `"finish_reason":"`+tc.want+`"`) {
				t.Fatalf("reason=%s missing finish_reason=%s in %s", tc.reason, tc.want, got)
			}
		}

		noCacheFrames := [][]byte{
			buildEventStreamFrame(t, "event", "metadata", []byte(`{"usage":{"inputTokens":12,"outputTokens":4,"cacheReadInputTokens":0}}`)),
		}
		r := newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(noCacheFrames[0])), "nova")
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatalf("no-cache metadata err: %v", err)
		}
		wantNoCache := referenceBedrockConverseSSE(t, noCacheFrames, "nova")
		if string(got) != wantNoCache {
			t.Fatalf("no-cache byte mismatch:\ngot:  %s\nwant: %s", got, wantNoCache)
		}
		if strings.Contains(string(got), "prompt_tokens_details") {
			t.Fatalf("unexpected prompt_tokens_details when cacheReadInputTokens==0: %s", got)
		}
	})
}

func TestBedrockAnthropicEventStreamParityBoundaryMatrix(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	largeAnthropicPayload := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("B", 70<<10) + `"}}`
	slashPayload := `{"type":"content_block_delta","delta":{"text":"a/b/c???"}}`
	slashB64Escaped := strings.ReplaceAll(b64(slashPayload), "/", `\/`)

	frames := [][]byte{
		buildEventStreamFrame(t, "keepalive", "chunk", []byte(`{"bytes":"`+b64(`{"type":"ignored"}`)+`"}`)),
		buildEventStreamFrame(t, "event", "not_chunk", []byte(`{"bytes":"`+b64(`{"type":"ignored"}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"type":"message_start","message":{"id":"m1"}}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+slashB64Escaped+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"\u0062ytes":"`+b64(`{"type":"ping"}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"type":"dup_first"}`)+`","bytes":null}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"bytes":"`+b64(`{"type":"gt8_outer"}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`  {"type":"esc\u005ftype","v":1}  `)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"f1":1,"f2":2,"f3":3,"f4":4,"f5":5,"f6":6,"f7":7,"f8":8,"f9":9,"type":"gt8_inner"}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"no_type":true}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"type":123}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`{"type":null}`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(`not-json-at-all`)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64(largeAnthropicPayload)+`"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":""}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":null}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":123}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"!!!not-base64!!!"}`)),
		buildEventStreamFrame(t, "event", "chunk", []byte(`{broken`)),
	}

	var flat bytes.Buffer
	var want strings.Builder
	for _, f := range frames {
		flat.Write(f)
		hdrLen := int(binary.BigEndian.Uint32(f[4:8]))
		hdrs := scanEventStreamHeaders(f[12 : 12+hdrLen])
		payload := f[12+hdrLen : len(f)-4]
		if string(hdrs.messageType) != "event" || string(hdrs.eventType) != "chunk" {
			continue
		}
		var chunk struct {
			Bytes string `json:"bytes"`
		}
		if json.Unmarshal(payload, &chunk) != nil || chunk.Bytes == "" {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(chunk.Bytes)
		if err != nil || len(decoded) == 0 {
			continue
		}
		var ev struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(decoded, &ev)
		if ev.Type != "" {
			want.WriteString("event: ")
			want.WriteString(ev.Type)
			want.WriteString("\ndata: ")
			want.Write(bytes.TrimSpace(decoded))
			want.WriteString("\n\n")
		} else {
			want.WriteString("data: ")
			want.Write(bytes.TrimSpace(decoded))
			want.WriteString("\n\n")
		}
	}

	for _, bufSize := range []int{1, 17, 64, 4096} {
		r := newBedrockEventStreamSSEReader(io.NopCloser(&esChunkedReader{data: flat.Bytes(), chunk: 19}))
		var out bytes.Buffer
		buf := make([]byte, bufSize)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("bufSize=%d err=%v", bufSize, err)
			}
		}
		_ = r.Close()
		if out.String() != want.String() {
			t.Fatalf("bufSize=%d byte mismatch:\ngot:  %q\nwant: %q", bufSize, out.String(), want.String())
		}
	}
}

type trackedEventStreamSource struct {
	frames     [][]byte
	idx        int
	off        int
	framesRead atomic.Int64
	closeCalls atomic.Int32
	closeErr   error
}

func (s *trackedEventStreamSource) Read(p []byte) (int, error) {
	if s.idx >= len(s.frames) {
		return 0, io.EOF
	}
	if s.off == 0 {
		s.framesRead.Add(1)
	}
	cur := s.frames[s.idx]
	n := copy(p, cur[s.off:])
	s.off += n
	if s.off >= len(cur) {
		s.idx++
		s.off = 0
	}
	return n, nil
}

func (s *trackedEventStreamSource) Close() error {
	s.closeCalls.Add(1)
	return s.closeErr
}

func TestBedrockExceptionAndErrorEventsStopImmediatelyWithoutLeak(t *testing.T) {
	secretErrPayload := []byte(`{"message":"secret sk-ant-should-never-echo internal trace"}`)
	tailFrame := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"should-never-be-read"}}`))

	for _, msgType := range []string{"exception", "error"} {
		excFrame := buildCustomEventStreamFrame(t, []rawEventStreamHeader{
			{name: ":message-type", valType: 7, rawVal: strHeaderVal(msgType)},
			{name: ":exception-type", valType: 7, rawVal: strHeaderVal("throttlingException")},
		}, secretErrPayload)

		t.Run("converse/"+msgType, func(t *testing.T) {
			src := &trackedEventStreamSource{frames: [][]byte{excFrame, tailFrame, tailFrame}}
			r := newBedrockConverseSSEReader(src, "nova")
			var out bytes.Buffer
			buf := make([]byte, 16)
			for {
				n, err := r.Read(buf)
				if n > 0 {
					out.Write(buf[:n])
				}
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("unexpected err=%v", err)
				}
			}
			_ = r.Close()
			want := "data: {\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n"
			if out.String() != want {
				t.Fatalf("got %q, want %q", out.String(), want)
			}
			if strings.Contains(out.String(), "sk-ant-") || strings.Contains(out.String(), "[DONE]") {
				t.Fatalf("leaked secret or emitted DONE on %s: %q", msgType, out.String())
			}
			if src.framesRead.Load() != 1 {
				t.Fatalf("expected exactly 1 frame read before stopping, got %d", src.framesRead.Load())
			}
			if src.closeCalls.Load() != 1 {
				t.Fatalf("expected src.Close called once, got %d", src.closeCalls.Load())
			}
		})

		t.Run("anthropic/"+msgType, func(t *testing.T) {
			src := &trackedEventStreamSource{frames: [][]byte{excFrame, tailFrame, tailFrame}}
			r := newBedrockEventStreamSSEReader(src)
			var out bytes.Buffer
			buf := make([]byte, 16)
			for {
				n, err := r.Read(buf)
				if n > 0 {
					out.Write(buf[:n])
				}
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("unexpected err=%v", err)
				}
			}
			_ = r.Close()
			want := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n"
			if out.String() != want {
				t.Fatalf("got %q, want %q", out.String(), want)
			}
			if strings.Contains(out.String(), "sk-ant-") {
				t.Fatalf("leaked secret on %s: %q", msgType, out.String())
			}
			if src.framesRead.Load() != 1 {
				t.Fatalf("expected exactly 1 frame read before stopping, got %d", src.framesRead.Load())
			}
			if src.closeCalls.Load() != 1 {
				t.Fatalf("expected src.Close called once, got %d", src.closeCalls.Load())
			}
		})
	}
}

func TestBedrockDroppedAfter1ChunkZeroExtraFramesZeroGoroutines(t *testing.T) {
	converseFrames, _ := buildBenchBedrockConverseFrames(5000)
	anthropicFrames, _ := buildBenchBedrockAnthropicFrames(5000)
	closeErr := errors.New("upstream close failure")

	check := func(t *testing.T, name string, frames [][]byte, mk func(io.ReadCloser) io.ReadCloser) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			beforeG := runtime.NumGoroutine()
			src := &trackedEventStreamSource{frames: frames, closeErr: closeErr}
			r := mk(src)
			var buf [64]byte
			n, err := r.Read(buf[:])
			if err != nil || n == 0 {
				t.Fatalf("first read failed: n=%d err=%v", n, err)
			}
			if err := r.Close(); !errors.Is(err, closeErr) {
				t.Fatalf("first Close err=%v, want %v", err, closeErr)
			}
			if err := r.Close(); err != nil {
				t.Fatalf("second Close must be idempotent nil, got %v", err)
			}
			if _, err := r.Read(buf[:]); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("Read after Close err=%v, want io.ErrClosedPipe", err)
			}
			if src.framesRead.Load() != 1 {
				t.Fatalf("expected strictly 1 frame read from upstream, got %d", src.framesRead.Load())
			}
			if src.closeCalls.Load() != 1 {
				t.Fatalf("expected src.Close called strictly once, got %d", src.closeCalls.Load())
			}
			afterG := runtime.NumGoroutine()
			if afterG > beforeG+1 {
				t.Fatalf("unexpected goroutine growth: before=%d after=%d", beforeG, afterG)
			}
		})
	}

	check(t, "converse", converseFrames, func(src io.ReadCloser) io.ReadCloser {
		return newBedrockConverseSSEReader(src, "amazon.nova-pro-v1:0")
	})
	check(t, "anthropic", anthropicFrames, newBedrockEventStreamSSEReader)
}

type twoPhaseBlockingReadCloser struct {
	started      chan struct{}
	closeEntered chan struct{}
	releaseRead  chan struct{}
	writeBytes   []byte
	closePanic   any
	once         sync.Once
}

func (b *twoPhaseBlockingReadCloser) Read(p []byte) (int, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.releaseRead
	if len(b.writeBytes) > 0 {
		n := copy(p, b.writeBytes)
		return n, nil
	}
	return 0, io.ErrClosedPipe
}

func (b *twoPhaseBlockingReadCloser) Close() error {
	b.once.Do(func() {
		if b.closeEntered != nil {
			close(b.closeEntered)
		}
	})
	if b.closePanic != nil {
		panic(b.closePanic)
	}
	return nil
}

func frameReaderOf(r io.ReadCloser) *eventStreamFrameReader {
	switch v := r.(type) {
	case *bedrockConverseSSEReader:
		return &v.eventStreamFrameReader
	case *bedrockEventStreamSSEReader:
		return &v.eventStreamFrameReader
	default:
		panic("unexpected reader type")
	}
}

func captureFrameReaderBuffers(fr *eventStreamFrameReader) [][]byte {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	var bufs [][]byte
	addPtr := func(p *[]byte) {
		if p != nil && cap(*p) > 0 {
			bufs = append(bufs, (*p)[:cap(*p)])
		}
	}
	addPtr(fr.rbufPtr)
	addPtr(fr.frameBufPtr)
	addPtr(fr.outBufPtr)
	addPtr(fr.decodeBufPtr)
	addPtr(fr.scratchBufPtr)
	if cap(fr.largeFrame) > 0 {
		bufs = append(bufs, fr.largeFrame[:cap(fr.largeFrame)])
	}
	if cap(fr.largeScratch) > 0 {
		bufs = append(bufs, fr.largeScratch[:cap(fr.largeScratch)])
	}
	return bufs
}

func assertAllZero(t *testing.T, label string, b []byte) {
	t.Helper()
	for i, v := range b {
		if v != 0 {
			t.Fatalf("%s[%d] = 0x%02x, want 0x00 (buffer not zeroed)", label, i, v)
		}
	}
}

func assertFrameReaderReleased(t *testing.T, fr *eventStreamFrameReader) {
	t.Helper()
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.rbufPtr != nil || fr.frameBufPtr != nil || fr.largeFrame != nil ||
		fr.outBufPtr != nil || fr.decodeBufPtr != nil || fr.scratchBufPtr != nil ||
		fr.largeScratch != nil {
		t.Fatalf("expected all buffers nil after release: rbuf=%v frame=%v largeFrame=%v out=%v decode=%v scratch=%v largeScratch=%v",
			fr.rbufPtr != nil, fr.frameBufPtr != nil, fr.largeFrame != nil,
			fr.outBufPtr != nil, fr.decodeBufPtr != nil, fr.scratchBufPtr != nil, fr.largeScratch != nil)
	}
	if fr.prelude != ([12]byte{}) {
		t.Fatalf("expected prelude zeroed, got %x", fr.prelude)
	}
}

func TestBedrockConcurrentCloseDuringBlockedReadRaceFree(t *testing.T) {
	for _, tc := range []struct {
		name string
		mk   func(io.ReadCloser) io.ReadCloser
	}{
		{"converse", func(src io.ReadCloser) io.ReadCloser { return newBedrockConverseSSEReader(src, "nova") }},
		{"anthropic", newBedrockEventStreamSSEReader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 10 {
				src := &twoPhaseBlockingReadCloser{
					started:      make(chan struct{}, 1),
					closeEntered: make(chan struct{}),
					releaseRead:  make(chan struct{}),
					writeBytes:   []byte("SENSITIVE_IN_FLIGHT_BYTES_WRITTEN_AFTER_CLOSE"),
				}
				r := tc.mk(src)
				fr := frameReaderOf(r)

				readDone := make(chan error, 1)
				go func() {
					var buf [128]byte
					_, err := r.Read(buf[:])
					readDone <- err
				}()

				select {
				case <-src.started:
				case <-time.After(2 * time.Second):
					t.Fatal("Read never entered src.Read")
				}

				closeDone := make(chan error, 1)
				go func() {
					closeDone <- r.Close()
				}()

				select {
				case err := <-closeDone:
					if err != nil {
						t.Fatalf("concurrent Close err=%v", err)
					}
				case <-time.After(2 * time.Second):
					close(src.releaseRead)
					t.Fatal("Close blocked waiting on active src.Read")
				}

				close(src.releaseRead)

				select {
				case err := <-readDone:
					if !errors.Is(err, io.ErrClosedPipe) {
						t.Fatalf("expected io.ErrClosedPipe from unblocked Read, got %v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("Read deadlocked after release")
				}

				assertFrameReaderReleased(t, fr)
				if err := r.Close(); err != nil {
					t.Fatalf("second Close err=%v", err)
				}
			}
		})
	}
}

func TestBedrockCloseHandoffWindowDeterministicAndStress(t *testing.T) {
	converseFrame1 := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"SECRET_CONVERSE_TOKEN_1"}}`))
	converseFrame2 := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"SECRET_CONVERSE_TOKEN_2"}}`))
	b64Esc := strings.ReplaceAll(base64.StdEncoding.EncodeToString([]byte(`{"type":"content_block_delta","delta":{"text":"SECRET_ANTHROPIC_a/b"}}`)), "/", `\/`)
	anthropicFrame1 := buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64Esc+`"}`))
	anthropicFrame2 := buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64Esc+`"}`))

	for _, tc := range []struct {
		name   string
		frames [][]byte
		mk     func(io.ReadCloser) io.ReadCloser
	}{
		{"converse", [][]byte{converseFrame1, converseFrame2}, func(src io.ReadCloser) io.ReadCloser { return newBedrockConverseSSEReader(src, "nova") }},
		{"anthropic", [][]byte{anthropicFrame1, anthropicFrame2}, newBedrockEventStreamSSEReader},
	} {
		t.Run(tc.name+"/deterministic_post_endRead_pre_muUnlock_window", func(t *testing.T) {
			closeEntered := make(chan struct{})
			src := &twoPhaseBlockingReadCloser{closeEntered: closeEntered, releaseRead: make(chan struct{})}
			r := tc.mk(&trackedEventStreamSource{frames: tc.frames})
			fr := frameReaderOf(r)

			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("seed read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if len(captured) == 0 {
				t.Fatal("expected populated buffers after partial read")
			}

			fr.mu.Lock()
			fr.src = src
			closeDone := make(chan error, 1)
			go func() {
				closeDone <- r.Close()
			}()

			select {
			case <-closeEntered:
			case <-time.After(2 * time.Second):
				fr.mu.Unlock()
				t.Fatal("Close never reached closeSrc")
			}
			fr.mu.Unlock()

			select {
			case err := <-closeDone:
				if err != nil {
					t.Fatalf("Close err=%v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Close deadlocked waiting for mu release")
			}

			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "handoff_buf_"+strconv.Itoa(i), b)
			}
		})

		t.Run(tc.name+"/concurrent_read_close_handoff_stress", func(t *testing.T) {
			for range 100 {
				r := tc.mk(&trackedEventStreamSource{frames: tc.frames})
				fr := frameReaderOf(r)

				var small [16]byte
				if n, err := r.Read(small[:]); err != nil || n == 0 {
					t.Fatalf("seed read failed: n=%d err=%v", n, err)
				}
				captured := captureFrameReaderBuffers(fr)

				start := make(chan struct{})
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					var buf [64]byte
					_, _ = r.Read(buf[:])
				}()
				go func() {
					defer wg.Done()
					<-start
					_ = r.Close()
				}()
				close(start)
				wg.Wait()

				assertFrameReaderReleased(t, fr)
				for i, b := range captured {
					assertAllZero(t, "stress_buf_"+strconv.Itoa(i), b)
				}
			}
		})
	}
}

func TestBedrockImplicitGrowthZeroesAbandonedBackingArrays(t *testing.T) {
	t.Run("converse_appendDeltaString_control_char_expansion", func(t *testing.T) {
		r := newBedrockConverseSSEReader(nil, "nova").(*bedrockConverseSSEReader)
		seed := make([]byte, 1024)
		for i := range seed {
			seed[i] = 0xAB
		}
		seedSlice := seed[:0]
		r.outBufPtr = &seedSlice

		r.appendDeltaStringFieldLocked(`"content":`, strings.Repeat("\x00", 300))
		if cap(*r.outBufPtr) == cap(seed) {
			t.Fatalf("expected backing array to grow beyond %d", cap(seed))
		}
		assertAllZero(t, "orig_delta_out", seed)
		_ = r.Close()
	})

	t.Run("converse_appendToolDeltaString_control_char_expansion", func(t *testing.T) {
		r := newBedrockConverseSSEReader(nil, "nova").(*bedrockConverseSSEReader)
		seed := make([]byte, 1024)
		for i := range seed {
			seed[i] = 0xCD
		}
		seedSlice := seed[:0]
		r.outBufPtr = &seedSlice

		r.appendToolDeltaStringLocked(0, strings.Repeat("\x00", 300))
		if cap(*r.outBufPtr) == cap(seed) {
			t.Fatalf("expected backing array to grow beyond %d", cap(seed))
		}
		assertAllZero(t, "orig_tool_delta_out", seed)
		_ = r.Close()
	})

	t.Run("converse_appendToolStart_control_char_expansion", func(t *testing.T) {
		r := newBedrockConverseSSEReader(nil, "nova").(*bedrockConverseSSEReader)
		seed := make([]byte, 1024)
		for i := range seed {
			seed[i] = 0xEF
		}
		seedSlice := seed[:0]
		r.outBufPtr = &seedSlice

		r.appendToolStartLocked(0, strings.Repeat("\x00", 180), strings.Repeat("\x00", 180))
		if cap(*r.outBufPtr) == cap(seed) {
			t.Fatalf("expected backing array to grow beyond %d", cap(seed))
		}
		assertAllZero(t, "orig_tool_start_out", seed)
		_ = r.Close()
	})

	t.Run("anthropic_unescapeIntoScratch_invalid_utf8_3x_expansion", func(t *testing.T) {
		r := newBedrockEventStreamSSEReader(nil).(*bedrockEventStreamSSEReader)
		seed := make([]byte, 1024)
		for i := range seed {
			seed[i] = 0x5A
		}
		seedSlice := seed[:0]
		r.scratchBufPtr = &seedSlice

		raw := make([]byte, 0, 410)
		raw = append(raw, '"', '\\', '/')
		for range 400 {
			raw = append(raw, 0xff)
		}
		raw = append(raw, '"')

		unesc, ok := r.unescapeIntoScratchLocked(raw)
		if !ok || len(unesc) <= 1024 {
			t.Fatalf("expected >1024 expanded bytes, ok=%v len=%d", ok, len(unesc))
		}
		assertAllZero(t, "orig_scratch_buf", seed)
		_ = r.Close()
	})

	t.Run("commitBufZeroOld_clears_when_backing_changes", func(t *testing.T) {
		orig := make([]byte, 32)
		for i := range orig {
			orig[i] = 0x77
		}
		s := orig[:16]
		next := append(s, make([]byte, 64)...)
		commitBufZeroOld(&s, orig, next)
		assertAllZero(t, "commit_old", orig)
	})
}

type panickingReadCloser struct {
	frames     [][]byte
	idx        int
	off        int
	readPanic  any
	closePanic any
	closeCalls atomic.Int32
}

func (p *panickingReadCloser) Read(dst []byte) (int, error) {
	if p.idx >= len(p.frames) {
		if p.readPanic != nil {
			panic(p.readPanic)
		}
		return 0, io.EOF
	}
	cur := p.frames[p.idx]
	n := copy(dst, cur[p.off:])
	p.off += n
	if p.off >= len(cur) {
		p.idx++
		p.off = 0
	}
	return n, nil
}

func (p *panickingReadCloser) Close() error {
	p.closeCalls.Add(1)
	if p.closePanic != nil {
		panic(p.closePanic)
	}
	return nil
}

func TestBedrockPanicInReadAndCloseZeroesAndReleasesBuffers(t *testing.T) {
	converseFrame := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"SECRET_BEFORE_PANIC"}}`))
	b64Esc := strings.ReplaceAll(base64.StdEncoding.EncodeToString([]byte(`{"type":"content_block_delta","delta":{"text":"SECRET_BEFORE_PANIC_a/b"}}`)), "/", `\/`)
	anthropicFrame := buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64Esc+`"}`))

	for _, tc := range []struct {
		name  string
		frame []byte
		mk    func(io.ReadCloser) io.ReadCloser
	}{
		{"converse", converseFrame, func(src io.ReadCloser) io.ReadCloser { return newBedrockConverseSSEReader(src, "nova") }},
		{"anthropic", anthropicFrame, newBedrockEventStreamSSEReader},
	} {
		t.Run(tc.name+"/src_read_panics", func(t *testing.T) {
			sentinel := "boom-src-read"
			src := &panickingReadCloser{frames: [][]byte{tc.frame}, readPanic: sentinel}
			r := tc.mk(src)
			fr := frameReaderOf(r)

			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("first read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if len(captured) == 0 {
				t.Fatal("expected populated buffers before panic")
			}

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				var buf [4096]byte
				for {
					_, err := r.Read(buf[:])
					if err != nil {
						return
					}
				}
			}()
			if recovered != sentinel {
				t.Fatalf("recovered panic = %v, want %v", recovered, sentinel)
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "read_panic_buf_"+strconv.Itoa(i), b)
			}
			var buf [16]byte
			if _, err := r.Read(buf[:]); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("Read after panic err=%v, want io.ErrClosedPipe", err)
			}
			if err := r.Close(); err != nil {
				t.Fatalf("Close after read panic err=%v", err)
			}
			if src.closeCalls.Load() != 1 {
				t.Fatalf("expected src.Close called once, got %d", src.closeCalls.Load())
			}
		})

		t.Run(tc.name+"/src_close_panics_on_direct_close", func(t *testing.T) {
			sentinel := "boom-src-close"
			src := &panickingReadCloser{frames: [][]byte{tc.frame}, closePanic: sentinel}
			r := tc.mk(src)
			fr := frameReaderOf(r)

			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("first read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if len(captured) == 0 {
				t.Fatal("expected populated buffers before close panic")
			}

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = r.Close()
			}()
			if recovered != sentinel {
				t.Fatalf("recovered close panic = %v, want %v", recovered, sentinel)
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "close_panic_buf_"+strconv.Itoa(i), b)
			}
			if err := r.Close(); err != nil {
				t.Fatalf("second Close after panic err=%v", err)
			}
		})

		t.Run(tc.name+"/src_close_panics_on_eof", func(t *testing.T) {
			sentinel := "boom-eof-close"
			src := &panickingReadCloser{frames: [][]byte{tc.frame}, closePanic: sentinel}
			r := tc.mk(src)
			fr := frameReaderOf(r)

			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("first read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_, _ = io.ReadAll(r)
			}()
			if recovered != sentinel {
				t.Fatalf("recovered eof close panic = %v, want %v", recovered, sentinel)
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "eof_close_panic_buf_"+strconv.Itoa(i), b)
			}
		})

		t.Run(tc.name+"/src_close_panics_concurrent_with_blocked_read", func(t *testing.T) {
			sentinel := "boom-concurrent-close"
			src := &twoPhaseBlockingReadCloser{
				started:      make(chan struct{}, 1),
				closeEntered: make(chan struct{}),
				releaseRead:  make(chan struct{}),
				writeBytes:   []byte("CONCURRENT_CLOSE_PANIC_PAYLOAD"),
				closePanic:   sentinel,
			}
			r := tc.mk(src)
			fr := frameReaderOf(r)

			readDone := make(chan error, 1)
			go func() {
				var buf [128]byte
				_, err := r.Read(buf[:])
				readDone <- err
			}()
			select {
			case <-src.started:
			case <-time.After(2 * time.Second):
				t.Fatal("Read never entered src.Read")
			}

			closePanicCh := make(chan any, 1)
			go func() {
				defer func() { closePanicCh <- recover() }()
				_ = r.Close()
			}()
			select {
			case gotPanic := <-closePanicCh:
				if gotPanic != sentinel {
					t.Fatalf("close panic = %v, want %v", gotPanic, sentinel)
				}
			case <-time.After(2 * time.Second):
				close(src.releaseRead)
				t.Fatal("panicking Close blocked waiting on active Read")
			}

			close(src.releaseRead)
			select {
			case err := <-readDone:
				if !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("Read after panicking Close err=%v, want io.ErrClosedPipe", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Read deadlocked after panicking Close")
			}
			assertFrameReaderReleased(t, fr)
		})
	}
}

func TestBedrockBufferZeroingAcrossTerminalPaths(t *testing.T) {
	converseFrame := buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"SECRET_TERMINAL_CONVERSE"}}`))
	b64Esc := strings.ReplaceAll(base64.StdEncoding.EncodeToString([]byte(`{"type":"content_block_delta","delta":{"text":"SECRET_TERMINAL_a/b"}}`)), "/", `\/`)
	anthropicFrame := buildEventStreamFrame(t, "event", "chunk", []byte(`{"bytes":"`+b64Esc+`"}`))
	badCRC := append([]byte(nil), converseFrame...)
	badCRC[len(badCRC)-1] ^= 0xff

	for _, tc := range []struct {
		name  string
		frame []byte
		mk    func(io.ReadCloser) io.ReadCloser
	}{
		{"converse", converseFrame, func(src io.ReadCloser) io.ReadCloser { return newBedrockConverseSSEReader(src, "nova") }},
		{"anthropic", anthropicFrame, newBedrockEventStreamSSEReader},
	} {
		t.Run(tc.name+"/eof", func(t *testing.T) {
			r := tc.mk(&trackedEventStreamSource{frames: [][]byte{tc.frame}})
			fr := frameReaderOf(r)
			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("partial read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if _, err := io.ReadAll(r); err != nil {
				t.Fatalf("drain to EOF failed: %v", err)
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "eof_buf_"+strconv.Itoa(i), b)
			}
			_ = r.Close()
		})

		t.Run(tc.name+"/crc_error", func(t *testing.T) {
			r := tc.mk(&trackedEventStreamSource{frames: [][]byte{tc.frame, badCRC}})
			fr := frameReaderOf(r)
			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("partial read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if _, err := io.ReadAll(r); err == nil {
				t.Fatal("expected CRC error")
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "crc_err_buf_"+strconv.Itoa(i), b)
			}
			_ = r.Close()
		})

		t.Run(tc.name+"/early_close", func(t *testing.T) {
			r := tc.mk(&trackedEventStreamSource{frames: [][]byte{tc.frame, tc.frame}})
			fr := frameReaderOf(r)
			var small [16]byte
			if n, err := r.Read(small[:]); err != nil || n == 0 {
				t.Fatalf("partial read failed: n=%d err=%v", n, err)
			}
			captured := captureFrameReaderBuffers(fr)
			if err := r.Close(); err != nil {
				t.Fatalf("early Close err=%v", err)
			}
			assertFrameReaderReleased(t, fr)
			for i, b := range captured {
				assertAllZero(t, "early_close_buf_"+strconv.Itoa(i), b)
			}
		})
	}
}

func TestParseJSONIntOrNullBoundaries(t *testing.T) {
	maxStr := strconv.FormatInt(math.MaxInt, 10)
	minStr := strconv.FormatInt(math.MinInt, 10)
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"null", 0, true},
		{"0", 0, true},
		{"-0", 0, true},
		{"42", 42, true},
		{"-42", -42, true},
		{maxStr, math.MaxInt, true},
		{minStr, math.MinInt, true},
		{"9223372036854775808", 0, false},
		{"-9223372036854775809", 0, false},
		{"", 0, false},
		{"-", 0, false},
		{"01", 0, false},
		{"-01", 0, false},
		{"1.0", 0, false},
		{"1e2", 0, false},
		{`"0"`, 0, false},
	}
	for _, tc := range cases {
		got, ok := parseJSONIntOrNull([]byte(tc.in))
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseJSONIntOrNull(%q) = (%d, %v), want (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBedrockStickyEOFAndCloseBeforeRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		mk   func(io.ReadCloser) io.ReadCloser
	}{
		{"converse", func(src io.ReadCloser) io.ReadCloser { return newBedrockConverseSSEReader(src, "nova") }},
		{"anthropic", newBedrockEventStreamSSEReader},
	} {
		t.Run(tc.name+"/close_before_read", func(t *testing.T) {
			src := &trackedEventStreamSource{}
			r := tc.mk(src)
			if err := r.Close(); err != nil {
				t.Fatalf("Close err=%v", err)
			}
			var buf [32]byte
			if _, err := r.Read(buf[:]); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("Read after Close err=%v, want io.ErrClosedPipe", err)
			}
			if src.closeCalls.Load() != 1 || src.framesRead.Load() != 0 {
				t.Fatalf("closeCalls=%d framesRead=%d", src.closeCalls.Load(), src.framesRead.Load())
			}
		})

		t.Run(tc.name+"/sticky_eof_and_nil_src", func(t *testing.T) {
			r := tc.mk(nil)
			_, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("ReadAll nil src err=%v", err)
			}
			var buf [16]byte
			if n, err := r.Read(buf[:]); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatalf("sticky EOF read = (%d, %v), want (0, io.EOF)", n, err)
			}
			if err := r.Close(); err != nil {
				t.Fatalf("Close after EOF err=%v", err)
			}
			if _, err := r.Read(buf[:]); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("Read after Close-post-EOF err=%v, want io.ErrClosedPipe", err)
			}
		})
	}
}

func TestBedrockConverseLongModelID(t *testing.T) {
	frames := [][]byte{
		buildEventStreamFrame(t, "event", "messageStart", []byte(`{"role":"assistant"}`)),
		buildEventStreamFrame(t, "event", "contentBlockStart", []byte(`{"contentBlockIndex":0,"start":{"toolUse":{"toolUseId":"call_1","name":"lookup"}}}`)),
		buildEventStreamFrame(t, "event", "contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"hello long model"}}`)),
		buildEventStreamFrame(t, "event", "messageStop", []byte(`{"stopReason":"end_turn"}`)),
		buildEventStreamFrame(t, "event", "metadata", []byte(`{"usage":{"inputTokens":10,"outputTokens":4}}`)),
	}
	var flat bytes.Buffer
	for _, f := range frames {
		flat.Write(f)
	}

	cases := []struct {
		name    string
		modelID string
	}{
		{"boundary_126b", strings.Repeat("m", 126)},
		{"long_512b_ascii", "arn:aws:bedrock:us-east-1:123456789012:inference-profile/" + strings.Repeat("a", 512)},
		{"long_512b_escaped", strings.Repeat(`m"x\`, 140) + "🚀"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newBedrockConverseSSEReader(io.NopCloser(bytes.NewReader(flat.Bytes())), tc.modelID)
			got, err := io.ReadAll(r)
			if err != nil {
				t.Fatalf("ReadAll err=%v", err)
			}
			if err := r.Close(); err != nil {
				t.Fatalf("Close err=%v", err)
			}
			want := referenceBedrockConverseSSE(t, frames, tc.modelID)
			assertSSEBlocksSemanticEqual(t, string(got), want)

			for block := range strings.SplitSeq(strings.TrimSuffix(string(got), "\n\n"), "\n\n") {
				if block == "data: [DONE]" {
					continue
				}
				var chunk struct {
					Model string `json:"model"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(block, "data: ")), &chunk); err != nil {
					t.Fatalf("invalid SSE chunk JSON %q: %v", block, err)
				}
				if chunk.Model != tc.modelID {
					t.Fatalf("model truncated/corrupted: got len=%d want len=%d", len(chunk.Model), len(tc.modelID))
				}
			}
		})
	}
}
