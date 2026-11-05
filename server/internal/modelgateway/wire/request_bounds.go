// 来源：yetone/magpie internal/gateway/request_bounds.go@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：从 Server 方法改为独立函数，上限由调用方按 config（model_gateway.max_request_bytes /
// model_gateway.request_read_timeout）传入；错误文案不回显客户端发来的 Content-Encoding 取值与解码器错误。zstd 解码器的
// 内存上限与上游相同（DefaultBodyLimit，限制窗口大小），解码后的字节数仍受本次上限约束。读取截止时间是套接字的墙钟
// 截止时间（net.Conn 只接受绝对时间），因此这里仍用 time.Now 而不是 pkg/clock。

package wire

import (
	"compress/gzip"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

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
	return body, 0, nil
}
