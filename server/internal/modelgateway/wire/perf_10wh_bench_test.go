package wire

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type fixedChunkBody struct {
	data  []byte
	off   int
	chunk int
}

func (r *fixedChunkBody) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	rem := len(r.data) - r.off
	n := min(len(p), r.chunk, rem)
	copy(p[:n], r.data[r.off:r.off+n])
	r.off += n
	return n, nil
}

func (r *fixedChunkBody) Close() error { return nil }

type countingDeadlineResponseWriter struct {
	hdr   http.Header
	calls *atomic.Int64
}

func (w *countingDeadlineResponseWriter) Header() http.Header         { return w.hdr }
func (w *countingDeadlineResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *countingDeadlineResponseWriter) WriteHeader(int)             {}

func (w *countingDeadlineResponseWriter) SetReadDeadline(time.Time) error {
	w.calls.Add(1)
	return nil
}

func perf10WHParallelism64() int {
	p := runtime.GOMAXPROCS(0)
	if p <= 0 {
		return 64
	}
	mult := (64 + p - 1) / p
	if mult < 1 {
		return 1
	}
	return mult
}

func BenchmarkPerf10WHIdleBodyRead_2MB_1KBChunks_HTTP2Timer(b *testing.B) {
	payload := bytes.Repeat([]byte("a"), 2<<20)
	limits := Limits{
		Body:            4 << 20,
		ReadTimeout:     60 * time.Second,
		MaxReadDuration: 240 * time.Second,
	}
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.SetParallelism(perf10WHParallelism64())
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", &fixedChunkBody{data: payload, chunk: 1024})
			req.Header.Set("Content-Type", "application/octet-stream")
			req.ContentLength = int64(len(payload))
			rec := httptest.NewRecorder()
			got, status, err := ReadRequestBody(rec, req, limits)
			if err != nil || status != 0 || len(got) != len(payload) {
				b.Fatalf("ReadRequestBody HTTP2Timer failed: status=%d len=%d err=%v", status, len(got), err)
			}
		}
	})
}

func BenchmarkPerf10WHIdleBodyRead_2MB_1KBChunks_NetConnDeadline(b *testing.B) {
	payload := bytes.Repeat([]byte("a"), 2<<20)
	limits := Limits{
		Body:            4 << 20,
		ReadTimeout:     60 * time.Second,
		MaxReadDuration: 240 * time.Second,
	}
	var deadlineCalls atomic.Int64
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.SetParallelism(perf10WHParallelism64())
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		w := &countingDeadlineResponseWriter{hdr: make(http.Header, 2), calls: &deadlineCalls}
		for pb.Next() {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", &fixedChunkBody{data: payload, chunk: 1024})
			req.Header.Set("Content-Type", "application/octet-stream")
			req.ContentLength = int64(len(payload))
			got, status, err := ReadRequestBody(w, req, limits)
			if err != nil || status != 0 || len(got) != len(payload) {
				b.Fatalf("ReadRequestBody NetConnDeadline failed: status=%d len=%d err=%v", status, len(got), err)
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(deadlineCalls.Load())/float64(b.N), "deadlines/op")
}
