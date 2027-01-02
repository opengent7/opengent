package http

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/gzip"
)

const gzipMinBytes = 2048

var thresholdGzipWriterPool = sync.Pool{
	New: func() any {
		return &thresholdGzipWriter{}
	},
}

func gzipJSON() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodHead ||
			!acceptsGzip(c.GetHeader("Accept-Encoding")) ||
			containsFoldASCII(c.GetHeader("Accept"), "text/event-stream") {
			c.Next()
			return
		}
		origWriter := c.Writer
		gw := thresholdGzipWriterPool.Get().(*thresholdGzipWriter)
		gw.ResponseWriter = origWriter
		gw.status = http.StatusOK
		c.Writer = gw
		completed := false
		defer func() {
			if completed {
				gw.finish()
			} else {
				gw.abort()
			}
			if c.Writer == gw {
				c.Writer = origWriter
				gw.reset()
				thresholdGzipWriterPool.Put(gw)
			}
		}()
		c.Next()
		completed = true
	}
}

func containsFoldASCII(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerNeedle[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if b != first {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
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
	aborted bool
	bufLen  int
	gz      *gzip.Writer
	buf     [gzipMinBytes]byte
}

func (w *thresholdGzipWriter) reset() {
	if w.bufLen > 0 {
		clear(w.buf[:w.bufLen])
		w.bufLen = 0
	}
	w.ResponseWriter = nil
	w.status = 0
	w.wrote = false
	w.size = 0
	w.decided = false
	w.useGzip = false
	w.aborted = false
	w.gz = nil
}

func (w *thresholdGzipWriter) Status() int {
	if w.aborted {
		return w.ResponseWriter.Status()
	}
	return w.status
}

func (w *thresholdGzipWriter) Written() bool {
	if w.aborted {
		return w.ResponseWriter.Written()
	}
	return w.wrote || w.ResponseWriter.Written()
}

func (w *thresholdGzipWriter) Size() int {
	if w.aborted || (w.decided && !w.useGzip) {
		return w.ResponseWriter.Size()
	}
	return w.size
}

func (w *thresholdGzipWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *thresholdGzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := w.ResponseWriter.Hijack()
	if err == nil {
		w.decided = true
		if w.bufLen > 0 {
			clear(w.buf[:w.bufLen])
			w.bufLen = 0
		}
	}
	return conn, rw, err
}

func (w *thresholdGzipWriter) WriteHeader(code int) {
	if w.aborted {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if w.decided {
		if !w.useGzip {
			w.ResponseWriter.WriteHeader(code)
			w.status = w.ResponseWriter.Status()
		}
		return
	}
	if code > 0 {
		w.status = code
	}
	w.wrote = true
}

func (w *thresholdGzipWriter) WriteHeaderNow() {
	if w.aborted {
		w.ResponseWriter.WriteHeaderNow()
		return
	}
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
		gz, _ := gzip.NewWriterLevel(w.ResponseWriter, gzip.BestSpeed)
		w.gz = gz
		if w.bufLen > 0 {
			_, _ = w.gz.Write(w.buf[:w.bufLen])
			clear(w.buf[:w.bufLen])
			w.bufLen = 0
		}
		return
	}
	if w.wrote || w.bufLen > 0 {
		w.ResponseWriter.WriteHeader(w.status)
	}
	if w.bufLen > 0 {
		_, _ = w.ResponseWriter.Write(w.buf[:w.bufLen])
		clear(w.buf[:w.bufLen])
		w.bufLen = 0
	}
}

func (w *thresholdGzipWriter) Write(p []byte) (int, error) {
	if w.aborted {
		return w.ResponseWriter.Write(p)
	}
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
		if w.bufLen+len(p) < gzipMinBytes {
			n := copy(w.buf[w.bufLen:], p)
			w.bufLen += n
			w.size += n
			return n, nil
		}
		w.decide(true)
	}
	if w.useGzip {
		if w.gz == nil {
			return 0, io.ErrClosedPipe
		}
		n, err := w.gz.Write(p)
		w.size += n
		return n, err
	}
	n, err := w.ResponseWriter.Write(p)
	w.size += n
	return n, err
}

func (w *thresholdGzipWriter) WriteString(s string) (int, error) {
	if w.aborted {
		return w.ResponseWriter.WriteString(s)
	}
	if !w.wrote {
		w.wrote = true
	}
	if !w.decided {
		if !w.canCompress() {
			w.decide(false)
			n, err := w.ResponseWriter.WriteString(s)
			w.size += n
			return n, err
		}
		if w.bufLen+len(s) < gzipMinBytes {
			n := copy(w.buf[w.bufLen:], s)
			w.bufLen += n
			w.size += n
			return n, nil
		}
		w.decide(true)
	}
	if w.useGzip {
		if w.gz == nil {
			return 0, io.ErrClosedPipe
		}
		n, err := io.WriteString(w.gz, s)
		w.size += n
		return n, err
	}
	n, err := w.ResponseWriter.WriteString(s)
	w.size += n
	return n, err
}

func (w *thresholdGzipWriter) Flush() {
	if w.aborted {
		w.ResponseWriter.Flush()
		return
	}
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
		w.gz = nil
	}
}

func (w *thresholdGzipWriter) abort() {
	if w.bufLen > 0 {
		clear(w.buf[:w.bufLen])
		w.bufLen = 0
	}
	w.gz = nil
	w.aborted = true
	w.useGzip = false
	if !w.decided {
		w.decided = true
		w.wrote = false
		w.status = 0
		w.size = -1
	}
}
