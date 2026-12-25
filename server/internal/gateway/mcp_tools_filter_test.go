package gateway

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

type failingReader struct {
	chunks [][]byte
	idx    int
	err    error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.idx < len(r.chunks) {
		n := copy(p, r.chunks[r.idx])
		r.chunks[r.idx] = r.chunks[r.idx][n:]
		if len(r.chunks[r.idx]) == 0 {
			r.idx++
		}
		return n, nil
	}
	return 0, r.err
}

func (r *failingReader) Close() error { return nil }

func TestSSEToolsListFilterBadConditions(t *testing.T) {
	disabled := []string{"delete_issue", "drop_db"}

	t.Run("unicode_escape_never_bypasses_filter", func(t *testing.T) {
		cases := []struct {
			name string
			sse  string
		}{
			{
				name: "escaped_t_in_tools",
				sse:  "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"\\u0074ools\":[{\"name\":\"delete_issue\"},{\"name\":\"list_issues\"}]}}\n\n",
			},
			{
				name: "escaped_s_in_tools",
				sse:  "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tool\\u0073\":[{\"name\":\"delete_issue\"},{\"name\":\"list_issues\"}]}}\n\n",
			},
			{
				name: "escaped_result_and_tools_and_name",
				sse:  "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":3,\"\\u0072esult\":{\"\\u0074ools\":[{\"name\":\"\\u0064elete_issue\"},{\"name\":\"list_issues\"}]}}\n\n",
			},
			{
				name: "batch_array_with_escaped_tools",
				sse:  "event: message\ndata: [{\"jsonrpc\":\"2.0\",\"id\":4,\"result\":{\"\\u0074ools\":[{\"name\":\"drop_db\"},{\"name\":\"list_issues\"}]}}]\n\n",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rc := newSSEToolsListFilter(&chunkedReader{data: []byte(tc.sse), chunkSize: 1}, disabled)
				got, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil {
					t.Fatalf("read failed: %v", err)
				}
				s := string(got)
				if strings.Contains(s, "delete_issue") || strings.Contains(s, "drop_db") || strings.Contains(s, `\u0064elete_issue`) {
					t.Fatalf("disabled tool leaked through unicode escape: %q", s)
				}
				if !strings.Contains(s, "list_issues") {
					t.Fatalf("allowed tool missing from filtered output: %q", s)
				}
			})
		}
	})

	t.Run("fragmented_1byte_bom_and_mixed_eol_parity", func(t *testing.T) {
		input := "\xEF\xBB\xBF" +
			": keepalive comment\r\n\r\n" +
			"id: 1\r" +
			"event: message\r" +
			"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"text\":\"hello\"}}\r\r" +
			"event: message\r\n" +
			"data: {\"jsonrpc\":\"2.0\",\"id\":2,\r\n" +
			"data: \"result\":{\"tools\":[{\"name\":\"delete_issue\"},{\"name\":\"list_issues\"}]}}\r\n\r\n" +
			"data: trailing-without-blank-line"

		rc := newSSEToolsListFilter(&chunkedReader{data: []byte(input), chunkSize: 1}, disabled)
		var out bytes.Buffer
		buf := make([]byte, 3)
		for {
			n, err := rc.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("read error: %v", err)
			}
		}
		_ = rc.Close()
		got := out.String()
		if strings.HasPrefix(got, "\xEF\xBB\xBF") {
			t.Fatalf("UTF-8 BOM was not stripped: %q", got)
		}
		if !strings.HasPrefix(got, ": keepalive comment\r\n\r\n") {
			t.Fatalf("comment + CRLF not preserved verbatim: %q", got)
		}
		if !strings.Contains(got, "id: 1\revent: message\rdata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"text\":\"hello\"}}\r\r") {
			t.Fatalf("non-tools CR event not preserved verbatim: %q", got)
		}
		if strings.Contains(got, "delete_issue") || !strings.Contains(got, "list_issues") {
			t.Fatalf("tools/list event not filtered properly: %q", got)
		}
		if !strings.HasSuffix(got, "data: trailing-without-blank-line") {
			t.Fatalf("trailing EOF event lost: %q", got)
		}
	})

	t.Run("oversized_event_fails_closed", func(t *testing.T) {
		hugeLine := "data: " + strings.Repeat("x", mcpToolsFilterMaxBytes+1) + "\n\n"
		rc := newSSEToolsListFilter(io.NopCloser(strings.NewReader(hugeLine)), disabled)
		_, err := io.ReadAll(rc)
		if !errors.Is(err, errMCPSSEEventTooLarge) {
			t.Fatalf("single huge line: got %v, want errMCPSSEEventTooLarge", err)
		}
		if _, err2 := rc.Read(make([]byte, 16)); !errors.Is(err2, errMCPSSEEventTooLarge) {
			t.Fatalf("subsequent read after error: got %v, want errMCPSSEEventTooLarge", err2)
		}
		_ = rc.Close()

		chunk := "data: " + strings.Repeat("y", 64<<10) + "\n"
		var b strings.Builder
		for range (mcpToolsFilterMaxBytes / len(chunk)) + 2 {
			b.WriteString(chunk)
		}
		b.WriteString("\n")
		rc2 := newSSEToolsListFilter(io.NopCloser(strings.NewReader(b.String())), disabled)
		_, err = io.ReadAll(rc2)
		_ = rc2.Close()
		if !errors.Is(err, errMCPSSEEventTooLarge) {
			t.Fatalf("multi-line huge event: got %v, want errMCPSSEEventTooLarge", err)
		}
	})

	t.Run("mid_stream_drop_propagates_error", func(t *testing.T) {
		dropErr := errors.New("connection reset by peer")
		cases := [][][]byte{
			{[]byte("event: message\ndata: partial")},
			{[]byte("event: message\r")},
			{[]byte("event: message\ndata: ok\n\ndata: next")},
		}
		for i, chunks := range cases {
			rc := newSSEToolsListFilter(&failingReader{chunks: chunks, err: dropErr}, disabled)
			_, err := io.ReadAll(rc)
			_ = rc.Close()
			if !errors.Is(err, dropErr) {
				t.Fatalf("case %d: got %v, want %v", i, err, dropErr)
			}
		}
	})

	t.Run("reverse_proxy_buffer_pool", func(t *testing.T) {
		b := mcpProxyBufferPool.Get()
		if len(b) != mcpProxyBufSize {
			t.Fatalf("buffer len = %d, want %d", len(b), mcpProxyBufSize)
		}
		mcpProxyBufferPool.Put(b)
		mcpProxyBufferPool.Put(make([]byte, 16))
		b2 := mcpProxyBufferPool.Get()
		if len(b2) != mcpProxyBufSize {
			t.Fatalf("buffer len after small put = %d, want %d", len(b2), mcpProxyBufSize)
		}
		mcpProxyBufferPool.Put(b2)
	})
}
