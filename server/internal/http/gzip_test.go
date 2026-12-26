package http

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

	req = httptest.NewRequest(http.MethodGet, "/large", nil)
	req.Header.Set("Accept-Encoding", "gzip;q=0.0")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzip;q=0.0 should not compress")
	}

	req = httptest.NewRequest(http.MethodGet, "/sse", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Accept", "text/event-stream")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("SSE should not be compressed")
	}
}

func buildRealisticUsageCSV(rows int) []byte {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	header := []string{
		"model", "label", "requested_model", "served_model",
		"request_count", "failed_count", "denied_count", "aborted_count", "usage_reported_count",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "cache_write_1h_tokens",
		"reasoning_tokens", "avg_latency_ms", "attempt_count",
		"estimated_cost_USD", "unpriced_request_count", "subscription_request_count", "web_search_requests",
	}
	if err := w.Write(header); err != nil {
		panic(err)
	}
	models := []string{"claude-sonnet-4-5", "gpt-5.4", "gemini-2.5-pro", "deepseek-r1"}
	for i := range rows {
		m := models[i%len(models)]
		row := []string{
			fmt.Sprintf("tenant-%02d/%s/project-%03d", i%10, m, i%50),
			fmt.Sprintf("Project %03d (%s)", i%50, m),
			m,
			m + "-20260101",
			strconv.Itoa(120 + i%400),
			strconv.Itoa(i % 7),
			strconv.Itoa(i % 3),
			strconv.Itoa(i % 2),
			strconv.Itoa(118 + i%400),
			strconv.Itoa(85000 + i*137),
			strconv.Itoa(24000 + i*53),
			strconv.Itoa(42000 + i*89),
			strconv.Itoa(12000 + i*31),
			strconv.Itoa(3000 + i*11),
			strconv.Itoa(6500 + i*19),
			fmt.Sprintf("%.1f", 412.5+float64(i%250)*0.7),
			strconv.Itoa(125 + i%410),
			fmt.Sprintf("%.6f", 0.425000+float64(i%100)*0.0137),
			strconv.Itoa(i % 4),
			strconv.Itoa(i % 15),
			strconv.Itoa(i % 9),
		}
		if err := w.Write(row); err != nil {
			panic(err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestGzipMiddlewareTable(t *testing.T) {
	gin.SetMode(gin.TestMode)

	largeCSV := buildRealisticUsageCSV(60)
	if len(largeCSV) <= gzipMinBytes {
		t.Fatalf("expected largeCSV > %d bytes, got %d", gzipMinBytes, len(largeCSV))
	}
	smallCSV := []byte("day,label,request_count\n2026-04-01,2026-04-01,42\n")
	if len(smallCSV) >= gzipMinBytes {
		t.Fatalf("expected smallCSV < %d bytes, got %d", gzipMinBytes, len(smallCSV))
	}
	exactBelowCSV := bytes.Repeat([]byte("a"), gzipMinBytes-1)
	exactAtCSV := bytes.Repeat([]byte("b"), gzipMinBytes)
	largeJSON := []byte(`{"items":["` + strings.Repeat("opengent-payload-", 256) + `"]}`)
	largeSSE := []byte("data: " + strings.Repeat("x", 4096) + "\n\n")

	tests := []struct {
		name               string
		method             string
		acceptEncoding     string
		accept             string
		contentType        string
		presetEncoding     string
		setContentLength   bool
		contentDisposition string
		status             int
		body               []byte
		chunks             [][]byte
		wantCompressed     bool
		wantEncoding       string
	}{
		{
			name:               "large text/csv with gzip and preset Content-Length",
			method:             http.MethodGet,
			acceptEncoding:     "gzip",
			contentType:        "text/csv",
			setContentLength:   true,
			contentDisposition: `attachment; filename="usage-day-2026-04-01-2026-04-30.csv"`,
			status:             http.StatusOK,
			body:               largeCSV,
			wantCompressed:     true,
			wantEncoding:       "gzip",
		},
		{
			name:             "large text/csv with charset parameter",
			method:           http.MethodGet,
			acceptEncoding:   "gzip, br",
			contentType:      "text/csv; charset=utf-8",
			setContentLength: true,
			status:           http.StatusOK,
			body:             largeCSV,
			wantCompressed:   true,
			wantEncoding:     "gzip",
		},
		{
			name:             "case-insensitive parameterized TEXT/CSV",
			method:           http.MethodGet,
			acceptEncoding:   "deflate, GZIP;q=0.8",
			contentType:      "TEXT/CSV; charset=utf-8",
			setContentLength: true,
			status:           http.StatusOK,
			body:             largeCSV,
			wantCompressed:   true,
			wantEncoding:     "gzip",
		},
		{
			name:           "whitespace-padded parameterized text/csv",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "  text/csv ; header=present",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: true,
			wantEncoding:   "gzip",
		},
		{
			name:           "case-insensitive parameterized APPLICATION/JSON",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "APPLICATION/JSON; charset=utf-8",
			status:         http.StatusOK,
			body:           largeJSON,
			wantCompressed: true,
			wantEncoding:   "gzip",
		},
		{
			name:             "exact threshold minus one stays uncompressed",
			method:           http.MethodGet,
			acceptEncoding:   "gzip",
			contentType:      "text/csv",
			setContentLength: true,
			status:           http.StatusOK,
			body:             exactBelowCSV,
			wantCompressed:   false,
		},
		{
			name:             "exact threshold is compressed",
			method:           http.MethodGet,
			acceptEncoding:   "gzip",
			contentType:      "text/csv",
			setContentLength: true,
			status:           http.StatusOK,
			body:             exactAtCSV,
			wantCompressed:   true,
			wantEncoding:     "gzip",
		},
		{
			name:             "small text/csv stays uncompressed",
			method:           http.MethodGet,
			acceptEncoding:   "gzip",
			contentType:      "text/csv; charset=utf-8",
			setContentLength: true,
			status:           http.StatusOK,
			body:             smallCSV,
			wantCompressed:   false,
		},
		{
			name:           "empty text/csv stays uncompressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/csv",
			status:         http.StatusOK,
			body:           nil,
			wantCompressed: false,
		},
		{
			name:             "large text/csv without Accept-Encoding stays uncompressed",
			method:           http.MethodGet,
			acceptEncoding:   "",
			contentType:      "text/csv",
			setContentLength: true,
			status:           http.StatusOK,
			body:             largeCSV,
			wantCompressed:   false,
		},
		{
			name:           "large text/csv with non-gzip Accept-Encoding stays uncompressed",
			method:         http.MethodGet,
			acceptEncoding: "br, identity",
			contentType:    "text/csv",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
		},
		{
			name:           "large text/csv with gzip q=0 stays uncompressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip;q=0",
			contentType:    "text/csv",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
		},
		{
			name:           "preset Content-Encoding br untouched",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/csv",
			presetEncoding: "br",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
			wantEncoding:   "br",
		},
		{
			name:           "preset Content-Encoding gzip untouched",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/csv",
			presetEncoding: "gzip",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
			wantEncoding:   "gzip",
		},
		{
			name:           "SSE with Accept header never compressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			accept:         "text/event-stream",
			contentType:    "text/event-stream",
			status:         http.StatusOK,
			body:           largeSSE,
			wantCompressed: false,
		},
		{
			name:           "SSE without Accept header never compressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/event-stream; charset=utf-8",
			status:         http.StatusOK,
			body:           largeSSE,
			wantCompressed: false,
		},
		{
			name:           "text/plain not compressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/plain; charset=utf-8",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
		},
		{
			name:           "text/csv-custom subtype not prefix-matched",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/csv-custom",
			status:         http.StatusOK,
			body:           largeCSV,
			wantCompressed: false,
		},
		{
			name:           "HEAD text/csv never compressed",
			method:         http.MethodHead,
			acceptEncoding: "gzip",
			contentType:    "text/csv",
			status:         http.StatusOK,
			body:           nil,
			wantCompressed: false,
		},
		{
			name:           "204 No Content never compressed",
			method:         http.MethodGet,
			acceptEncoding: "gzip",
			contentType:    "text/csv",
			status:         http.StatusNoContent,
			body:           nil,
			wantCompressed: false,
		},
		{
			name:             "multi-chunk text/csv crossing threshold compresses cleanly",
			method:           http.MethodGet,
			acceptEncoding:   "gzip",
			contentType:      "text/csv; charset=utf-8",
			setContentLength: true,
			status:           http.StatusOK,
			body:             largeCSV,
			chunks:           [][]byte{largeCSV[:512], largeCSV[512:1536], largeCSV[1536:]},
			wantCompressed:   true,
			wantEncoding:     "gzip",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(gzipJSON())
			r.Handle(tc.method, "/test", func(c *gin.Context) {
				if tc.contentType != "" {
					c.Header("Content-Type", tc.contentType)
				}
				if tc.presetEncoding != "" {
					c.Header("Content-Encoding", tc.presetEncoding)
				}
				if tc.contentDisposition != "" {
					c.Header("Content-Disposition", tc.contentDisposition)
				}
				if tc.setContentLength {
					c.Header("Content-Length", strconv.Itoa(len(tc.body)))
				}
				c.Status(tc.status)
				if len(tc.chunks) > 0 {
					for _, chunk := range tc.chunks {
						if _, err := c.Writer.Write(chunk); err != nil {
							t.Errorf("write chunk: %v", err)
							return
						}
					}
					return
				}
				if len(tc.body) > 0 {
					if _, err := c.Writer.Write(tc.body); err != nil {
						t.Errorf("write body: %v", err)
					}
				}
			})

			req := httptest.NewRequest(tc.method, "/test", nil)
			if tc.acceptEncoding != "" {
				req.Header.Set("Accept-Encoding", tc.acceptEncoding)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if gotEnc := rec.Header().Get("Content-Encoding"); gotEnc != tc.wantEncoding {
				t.Fatalf("Content-Encoding = %q, want %q", gotEnc, tc.wantEncoding)
			}
			if tc.contentDisposition != "" {
				if gotCD := rec.Header().Get("Content-Disposition"); gotCD != tc.contentDisposition {
					t.Fatalf("Content-Disposition = %q, want %q", gotCD, tc.contentDisposition)
				}
			}

			if tc.wantCompressed {
				if !slices.Contains(rec.Header().Values("Vary"), "Accept-Encoding") {
					t.Fatalf("expected Vary to contain Accept-Encoding, got %v", rec.Header().Values("Vary"))
				}
				if cl := rec.Header().Get("Content-Length"); cl != "" {
					t.Fatalf("expected Content-Length to be removed when compressed, got %q", cl)
				}
				gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if err != nil {
					t.Fatalf("gzip.NewReader: %v", err)
				}
				got, err := io.ReadAll(gr)
				if closeErr := gr.Close(); closeErr != nil {
					t.Fatalf("gzip close: %v", closeErr)
				}
				if err != nil {
					t.Fatalf("read gzipped body: %v", err)
				}
				if !bytes.Equal(got, tc.body) {
					t.Fatalf("gunzipped body mismatch: got %d bytes, want %d bytes", len(got), len(tc.body))
				}
				return
			}

			if tc.setContentLength {
				if gotCL, wantCL := rec.Header().Get("Content-Length"), strconv.Itoa(len(tc.body)); gotCL != wantCL {
					t.Fatalf("Content-Length = %q, want %q", gotCL, wantCL)
				}
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.body) {
				t.Fatalf("uncompressed body mismatch: got %d bytes, want %d bytes", rec.Body.Len(), len(tc.body))
			}
		})
	}
}

func TestGzipCSVExport1000RowsWireBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := buildRealisticUsageCSV(1000)

	r := gin.New()
	r.Use(gzipJSON())
	r.GET("/export.csv", func(c *gin.Context) {
		c.Header("Content-Type", "text/csv")
		c.Header("Content-Length", strconv.Itoa(len(payload)))
		c.Header("Content-Disposition", `attachment; filename="llm-usage-model-2026-04-01-2026-04-30.csv"`)
		c.Status(http.StatusOK)
		_, _ = io.Copy(c.Writer, bytes.NewReader(payload))
	})

	rawReq := httptest.NewRequest(http.MethodGet, "/export.csv", nil)
	rawRec := httptest.NewRecorder()
	r.ServeHTTP(rawRec, rawReq)

	gzReq := httptest.NewRequest(http.MethodGet, "/export.csv", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzRec := httptest.NewRecorder()
	r.ServeHTTP(gzRec, gzReq)

	if rawRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("uncompressed request unexpectedly encoded: %q", rawRec.Header().Get("Content-Encoding"))
	}
	if gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", gzRec.Header().Get("Content-Encoding"))
	}
	if gzRec.Header().Get("Content-Length") != "" {
		t.Fatalf("expected Content-Length stripped, got %q", gzRec.Header().Get("Content-Length"))
	}

	gr, err := gzip.NewReader(bytes.NewReader(gzRec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	if closeErr := gr.Close(); closeErr != nil {
		t.Fatalf("gzip close: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	if !bytes.Equal(decoded, payload) {
		t.Fatalf("decoded 1000-row CSV mismatch")
	}

	rawBytes := rawRec.Body.Len()
	gzBytes := gzRec.Body.Len()
	if gzBytes >= rawBytes {
		t.Fatalf("expected gzip wire bytes (%d) < raw wire bytes (%d)", gzBytes, rawBytes)
	}
	t.Logf("1000-row CSV wire bytes: uncompressed=%d B, gzip=%d B (%.2f%% reduction, %.2fx smaller)",
		rawBytes, gzBytes, (1.0-float64(gzBytes)/float64(rawBytes))*100, float64(rawBytes)/float64(gzBytes))
}

func BenchmarkGzipCSVExport1000Rows(b *testing.B) {
	gin.SetMode(gin.TestMode)
	payload := buildRealisticUsageCSV(1000)

	r := gin.New()
	r.Use(gzipJSON())
	r.GET("/export.csv", func(c *gin.Context) {
		c.Header("Content-Type", "text/csv")
		c.Header("Content-Length", strconv.Itoa(len(payload)))
		c.Header("Content-Disposition", `attachment; filename="llm-usage-model-2026-04-01-2026-04-30.csv"`)
		c.Status(http.StatusOK)
		_, _ = io.Copy(c.Writer, bytes.NewReader(payload))
	})

	cases := []struct {
		name           string
		acceptEncoding string
	}{
		{name: "uncompressed", acceptEncoding: ""},
		{name: "gzip", acceptEncoding: "gzip"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			var lastWireBytes int
			b.ResetTimer()
			for b.Loop() {
				req := httptest.NewRequest(http.MethodGet, "/export.csv", nil)
				if tc.acceptEncoding != "" {
					req.Header.Set("Accept-Encoding", tc.acceptEncoding)
				}
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				lastWireBytes = rec.Body.Len()
			}
			b.ReportMetric(float64(lastWireBytes), "wire_bytes/op")
			b.ReportMetric(float64(len(payload)), "raw_bytes/op")
		})
	}
}
