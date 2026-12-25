package gateway

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func BenchmarkAPIAndRegistryProxyParallel(b *testing.B) {
	payload := bytes.Repeat([]byte("a"), 64<<10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.Run("APIProxy_64KB", func(b *testing.B) {
		rp := apiProxy(target, nil, logger)
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				req := httptest.NewRequest(http.MethodGet, "https://app.example/api/v1/items", nil)
				rec := httptest.NewRecorder()
				rp.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK || rec.Body.Len() != len(payload) {
					b.Fatalf("unexpected status=%d len=%d", rec.Code, rec.Body.Len())
				}
			}
		})
	})

	b.Run("RegistryProxy_64KB", func(b *testing.B) {
		rp := registryProxy(target, nil, logger)
		b.SetBytes(int64(len(payload)))
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				req := httptest.NewRequest(http.MethodGet, "https://app.example/v2/repo/blobs/sha256:abc", nil)
				rec := httptest.NewRecorder()
				rp.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK || rec.Body.Len() != len(payload) {
					b.Fatalf("unexpected status=%d len=%d", rec.Code, rec.Body.Len())
				}
			}
		})
	})
}
