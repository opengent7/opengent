package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"testing"
)

func BenchmarkDecodeSSEBodyGzip(b *testing.B) {
	var compressed bytes.Buffer
	gw := gzip.NewWriter(&compressed)
	_, _ = gw.Write([]byte("event: endpoint\ndata: /messages?session_id=abc123\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"ok\":true}}\n\n"))
	_ = gw.Close()
	payload := compressed.Bytes()

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		resp := &http.Response{
			Header: http.Header{"Content-Encoding": {"gzip"}},
			Body:   io.NopCloser(bytes.NewReader(payload)),
		}
		rc, err := decodeSSEBody(resp)
		if err != nil {
			b.Fatalf("decodeSSEBody: %v", err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			b.Fatalf("read decoded SSE: %v", err)
		}
		if err := rc.Close(); err != nil {
			b.Fatalf("close decoded SSE: %v", err)
		}
	}
}
