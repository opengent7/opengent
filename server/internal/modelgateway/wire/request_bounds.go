// 来源：yetone/magpie internal/gateway/request_bounds.go 与 body_text.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：从 Server 方法改为独立函数，上限由调用方按 config（model_gateway.max_request_bytes /
// model_gateway.request_read_timeout）传入；错误文案不回显客户端发来的 Content-Encoding 取值与解码器错误。zstd 解码器的
// 内存上限与上游相同（DefaultBodyLimit，限制窗口大小），解码后的字节数仍受本次上限约束。读取截止时间是套接字的墙钟
// 截止时间（net.Conn 只接受绝对时间），因此这里仍用 time.Now 而不是 pkg/clock。合入 0791c91c5 的 JSON 非法 UTF-8 /
// 孤立代理项替换为 U+FFFD。

package wire

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
)

// Bound a single body and its read time without limiting how long a client
// may wait for a provider slot or how many streams a gateway may serve.
const (
	// DefaultBodyLimit bounds the decoded body when no size limit is supplied.
	DefaultBodyLimit = 128 << 20
	// DefaultBodyTimeout bounds idle socket reads when no timeout is supplied.
	DefaultBodyTimeout = 60 * time.Second
)

// 读取请求体失败的原因。文案是 OpenGent 自己的，不含请求内容。
var (
	// ErrBodyTooLarge 表示请求体或解压后的正文超过上限。
	ErrBodyTooLarge = errors.New("request body exceeds gateway limit")
	// ErrBodyTimeout 表示读取请求体时发生超时。
	ErrBodyTimeout = errors.New("request body read timed out")
	// ErrBodyEncoding is a Content-Encoding the gateway can't decode.
	ErrBodyEncoding = errors.New("unsupported Content-Encoding; send the body as identity, gzip or zstd")
	// ErrBodyRead 隐藏读取或解码失败的底层错误，避免回显请求内容。
	ErrBodyRead = errors.New("could not read request body")
)

// Limits 是单个请求体的上限；零值使用 DefaultBodyLimit 与 DefaultBodyTimeout。
type Limits struct {
	Body        int64
	ReadTimeout time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.Body <= 0 {
		l.Body = DefaultBodyLimit
	}
	if l.ReadTimeout <= 0 {
		l.ReadTimeout = DefaultBodyTimeout
	}
	return l
}

// idleBody renews the socket deadline on wire bytes, including reads made by
// decoder initialization. Decompressed output must not keep a stalled socket alive.
type idleBody struct {
	io.ReadCloser
	controller *http.ResponseController
	idle       time.Duration
}

// Read renews the idle deadline only when compressed or identity bytes arrive from the client.
func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		if e := b.controller.SetReadDeadline(time.Now().Add(b.idle)); e != nil && !errors.Is(e, http.ErrNotSupported) {
			return n, e
		}
	}
	return n, err
}

// decodedBody reads r.Body through its Content-Encoding: Codex sends its
// bodies zstd, and other clients gzip. The header is dropped once decoded,
// so nothing after this sees or forwards it.
func decodedBody(r *http.Request) (io.ReadCloser, error) {
	rd := io.NopCloser(r.Body)
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "zstd":
		d, err := zstd.NewReader(r.Body, zstd.WithDecoderMaxMemory(DefaultBodyLimit))
		if err != nil {
			return nil, err
		}
		rd = d.IOReadCloser()
	case "gzip", "x-gzip":
		g, err := gzip.NewReader(r.Body)
		if err != nil {
			// The caller classifies timeouts before replacing decoder details
			// with a fixed, content-free error.
			return nil, err
		}
		rd = g
	default:
		return nil, ErrBodyEncoding
	}
	r.Header.Del("Content-Encoding")
	return rd, nil
}

// ReadRequestBody reads one bounded body, decoded; callers choose their
// protocol's error envelope (WriteError) for the returned status. The limit
// holds for the decoded bytes too.
func ReadRequestBody(w http.ResponseWriter, r *http.Request, limits Limits) ([]byte, int, error) {
	limits = limits.withDefaults()
	controller := http.NewResponseController(w)
	reject := func(status int, err error) ([]byte, int, error) {
		// Do not let net/http drain a rejected body from a stalled client.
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
	if err := controller.SetReadDeadline(time.Now().Add(limits.ReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return reject(http.StatusInternalServerError, errors.New("could not set request body deadline"))
	}
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	readFailure := func(err error) ([]byte, int, error) {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return reject(http.StatusRequestTimeout, ErrBodyTimeout)
		}
		return reject(http.StatusBadRequest, ErrBodyRead)
	}
	original := r.Body
	r.Body = &idleBody{original, controller, limits.ReadTimeout}
	defer func() { r.Body = original }()
	rd, err := decodedBody(r)
	if errors.Is(err, ErrBodyEncoding) {
		return reject(http.StatusUnsupportedMediaType, err)
	}
	if err != nil {
		return readFailure(err)
	}
	defer func() { _ = rd.Close() }()
	// Limit decoded bytes as well, without allocating from Content-Length.
	body, err := io.ReadAll(io.LimitReader(rd, limits.Body+1))
	if int64(len(body)) > limits.Body {
		return reject(http.StatusRequestEntityTooLarge, ErrBodyTooLarge)
	}
	if err != nil {
		return readFailure(err)
	}
	return textBody(r.Header, body), 0, nil
}

// textBody replaces invalid UTF-8 bytes and lone UTF-16 surrogate escapes in a
// JSON request body with U+FFFD so strict upstreams do not reject an entire
// session over a non-UTF-8 file fragment in a tool result (0791c91c5). Valid
// bodies are returned untouched without copying.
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
	for i := 2; i < 6; i++ {
		c := b[i]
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
			if body[i+1] != 'u' {
				out = append(out, c, body[i+1])
				i += 2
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
