package snapshot

import (
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

const (
	FormatV1        = 1
	FormatV2        = 2
	DefaultPackSize = 64 << 20
	idSize          = 32
	nonceSize       = 12
	indexMagic      = "OGIDX2\n"
)

var (
	ErrChunkCorrupt  = errors.New("snapshot: chunk is corrupt or was tampered with")
	ErrIndexCorrupt  = errors.New("snapshot: index is corrupt or was tampered with")
	ErrPackExhausted = errors.New("snapshot: more packs than upload slots")
)

// 由实例快照密钥派生（同实例所有 v2 快照共用以跨快照去重）。
type Keys struct {
	id, chunk, index []byte
	chunkAEAD        cipher.AEAD
	indexAEAD        cipher.AEAD
}

func DeriveKeys(instanceKey []byte) (*Keys, error) {
	if len(instanceKey) != KeySize {
		return nil, fmt.Errorf("snapshot: key must be %d bytes", KeySize)
	}
	derive := func(info string) ([]byte, error) {
		return hkdf.Key(sha256.New, instanceKey, nil, "opengent-snapshot-v2/"+info, KeySize)
	}
	k := &Keys{}
	var err error
	if k.id, err = derive("chunk-id"); err != nil {
		return nil, err
	}
	if k.chunk, err = derive("chunk"); err != nil {
		return nil, err
	}
	if k.index, err = derive("index"); err != nil {
		return nil, err
	}
	if k.chunkAEAD, err = newAEAD(k.chunk); err != nil {
		return nil, err
	}
	if k.indexAEAD, err = newAEAD(k.index); err != nil {
		return nil, err
	}
	return k, nil
}

// HMAC-SHA256(块 ID 密钥, 明文)，防止存储方用已知内容哈希探测存在性。
func (k *Keys) ChunkID(plain []byte) [idSize]byte {
	m := hmac.New(sha256.New, k.id)
	m.Write(plain)
	var id [idSize]byte
	copy(id[:], m.Sum(nil))
	return id
}

var (
	chunkEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	chunkDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
)

// 格式 nonce‖AES-256-GCM(zstd(plain))，AAD 为块 ID。
func (k *Keys) SealChunk(id [idSize]byte, plain []byte) ([]byte, error) {
	nonce := make([]byte, nonceSize, nonceSize+len(plain)/2+64)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.chunkAEAD.Seal(nonce, nonce, chunkEncoder.EncodeAll(plain, nil), id[:]), nil
}

// 解密解压后重算并校验块 ID，防替换为同密钥下的其他块。
func (k *Keys) OpenChunk(id [idSize]byte, blob []byte, plainLen int) ([]byte, error) {
	if len(blob) < nonceSize+tagSize {
		return nil, ErrChunkCorrupt
	}
	compressed, err := k.chunkAEAD.Open(nil, blob[:nonceSize], blob[nonceSize:], id[:])
	if err != nil {
		return nil, ErrChunkCorrupt
	}
	plain, err := chunkDecoder.DecodeAll(compressed, make([]byte, 0, plainLen))
	if err != nil || len(plain) != plainLen {
		return nil, ErrChunkCorrupt
	}
	if k.ChunkID(plain) != id {
		return nil, ErrChunkCorrupt
	}
	return plain, nil
}

type IndexEntry struct {
	ID          [idSize]byte
	Pack        string
	Offset      uint64
	Length      uint32
	PlainLength uint32
}

type Index struct {
	Entries []IndexEntry
}

func (x *Index) Packs() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range x.Entries {
		if !seen[e.Pack] {
			seen[e.Pack] = true
			out = append(out, e.Pack)
		}
	}
	return out
}

func indexAAD(snapshotID string) []byte { return []byte("opengent-snapshot-v2-index/" + snapshotID) }

func (k *Keys) SealIndex(x *Index, snapshotID string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(indexMagic)
	packs := x.Packs()
	pos := make(map[string]uint32, len(packs))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(packs))) //nolint:gosec // pack 数量有上限
	for i, p := range packs {
		pos[p] = uint32(i)                                     //nolint:gosec // 同上
		_ = binary.Write(&b, binary.BigEndian, uint16(len(p))) //nolint:gosec // pack 名很短
		b.WriteString(p)
	}
	_ = binary.Write(&b, binary.BigEndian, uint64(len(x.Entries)))
	for _, e := range x.Entries {
		b.Write(e.ID[:])
		_ = binary.Write(&b, binary.BigEndian, pos[e.Pack])
		_ = binary.Write(&b, binary.BigEndian, e.Offset)
		_ = binary.Write(&b, binary.BigEndian, e.Length)
		_ = binary.Write(&b, binary.BigEndian, e.PlainLength)
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.indexAEAD.Seal(nonce, nonce, chunkEncoder.EncodeAll(b.Bytes(), nil), indexAAD(snapshotID)), nil
}

func (k *Keys) OpenIndex(data []byte, snapshotID string) (*Index, error) {
	if len(data) < nonceSize+tagSize {
		return nil, ErrIndexCorrupt
	}
	compressed, err := k.indexAEAD.Open(nil, data[:nonceSize], data[nonceSize:], indexAAD(snapshotID))
	if err != nil {
		return nil, ErrIndexCorrupt
	}
	raw, err := chunkDecoder.DecodeAll(compressed, nil)
	if err != nil || !bytes.HasPrefix(raw, []byte(indexMagic)) {
		return nil, ErrIndexCorrupt
	}
	r := bytes.NewReader(raw[len(indexMagic):])
	var nPacks uint32
	if err := binary.Read(r, binary.BigEndian, &nPacks); err != nil || int(nPacks) > r.Len() {
		return nil, ErrIndexCorrupt
	}
	packs := make([]string, nPacks)
	for i := range packs {
		var l uint16
		if err := binary.Read(r, binary.BigEndian, &l); err != nil || int(l) > r.Len() {
			return nil, ErrIndexCorrupt
		}
		name := make([]byte, l)
		if _, err := io.ReadFull(r, name); err != nil {
			return nil, ErrIndexCorrupt
		}
		packs[i] = string(name)
	}
	var n uint64
	if err := binary.Read(r, binary.BigEndian, &n); err != nil || n > uint64(r.Len())/(idSize+20) { //nolint:gosec // Len 非负
		return nil, ErrIndexCorrupt
	}
	x := &Index{Entries: make([]IndexEntry, n)}
	for i := range x.Entries {
		e := &x.Entries[i]
		var p uint32
		if _, err := io.ReadFull(r, e.ID[:]); err != nil {
			return nil, ErrIndexCorrupt
		}
		for _, v := range []any{&p, &e.Offset, &e.Length, &e.PlainLength} {
			if err := binary.Read(r, binary.BigEndian, v); err != nil {
				return nil, ErrIndexCorrupt
			}
		}
		if int(p) >= len(packs) || e.PlainLength > ChunkMax || e.Length > ChunkMax+ChunkMax/8+1024 {
			return nil, ErrIndexCorrupt
		}
		e.Pack = packs[p]
	}
	if r.Len() != 0 {
		return nil, ErrIndexCorrupt
	}
	return x, nil
}

type PackInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type BackupOptions struct {
	Keys       *Keys
	SnapshotID string
	Previous   *Index
	// 预分配 pack 名称；PutPack 返回后数据缓冲可被重用。
	Packs    []string
	PutPack  func(i int, data []byte) error
	PackSize int
	Chunker  func(io.Reader) *Chunker
}

type BackupResult struct {
	Index        *Index
	NewPacks     []PackInfo
	NewBytes     int64
	LogicalBytes int64
}

func Backup(r io.Reader, o BackupOptions) (*BackupResult, error) {
	if o.PackSize <= 0 {
		o.PackSize = DefaultPackSize
	}
	newChunker := o.Chunker
	if newChunker == nil {
		newChunker = NewChunker
	}
	known := map[[idSize]byte]IndexEntry{}
	if o.Previous != nil {
		for _, e := range o.Previous.Entries {
			known[e.ID] = e
		}
	}
	res := &BackupResult{Index: &Index{}}
	var (
		pack    []byte
		packIdx = -1
	)
	flush := func() error {
		if packIdx < 0 || len(pack) == 0 {
			return nil
		}
		if err := o.PutPack(packIdx, pack); err != nil {
			return fmt.Errorf("upload pack %s: %w", o.Packs[packIdx], err)
		}
		res.NewPacks = append(res.NewPacks, PackInfo{Name: o.Packs[packIdx], Size: int64(len(pack))})
		res.NewBytes += int64(len(pack))
		pack = pack[:0]
		return nil
	}
	c := newChunker(r)
	for {
		plain, err := c.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		res.LogicalBytes += int64(len(plain))
		id := o.Keys.ChunkID(plain)
		if e, ok := known[id]; ok {
			res.Index.Entries = append(res.Index.Entries, e)
			continue
		}
		blob, err := o.Keys.SealChunk(id, plain)
		if err != nil {
			return nil, err
		}
		if packIdx < 0 || len(pack)+len(blob) > o.PackSize && len(pack) > 0 {
			if err := flush(); err != nil {
				return nil, err
			}
			packIdx++
			if packIdx >= len(o.Packs) {
				return nil, ErrPackExhausted
			}
		}
		e := IndexEntry{
			ID: id, Pack: o.Packs[packIdx], Offset: uint64(len(pack)),
			Length: uint32(len(blob)), PlainLength: uint32(len(plain)), //nolint:gosec // 不超过 ChunkMax 加开销
		}
		pack = append(pack, blob...)
		known[id] = e
		res.Index.Entries = append(res.Index.Entries, e)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return res, nil
}

type RangeFetcher func(pack string, offset, length int64) (io.ReadCloser, error)

func Restore(w io.Writer, x *Index, keys *Keys, fetch RangeFetcher) error {
	entries := x.Entries
	for i := 0; i < len(entries); {
		j := i + 1
		end := entries[i].Offset + uint64(entries[i].Length)
		for j < len(entries) && entries[j].Pack == entries[i].Pack && entries[j].Offset == end {
			end += uint64(entries[j].Length)
			j++
		}
		rc, err := fetch(entries[i].Pack, int64(entries[i].Offset), int64(end-entries[i].Offset)) //nolint:gosec // 偏移来自已认证的索引
		if err != nil {
			return fmt.Errorf("read pack %s: %w", entries[i].Pack, err)
		}
		for k := i; k < j; k++ {
			blob := make([]byte, entries[k].Length)
			if _, err := io.ReadFull(rc, blob); err != nil {
				_ = rc.Close()
				return fmt.Errorf("read pack %s: %w", entries[k].Pack, err)
			}
			plain, err := keys.OpenChunk(entries[k].ID, blob, int(entries[k].PlainLength))
			if err != nil {
				_ = rc.Close()
				return err
			}
			if _, err := w.Write(plain); err != nil {
				_ = rc.Close()
				return err
			}
		}
		_ = rc.Close()
		i = j
	}
	return nil
}
