package http

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestGzipJSONMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var observedInnerStatus int
	r.Use(gzipJSON())
	r.Use(func(c *gin.Context) {
		c.Next()
		observedInnerStatus = c.Writer.Status()
	})

	largeJSON := `{"items":["` + strings.Repeat("opengent-payload-", 256) + `"]}`
	r.GET("/large", func(c *gin.Context) {
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(largeJSON))
	})
	r.GET("/small", func(c *gin.Context) {
		c.Data(http.StatusCreated, "application/json; charset=utf-8", []byte(`{"ok":true}`))
	})
	r.GET("/sse", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.Write([]byte("data: " + strings.Repeat("x", 4096) + "\n\n"))
	})

	// Large JSON with Accept-Encoding: gzip is compressed.
	req := httptest.NewRequest(http.MethodGet, "/large", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	got, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	if string(got) != largeJSON {
		t.Fatalf("decoded payload mismatch")
	}

	// Small JSON below threshold is not compressed and preserves status for inner middleware.
	req = httptest.NewRequest(http.MethodGet, "/small", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || observedInnerStatus != http.StatusCreated {
		t.Fatalf("status=%d inner=%d, want 201", rec.Code, observedInnerStatus)
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("small payload should not be compressed")
	}

	// q=0 disables gzip.
	req = httptest.NewRequest(http.MethodGet, "/large", nil)
	req.Header.Set("Accept-Encoding", "gzip;q=0.0")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzip;q=0.0 should not compress")
	}

	// SSE bypasses gzip even if body > threshold.
	req = httptest.NewRequest(http.MethodGet, "/sse", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Accept", "text/event-stream")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE should not be compressed")
	}
}
