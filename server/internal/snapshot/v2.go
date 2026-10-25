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

// 格式 v2（D-058）：打包流（tar + zstd 之前的 tar 流）按内容切块；每块以实例的快照密钥派生的密钥计算块 ID、压缩并加密，
// 追加写入 pack 文件；每份快照一个完整的加密索引，按流的顺序列出全部块。同一实例的后续快照只上传前一份快照没有的块。
const (
	// FormatV1 是整体打包、分块加密、固定分段的格式（D-055）。
	FormatV1 = 1
	// FormatV2 是按内容切块、跨快照去重并独立加密索引的格式（D-058）。
	FormatV2 = 2
	// DefaultPackSize 是 pack 文件的目标大小：写满后经一个预签名 PUT 上传。
	DefaultPackSize = 64 << 20
	idSize          = 32
	nonceSize       = 12
	indexMagic      = "OGIDX2\n"
)

// v2 的错误。
var (
	// ErrChunkCorrupt 表示块认证、解压、明文长度或块 ID 校验失败。
	ErrChunkCorrupt = errors.New("snapshot: chunk is corrupt or was tampered with")
	// ErrIndexCorrupt 表示索引认证或格式校验失败。
	ErrIndexCorrupt = errors.New("snapshot: index is corrupt or was tampered with")
	// ErrPackExhausted 表示新块超过控制面预分配的 pack 上传数量。
	ErrPackExhausted = errors.New("snapshot: more packs than upload slots")
)

// Keys 是由实例快照密钥派生的密钥：块 ID 密钥（HMAC）、块加密密钥与索引加密密钥。实例快照密钥由控制面以主密钥封装保存，
// 同一实例的所有 v2 快照共用，才能跨快照识别相同的块。
type Keys struct {
	id, chunk, index []byte
	chunkAEAD        cipher.AEAD
	indexAEAD        cipher.AEAD
}

// DeriveKeys 以 HKDF-SHA256 从实例快照密钥派生各密钥。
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

// ChunkID 是块 ID：HMAC-SHA256(块 ID 密钥, 明文)。存储方不能用已知内容的哈希确认它是否存在。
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

// SealChunk 压缩并加密一块：nonce ‖ AES-256-GCM(zstd(明文))，附加数据为块 ID。
func (k *Keys) SealChunk(id [idSize]byte, plain []byte) ([]byte, error) {
	nonce := make([]byte, nonceSize, nonceSize+len(plain)/2+64)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.chunkAEAD.Seal(nonce, nonce, chunkEncoder.EncodeAll(plain, nil), id[:]), nil
}

// OpenChunk 解密、解压一块并校验块 ID（防止替换为同一密钥下的其他块）。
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

// IndexEntry 是索引中的一块：在流中按顺序排列；Pack 是所在 pack 的名称，Offset / Length 是密文在 pack 中的位置。
type IndexEntry struct {
	ID          [idSize]byte
	Pack        string
	Offset      uint64
	Length      uint32
	PlainLength uint32
}

// Index 是一份快照的完整块列表。
type Index struct {
	Entries []IndexEntry
}

// Packs 返回索引引用的 pack（按首次出现的顺序，不重复）。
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

// SealIndex 编码、压缩并加密索引（附加数据绑定快照 ID）。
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

// OpenIndex 解密并解码索引。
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

// PackInfo 是本次快照写入的一个新 pack。
type PackInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// BackupOptions 是一次 v2 快照的参数。
type BackupOptions struct {
	Keys       *Keys
	SnapshotID string
	// Previous 是同一实例前一份 v2 快照的索引（没有时为 nil）：其中已有的块不再上传，索引直接引用原位置。
	Previous *Index
	// Packs 是控制面预先分配的 pack 名称；PutPack 上传第 i 个（数据在返回后可以重用）。
	Packs    []string
	PutPack  func(i int, data []byte) error
	PackSize int
	// Chunker 为 nil 时用默认参数切块。
	Chunker func(io.Reader) *Chunker
}

// BackupResult 是一次 v2 快照的结果：完整索引、新写入的 pack 与字节数。
type BackupResult struct {
	Index    *Index
	NewPacks []PackInfo
	// NewBytes 是新 pack 的总大小；LogicalBytes 是快照的明文总大小。
	NewBytes     int64
	LogicalBytes int64
}

// Backup 切块、去重、加密并写入 pack，返回本快照的完整索引（尚未上传）。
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

// RangeFetcher 读取 pack 中从 offset 开始的 length 字节。
type RangeFetcher func(pack string, offset, length int64) (io.ReadCloser, error)

// Restore 按索引顺序读取、解密并校验各块，把明文流写入 w。同一 pack 中相邻的块合并为一次范围读取。
func Restore(w io.Writer, x *Index, keys *Keys, fetch RangeFetcher) error {
	entries := x.Entries
	for i := 0; i < len(entries); {
		// 找出从 i 开始、在同一 pack 中首尾相接的一段。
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
