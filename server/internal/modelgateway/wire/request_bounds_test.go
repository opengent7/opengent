// 来源：yetone/magpie internal/gateway/request_bounds_test.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package wire

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func boundedHandler(limits Limits) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, status, err := ReadRequestBody(w, r, limits)
		if err != nil {
			WriteError(w, Chat, status, errs.CodeInvalidArgument, err.Error())
			return
		}
		_, _ = w.Write(body)
	}
}

func TestRequestBodyTooLarge(t *testing.T) {
	for _, proto := range Protocols() {
		t.Run(string(proto), func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
			r.ContentLength = 129 << 20
			w := httptest.NewRecorder()
			_, status, err := ReadRequestBody(w, r, Limits{})
			if err == nil {
				t.Fatal("oversized body accepted")
			}
			WriteError(w, proto, status, errs.CodePayloadTooLarge, err.Error())
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413", w.Code)
			}
		})
	}
}

func TestRequestBodySocketTimeout(t *testing.T) {
	gw := httptest.NewServer(boundedHandler(Limits{ReadTimeout: 40 * time.Millisecond}))
	defer gw.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 20\r\n\r\n{")
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("slow body: status %d", res.StatusCode)
	}
}

type headerTimeoutReader struct{}

func (headerTimeoutReader) Read([]byte) (int, error) {
	return 0, &net.DNSError{Err: "SECRET_TIMEOUT_DETAIL", IsTimeout: true}
}

func TestGzipHeaderTimeout(t *testing.T) {
	for _, encoding := range []string{"gzip", "x-gzip"} {
		t.Run(encoding, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", headerTimeoutReader{})
			r.Header.Set("Content-Encoding", encoding)
			_, status, err := ReadRequestBody(httptest.NewRecorder(), r, Limits{})
			if status != http.StatusRequestTimeout || !errors.Is(err, ErrBodyTimeout) {
				t.Fatalf("gzip header timeout: status %d, error %v", status, err)
			}
			if strings.Contains(err.Error(), "SECRET_") {
				t.Fatal("timeout error contains reader details")
			}
		})
	}
}

func TestRequestBodyDeadlineCleared(t *testing.T) {
	var connections atomic.Int64
	gw := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadlines := []time.Time{}
		_, _, err := ReadRequestBody(deadlineRecorder{w, &deadlines}, r, Limits{ReadTimeout: 30 * time.Millisecond})
		if len(deadlines) < 2 || deadlines[0].IsZero() || !deadlines[len(deadlines)-1].IsZero() {
			t.Errorf("body deadline was not cleared: %v", deadlines)
		}
		if err != nil {
			return
		}
		_, _ = io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(w, "last\n")
	}))
	gw.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	gw.Start()
	defer gw.Close()
	for range 2 {
		res, err := gw.Client().Post(gw.URL, "application/json", strings.NewReader("abc"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || string(b) != "first\nlast\n" {
			t.Fatalf("long response = %q, %v", b, err)
		}
	}
	if n := connections.Load(); n != 1 {
		t.Fatalf("streaming deadline broke keepalive: %d connections", n)
	}
}

func TestExpandedBodyBound(t *testing.T) {
	for _, enc := range []string{"gzip", "zstd"} {
		t.Run(enc, func(t *testing.T) {
			var compressed bytes.Buffer
			if enc == "gzip" {
				zw := gzip.NewWriter(&compressed)
				_, _ = zw.Write(bytes.Repeat([]byte("x"), 2048))
				_ = zw.Close()
			} else {
				zw, err := zstd.NewWriter(&compressed)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = zw.Write(bytes.Repeat([]byte("x"), 2048))
				_ = zw.Close()
			}
			r := httptest.NewRequest(http.MethodPost, "/responses", &compressed)
			r.Header.Set("Content-Encoding", enc)
			w := httptest.NewRecorder()
			boundedHandler(Limits{Body: 1024})(w, r)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("inflated %s: status %d", enc, w.Code)
			}
		})
	}
}

func TestDecodedBodyWithinBound(t *testing.T) {
	var compressed bytes.Buffer
	zw, err := zstd.NewWriter(&compressed)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = zw.Write([]byte(`{"model":"m"}`))
	_ = zw.Close()
	r := httptest.NewRequest(http.MethodPost, "/", &compressed)
	r.Header.Set("Content-Encoding", "zstd")
	body, _, err := ReadRequestBody(httptest.NewRecorder(), r, Limits{Body: 1024})
	if err != nil || string(body) != `{"model":"m"}` || r.Header.Get("Content-Encoding") != "" {
		t.Fatalf("zstd body %q, %v, encoding %q", body, err, r.Header.Get("Content-Encoding"))
	}
}

func TestUnsupportedEncodingNotEchoed(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x"))
	r.Header.Set("Content-Encoding", "SECRET_ENCODING")
	w := httptest.NewRecorder()
	boundedHandler(Limits{})(w, r)
	if w.Code != http.StatusUnsupportedMediaType || strings.Contains(w.Body.String(), "SECRET_ENCODING") {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func TestRequestBodyUnknownLength(t *testing.T) {
	for _, size := range []int{16, 17} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", size)))
		r.ContentLength = -1
		w := httptest.NewRecorder()
		body, status, err := ReadRequestBody(w, r, Limits{Body: 16})
		if size == 16 && (err != nil || len(body) != size) {
			t.Fatalf("exact limit: %d, %v", len(body), err)
		}
		if size == 17 && (err == nil || status != http.StatusRequestEntityTooLarge) {
			t.Fatalf("unknown length overflow: %d, %v", status, err)
		}
	}
}

func TestRequestBodyReadError(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Body = io.NopCloser(io.MultiReader(strings.NewReader("abc"), failedBodyReader{}))
	w := httptest.NewRecorder()
	if _, status, err := ReadRequestBody(w, r, Limits{}); err == nil || status != http.StatusBadRequest {
		t.Fatalf("read failure: status %d", status)
	}
}

type failedBodyReader struct{}

func (failedBodyReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type deadlineRecorder struct {
	http.ResponseWriter
	deadlines *[]time.Time
}

func (w deadlineRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w deadlineRecorder) SetReadDeadline(at time.Time) error {
	*w.deadlines = append(*w.deadlines, at)
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
}

func TestRejectedBodySocketDoesNotDrain(t *testing.T) {
	gw := httptest.NewServer(boundedHandler(Limits{Body: 4}))
	defer gw.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 20\r\n\r\n{")
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("rejected slow input: status %d", res.StatusCode)
	}
}

func TestPooledDecodersSafeAfterErrorsAndConcurrentUse(t *testing.T) {
	compress := func(enc string, payload []byte) []byte {
		var buf bytes.Buffer
		if enc == "gzip" {
			gw := gzip.NewWriter(&buf)
			_, _ = gw.Write(payload)
			_ = gw.Close()
		} else {
			zw, err := zstd.NewWriter(&buf)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = zw.Write(payload)
			_ = zw.Close()
		}
		return buf.Bytes()
	}

	for _, enc := range []string{"zstd", "gzip"} {
		t.Run(enc, func(t *testing.T) {
			validPayload := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hello world"}]}`)
			validComp := compress(enc, validPayload)
			bombComp := compress(enc, bytes.Repeat([]byte("a"), 4096))

			rBad := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte("not-compressed-data")))
			rBad.Header.Set("Content-Encoding", enc)
			if _, status, err := ReadRequestBody(httptest.NewRecorder(), rBad, Limits{Body: 1024}); err == nil || status != http.StatusBadRequest {
				t.Fatalf("corrupt %s: status=%d err=%v", enc, status, err)
			}

			rBomb := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(bombComp))
			rBomb.Header.Set("Content-Encoding", enc)
			if _, status, err := ReadRequestBody(httptest.NewRecorder(), rBomb, Limits{Body: 512}); err == nil || status != http.StatusRequestEntityTooLarge {
				t.Fatalf("bomb %s: status=%d err=%v", enc, status, err)
			}

			for range 8 {
				rOK := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(validComp))
				rOK.Header.Set("Content-Encoding", enc)
				rOK.ContentLength = int64(len(validComp))
				got, status, err := ReadRequestBody(httptest.NewRecorder(), rOK, Limits{Body: 1024})
				if err != nil || status != 0 || !bytes.Equal(got, validPayload) {
					t.Fatalf("post-error valid %s: status=%d err=%v got=%q", enc, status, err, got)
				}
			}
		})
	}
}

type trickleBody struct {
	interval time.Duration
	closed   atomic.Bool
}

func (b *trickleBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	time.Sleep(b.interval)
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	p[0] = 'a'
	return 1, nil
}

func (b *trickleBody) Close() error {
	b.closed.Store(true)
	return nil
}

func TestRequestBodyMaxReadDurationCapsSlowTrickleAndUnsupportedDeadline(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", &trickleBody{interval: 15 * time.Millisecond})
	w := httptest.NewRecorder()
	_, status, err := ReadRequestBody(w, r, Limits{
		Body:            1024,
		ReadTimeout:     50 * time.Millisecond,
		MaxReadDuration: 80 * time.Millisecond,
	})
	if status != http.StatusRequestTimeout || !errors.Is(err, ErrBodyTimeout) {
		t.Fatalf("expected 408 ErrBodyTimeout on slow trickle with unsupported SetReadDeadline, got status=%d err=%v", status, err)
	}
}

func TestRequestBodyUnsupportedDeadlineEnforcesIdleTimeout(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	r := httptest.NewRequest(http.MethodPost, "/", pr)
	w := httptest.NewRecorder()
	_, status, err := ReadRequestBody(w, r, Limits{
		Body:            1024,
		ReadTimeout:     40 * time.Millisecond,
		MaxReadDuration: 200 * time.Millisecond,
	})
	if status != http.StatusRequestTimeout || !errors.Is(err, ErrBodyTimeout) {
		t.Fatalf("expected 408 ErrBodyTimeout on stalled reader without SetReadDeadline, got status=%d err=%v", status, err)
	}
}

type pacedChunkBody struct {
	chunks int
	delay  time.Duration
	sent   int
}

func (b *pacedChunkBody) Read(p []byte) (int, error) {
	if b.sent >= b.chunks {
		return 0, io.EOF
	}
	if b.delay > 0 {
		time.Sleep(b.delay)
	}
	b.sent++
	p[0] = 'x'
	return 1, nil
}

func (b *pacedChunkBody) Close() error { return nil }

type scriptedChunk struct {
	delay time.Duration
	data  string
}

type scriptedBody struct {
	steps  []scriptedChunk
	idx    int
	closed atomic.Bool
}

func (b *scriptedBody) Read(p []byte) (int, error) {
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if b.idx >= len(b.steps) {
		return 0, io.EOF
	}
	step := b.steps[b.idx]
	b.idx++
	if step.delay > 0 {
		time.Sleep(step.delay)
	}
	if b.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	n := copy(p, step.data)
	return n, nil
}

func (b *scriptedBody) Close() error {
	b.closed.Store(true)
	return nil
}

type slowDeadlineResponseWriter struct {
	http.ResponseWriter
	delay time.Duration
	err   error
	first atomic.Bool
}

func (w *slowDeadlineResponseWriter) SetReadDeadline(time.Time) error {
	if w.first.CompareAndSwap(false, true) && w.delay > 0 {
		time.Sleep(w.delay)
	}
	return w.err
}

func TestIdleBodyThrottlesFastReadsAndExtendsSlowReads(t *testing.T) {
	t.Run("netconn_fast_2mb_throttled", func(t *testing.T) {
		payload := bytes.Repeat([]byte("a"), 2<<20)
		var calls atomic.Int64
		w := &countingDeadlineResponseWriter{hdr: make(http.Header, 2), calls: &calls}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", &fixedChunkBody{data: payload, chunk: 1024})
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = int64(len(payload))
		got, status, err := ReadRequestBody(w, req, Limits{
			Body:            4 << 20,
			ReadTimeout:     60 * time.Second,
			MaxReadDuration: 240 * time.Second,
		})
		if err != nil || status != 0 || len(got) != len(payload) {
			t.Fatalf("ReadRequestBody failed: status=%d len=%d err=%v", status, len(got), err)
		}
		if n := calls.Load(); n != 2 {
			t.Fatalf("SetReadDeadline called %d times for fast 2MB read, want 2", n)
		}
	})

	t.Run("http2_timer_fast_2mb_throttled", func(t *testing.T) {
		payload := bytes.Repeat([]byte("a"), 2<<20)
		start := time.Now()
		var timedOut atomic.Bool
		ib := &idleBody{
			ReadCloser:    &fixedChunkBody{data: payload, chunk: 1024},
			start:         start,
			idle:          60 * time.Second,
			totalDeadline: start.Add(240 * time.Second),
			useTimer:      true,
			timedOut:      &timedOut,
		}
		ib.armTimer()
		defer ib.stopTimer()
		buf := make([]byte, 1024)
		total := 0
		for {
			n, err := ib.Read(buf)
			total += n
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("Read failed: %v", err)
			}
		}
		if total != len(payload) {
			t.Fatalf("total = %d, want %d", total, len(payload))
		}
		ib.timerMu.Lock()
		ext := ib.extendCount
		ib.timerMu.Unlock()
		if ext != 0 {
			t.Fatalf("extendCount = %d for fast 2MB timer read, want 0", ext)
		}
	})

	t.Run("slow_legitimate_chunks_extend_deadline_past_single_idle_window", func(t *testing.T) {
		for _, useTimer := range []bool{false, true} {
			name := "netconn"
			if useTimer {
				name = "timer"
			}
			t.Run(name, func(t *testing.T) {
				body := &pacedChunkBody{chunks: 5, delay: 15 * time.Millisecond}
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", body)
				var calls atomic.Int64
				var w http.ResponseWriter
				if useTimer {
					w = httptest.NewRecorder()
				} else {
					w = &countingDeadlineResponseWriter{hdr: make(http.Header, 2), calls: &calls}
				}
				got, status, err := ReadRequestBody(w, req, Limits{
					Body:            1024,
					ReadTimeout:     45 * time.Millisecond,
					MaxReadDuration: 300 * time.Millisecond,
				})
				if err != nil || status != 0 || len(got) != 5 {
					t.Fatalf("slow valid stream failed: status=%d len=%d err=%v", status, len(got), err)
				}
			})
		}
	})

	t.Run("sf1_no_false_408_near_idle_boundary_timer", func(t *testing.T) {
		body := &scriptedBody{steps: []scriptedChunk{
			{delay: 35 * time.Millisecond, data: "ab"},
			{delay: 80 * time.Millisecond, data: "cd"},
		}}
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", body)
		got, status, err := ReadRequestBody(httptest.NewRecorder(), req, Limits{
			Body:            1024,
			ReadTimeout:     100 * time.Millisecond,
			MaxReadDuration: 500 * time.Millisecond,
		})
		if err != nil || status != 0 || string(got) != "abcd" {
			t.Fatalf("expected valid chunk within idle window to succeed, got status=%d body=%q err=%v", status, got, err)
		}
	})

	t.Run("sf1_no_false_408_near_idle_boundary_tcp_socket", func(t *testing.T) {
		gw := httptest.NewServer(boundedHandler(Limits{
			Body:            1024,
			ReadTimeout:     120 * time.Millisecond,
			MaxReadDuration: 600 * time.Millisecond,
		}))
		defer gw.Close()
		conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 4\r\n\r\n")
		time.Sleep(40 * time.Millisecond)
		_, _ = conn.Write([]byte("ab"))
		time.Sleep(95 * time.Millisecond)
		_, _ = conn.Write([]byte("cd"))
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || string(b) != "abcd" {
			t.Fatalf("tcp slow-but-within-idle failed: status=%d body=%q", res.StatusCode, b)
		}
	})

	t.Run("sf1_tcp_socket_stalled_after_chunk_times_out_at_idle_not_total", func(t *testing.T) {
		gw := httptest.NewServer(boundedHandler(Limits{
			Body:            1024,
			ReadTimeout:     50 * time.Millisecond,
			MaxReadDuration: 500 * time.Millisecond,
		}))
		defer gw.Close()
		conn, err := net.Dial("tcp", strings.TrimPrefix(gw.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		start := time.Now()
		_, _ = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 20\r\n\r\n{")
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		elapsed := time.Since(start)
		if res.StatusCode != http.StatusRequestTimeout {
			t.Fatalf("expected 408 on stalled socket, got %d", res.StatusCode)
		}
		if elapsed > 300*time.Millisecond {
			t.Fatalf("socket idle timeout took %v, expected near 50ms rather than 500ms total", elapsed)
		}
	})

	t.Run("sf2_slow_set_read_deadline_does_not_extend_deadline", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			err     error
			delay   time.Duration
			idle    time.Duration
			maxWait time.Duration
		}{
			{"unsupported_exceeds_idle", http.ErrNotSupported, 70 * time.Millisecond, 50 * time.Millisecond, 110 * time.Millisecond},
			{"unsupported_partial_elapsed", http.ErrNotSupported, 45 * time.Millisecond, 90 * time.Millisecond, 150 * time.Millisecond},
			{"supported_exceeds_idle", nil, 70 * time.Millisecond, 50 * time.Millisecond, 110 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pr, pw := io.Pipe()
				defer func() { _ = pw.Close() }()
				req := httptest.NewRequest(http.MethodPost, "/v1/messages", pr)
				w := &slowDeadlineResponseWriter{
					ResponseWriter: httptest.NewRecorder(),
					delay:          tc.delay,
					err:            tc.err,
				}
				start := time.Now()
				_, status, err := ReadRequestBody(w, req, Limits{
					Body:            1024,
					ReadTimeout:     tc.idle,
					MaxReadDuration: 400 * time.Millisecond,
				})
				elapsed := time.Since(start)
				if status != http.StatusRequestTimeout || !errors.Is(err, ErrBodyTimeout) {
					t.Fatalf("expected 408 ErrBodyTimeout, got status=%d err=%v", status, err)
				}
				if elapsed > tc.maxWait {
					t.Fatalf("timeout elapsed %v > maxWait %v (deadline was extended)", elapsed, tc.maxWait)
				}
			})
		}
	})

	t.Run("short_20ms_idle_timeout_enforced_after_initial_chunk", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()
		go func() {
			_, _ = pw.Write([]byte("a"))
		}()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", pr)
		start := time.Now()
		_, status, err := ReadRequestBody(httptest.NewRecorder(), req, Limits{
			Body:            1024,
			ReadTimeout:     25 * time.Millisecond,
			MaxReadDuration: 200 * time.Millisecond,
		})
		elapsed := time.Since(start)
		if status != http.StatusRequestTimeout || !errors.Is(err, ErrBodyTimeout) {
			t.Fatalf("expected 408 ErrBodyTimeout, got status=%d err=%v", status, err)
		}
		if elapsed > 150*time.Millisecond {
			t.Fatalf("idle timeout took %v, expected close to 25ms", elapsed)
		}
	})
}
