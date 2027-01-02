// 来源：yetone/magpie internal/gateway/request_bounds.go 与 body_text.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// 注：net.Conn 的读截止时间只接受墙钟绝对时间，因此此处直接使用 time.Now 而非 pkg/clock。

package wire

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

const (
	DefaultBodyLimit   = 128 << 20
	DefaultBodyTimeout = 60 * time.Second
	maxInitialReadCap  = 4 << 20
)

var (
	ErrBodyTooLarge = errors.New("request body exceeds gateway limit")
	ErrBodyTimeout  = errors.New("request body read timed out")
	ErrBodyEncoding = errors.New("unsupported Content-Encoding; send the body as identity, gzip or zstd")
	ErrBodyRead     = errors.New("could not read request body")
)

type Limits struct {
	Body            int64
	ReadTimeout     time.Duration
	MaxReadDuration time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.Body <= 0 {
		l.Body = DefaultBodyLimit
	}
	if l.ReadTimeout <= 0 {
		l.ReadTimeout = DefaultBodyTimeout
	}
	if l.MaxReadDuration <= 0 {
		l.MaxReadDuration = l.ReadTimeout * 4
	}
	if l.MaxReadDuration < l.ReadTimeout {
		l.MaxReadDuration = l.ReadTimeout
	}
	return l
}

type idleBody struct {
	io.ReadCloser
	controller       *http.ResponseController
	start            time.Time
	idle             time.Duration
	totalDeadline    time.Time
	useTimer         bool
	timedOut         *atomic.Bool
	lastActivityNano atomic.Int64
	timerMu          sync.Mutex
	timer            *time.Timer
	stopped          bool
	extendCount      int
}

func (b *idleBody) deadlineFor(offsetNano int64) time.Time {
	if offsetNano < 0 {
		offsetNano = 0
	}
	d := b.start.Add(time.Duration(offsetNano) + b.idle)
	if !b.totalDeadline.IsZero() && d.After(b.totalDeadline) {
		return b.totalDeadline
	}
	return d
}

func (b *idleBody) fireTimeoutLocked() {
	b.stopped = true
	if b.timedOut != nil {
		b.timedOut.Store(true)
	}
	if b.useTimer {
		_ = b.Close()
		return
	}
	if b.controller != nil {
		_ = b.controller.SetReadDeadline(time.Now())
	}
}

func (b *idleBody) onTimer() {
	b.timerMu.Lock()
	defer b.timerMu.Unlock()
	if b.stopped {
		return
	}
	deadline := b.deadlineFor(b.lastActivityNano.Load())
	if rem := time.Until(deadline); rem > 0 {
		b.extendCount++
		b.timer.Reset(rem)
		return
	}
	b.fireTimeoutLocked()
}

func (b *idleBody) armTimer() {
	b.timerMu.Lock()
	defer b.timerMu.Unlock()
	if b.stopped {
		return
	}
	deadline := b.deadlineFor(b.lastActivityNano.Load())
	wait := time.Until(deadline)
	if wait <= 0 {
		b.fireTimeoutLocked()
		return
	}
	b.timer = time.AfterFunc(wait, b.onTimer)
}

func (b *idleBody) stopTimer() {
	b.timerMu.Lock()
	b.stopped = true
	t := b.timer
	b.timer = nil
	b.timerMu.Unlock()
	if t != nil {
		t.Stop()
	}
}

func (b *idleBody) Read(p []byte) (int, error) {
	if b.timedOut != nil && b.timedOut.Load() {
		return 0, ErrBodyTimeout
	}
	n, err := b.ReadCloser.Read(p)
	if b.timedOut != nil && b.timedOut.Load() {
		return n, ErrBodyTimeout
	}
	if n > 0 {
		now := time.Now()
		if !b.totalDeadline.IsZero() && !now.Before(b.totalDeadline) {
			if b.timedOut != nil {
				b.timedOut.Store(true)
			}
			return n, ErrBodyTimeout
		}
		b.lastActivityNano.Store(int64(now.Sub(b.start)))
	}
	return n, err
}

var zstdDecoderPool = sync.Pool{
	New: func() any {
		d, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(DefaultBodyLimit))
		if err != nil {
			return nil
		}
		return d
	},
}

type pooledZstdReader struct {
	dec    *zstd.Decoder
	closed bool
}

func (p *pooledZstdReader) Read(b []byte) (int, error) {
	if p.dec == nil {
		return 0, io.EOF
	}
	return p.dec.Read(b)
}

func (p *pooledZstdReader) Close() error {
	if p.closed {
		return nil
	}
	p.closed = true
	dec := p.dec
	p.dec = nil
	if dec != nil {
		_ = dec.Reset(nil)
		zstdDecoderPool.Put(dec)
	}
	return nil
}

type emptyFlateReader struct{}

func (emptyFlateReader) Read([]byte) (int, error) { return 0, io.EOF }
func (emptyFlateReader) ReadByte() (byte, error)  { return 0, io.EOF }

var gzipReaderPool sync.Pool

type pooledGzipState struct {
	gr *gzip.Reader
	br *bufio.Reader
}

type pooledGzipReader struct {
	st     *pooledGzipState
	closed bool
}

func (p *pooledGzipReader) Read(b []byte) (int, error) {
	if p.st == nil {
		return 0, io.EOF
	}
	return p.st.gr.Read(b)
}

func (p *pooledGzipReader) Close() error {
	if p.closed {
		return nil
	}
	p.closed = true
	st := p.st
	p.st = nil
	if st == nil {
		return nil
	}
	err := st.gr.Close()
	st.br.Reset(emptyFlateReader{})
	_ = st.gr.Reset(emptyFlateReader{})
	gzipReaderPool.Put(st)
	return err
}

func decodedBody(r *http.Request) (io.ReadCloser, bool, error) {
	rd := io.NopCloser(r.Body)
	compressed := false
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "zstd":
		dec, _ := zstdDecoderPool.Get().(*zstd.Decoder)
		if dec == nil {
			var err error
			dec, err = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(DefaultBodyLimit))
			if err != nil {
				return nil, false, err
			}
		}
		if err := dec.Reset(r.Body); err != nil {
			_ = dec.Reset(nil)
			zstdDecoderPool.Put(dec)
			return nil, false, err
		}
		rd = &pooledZstdReader{dec: dec}
		compressed = true
	case "gzip", "x-gzip":
		var st *pooledGzipState
		if pooled, ok := gzipReaderPool.Get().(*pooledGzipState); ok && pooled != nil {
			pooled.br.Reset(r.Body)
			if err := pooled.gr.Reset(pooled.br); err != nil {
				pooled.br.Reset(emptyFlateReader{})
				_ = pooled.gr.Reset(emptyFlateReader{})
				gzipReaderPool.Put(pooled)
				return nil, false, err
			}
			st = pooled
		} else {
			br := bufio.NewReader(r.Body)
			g, err := gzip.NewReader(br)
			if err != nil {
				return nil, false, err
			}
			st = &pooledGzipState{gr: g, br: br}
		}
		rd = &pooledGzipReader{st: st}
		compressed = true
	default:
		return nil, false, ErrBodyEncoding
	}
	r.Header.Del("Content-Encoding")
	return rd, compressed, nil
}

func readAllLimited(r io.Reader, limit int64, sizeHint int64) ([]byte, error) {
	maxBytes := limit + 1
	capHint := int64(512)
	if sizeHint > capHint {
		capHint = sizeHint
	}
	if capHint > maxInitialReadCap {
		capHint = maxInitialReadCap
	}
	if capHint > maxBytes {
		capHint = maxBytes
	}
	buf := make([]byte, 0, capHint)
	for {
		if int64(len(buf)) >= maxBytes {
			return buf, nil
		}
		if len(buf) == cap(buf) {
			nextCap := int64(cap(buf)) * 2
			if nextCap < 512 {
				nextCap = 512
			}
			if nextCap > maxBytes {
				nextCap = maxBytes
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		end := cap(buf)
		if int64(end) > maxBytes {
			end = int(maxBytes)
		}
		n, err := r.Read(buf[len(buf):end])
		buf = buf[:len(buf)+n]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return buf, err
		}
	}
}

func ReadRequestBody(w http.ResponseWriter, r *http.Request, limits Limits) ([]byte, int, error) {
	limits = limits.withDefaults()
	controller := http.NewResponseController(w)
	var ib *idleBody
	reject := func(status int, err error) ([]byte, int, error) {
		if ib != nil {
			ib.stopTimer()
		}
		// external: Prevent Go net/http from draining a rejected request body from a stalled client.
		w.Header().Set("Connection", "close")
		_ = controller.SetReadDeadline(time.Now())
		if r.Body != nil {
			_ = r.Body.Close()
		}
		_ = controller.SetReadDeadline(time.Time{})
		return nil, status, err
	}
	if r.ContentLength > limits.Body {
		return reject(http.StatusRequestEntityTooLarge, ErrBodyTooLarge)
	}
	start := time.Now()
	totalDeadline := start.Add(limits.MaxReadDuration)
	useTimer := false
	if err := controller.SetReadDeadline(totalDeadline); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			useTimer = true
		} else {
			return reject(http.StatusInternalServerError, errors.New("could not set request body deadline"))
		}
	}
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	var timedOut atomic.Bool
	readFailure := func(err error) ([]byte, int, error) {
		if errors.Is(err, ErrBodyTimeout) || timedOut.Load() {
			return reject(http.StatusRequestTimeout, ErrBodyTimeout)
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return reject(http.StatusRequestTimeout, ErrBodyTimeout)
		}
		return reject(http.StatusBadRequest, ErrBodyRead)
	}
	original := r.Body
	ib = &idleBody{
		ReadCloser:    original,
		controller:    controller,
		start:         start,
		idle:          limits.ReadTimeout,
		totalDeadline: totalDeadline,
		useTimer:      useTimer,
		timedOut:      &timedOut,
	}
	ib.armTimer()
	defer ib.stopTimer()
	r.Body = ib
	defer func() { r.Body = original }()
	rd, compressed, err := decodedBody(r)
	if errors.Is(err, ErrBodyEncoding) {
		return reject(http.StatusUnsupportedMediaType, err)
	}
	if err != nil {
		return readFailure(err)
	}
	defer func() { _ = rd.Close() }()
	var sizeHint int64
	if r.ContentLength > 0 {
		if compressed {
			if r.ContentLength > maxInitialReadCap/4 {
				sizeHint = maxInitialReadCap
			} else {
				sizeHint = r.ContentLength * 4
			}
		} else {
			sizeHint = r.ContentLength + 1
		}
	}
	body, err := readAllLimited(rd, limits.Body, sizeHint)
	if int64(len(body)) > limits.Body {
		return reject(http.StatusRequestEntityTooLarge, ErrBodyTooLarge)
	}
	if err != nil {
		return readFailure(err)
	}
	return textBody(r.Header, body), 0, nil
}

// external: Strict upstreams reject invalid UTF-8 and lone UTF-16 surrogates inside tool-result file fragments.
func textBody(h http.Header, body []byte) []byte {
	if !jsonBody(h, body) || !needsText(body) {
		return body
	}
	return fixText(body)
}

func jsonBody(h http.Header, body []byte) bool {
	if ct := h.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			mt = strings.ToLower(strings.TrimSpace(ct))
		}
		if strings.HasPrefix(mt, "multipart/") || strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "image/") ||
			strings.HasPrefix(mt, "video/") || mt == "application/octet-stream" || mt == "application/x-www-form-urlencoded" {
			return false
		}
	}
	t := bytes.TrimLeft(body, " \t\r\n")
	return len(t) > 0 && (t[0] == '{' || t[0] == '[')
}

func needsText(body []byte) bool {
	if !utf8.Valid(body) {
		return true
	}
	for i := 0; i < len(body); {
		j := bytes.IndexByte(body[i:], '\\')
		if j < 0 {
			return false
		}
		i += j
		if i+1 >= len(body) {
			return false
		}
		if body[i+1] != 'u' {
			i += 2
			continue
		}
		switch r := hex4(body[i:]); {
		case r >= 0xD800 && r <= 0xDBFF:
			if !lowNext(body, i+6) {
				return true
			}
			i += 12
		case r >= 0xDC00 && r <= 0xDFFF:
			return true
		default:
			i += 2
		}
	}
	return false
}

func lowNext(body []byte, i int) bool {
	if i > len(body) {
		return false
	}
	lo := hex4(body[i:])
	return lo >= 0xDC00 && lo <= 0xDFFF
}

func hex4(b []byte) int {
	if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
		return -1
	}
	v := 0
	for _, c := range b[2:6] {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= int(c - '0')
		case c >= 'a' && c <= 'f':
			v |= int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= int(c-'A') + 10
		default:
			return -1
		}
	}
	return v
}

func fixText(body []byte) []byte {
	out := make([]byte, 0, len(body)+16)
	for i := 0; i < len(body); {
		c := body[i]
		if c == '\\' && i+1 < len(body) {
			next := body[i+1]
			if next != 'u' {
				if next < utf8.RuneSelf {
					out = append(out, c, next)
					i += 2
					continue
				}
				r, size := utf8.DecodeRune(body[i+1:])
				if r == utf8.RuneError && size <= 1 {
					out = append(out, c)
					out = append(out, "\uFFFD"...)
					i += 2
					continue
				}
				out = append(out, c)
				out = append(out, body[i+1:i+1+size]...)
				i += 1 + size
				continue
			}
			r := hex4(body[i:])
			switch {
			case r < 0:
				out = append(out, c, 'u')
				i += 2
			case r >= 0xD800 && r <= 0xDBFF:
				if lowNext(body, i+6) {
					out = append(out, body[i:i+12]...)
					i += 12
					continue
				}
				out = append(out, `\ufffd`...)
				i += 6
			case r >= 0xDC00 && r <= 0xDFFF:
				out = append(out, `\ufffd`...)
				i += 6
			default:
				out = append(out, body[i:i+6]...)
				i += 6
			}
			continue
		}
		if c < utf8.RuneSelf {
			out = append(out, c)
			i++
			continue
		}
		r, size := utf8.DecodeRune(body[i:])
		if r == utf8.RuneError && size <= 1 {
			out = append(out, "\uFFFD"...)
			i++
			continue
		}
		out = append(out, body[i:i+size]...)
		i += size
	}
	return out
}
