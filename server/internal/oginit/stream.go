package oginit

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"sync"
)

const (
	maxFrame         = 1 << 20
	StreamBufferSize = 256 << 10
)

var (
	ErrBadFrame  = errors.New("oginit: invalid stream frame")
	frameBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 4+64<<10)
			return &b
		},
	}
)

type FrameWriter struct {
	W  io.Writer
	bw *bufio.Writer
}

func NewFrameWriter(w io.Writer) *FrameWriter {
	if bw, ok := w.(*bufio.Writer); ok && bw.Size() >= StreamBufferSize {
		return &FrameWriter{W: bw, bw: bw}
	}
	bw := bufio.NewWriterSize(w, StreamBufferSize)
	return &FrameWriter{W: bw, bw: bw}
}

func (f FrameWriter) bufferedWriter() *bufio.Writer {
	if f.bw != nil {
		return f.bw
	}
	bw, _ := f.W.(*bufio.Writer)
	return bw
}

func (f FrameWriter) Write(p []byte) (int, error) {
	written := 0
	if bw := f.bufferedWriter(); bw != nil {
		for len(p) > 0 {
			n := min(len(p), maxFrame)
			u := uint32(n) //nolint:gosec // 不超过 maxFrame
			if err := bw.WriteByte(byte((u >> 24) & 0xff)); err != nil {
				return written, err
			}
			if err := bw.WriteByte(byte((u >> 16) & 0xff)); err != nil {
				return written, err
			}
			if err := bw.WriteByte(byte((u >> 8) & 0xff)); err != nil {
				return written, err
			}
			if err := bw.WriteByte(byte(u & 0xff)); err != nil {
				return written, err
			}
			if _, err := bw.Write(p[:n]); err != nil {
				return written, err
			}
			p, written = p[n:], written+n
		}
		return written, nil
	}
	for len(p) > 0 {
		n := len(p)
		if n > maxFrame {
			n = maxFrame
		}
		const maxFrameBuf = 4 + maxFrame
		need := 4 + n
		bp := frameBufPool.Get().(*[]byte)
		buf := *bp
		if cap(buf) < need {
			buf = make([]byte, 0, maxFrameBuf)
		}
		buf = buf[:need]
		binary.BigEndian.PutUint32(buf[:4], uint32(n)) //nolint:gosec // 不超过 maxFrame
		copy(buf[4:], p[:n])
		_, err := f.W.Write(buf)
		if cap(buf) <= maxFrameBuf {
			*bp = buf[:0]
			frameBufPool.Put(bp)
		}
		if err != nil {
			return written, err
		}
		p, written = p[n:], written+n
	}
	return written, nil
}

func (f FrameWriter) Flush() error {
	if bw := f.bufferedWriter(); bw != nil {
		return bw.Flush()
	}
	return nil
}

func (f FrameWriter) Close() error {
	if bw := f.bufferedWriter(); bw != nil {
		if _, err := bw.Write([]byte{0, 0, 0, 0}); err != nil {
			return err
		}
		return bw.Flush()
	}
	_, err := f.W.Write([]byte{0, 0, 0, 0})
	return err
}

type FrameReader struct {
	R    io.Reader
	hdr  [4]byte
	left uint32
	done bool
}

func NewFrameReader(r io.Reader) *FrameReader {
	if br, ok := r.(*bufio.Reader); ok && br.Size() >= StreamBufferSize {
		return &FrameReader{R: br}
	}
	return &FrameReader{R: bufio.NewReaderSize(r, StreamBufferSize)}
}

func (f *FrameReader) Read(p []byte) (int, error) {
	for f.left == 0 {
		if f.done {
			return 0, io.EOF
		}
		if _, err := io.ReadFull(f.R, f.hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		n := binary.BigEndian.Uint32(f.hdr[:])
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
		err = nil
		if f.left > 0 {
			err = io.ErrUnexpectedEOF
		}
	}
	return n, err
}
