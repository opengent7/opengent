package magpieplugin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func BenchmarkEgressProxyCopyParallel(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 64<<10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	ep, err := startEgressProxy(true)
	if err != nil {
		b.Fatalf("startEgressProxy: %v", err)
	}
	defer ep.close()

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(http.MethodPost, "http://localhost/proxy", nil)
			req.Header.Set(proxyTokenHeader, ep.token)
			req.Header.Set(proxyTargetURLHeader, upstream.URL+"/data")
			req.Header.Set(proxyTargetMethodHdr, http.MethodGet)
			rec := httptest.NewRecorder()
			ep.handleProxy(rec, req)
			if rec.Code != http.StatusOK || rec.Body.Len() != len(payload) {
				b.Fatalf("unexpected status=%d len=%d", rec.Code, rec.Body.Len())
			}
		}
	})
}
