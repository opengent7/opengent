package oginit

import (
	"encoding/binary"
	"errors"
	"io"
)

// 快照的打包与解包（M2 S3）在 init.sock 上传输明文字节流。流按帧传输：每帧 4 字节大端长度 + 数据，长度为 0 的帧表示
// 结束，其后是一行 JSON 响应。这样接收方能区分完整的流与中途失败（失败时同样以结束帧加错误响应收尾）。
const maxFrame = 1 << 20

// ErrBadFrame 表示帧长度不合法。
var ErrBadFrame = errors.New("oginit: invalid stream frame")

// FrameWriter 把写入的数据分帧写入下游。Close 写入结束帧，不关闭下游。
type FrameWriter struct{ W io.Writer }

// Write 实现 io.Writer。
func (f FrameWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), maxFrame)
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(n)) //nolint:gosec // 不超过 maxFrame
		if _, err := f.W.Write(hdr[:]); err != nil {
			return written, err
		}
		if _, err := f.W.Write(p[:n]); err != nil {
			return written, err
		}
		p, written = p[n:], written+n
	}
	return written, nil
}

// Close 写入结束帧。
func (f FrameWriter) Close() error {
	_, err := f.W.Write([]byte{0, 0, 0, 0})
	return err
}

// FrameReader 读取分帧的流，遇到结束帧时返回 io.EOF；之后下游中剩余的是 JSON 响应。流在结束帧之前中断时返回
// io.ErrUnexpectedEOF。
type FrameReader struct {
	R    io.Reader
	left uint32
	done bool
}

// Read 实现 io.Reader。
func (f *FrameReader) Read(p []byte) (int, error) {
	for f.left == 0 {
		if f.done {
			return 0, io.EOF
		}
		var hdr [4]byte
		if _, err := io.ReadFull(f.R, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		n := binary.BigEndian.Uint32(hdr[:])
		if n == 0 {
			f.done = true
			return 0, io.EOF
		}
		if n > maxFrame {
			return 0, ErrBadFrame
		}
		f.left = n
	}
	if uint32(len(p)) > f.left { //nolint:gosec // len 非负
		p = p[:f.left]
	}
	n, err := f.R.Read(p)
	f.left -= uint32(n) //nolint:gosec // n <= len(p)
	if errors.Is(err, io.EOF) {
		// 下游结束：帧未读完是截断；读完时交给下一次读取去要求结束帧。
		err = nil
		if f.left > 0 {
			err = io.ErrUnexpectedEOF
		}
	}
	return n, err
}
