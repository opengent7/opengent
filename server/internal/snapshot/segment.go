package snapshot

import (
	"errors"
	"fmt"
	"io"
)

// 预签名 PUT 需已知长度，单段缓冲于内存。
const DefaultSegmentSize = 32 << 20

var ErrTooManySegments = errors.New("snapshot: more segments than upload slots")

type SegmentWriter struct {
	Size int
	Max  int
	Put  func(index int, data []byte) error

	buf   []byte
	count int
	total int64
}

func (s *SegmentWriter) Write(p []byte) (int, error) {
	if s.Size <= 0 {
		s.Size = DefaultSegmentSize
	}
	written := 0
	for len(p) > 0 {
		k := min(s.Size-len(s.buf), len(p))
		s.buf = append(s.buf, p[:k]...)
		p, written = p[k:], written+k
		if len(s.buf) == s.Size {
			if err := s.flush(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (s *SegmentWriter) flush() error {
	if s.Max > 0 && s.count >= s.Max {
		return ErrTooManySegments
	}
	if err := s.Put(s.count, s.buf); err != nil {
		return fmt.Errorf("upload segment %d: %w", s.count, err)
	}
	s.total += int64(len(s.buf))
	s.count++
	s.buf = s.buf[:0]
	return nil
}

// 无数据时也上传空段，保证快照至少有一个对象。
func (s *SegmentWriter) Close() error {
	if len(s.buf) > 0 || s.count == 0 {
		return s.flush()
	}
	return nil
}

func (s *SegmentWriter) Count() int { return s.count }

func (s *SegmentWriter) Bytes() int64 { return s.total }

type SegmentReader struct {
	Count int
	Get   func(index int) (io.ReadCloser, error)

	next int
	cur  io.ReadCloser
}

func (s *SegmentReader) Read(p []byte) (int, error) {
	for {
		if s.cur == nil {
			if s.next >= s.Count {
				return 0, io.EOF
			}
			rc, err := s.Get(s.next)
			if err != nil {
				return 0, fmt.Errorf("download segment %d: %w", s.next, err)
			}
			s.cur, s.next = rc, s.next+1
		}
		n, err := s.cur.Read(p)
		if errors.Is(err, io.EOF) {
			_ = s.cur.Close()
			s.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (s *SegmentReader) Close() error {
	if s.cur != nil {
		return s.cur.Close()
	}
	return nil
}
