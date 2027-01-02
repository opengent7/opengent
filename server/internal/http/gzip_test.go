package http

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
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

func TestContainsFoldASCII(t *testing.T) {
	tests := []struct {
		name   string
		s      string
		needle string
		want   bool
	}{
		{name: "empty needle", s: "abc", needle: "", want: true},
		{name: "empty input", s: "", needle: "text/event-stream", want: false},
		{name: "shorter than needle", s: "application/json", needle: "text/event-stream", want: false},
		{name: "exact lowercase", s: "text/event-stream", needle: "text/event-stream", want: true},
		{name: "exact uppercase", s: "TEXT/EVENT-STREAM", needle: "text/event-stream", want: true},
		{name: "mixed case in list", s: "application/json, Text/Event-Stream;q=0.9", needle: "text/event-stream", want: true},
		{name: "overlap prefix", s: "text/text/event-stream", needle: "text/event-stream", want: true},
		{name: "suffix mismatch", s: "text/event-strea", needle: "text/event-stream", want: false},
		{name: "non-ascii mismatch", s: "text/event-stréam", needle: "text/event-stream", want: false},
		{name: "non-ascii prefix then match", s: "éTEXT/EVENT-STREAM", needle: "text/event-stream", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := containsFoldASCII(tc.s, tc.needle); got != tc.want {
				t.Fatalf("containsFoldASCII(%q, %q) = %v, want %v", tc.s, tc.needle, got, tc.want)
			}
		})
	}

	allocs := testing.AllocsPerRun(100, func() {
		if !containsFoldASCII("application/json, TEXT/EVENT-STREAM;q=0.9", "text/event-stream") {
			t.Fatal("expected match")
		}
	})
	if allocs != 0 {
		t.Fatalf("containsFoldASCII allocated %v times/op, want 0", allocs)
	}
}

type hijackTestRecorder struct {
	*httptest.ResponseRecorder
	hijackErr error
	hijacked  bool
}

func (r *hijackTestRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if r.hijackErr != nil {
		return nil, nil, r.hijackErr
	}
	r.hijacked = true
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, bufio.NewReadWriter(bufio.NewReader(c1), bufio.NewWriter(c1)), nil
}

func TestGzipEdgeCasesAndPoolIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("304 Not Modified and WriteHeader without body", func(t *testing.T) {
		for _, status := range []int{http.StatusNoContent, http.StatusNotModified, http.StatusAccepted} {
			r := gin.New()
			r.Use(gzipJSON())
			r.GET("/empty", func(c *gin.Context) {
				c.Header("Content-Type", "application/json")
				c.Status(status)
			})
			req := httptest.NewRequest(http.MethodGet, "/empty", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != status {
				t.Fatalf("status=%d, want %d", rec.Code, status)
			}
			if rec.Header().Get("Content-Encoding") != "" {
				t.Fatalf("status %d must not set Content-Encoding", status)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("status %d must not write body, got %d bytes", status, rec.Body.Len())
			}
		}
	})

	t.Run("WriteHeaderNow before write disables gzip", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		payload := strings.Repeat("a", gzipMinBytes+512)
		r.GET("/now", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			c.Status(http.StatusAccepted)
			c.Writer.WriteHeaderNow()
			_, _ = c.Writer.WriteString(payload)
		})
		req := httptest.NewRequest(http.MethodGet, "/now", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("status=%d, want 202", rec.Code)
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected uncompressed after WriteHeaderNow, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != payload {
			t.Fatalf("body mismatch: got %d want %d", rec.Body.Len(), len(payload))
		}
	})

	t.Run("Flush before threshold commits uncompressed", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		part1 := `{"chunk":1,"pad":"` + strings.Repeat("x", 100) + `"}`
		part2 := strings.Repeat("y", gzipMinBytes+256)
		r.GET("/flush-early", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(part1)
			c.Writer.Flush()
			_, _ = c.Writer.WriteString(part2)
		})
		req := httptest.NewRequest(http.MethodGet, "/flush-early", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("expected uncompressed after early Flush, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != part1+part2 {
			t.Fatalf("body mismatch: got %d want %d", rec.Body.Len(), len(part1)+len(part2))
		}
	})

	t.Run("Flush after threshold streams valid gzip", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		part1 := `{"a":"` + strings.Repeat("m", gzipMinBytes+128) + `",`
		part2 := `"b":"` + strings.Repeat("n", 1024) + `"}`
		r.GET("/flush-gzip", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(part1)
			c.Writer.Flush()
			_, _ = c.Writer.WriteString(part2)
		})
		req := httptest.NewRequest(http.MethodGet, "/flush-gzip", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip, got %q", rec.Header().Get("Content-Encoding"))
		}
		gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("stdlib gzip.NewReader: %v", err)
		}
		got, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil || string(got) != part1+part2 {
			t.Fatalf("decoded mismatch: err=%v len=%d want=%d", err, len(got), len(part1)+len(part2))
		}
	})

	t.Run("Accept uppercase TEXT/EVENT-STREAM bypasses gzip", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		payload := strings.Repeat("data: ok\n\n", 512)
		r.GET("/sse-upper", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(payload)
		})
		req := httptest.NewRequest(http.MethodGet, "/sse-upper", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("Accept", "application/json, TEXT/EVENT-STREAM")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("uppercase SSE Accept must bypass gzip, got %q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Body.String() != payload {
			t.Fatalf("body mismatch")
		}
	})

	t.Run("Unwrap and Hijack", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		var unwrappedOK bool
		r.GET("/hijack-ok", func(c *gin.Context) {
			uw, ok := c.Writer.(interface{ Unwrap() http.ResponseWriter })
			unwrappedOK = ok && uw.Unwrap() != nil
			conn, _, err := c.Writer.Hijack()
			if err != nil {
				t.Errorf("Hijack failed: %v", err)
				return
			}
			_ = conn.Close()
		})
		r.GET("/hijack-err", func(c *gin.Context) {
			if _, _, err := c.Writer.Hijack(); err == nil {
				t.Error("expected hijack error")
				return
			}
			c.Data(http.StatusOK, "application/json", []byte(strings.Repeat("z", gzipMinBytes+64)))
		})

		recOK := &hijackTestRecorder{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequest(http.MethodGet, "/hijack-ok", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		r.ServeHTTP(recOK, req)
		if !unwrappedOK || !recOK.hijacked {
			t.Fatalf("unwrappedOK=%v hijacked=%v", unwrappedOK, recOK.hijacked)
		}

		recErr := &hijackTestRecorder{
			ResponseRecorder: httptest.NewRecorder(),
			hijackErr:        errors.New("not supported"),
		}
		req2 := httptest.NewRequest(http.MethodGet, "/hijack-err", nil)
		req2.Header.Set("Accept-Encoding", "gzip")
		r.ServeHTTP(recErr, req2)
		if recErr.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("failed hijack must still allow gzip response, got %q", recErr.Header().Get("Content-Encoding"))
		}
	})

	t.Run("Panic restores writer and isolates pooled state", func(t *testing.T) {
		r := gin.New()
		var restoredWriter bool
		r.Use(func(c *gin.Context) {
			outer := c.Writer
			defer func() {
				if p := recover(); p != nil {
					restoredWriter = c.Writer == outer
					if !c.Writer.Written() {
						c.Data(http.StatusInternalServerError, "application/json", []byte(`{"error":"recovered"}`))
					}
				}
			}()
			c.Next()
		})
		r.Use(gzipJSON())
		r.GET("/panic-empty", func(_ *gin.Context) {
			panic("boom-empty")
		})
		r.GET("/panic-buffered", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(`{"secret":"must-not-leak"}`)
			panic("boom-buffered")
		})
		r.GET("/panic-streaming", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(strings.Repeat("p", gzipMinBytes+128))
			panic("boom-streaming")
		})
		r.GET("/clean-small", func(c *gin.Context) {
			c.Data(http.StatusCreated, "application/json", []byte(`{"clean":true}`))
		})

		for _, path := range []string{"/panic-empty", "/panic-buffered"} {
			restoredWriter = false
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if !restoredWriter {
				t.Fatalf("%s: c.Writer was not restored before recovery", path)
			}
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("%s: status=%d, want 500", path, rec.Code)
			}
			if rec.Body.String() != `{"error":"recovered"}` {
				t.Fatalf("%s: body=%q, want recovered error without partial leak", path, rec.Body.String())
			}
		}

		restoredWriter = false
		reqStream := httptest.NewRequest(http.MethodGet, "/panic-streaming", nil)
		reqStream.Header.Set("Accept-Encoding", "gzip")
		recStream := httptest.NewRecorder()
		r.ServeHTTP(recStream, reqStream)
		if !restoredWriter {
			t.Fatal("panic-streaming: c.Writer was not restored before recovery")
		}
		if recStream.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("panic-streaming: expected gzip header already committed")
		}

		reqClean := httptest.NewRequest(http.MethodGet, "/clean-small", nil)
		reqClean.Header.Set("Accept-Encoding", "gzip")
		recClean := httptest.NewRecorder()
		r.ServeHTTP(recClean, reqClean)
		if recClean.Code != http.StatusCreated || recClean.Body.String() != `{"clean":true}` {
			t.Fatalf("post-panic clean request corrupted: code=%d body=%q", recClean.Code, recClean.Body.String())
		}
	})

	t.Run("Concurrent pool reuse across mixed responses", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		large := `{"data":"` + strings.Repeat("concurrent-gzip-", 256) + `"}`
		small := `{"ok":true}`
		r.GET("/large", func(c *gin.Context) {
			c.Data(http.StatusOK, "application/json", []byte(large))
		})
		r.GET("/small", func(c *gin.Context) {
			c.Data(http.StatusCreated, "application/json", []byte(small))
		})
		r.GET("/empty", func(c *gin.Context) {
			c.Status(http.StatusNoContent)
		})

		var wg sync.WaitGroup
		for g := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 64 {
					switch (id + i) % 3 {
					case 0:
						req := httptest.NewRequest(http.MethodGet, "/large", nil)
						req.Header.Set("Accept-Encoding", "gzip")
						rec := httptest.NewRecorder()
						r.ServeHTTP(rec, req)
						if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
							t.Errorf("large status=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
							return
						}
						gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
						if err != nil {
							t.Errorf("gzip reader: %v", err)
							return
						}
						got, err := io.ReadAll(gr)
						_ = gr.Close()
						if err != nil || string(got) != large {
							t.Errorf("large body mismatch: err=%v len=%d", err, len(got))
							return
						}
					case 1:
						req := httptest.NewRequest(http.MethodGet, "/small", nil)
						req.Header.Set("Accept-Encoding", "gzip")
						rec := httptest.NewRecorder()
						r.ServeHTTP(rec, req)
						if rec.Code != http.StatusCreated || rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != small {
							t.Errorf("small mismatch: code=%d enc=%q body=%q", rec.Code, rec.Header().Get("Content-Encoding"), rec.Body.String())
							return
						}
					default:
						req := httptest.NewRequest(http.MethodGet, "/empty", nil)
						req.Header.Set("Accept-Encoding", "gzip")
						rec := httptest.NewRecorder()
						r.ServeHTTP(rec, req)
						if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
							t.Errorf("empty mismatch: code=%d len=%d", rec.Code, rec.Body.Len())
							return
						}
					}
				}
			}(g)
		}
		wg.Wait()
	})

	t.Run("Small response gzip middleware performs zero writer allocations", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		payload := buildSmallJSON512B()
		ct := []string{"application/json; charset=utf-8"}
		r.GET("/zero-alloc", func(c *gin.Context) {
			c.Writer.Header()["Content-Type"] = ct
			c.Status(http.StatusOK)
			_, _ = c.Writer.Write(payload)
		})
		req := httptest.NewRequest(http.MethodGet, "/zero-alloc", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("Accept", "APPLICATION/JSON")
		rw := newBenchCountResponseWriter()

		r.ServeHTTP(rw, req)
		if rw.written != len(payload) {
			t.Fatalf("written=%d want %d", rw.written, len(payload))
		}
		if raceDetectorEnabled() {
			return
		}
		allocs := testing.AllocsPerRun(200, func() {
			rw.Reset()
			r.ServeHTTP(rw, req)
		})
		if allocs != 0 {
			t.Fatalf("small JSON through gzipJSON allocated %v times/op, want 0", allocs)
		}
	})

	t.Run("Wrapped writer panic triggers production recovery HTTP 500", func(t *testing.T) {
		type passthroughGinWriter struct {
			gin.ResponseWriter
		}

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		r := gin.New()
		r.Use(recovery(logger, func(c *gin.Context, _ *slog.Logger, e *errs.Error) {
			c.JSON(http.StatusInternalServerError, gin.H{"code": e.Code, "message": e.Message})
		}))
		r.Use(gzipJSON())
		r.Use(func(c *gin.Context) {
			c.Writer = &passthroughGinWriter{ResponseWriter: c.Writer}
			c.Next()
		})
		r.GET("/wrapped-panic-small", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			c.Status(http.StatusOK)
			_, _ = c.Writer.WriteString(`{"partial":"must-not-appear"}`)
			panic("wrapped-small-boom")
		})
		r.GET("/wrapped-panic-committed", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(strings.Repeat("k", gzipMinBytes+128))
			panic("wrapped-committed-boom")
		})

		req := httptest.NewRequest(http.MethodGet, "/wrapped-panic-small", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("wrapped small panic status = %d, want 500", rec.Code)
		}
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("wrapped small panic must not set Content-Encoding, got %q", rec.Header().Get("Content-Encoding"))
		}
		if strings.Contains(rec.Body.String(), "must-not-appear") {
			t.Fatalf("wrapped small panic leaked uncommitted buffer: %q", rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "internal error") {
			t.Fatalf("wrapped small panic body = %q, want internal error JSON", rec.Body.String())
		}

		req2 := httptest.NewRequest(http.MethodGet, "/wrapped-panic-committed", nil)
		req2.Header.Set("Accept-Encoding", "gzip")
		rec2 := httptest.NewRecorder()
		r.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("wrapped committed panic status = %d, want 200 (headers already sent)", rec2.Code)
		}
		if rec2.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("wrapped committed panic Content-Encoding = %q, want gzip", rec2.Header().Get("Content-Encoding"))
		}
		if strings.Contains(rec2.Body.String(), "internal error") {
			t.Fatalf("recovery must not append 500 body to already-committed gzip stream")
		}
	})

	t.Run("Zero plaintext response retention across pooled writers", func(t *testing.T) {
		r := gin.New()
		r.Use(gzipJSON())
		var inspected *thresholdGzipWriter
		r.Use(func(c *gin.Context) {
			if gw, ok := c.Writer.(*thresholdGzipWriter); ok {
				inspected = gw
			}
			c.Next()
		})

		largeSecret := "TENANT-A-LARGE-SECRET-9f8e7d6c5b4a"
		largeBody := `{"secret":"` + strings.Repeat(largeSecret, 128) + `"}`
		smallSecret := "TENANT-A-SMALL-SECRET-1a2b3c4d5e6f"
		smallBody := `{"secret":"` + smallSecret + `"}`

		r.GET("/secret-large", func(c *gin.Context) {
			c.Data(http.StatusOK, "application/json", []byte(largeBody))
		})
		r.GET("/secret-small", func(c *gin.Context) {
			c.Data(http.StatusOK, "application/json", []byte(smallBody))
		})
		r.GET("/secret-chunked", func(c *gin.Context) {
			c.Header("Content-Type", "application/json")
			_, _ = c.Writer.WriteString(smallBody)
			_, _ = c.Writer.WriteString(strings.Repeat("x", gzipMinBytes))
		})

		for _, tc := range []struct {
			path       string
			secret     string
			compressed bool
		}{
			{path: "/secret-large", secret: largeSecret, compressed: true},
			{path: "/secret-small", secret: smallSecret, compressed: false},
			{path: "/secret-chunked", secret: smallSecret, compressed: true},
		} {
			inspected = nil
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if tc.compressed && rec.Header().Get("Content-Encoding") != "gzip" {
				t.Fatalf("%s: expected gzip", tc.path)
			}
			if inspected == nil {
				t.Fatalf("%s: expected thresholdGzipWriter", tc.path)
			}
			if inspected.gz != nil {
				t.Fatalf("%s: pooled thresholdGzipWriter retained non-nil gzip.Writer", tc.path)
			}
			if bytes.Contains(inspected.buf[:], []byte(tc.secret)) {
				t.Fatalf("%s: pooled thresholdGzipWriter.buf retained secret bytes", tc.path)
			}
			for i, b := range inspected.buf {
				if b != 0 {
					t.Fatalf("%s: pooled thresholdGzipWriter.buf[%d] = %d, want 0", tc.path, i, b)
				}
			}
		}
	})
}

func raceDetectorEnabled() bool {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range bi.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}
