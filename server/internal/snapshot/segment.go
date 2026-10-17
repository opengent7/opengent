package snapshot

import (
	"errors"
	"fmt"
	"io"
)

// DefaultSegmentSize 是每个对象的大小上限：每段用一个预签名 PUT 上传（需要已知长度），缓冲在内存中。
const DefaultSegmentSize = 32 << 20

// ErrTooManySegments 表示快照超过了预先签发的上传地址数量（大于实例磁盘规格，不应发生）。
var ErrTooManySegments = errors.New("snapshot: more segments than upload slots")

// SegmentWriter 把密文流切成固定大小的段，每满一段调用 Put 上传。Close 上传最后一段（至少一段）。
type SegmentWriter struct {
	Size int
	// Max 是可用的上传地址数量；0 表示不限制。
	Max int
	Put func(index int, data []byte) error

	buf   []byte
	count int
	total int64
}

// Write 实现 io.Writer。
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

// Close 上传剩余数据（没有任何段时也上传一个空段，保证快照至少有一个对象）。
func (s *SegmentWriter) Close() error {
	if len(s.buf) > 0 || s.count == 0 {
		return s.flush()
	}
	return nil
}

// Count 返回已上传的段数。
func (s *SegmentWriter) Count() int { return s.count }

// Bytes 返回已上传的密文总大小。
func (s *SegmentWriter) Bytes() int64 { return s.total }

// SegmentReader 按顺序拼接 Count 个段（Get 下载第 i 段）。
type SegmentReader struct {
	Count int
	Get   func(index int) (io.ReadCloser, error)

	next int
	cur  io.ReadCloser
}

// Read 实现 io.Reader。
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

// Close 关闭正在读取的段。
func (s *SegmentReader) Close() error {
	if s.cur != nil {
		return s.cur.Close()
	}
	return nil
}
