package registry

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

func TestTagManifestRejectsTruncation(t *testing.T) {
	for _, size := range []int{maxManifest - 1, maxManifest, maxManifest + 1} {
		t.Run(stringSizeName(size), func(t *testing.T) {
			manifest := bytes.Repeat([]byte("x"), size)
			var puts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
					_, _ = w.Write(manifest)
				case http.MethodPut:
					puts.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(body, manifest) {
						t.Error("tag upload did not preserve the complete manifest")
					}
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			}))
			t.Cleanup(srv.Close)
			base, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			client := NewClient(base, srv.Client())
			err = client.TagManifest(t.Context(), "tenant/image", "sha256:abc", "stable", "test-token")
			if size > maxManifest {
				if err == nil || puts.Load() != 0 {
					t.Fatalf("oversized manifest: err=%v uploads=%d", err, puts.Load())
				}
				return
			}
			if err != nil || puts.Load() != 1 {
				t.Fatalf("valid manifest: err=%v uploads=%d", err, puts.Load())
			}
		})
	}
}

func stringSizeName(size int) string {
	switch {
	case size < maxManifest:
		return "below limit"
	case size == maxManifest:
		return "at limit"
	default:
		return "above limit"
	}
}
