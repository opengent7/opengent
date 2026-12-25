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

const (
	magic     = "OGSNAP1\n"
	ChunkSize = 1 << 20
	KeySize   = 32
	aadPrefix = "opengent-snapshot-v1"
	tagSize   = 16
)

var (
	ErrNotSnapshot = errors.New("snapshot: not an encrypted snapshot stream")
	ErrTruncated   = errors.New("snapshot: stream is truncated")
	ErrCorrupt     = errors.New("snapshot: stream is corrupt or was tampered with")
)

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

func aad(snapshotID string, final bool) []byte {
	var b bytes.Buffer
	b.Grow(len(aadPrefix) + len(snapshotID) + 1)
	b.WriteString(aadPrefix)
	b.WriteString(snapshotID)
	if final {
		b.WriteByte(1)
	} else {
		b.WriteByte(0)
	}
	return b.Bytes()
}

type Encrypter struct {
	w        io.Writer
	aead     cipher.AEAD
	nonceBuf [12]byte
	aadCont  []byte
	aadFinal []byte
	buf      []byte
	ctBuf    []byte
	n        uint64
	closed   bool
}

func NewEncrypter(w io.Writer, key []byte, snapshotID string) (*Encrypter, error) {
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	var hdr [len(magic) + 4]byte
	copy(hdr[:], magic)
	if _, err := rand.Read(hdr[len(magic):]); err != nil {
		return nil, err
	}
	if _, err := w.Write(hdr[:]); err != nil {
		return nil, err
	}
	e := &Encrypter{
		w:        w,
		aead:     a,
		aadCont:  aad(snapshotID, false),
		aadFinal: aad(snapshotID, true),
		buf:      make([]byte, 0, ChunkSize),
	}
	copy(e.nonceBuf[:4], hdr[len(magic):])
	return e, nil
}

func (e *Encrypter) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("snapshot: write after close")
	}
	written := 0
	for len(p) > 0 {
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
	binary.BigEndian.PutUint64(e.nonceBuf[4:], e.n)
	chunkAAD := e.aadCont
	if final {
		chunkAAD = e.aadFinal
	}
	const maxSealedChunk = 4 + ChunkSize + tagSize
	if len(e.buf) > ChunkSize {
		return fmt.Errorf("snapshot: chunk length %d exceeds %d", len(e.buf), ChunkSize)
	}
	if cap(e.ctBuf) < maxSealedChunk {
		e.ctBuf = make([]byte, 4, maxSealedChunk)
	} else {
		e.ctBuf = e.ctBuf[:4]
	}
	out := e.aead.Seal(e.ctBuf, e.nonceBuf[:], e.buf, chunkAAD)
	binary.BigEndian.PutUint32(out[:4], uint32(len(out)-4)) //nolint:gosec // 不超过 ChunkSize + tag
	if _, err := e.w.Write(out); err != nil {
		return err
	}
	e.ctBuf = out
	e.n++
	e.buf = e.buf[:0]
	return nil
}

func (e *Encrypter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.seal(true)
}

type Decrypter struct {
	r        io.Reader
	aead     cipher.AEAD
	nonceBuf [12]byte
	aadCont  []byte
	aadFinal []byte
	ctBuf    []byte
	plainBuf []byte
	plain    []byte
	n        uint64
	done     bool
	err      error
}

func NewDecrypter(r io.Reader, key []byte, snapshotID string) (*Decrypter, error) {
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	var hdr [len(magic) + 4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, ErrNotSnapshot
	}
	if string(hdr[:len(magic)]) != magic {
		return nil, ErrNotSnapshot
	}
	d := &Decrypter{
		r:        r,
		aead:     a,
		aadCont:  aad(snapshotID, false),
		aadFinal: aad(snapshotID, true),
	}
	copy(d.nonceBuf[:4], hdr[len(magic):])
	return d, nil
}

func (d *Decrypter) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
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
	if cap(d.ctBuf) < int(size) {
		d.ctBuf = make([]byte, size)
	}
	ct := d.ctBuf[:size]
	if _, err := io.ReadFull(d.r, ct); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	binary.BigEndian.PutUint64(d.nonceBuf[4:], d.n)
	plainCap := int(size) - tagSize
	if cap(d.plainBuf) < plainCap {
		d.plainBuf = make([]byte, 0, plainCap)
	}
	if plain, err := d.aead.Open(d.plainBuf[:0], d.nonceBuf[:], ct, d.aadCont); err == nil {
		d.plainBuf, d.plain, d.done = plain, plain, false
		d.n++
		return nil
	}
	if plain, err := d.aead.Open(d.plainBuf[:0], d.nonceBuf[:], ct, d.aadFinal); err == nil {
		d.plainBuf, d.plain, d.done = plain, plain, true
		d.n++
		return nil
	}
	return ErrCorrupt
}
