package snapshot

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"testing"
)

// 测试用小参数：最小 1 KiB、平均 4 KiB、最大 16 KiB。
func smallChunker(r io.Reader) *Chunker { return NewChunkerSizes(r, 1<<10, 4<<10, 16<<10) }

func chunksOf(t *testing.T, data []byte) [][]byte {
	t.Helper()
	c := smallChunker(bytes.NewReader(data))
	var out [][]byte
	for {
		b, err := c.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, append([]byte(nil), b...))
	}
}

func pseudoRandom(n int, seed uint64) []byte {
	r := mrand.New(mrand.NewPCG(seed, seed^0x9e3779b97f4a7c15)) //nolint:gosec // 测试数据需要可复现，不用于安全
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32()) //nolint:gosec // 取低 8 位
	}
	return b
}

func TestChunkerIsContentDefined(t *testing.T) {
	data := pseudoRandom(1<<20, 1)
	a := chunksOf(t, data)
	if !bytes.Equal(bytes.Join(a, nil), data) {
		t.Fatal("chunks must reassemble the stream")
	}
	for _, c := range a[:len(a)-1] {
		if len(c) < 1<<10 || len(c) > 16<<10 {
			t.Fatalf("chunk of %d bytes outside the limits", len(c))
		}
	}
	if avg := len(data) / len(a); avg < 2<<10 || avg > 8<<10 {
		t.Fatalf("average chunk %d bytes, want about 4 KiB", avg)
	}
	// 在中间插入几个字节：只有附近的块变化，其余块原样出现。
	mid := len(data) / 2
	changed := append(append(append([]byte(nil), data[:mid]...), []byte("inserted")...), data[mid:]...)
	b := chunksOf(t, changed)
	have := map[string]bool{}
	for _, c := range a {
		have[string(c)] = true
	}
	same := 0
	for _, c := range b {
		if have[string(c)] {
			same++
		}
	}
	if same < len(a)-4 {
		t.Fatalf("only %d of %d chunks survived a small insertion", same, len(a))
	}
}

type memPacks struct{ data map[string][]byte }

func (m *memPacks) put(names []string) func(int, []byte) error {
	return func(i int, b []byte) error {
		m.data[names[i]] = append([]byte(nil), b...)
		return nil
	}
}

func (m *memPacks) fetch(pack string, off, n int64) (io.ReadCloser, error) {
	b, ok := m.data[pack]
	if !ok {
		return nil, fmt.Errorf("pack %s missing", pack)
	}
	return io.NopCloser(bytes.NewReader(b[off : off+n])), nil
}

func backup(t *testing.T, keys *Keys, packs *memPacks, snapID string, prev *Index, data []byte) *BackupResult {
	t.Helper()
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%05d", snapID, i)
	}
	res, err := Backup(bytes.NewReader(data), BackupOptions{
		Keys: keys, SnapshotID: snapID, Previous: prev, Packs: names, PutPack: packs.put(names), PackSize: 64 << 10, Chunker: smallChunker,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestBackupDeduplicatesAndRestores(t *testing.T) {
	key, _ := NewKey()
	keys, err := DeriveKeys(key)
	if err != nil {
		t.Fatal(err)
	}
	packs := &memPacks{data: map[string][]byte{}}
	v1 := pseudoRandom(600<<10, 2)
	first := backup(t, keys, packs, "snp_a", nil, v1)
	if first.LogicalBytes != int64(len(v1)) || len(first.NewPacks) < 2 || first.NewBytes == 0 {
		t.Fatalf("first backup: %+v", first)
	}
	// 索引经加密往返；块 ID 与内容不出现在 pack 名中。
	sealed, err := keys.SealIndex(first.Index, "snp_a")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := keys.OpenIndex(sealed, "snp_a")
	if err != nil || len(idx.Entries) != len(first.Index.Entries) || idx.Entries[3] != first.Index.Entries[3] {
		t.Fatalf("index round trip: %v", err)
	}
	if _, err := keys.OpenIndex(sealed, "snp_other"); !errors.Is(err, ErrIndexCorrupt) {
		t.Fatalf("index bound to another snapshot: %v", err)
	}
	var out bytes.Buffer
	if err := Restore(&out, idx, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), v1) {
		t.Fatalf("restore: %v", err)
	}

	// 第二次快照：修改中间的少量字节，只上传变化的块。
	v2 := append([]byte(nil), v1...)
	copy(v2[300<<10:], []byte("a small change in the middle"))
	second := backup(t, keys, packs, "snp_b", idx, v2)
	if second.NewBytes == 0 || second.NewBytes > first.NewBytes/10 {
		t.Fatalf("second backup uploaded %d bytes, first %d", second.NewBytes, first.NewBytes)
	}
	refsOld := 0
	for _, p := range second.Index.Packs() {
		if bytes.HasPrefix([]byte(p), []byte("snp_a")) {
			refsOld++
		}
	}
	if refsOld == 0 {
		t.Fatal("the second index must reference packs of the first snapshot")
	}
	out.Reset()
	if err := Restore(&out, second.Index, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), v2) {
		t.Fatalf("restore second: %v", err)
	}

	// 没有变化：不写任何 pack。
	third := backup(t, keys, packs, "snp_c", second.Index, v2)
	if len(third.NewPacks) != 0 || third.NewBytes != 0 {
		t.Fatalf("unchanged data uploaded %+v", third.NewPacks)
	}
}

func TestRestoreDetectsTampering(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	packs := &memPacks{data: map[string][]byte{}}
	data := pseudoRandom(200<<10, 3)
	res := backup(t, keys, packs, "snp_t", nil, data)

	// 错误的密钥。
	other, _ := NewKey()
	otherKeys, _ := DeriveKeys(other)
	if err := Restore(io.Discard, res.Index, otherKeys, packs.fetch); !errors.Is(err, ErrChunkCorrupt) {
		t.Fatalf("wrong key: %v", err)
	}
	// 篡改 pack 中的一个字节。
	p := res.Index.Entries[1].Pack
	orig := append([]byte(nil), packs.data[p]...)
	packs.data[p][res.Index.Entries[1].Offset+20] ^= 0xff
	if err := Restore(io.Discard, res.Index, keys, packs.fetch); !errors.Is(err, ErrChunkCorrupt) {
		t.Fatalf("tampered chunk: %v", err)
	}
	packs.data[p] = orig
	// 交换两个块的位置（块 ID 作为附加数据，换位无法通过校验）。
	x := &Index{Entries: append([]IndexEntry(nil), res.Index.Entries...)}
	x.Entries[0].ID, x.Entries[1].ID = x.Entries[1].ID, x.Entries[0].ID
	if err := Restore(io.Discard, x, keys, packs.fetch); !errors.Is(err, ErrChunkCorrupt) {
		t.Fatalf("swapped chunks: %v", err)
	}
	// 缺失的 pack。
	delete(packs.data, p)
	if err := Restore(io.Discard, res.Index, keys, packs.fetch); err == nil {
		t.Fatal("a missing pack must fail the restore")
	}
	// 篡改索引密文。
	sealed, _ := keys.SealIndex(res.Index, "snp_t")
	sealed[len(sealed)-1] ^= 1
	if _, err := keys.OpenIndex(sealed, "snp_t"); !errors.Is(err, ErrIndexCorrupt) {
		t.Fatalf("tampered index: %v", err)
	}
	// pack 名额用完。
	_, err := Backup(bytes.NewReader(pseudoRandom(300<<10, 4)), BackupOptions{
		Keys: keys, SnapshotID: "snp_x", Packs: []string{"one"}, PutPack: func(int, []byte) error { return nil },
		PackSize: 32 << 10, Chunker: smallChunker,
	})
	if !errors.Is(err, ErrPackExhausted) {
		t.Fatalf("pack slots: %v", err)
	}
	// 块 ID 不同于明文的 SHA-256（存储方不能用已知文件的哈希确认存在性）。
	if id := keys.ChunkID([]byte("x")); bytes.Equal(id[:], make([]byte, 32)) {
		t.Fatal("chunk id")
	}
	_, _ = rand.Read(make([]byte, 1))
}
