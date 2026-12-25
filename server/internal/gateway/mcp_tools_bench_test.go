package gateway

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

type chunkedReader struct {
	data      []byte
	pos       int
	chunkSize int
}

func (r *chunkedReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := min(len(p), r.chunkSize, len(r.data)-r.pos)
	copy(p[:n], r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

func (r *chunkedReader) Close() error { return nil }

func buildNonToolsSSEPayload(eventCount, payloadBytes int) []byte {
	var buf bytes.Buffer
	pad := strings.Repeat("a", payloadBytes)
	for range eventCount {
		buf.WriteString("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"")
		buf.WriteString(pad)
		buf.WriteString("\"}]}}\n\n")
	}
	return buf.Bytes()
}

func BenchmarkSSEToolsListFilter_NonTools_16KiBx8(b *testing.B) {
	payload := buildNonToolsSSEPayload(8, 16<<10)
	disabled := []string{"delete_issue", "drop_table"}
	readBuf := make([]byte, 32<<10)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rc := newSSEToolsListFilter(io.NopCloser(bytes.NewReader(payload)), disabled)
		for {
			_, err := rc.Read(readBuf)
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = rc.Close()
	}
}

func BenchmarkSSEToolsListFilter_Fragmented1Byte(b *testing.B) {
	payload := buildNonToolsSSEPayload(4, 1024)
	disabled := []string{"delete_issue"}
	readBuf := make([]byte, 4<<10)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		src := &chunkedReader{data: payload, chunkSize: 1}
		rc := newSSEToolsListFilter(src, disabled)
		for {
			_, err := rc.Read(readBuf)
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = rc.Close()
	}
}

func BenchmarkSSEToolsListFilter_ToolsListMatch(b *testing.B) {
	payload := []byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"list_issues\",\"description\":\"List issues\"},{\"name\":\"delete_issue\",\"description\":\"Delete issue\"},{\"name\":\"create_issue\",\"description\":\"Create issue\"}]}}\n\n")
	disabled := []string{"delete_issue"}
	readBuf := make([]byte, 8<<10)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rc := newSSEToolsListFilter(io.NopCloser(bytes.NewReader(payload)), disabled)
		for {
			_, err := rc.Read(readBuf)
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = rc.Close()
	}
}
