package snapshot

import (
	"errors"
	"io"
)

// 内容切块的参数（D-058）：最小 512 KiB、平均 2 MiB、最大 8 MiB。
const (
	// ChunkMin 是默认内容切块的最小字节数，流的最后一块可以更小。
	ChunkMin = 512 << 10
	// ChunkAvg 是默认内容切块的目标平均字节数。
	ChunkAvg = 2 << 20
	// ChunkMax 是默认内容切块的最大字节数。
	ChunkMax = 8 << 20
)

// gear 是 FastCDC 的滚动哈希表：由固定种子的 splitmix64 生成，切点只取决于内容，各版本、各实例一致。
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

// cdcMasks 返回归一化切块（FastCDC）的两个掩码：平均长度之前用更难满足的掩码（log2(avg)+2 位），之后用更容易满足的
// 掩码（log2(avg)-2 位），块长集中在平均值附近。掩码取高位：滚动哈希每次左移一位，高位覆盖最近 64 字节的内容。
func cdcMasks(avgSize int) (small, large uint64) {
	bits := 0
	for (1 << (bits + 1)) <= avgSize {
		bits++
	}
	mask := func(n int) uint64 { return ((uint64(1) << n) - 1) << (64 - n) }
	return mask(bits + 2), mask(max(bits-2, 1))
}

// cutPoint 返回 data 中第一个块的长度（data 不超过最大长度时可能返回 len(data)）。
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

// Chunker 把流切成内容定义的块：在流中插入或修改少量字节只影响附近的块，其余块的边界与内容不变（未改动的部分可以去重）。
type Chunker struct {
	r                         io.Reader
	buf                       []byte
	start, end                int
	eof                       bool
	minSize, avgSize, maxSize int
	maskSmall, maskLarge      uint64
}

// NewChunker 以默认参数切块。
func NewChunker(r io.Reader) *Chunker { return NewChunkerSizes(r, ChunkMin, ChunkAvg, ChunkMax) }

// NewChunkerSizes 以指定参数切块（测试用小参数）；调用方须保证 0 < minSize <= avgSize <= maxSize。
func NewChunkerSizes(r io.Reader, minSize, avgSize, maxSize int) *Chunker {
	small, large := cdcMasks(avgSize)
	return &Chunker{
		r: r, minSize: minSize, avgSize: avgSize, maxSize: maxSize, buf: make([]byte, 2*maxSize),
		maskSmall: small, maskLarge: large,
	}
}

// Next 返回下一个块（在调用方下一次调用 Next 之前有效）；流结束时返回 io.EOF。
func (c *Chunker) Next() ([]byte, error) {
	// 缓冲区中至少保留一个最大块的数据（或读到流尾）再找切点。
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
