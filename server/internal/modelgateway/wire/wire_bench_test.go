package wire

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func buildStrictBenchPayload(msgCount int, msgBytes int) []byte {
	var b bytes.Buffer
	b.Grow(msgCount*msgBytes + 8192)
	b.WriteString(`{"model":"claude-sonnet-4-5","max_tokens":8192,"stream":true,"thinking":{"type":"enabled","budget_tokens":4096},"stream_options":{"include_usage":true},"system":[{"type":"text","text":"You are a coding assistant."}],`)
	b.WriteString(`"tools":[{"name":"read_file","input_schema":{"type":"object","properties":{"path":{"type":"string"},"Type":{"type":"string"}}}},{"name":"write_file","input_schema":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}}}}],"messages":[`)
	pad := strings.Repeat(`func handle(w http.ResponseWriter, r *http.Request) { /* code */ }\n`, max(msgBytes/68, 1))
	for i := range msgCount {
		if i > 0 {
			b.WriteByte(',')
		}
		if i%2 == 0 {
			fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Turn %d:\n%s"}]}`, i, pad)
		} else {
			fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"thinking","thinking":"step %d","signature":"sig_%d"},{"type":"tool_use","id":"tu_%d","name":"read_file","input":{"path":"a.go","Type":"Go"}},{"type":"text","text":"%s"}]}`, i, i, i, pad[:min(len(pad), 512)])
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkRejectAmbiguousRequestKeys(b *testing.B) {
	payload := buildStrictBenchPayload(100, 10*1024)
	b.Run("Anthropic_100msg_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := RejectAmbiguousRequestKeys(Anthropic, payload); err != nil {
				b.Fatalf("unexpected error: %v", err)
			}
		}
	})
	b.Run("Chat_100msg_1MB", func(b *testing.B) {
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := RejectAmbiguousRequestKeys(Chat, payload); err != nil {
				b.Fatalf("unexpected error: %v", err)
			}
		}
	})
}

func BenchmarkReadRequestBody_Zstd(b *testing.B) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"64KB", buildStrictBenchPayload(16, 4*1024)},
		{"512KB", buildStrictBenchPayload(64, 8*1024)},
	} {
		var compressed bytes.Buffer
		zw, err := zstd.NewWriter(&compressed)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := zw.Write(tc.raw); err != nil {
			b.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			b.Fatal(err)
		}
		data := compressed.Bytes()

		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.raw)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(data))
				req.Header.Set("Content-Encoding", "zstd")
				req.Header.Set("Content-Type", "application/json")
				req.ContentLength = int64(len(data))
				rec := httptest.NewRecorder()
				got, _, rerr := ReadRequestBody(rec, req, Limits{})
				if rerr != nil || len(got) != len(tc.raw) {
					b.Fatalf("ReadRequestBody zstd failed: len=%d want=%d err=%v", len(got), len(tc.raw), rerr)
				}
			}
		})
	}
}

func BenchmarkReadRequestBody_Gzip(b *testing.B) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"64KB", buildStrictBenchPayload(16, 4*1024)},
		{"512KB", buildStrictBenchPayload(64, 8*1024)},
	} {
		var compressed bytes.Buffer
		gw := gzip.NewWriter(&compressed)
		if _, err := gw.Write(tc.raw); err != nil {
			b.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			b.Fatal(err)
		}
		data := compressed.Bytes()

		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.raw)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(data))
				req.Header.Set("Content-Encoding", "gzip")
				req.Header.Set("Content-Type", "application/json")
				req.ContentLength = int64(len(data))
				rec := httptest.NewRecorder()
				got, _, rerr := ReadRequestBody(rec, req, Limits{})
				if rerr != nil || len(got) != len(tc.raw) {
					b.Fatalf("ReadRequestBody gzip failed: len=%d want=%d err=%v", len(got), len(tc.raw), rerr)
				}
			}
		})
	}
}
