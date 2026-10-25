// Package snapshot 是实例快照的打包与加密（需求文档 §5.3.7；M2 S3，格式见 D-047）：实例持久卷（/home/agent 与
// /workspace）以 tar 打包、zstd 压缩，再以每份快照独立的数据密钥分块 AES-256-GCM 加密，切成固定大小的段直接上传到对象
// 存储。打包与解包在实例内以 agent 身份进行，加解密由 Runtime Agent 完成；控制面与对象存储只接触密文。
package snapshot

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// 加密流的格式（版本 1）：
//
//	magic "OGSNAP1\n" | 4 字节随机 nonce 前缀 | 若干块：4 字节大端密文长度 + 密文
//
// 每块明文不超过 ChunkSize。第 i 块的 nonce = 前缀 ‖ 8 字节大端 i；附加数据 = "opengent-snapshot-v1" ‖ 快照 ID ‖ 结束标记
// （最后一块为 1，其余为 0）。最后一块可以为空。读取方要求最后一块带结束标记且其后没有数据，因此截断、重排、替换或
// 拼接其他快照的块都会被发现。每份快照一个随机数据密钥，nonce 不会重复。
const (
	magic = "OGSNAP1\n"
	// ChunkSize 是 v1 加密流中每块明文的大小上限。
	ChunkSize = 1 << 20
	// KeySize 是 AES-256 数据密钥的字节数。
	KeySize   = 32
	aadPrefix = "opengent-snapshot-v1"
	tagSize   = 16
)

// 解密错误。
var (
	// ErrNotSnapshot 表示输入缺少有效的 v1 加密流头。
	ErrNotSnapshot = errors.New("snapshot: not an encrypted snapshot stream")
	// ErrTruncated 表示加密流在认证的结束块之前被截断。
	ErrTruncated = errors.New("snapshot: stream is truncated")
	// ErrCorrupt 表示块认证失败、块长度非法或结束块后仍有数据。
	ErrCorrupt = errors.New("snapshot: stream is corrupt or was tampered with")
)

// NewKey 生成一个数据密钥。
func NewKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("snapshot: key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(prefix []byte, i uint64) []byte {
	n := make([]byte, 12)
	copy(n, prefix)
	binary.BigEndian.PutUint64(n[4:], i)
	return n
}

func aad(snapshotID string, final bool) []byte {
	var b bytes.Buffer
	b.WriteString(aadPrefix)
	b.WriteString(snapshotID)
	if final {
		b.WriteByte(1)
	} else {
		b.WriteByte(0)
	}
	return b.Bytes()
}

// Encrypter 把明文分块加密写入下游。Close 写入带结束标记的最后一块，不关闭下游。
type Encrypter struct {
	w          io.Writer
	aead       cipher.AEAD
	prefix     []byte
	snapshotID string
	buf        []byte
	n          uint64
	closed     bool
}

// NewEncrypter 写入格式头并返回加密写入器。
func NewEncrypter(w io.Writer, key []byte, snapshotID string) (*Encrypter, error) {
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	prefix := make([]byte, 4)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, magic); err != nil {
		return nil, err
	}
	if _, err := w.Write(prefix); err != nil {
		return nil, err
	}
	return &Encrypter{w: w, aead: a, prefix: prefix, snapshotID: snapshotID, buf: make([]byte, 0, ChunkSize)}, nil
}

// Write 实现 io.Writer。
func (e *Encrypter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("snapshot: write after close")
	}
	written := 0
	for len(p) > 0 {
		// 缓冲区满了才发出非最后一块：最后一块必须留到 Close，才能带上结束标记。
		if len(e.buf) == ChunkSize {
			if err := e.seal(false); err != nil {
				return written, err
			}
		}
		k := min(ChunkSize-len(e.buf), len(p))
		e.buf = append(e.buf, p[:k]...)
		p, written = p[k:], written+k
	}
	return written, nil
}

func (e *Encrypter) seal(final bool) error {
	ct := e.aead.Seal(nil, nonce(e.prefix, e.n), e.buf, aad(e.snapshotID, final))
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(ct))) //nolint:gosec // 不超过 ChunkSize + tag
	if _, err := e.w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := e.w.Write(ct); err != nil {
		return err
	}
	e.n++
	e.buf = e.buf[:0]
	return nil
}

// Close 写入最后一块。
func (e *Encrypter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.seal(true)
}

// Decrypter 读取并校验加密流，输出明文。流在结束标记之前结束返回 ErrTruncated，任何认证失败返回 ErrCorrupt。
type Decrypter struct {
	r          io.Reader
	aead       cipher.AEAD
	prefix     []byte
	snapshotID string
	plain      []byte
	n          uint64
	done       bool
	err        error
}

// NewDecrypter 校验格式头并返回解密读取器。
func NewDecrypter(r io.Reader, key []byte, snapshotID string) (*Decrypter, error) {
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, len(magic)+4)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, ErrNotSnapshot
	}
	if string(hdr[:len(magic)]) != magic {
		return nil, ErrNotSnapshot
	}
	return &Decrypter{r: r, aead: a, prefix: hdr[len(magic):], snapshotID: snapshotID}, nil
}

// Read 实现 io.Reader。
func (d *Decrypter) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			// 结束标记之后不能再有数据（防止在合法流后拼接内容）。
			// 必须确认源已结束；短暂的空读取或源错误都不能当成 EOF。
			var one [1]byte
			if n, err := io.ReadFull(d.r, one[:]); n > 0 {
				d.err = ErrCorrupt
			} else if errors.Is(err, io.EOF) {
				d.err = io.EOF
			} else {
				d.err = fmt.Errorf("finish snapshot stream: %w", err)
			}
			return 0, d.err
		}
		d.err = d.next()
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}

func (d *Decrypter) next() error {
	var hdr [4]byte
	if _, err := io.ReadFull(d.r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	size := binary.BigEndian.Uint32(hdr[:])
	if size < tagSize || size > ChunkSize+tagSize {
		return ErrCorrupt
	}
	ct := make([]byte, size)
	if _, err := io.ReadFull(d.r, ct); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	// 先按非最后一块解密，失败再按最后一块：附加数据中的结束标记是认证的一部分。
	for _, final := range []bool{false, true} {
		if plain, err := d.aead.Open(nil, nonce(d.prefix, d.n), ct, aad(d.snapshotID, final)); err == nil {
			d.plain, d.done = plain, final
			d.n++
			return nil
		}
	}
	return ErrCorrupt
}
