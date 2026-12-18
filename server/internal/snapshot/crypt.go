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

type Encrypter struct {
	w          io.Writer
	aead       cipher.AEAD
	prefix     []byte
	snapshotID string
	buf        []byte
	n          uint64
	closed     bool
}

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

func (e *Encrypter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.seal(true)
}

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
	ct := make([]byte, size)
	if _, err := io.ReadFull(d.r, ct); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	for _, final := range []bool{false, true} {
		if plain, err := d.aead.Open(nil, nonce(d.prefix, d.n), ct, aad(d.snapshotID, final)); err == nil {
			d.plain, d.done = plain, final
			d.n++
			return nil
		}
	}
	return ErrCorrupt
}
