package oginit

import (
	"encoding/binary"
	"errors"
	"io"
)

const maxFrame = 1 << 20

var ErrBadFrame = errors.New("oginit: invalid stream frame")

type FrameWriter struct{ W io.Writer }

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

func (f FrameWriter) Close() error {
	_, err := f.W.Write([]byte{0, 0, 0, 0})
	return err
}

type FrameReader struct {
	R    io.Reader
	left uint32
	done bool
}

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
		err = nil
		if f.left > 0 {
			err = io.ErrUnexpectedEOF
		}
	}
	return n, err
}
