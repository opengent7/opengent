package magpieplugin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestEgressProxyPooledCopyBufferIntegrityParallel(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch := byte('0')
		if len(r.URL.Path) > 0 {
			ch = r.URL.Path[len(r.URL.Path)-1]
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte{ch}, 96<<10))
	}))
	defer upstream.Close()

	ep, err := startEgressProxy(true)
	if err != nil {
		t.Fatalf("startEgressProxy: %v", err)
	}
	defer ep.close()

	var wg sync.WaitGroup
	for i := range 16 {
		ch := byte('a' + i)
		want := bytes.Repeat([]byte{ch}, 96<<10)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				req := httptest.NewRequest(http.MethodPost, "http://localhost/proxy", nil)
				req.Header.Set(proxyTokenHeader, ep.token)
				req.Header.Set(proxyTargetURLHeader, upstream.URL+"/buf/"+string(ch))
				req.Header.Set(proxyTargetMethodHdr, http.MethodGet)
				rec := httptest.NewRecorder()
				ep.handleProxy(rec, req)
				if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
					t.Errorf("egress proxy buffer corruption for %c: code=%d len=%d", ch, rec.Code, rec.Body.Len())
					return
				}
			}
		}()
	}
	wg.Wait()
}
