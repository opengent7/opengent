package snapshot

import (
	"errors"
	"io"
)

const (
	ChunkMin = 512 << 10
	ChunkAvg = 2 << 20
	ChunkMax = 8 << 20
)

// 固定种子 splitmix64 生成 FastCDC 表，保证跨版本/跨实例切点一致。
var gear = func() [256]uint64 {
	var t [256]uint64
	x := uint64(0x6f70656e67656e74) // "opengent"
	for i := range t {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		t[i] = z ^ (z >> 31)
	}
	return t
}()

// FastCDC 归一化双掩码（均值前严格 log2+2 位、后宽松 log2-2 位），取高位覆盖最近 64 字节。
func cdcMasks(avgSize int) (small, large uint64) {
	bits := 0
	for (1 << (bits + 1)) <= avgSize {
		bits++
	}
	mask := func(n int) uint64 { return ((uint64(1) << n) - 1) << (64 - n) }
	return mask(bits + 2), mask(max(bits-2, 1))
}

func cutPoint(data []byte, minSize, avgSize, maxSize int, maskSmall, maskLarge uint64) int {
	n := len(data)
	if n <= minSize {
		return n
	}
	if n > maxSize {
		n = maxSize
	}
	normal := min(avgSize, n)
	var fp uint64
	i := minSize
	for ; i < normal; i++ {
		fp = (fp << 1) + gear[data[i]]
		if fp&maskSmall == 0 {
			return i + 1
		}
	}
	for ; i < n; i++ {
		fp = (fp << 1) + gear[data[i]]
		if fp&maskLarge == 0 {
			return i + 1
		}
	}
	return n
}

type Chunker struct {
	r                         io.Reader
	buf                       []byte
	start, end                int
	eof                       bool
	minSize, avgSize, maxSize int
	maskSmall, maskLarge      uint64
}

func NewChunker(r io.Reader) *Chunker { return NewChunkerSizes(r, ChunkMin, ChunkAvg, ChunkMax) }

// 调用方须保证 0 < minSize <= avgSize <= maxSize。
func NewChunkerSizes(r io.Reader, minSize, avgSize, maxSize int) *Chunker {
	small, large := cdcMasks(avgSize)
	return &Chunker{
		r: r, minSize: minSize, avgSize: avgSize, maxSize: maxSize, buf: make([]byte, 2*maxSize),
		maskSmall: small, maskLarge: large,
	}
}

// 返回切片仅在下次 Next 调用前有效。
func (c *Chunker) Next() ([]byte, error) {
	if c.end-c.start < c.maxSize && !c.eof {
		if c.start > 0 {
			copy(c.buf, c.buf[c.start:c.end])
			c.end -= c.start
			c.start = 0
		}
		for c.end < len(c.buf) && !c.eof {
			n, err := c.r.Read(c.buf[c.end:])
			c.end += n
			if errors.Is(err, io.EOF) {
				c.eof = true
			} else if err != nil {
				return nil, err
			}
		}
	}
	if c.start == c.end {
		return nil, io.EOF
	}
	n := cutPoint(c.buf[c.start:c.end], c.minSize, c.avgSize, c.maxSize, c.maskSmall, c.maskLarge)
	chunk := c.buf[c.start : c.start+n]
	c.start += n
	return chunk, nil
}
