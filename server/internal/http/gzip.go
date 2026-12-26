package http

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

const gzipMinBytes = 2048

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

func gzipJSON() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodHead ||
			!acceptsGzip(c.GetHeader("Accept-Encoding")) ||
			strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/event-stream") {
			c.Next()
			return
		}
		gw := &thresholdGzipWriter{
			ResponseWriter: c.Writer,
			status:         http.StatusOK,
		}
		c.Writer = gw
		defer gw.finish()
		c.Next()
	}
}

func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		enc, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		for param := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil && q <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

type thresholdGzipWriter struct {
	gin.ResponseWriter
	status  int
	wrote   bool
	size    int
	decided bool
	useGzip bool
	buf     bytes.Buffer
	gz      *gzip.Writer
}

func (w *thresholdGzipWriter) Status() int {
	return w.status
}

func (w *thresholdGzipWriter) Written() bool {
	return w.wrote || w.ResponseWriter.Written()
}

func (w *thresholdGzipWriter) Size() int {
	if w.decided && !w.useGzip {
		return w.ResponseWriter.Size()
	}
	return w.size
}

func (w *thresholdGzipWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *thresholdGzipWriter) WriteHeader(code int) {
	if code > 0 && w.status != code {
		w.status = code
	}
	w.wrote = true
	if w.decided && !w.useGzip {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *thresholdGzipWriter) WriteHeaderNow() {
	if !w.decided {
		w.decide(false)
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *thresholdGzipWriter) canCompress() bool {
	if w.status < 200 || w.status == http.StatusNoContent || w.status == http.StatusNotModified {
		return false
	}
	if w.Header().Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, _ := strings.Cut(w.Header().Get("Content-Type"), ";")
	mediaType = strings.TrimSpace(mediaType)
	return strings.EqualFold(mediaType, "application/json") || strings.EqualFold(mediaType, "text/csv")
}

func (w *thresholdGzipWriter) decide(compress bool) {
	if w.decided {
		return
	}
	w.decided = true
	if compress && w.canCompress() {
		w.useGzip = true
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		w.ResponseWriter.WriteHeader(w.status)
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(w.ResponseWriter)
		w.gz = gz
		if w.buf.Len() > 0 {
			_, _ = w.gz.Write(w.buf.Bytes())
			w.buf.Reset()
		}
		return
	}
	if w.wrote || w.buf.Len() > 0 {
		w.ResponseWriter.WriteHeader(w.status)
	}
	if w.buf.Len() > 0 {
		_, _ = w.ResponseWriter.Write(w.buf.Bytes())
		w.buf.Reset()
	}
}

func (w *thresholdGzipWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
	}
	if !w.decided {
		if !w.canCompress() {
			w.decide(false)
			n, err := w.ResponseWriter.Write(p)
			w.size += n
			return n, err
		}
		if w.buf.Len()+len(p) < gzipMinBytes {
			n, err := w.buf.Write(p)
			w.size += n
			return n, err
		}
		w.decide(true)
	}
	if w.useGzip {
		n, err := w.gz.Write(p)
		w.size += n
		return n, err
	}
	n, err := w.ResponseWriter.Write(p)
	w.size += n
	return n, err
}

func (w *thresholdGzipWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *thresholdGzipWriter) Flush() {
	if !w.decided {
		w.decide(false)
	}
	if w.useGzip && w.gz != nil {
		_ = w.gz.Flush()
	}
	w.ResponseWriter.Flush()
}

func (w *thresholdGzipWriter) finish() {
	if !w.decided {
		w.decide(false)
	}
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
	}
}
