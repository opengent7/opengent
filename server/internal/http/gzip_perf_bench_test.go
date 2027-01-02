package http

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
)

type benchCountResponseWriter struct {
	header  http.Header
	status  int
	written int
}

func newBenchCountResponseWriter() *benchCountResponseWriter {
	return &benchCountResponseWriter{
		header: make(http.Header, 8),
	}
}

func (w *benchCountResponseWriter) Reset() {
	clear(w.header)
	w.status = 0
	w.written = 0
}

func (w *benchCountResponseWriter) Header() http.Header {
	return w.header
}

func (w *benchCountResponseWriter) WriteHeader(code int) {
	w.status = code
}

func (w *benchCountResponseWriter) Write(p []byte) (int, error) {
	w.written += len(p)
	return len(p), nil
}

func (w *benchCountResponseWriter) Flush() {}

func buildRealisticJSONPayload(targetBytes int) []byte {
	var buf bytes.Buffer
	buf.Grow(targetBytes + 512)
	buf.WriteString(`{"items":[`)
	models := []string{"claude-sonnet-4-5", "gpt-5.4", "gemini-2.5-pro", "deepseek-r1"}
	statuses := []string{"running", "ready", "stopped", "provisioning"}
	for i := 0; buf.Len() < targetBytes; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		fmt.Fprintf(
			&buf,
			`{"id":"inst_%06d","tenant":"tenant-%02d","project":"project-%03d","model":"%s","status":"%s","region":"us-west-%d","input_tokens":%d,"output_tokens":%d,"cache_read_tokens":%d,"latency_ms":%.1f,"created_at":"2026-12-%02dT%02d:%02d:00Z"}`,
			i, i%10, i%50, models[i%len(models)], statuses[i%len(statuses)], i%4,
			85000+i*137, 24000+i*53, 42000+i*89, 120.5+float64(i%300)*0.5,
			1+i%28, i%24, i%60,
		)
	}
	buf.WriteString(`],"total":10000}`)
	return buf.Bytes()
}

func buildRealisticCSVPayload(targetBytes int) []byte {
	rows := max(targetBytes/150, 10)
	payload := buildRealisticUsageCSV(rows)
	for len(payload) < targetBytes {
		rows = rows * 5 / 4
		payload = buildRealisticUsageCSV(rows)
	}
	return payload
}

func buildSmallJSON512B() []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"id":"inst_000042","tenant":"tenant-01","project":"project-007","status":"running","region":"us-west-2","model":"claude-sonnet-4-5","endpoints":{"http":"https://inst-000042.opengent.internal","ws":"wss://inst-000042.opengent.internal/ws"},"quota":{"cpu_millicores":4000,"memory_mib":8192,"disk_gib":50},"tags":["prod","coding-agent","managed"],"updated_at":"2026-12-31T23:59:59Z","note":"`)
	for buf.Len() < 510 {
		buf.WriteByte('x')
	}
	buf.WriteString(`"}`)
	return buf.Bytes()
}

func BenchmarkPerf10WH_Gzip(b *testing.B) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name           string
		contentType    string
		payload        []byte
		wantCompressed bool
	}{
		{
			name:           "JSON_100KiB",
			contentType:    "application/json; charset=utf-8",
			payload:        buildRealisticJSONPayload(100 * 1024),
			wantCompressed: true,
		},
		{
			name:           "JSON_2MiB",
			contentType:    "application/json; charset=utf-8",
			payload:        buildRealisticJSONPayload(2 * 1024 * 1024),
			wantCompressed: true,
		},
		{
			name:           "CSV_100KiB",
			contentType:    "text/csv; charset=utf-8",
			payload:        buildRealisticCSVPayload(100 * 1024),
			wantCompressed: true,
		},
		{
			name:           "CSV_2MiB",
			contentType:    "text/csv; charset=utf-8",
			payload:        buildRealisticCSVPayload(2 * 1024 * 1024),
			wantCompressed: true,
		},
		{
			name:           "SmallJSON_512B",
			contentType:    "application/json; charset=utf-8",
			payload:        buildSmallJSON512B(),
			wantCompressed: false,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			r := gin.New()
			r.Use(gzipJSON())
			r.GET("/payload", func(c *gin.Context) {
				c.Header("Content-Type", tc.contentType)
				c.Header("Content-Length", strconv.Itoa(len(tc.payload)))
				c.Status(http.StatusOK)
				_, _ = c.Writer.Write(tc.payload)
			})

			checkReq := httptest.NewRequest(http.MethodGet, "/payload", nil)
			checkReq.Header.Set("Accept-Encoding", "gzip")
			checkReq.Header.Set("Accept", "application/json")
			checkRec := httptest.NewRecorder()
			r.ServeHTTP(checkRec, checkReq)
			if checkRec.Code != http.StatusOK {
				b.Fatalf("sanity status = %d, want 200", checkRec.Code)
			}
			if tc.wantCompressed {
				if checkRec.Header().Get("Content-Encoding") != "gzip" {
					b.Fatalf("expected gzip Content-Encoding, got %q", checkRec.Header().Get("Content-Encoding"))
				}
				gr, err := gzip.NewReader(bytes.NewReader(checkRec.Body.Bytes()))
				if err != nil {
					b.Fatalf("stdlib gzip.NewReader: %v", err)
				}
				decoded, err := io.ReadAll(gr)
				_ = gr.Close()
				if err != nil || !bytes.Equal(decoded, tc.payload) {
					b.Fatalf("decoded payload mismatch: err=%v len=%d want=%d", err, len(decoded), len(tc.payload))
				}
			} else {
				if checkRec.Header().Get("Content-Encoding") != "" {
					b.Fatalf("expected uncompressed response, got %q", checkRec.Header().Get("Content-Encoding"))
				}
				if !bytes.Equal(checkRec.Body.Bytes(), tc.payload) {
					b.Fatalf("small payload mismatch")
				}
			}

			req := httptest.NewRequest(http.MethodGet, "/payload", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			req.Header.Set("Accept", "application/json")
			rw := newBenchCountResponseWriter()

			b.ReportAllocs()
			b.SetBytes(int64(len(tc.payload)))
			var lastWire int
			b.ResetTimer()
			for b.Loop() {
				rw.Reset()
				r.ServeHTTP(rw, req)
				lastWire = rw.written
			}
			b.ReportMetric(float64(lastWire), "wire_bytes/op")
			b.ReportMetric(float64(len(tc.payload)), "raw_bytes/op")
			b.ReportMetric(float64(lastWire)/float64(len(tc.payload)), "ratio")
		})
	}
}
