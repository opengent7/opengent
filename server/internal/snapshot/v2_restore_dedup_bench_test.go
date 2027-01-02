package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type pcgStreamReader struct {
	rng *mrand.Rand
}

func newPCGStreamReader(seed uint64) *pcgStreamReader {
	return &pcgStreamReader{
		rng: mrand.New(mrand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), //nolint:gosec // benchmark fixture
	}
}

func (r *pcgStreamReader) Read(p []byte) (int, error) {
	i := 0
	for ; i+8 <= len(p); i += 8 {
		binary.LittleEndian.PutUint64(p[i:], r.rng.Uint64())
	}
	if i < len(p) {
		var tail [8]byte
		binary.LittleEndian.PutUint64(tail[:], r.rng.Uint64())
		copy(p[i:], tail[:])
	}
	return len(p), nil
}

func extractRealCDCChunks(tb testing.TB, count, minLen, maxLen int, seed uint64) [][]byte {
	tb.Helper()
	c := NewChunker(newPCGStreamReader(seed))
	out := make([][]byte, 0, count)
	for len(out) < count {
		ch, err := c.Next()
		if err != nil {
			tb.Fatal(err)
		}
		if len(ch) >= minLen && len(ch) <= maxLen {
			out = append(out, append([]byte(nil), ch...))
		}
	}
	return out
}

type countingMemPacks struct {
	mu    sync.RWMutex
	data  map[string][]byte
	delay time.Duration
	gets  atomic.Int64
	bytes atomic.Int64
}

func (m *countingMemPacks) put(names []string) func(int, []byte) error {
	return func(i int, b []byte) error {
		cp := append([]byte(nil), b...)
		m.mu.Lock()
		m.data[names[i]] = cp
		m.mu.Unlock()
		return nil
	}
}

func (m *countingMemPacks) fetch(ctx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
	m.gets.Add(1)
	m.bytes.Add(n)
	if m.delay > 0 {
		timer := time.NewTimer(m.delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
	m.mu.RLock()
	b, ok := m.data[pack]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("pack %s missing", pack)
	}
	if off < 0 || n < 0 || off+n > int64(len(b)) {
		return nil, io.ErrUnexpectedEOF
	}
	return io.NopCloser(bytes.NewReader(b[off : off+n])), nil
}

type multiChunkStream struct {
	chunks [][]byte
	idx    int
	off    int
}

func (s *multiChunkStream) Read(p []byte) (int, error) {
	for s.idx < len(s.chunks) {
		cur := s.chunks[s.idx]
		if s.off >= len(cur) {
			s.idx++
			s.off = 0
			continue
		}
		n := copy(p, cur[s.off:])
		s.off += n
		return n, nil
	}
	return 0, io.EOF
}

func sha256Chunks(chunks [][]byte) ([32]byte, int64) {
	h := sha256.New()
	var total int64
	for _, c := range chunks {
		_, _ = h.Write(c)
		total += int64(len(c))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, total
}

type restoreBenchCase struct {
	name          string
	chunks        [][]byte
	packSize      int
	wantMinChunks int
	wantEntries   int
}

func buildRestoreBenchFixtures(b *testing.B) []restoreBenchCase {
	b.Helper()
	pool := extractRealCDCChunks(b, 50, 750<<10, 850<<10, 20261230)

	dup192 := make([][]byte, 192)
	for i := range dup192 {
		dup192[i] = pool[0]
	}

	dup20x10 := make([][]byte, 0, 200)
	for i := range 20 {
		for range 10 {
			dup20x10 = append(dup20x10, pool[i])
		}
	}

	dup50x4 := make([][]byte, 0, 200)
	for i := range 50 {
		for range 4 {
			dup50x4 = append(dup50x4, pool[i])
		}
	}

	unique16MiB := make([]byte, 16<<20)
	if _, err := io.ReadFull(newPCGStreamReader(9001), unique16MiB); err != nil {
		b.Fatal(err)
	}

	return []restoreBenchCase{
		{
			name:        "UniqueSingle800KiB",
			chunks:      [][]byte{pool[0]},
			packSize:    DefaultPackSize,
			wantEntries: 1,
		},
		{
			name:          "Unique16MiB",
			chunks:        [][]byte{unique16MiB},
			packSize:      4 << 20,
			wantMinChunks: 7,
		},
		{
			name:        "Dup192x800KiB",
			chunks:      dup192,
			packSize:    DefaultPackSize,
			wantEntries: 192,
		},
		{
			name:        "Dup20x10_800KiB",
			chunks:      dup20x10,
			packSize:    DefaultPackSize,
			wantEntries: 200,
		},
		{
			name:        "DupOverBudget50x4_800KiB",
			chunks:      dup50x4,
			packSize:    DefaultPackSize,
			wantEntries: 200,
		},
	}
}

func BenchmarkV2RestoreDedup(b *testing.B) {
	key, err := NewKey()
	if err != nil {
		b.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		b.Fatal(err)
	}
	cases := buildRestoreBenchFixtures(b)

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			wantSum, totalBytes := sha256Chunks(tc.chunks)
			names := make([]string, 64)
			for i := range names {
				names[i] = fmt.Sprintf("bench-%s-%04d", tc.name, i)
			}
			packs := &countingMemPacks{data: map[string][]byte{}}
			res, err := Backup(&multiChunkStream{chunks: tc.chunks}, BackupOptions{
				Keys:       keys,
				SnapshotID: "snp_bench_" + tc.name,
				Packs:      names,
				PutPack:    packs.put(names),
				PackSize:   tc.packSize,
			})
			if err != nil {
				b.Fatal(err)
			}
			if tc.wantEntries > 0 && len(res.Index.Entries) != tc.wantEntries {
				b.Fatalf("entries = %d, want %d", len(res.Index.Entries), tc.wantEntries)
			}
			if tc.wantMinChunks > 0 && len(res.Index.Entries) < tc.wantMinChunks {
				b.Fatalf("entries = %d, want >= %d", len(res.Index.Entries), tc.wantMinChunks)
			}

			verifyHash := sha256.New()
			if err := RestoreContext(context.Background(), verifyHash, res.Index, keys, packs.fetch); err != nil {
				b.Fatalf("parity restore failed: %v", err)
			}
			var gotSum [32]byte
			verifyHash.Sum(gotSum[:0])
			if gotSum != wantSum {
				b.Fatalf("sha256 mismatch: got %x want %x", gotSum, wantSum)
			}

			for _, rtt := range []struct {
				name  string
				delay time.Duration
			}{
				{name: "RTT0ms", delay: 0},
				{name: "RTT100ms", delay: 100 * time.Millisecond},
			} {
				b.Run(rtt.name, func(b *testing.B) {
					packs.delay = rtt.delay
					packs.gets.Store(0)
					packs.bytes.Store(0)
					b.ReportAllocs()
					b.SetBytes(totalBytes)
					b.ResetTimer()
					for range b.N {
						if err := RestoreContext(context.Background(), io.Discard, res.Index, keys, packs.fetch); err != nil {
							b.Fatal(err)
						}
					}
					b.StopTimer()
					b.ReportMetric(float64(packs.gets.Load())/float64(b.N), "GETs/op")
					b.ReportMetric(float64(packs.bytes.Load())/float64(b.N), "get-B/op")
				})
			}
		})
	}
}

func buildFragmentedIncrementalFixture(tb testing.TB, keys *Keys, generations, numChunks, chunkSize int, churnRate float64) (*Index, *countingMemPacks, [32]byte, int64) {
	tb.Helper()
	rng := mrand.New(mrand.NewPCG(20270102, 0x9e3779b97f4a7c15)) //nolint:gosec // deterministic fixture
	packs := &countingMemPacks{data: map[string][]byte{}}

	entries := make([]IndexEntry, numChunks)
	plains := make([][]byte, numChunks)

	makeChunk := func(gen, slot int) []byte {
		buf := make([]byte, chunkSize)
		prefix := fmt.Sprintf("gen=%02d,slot=%05d,", gen, slot)
		for off := 0; off < len(buf); {
			off += copy(buf[off:], prefix)
			if off+8 <= len(buf) {
				binary.LittleEndian.PutUint64(buf[off:], rng.Uint64())
				off += 8
			}
		}
		return buf
	}

	writeGenPack := func(gen int, slots []int) {
		packName := fmt.Sprintf("gen-%02d-00000", gen)
		var packBuf []byte
		for _, slot := range slots {
			plain := makeChunk(gen, slot)
			id := keys.ChunkID(plain)
			blob, err := keys.SealChunk(id, plain)
			if err != nil {
				tb.Fatal(err)
			}
			entries[slot] = IndexEntry{
				ID:          id,
				Pack:        packName,
				Offset:      uint64(len(packBuf)),
				Length:      uint32(len(blob)),  //nolint:gosec // benchmark chunk fits uint32
				PlainLength: uint32(len(plain)), //nolint:gosec // benchmark chunk fits uint32
			}
			plains[slot] = plain
			packBuf = append(packBuf, blob...)
		}
		packs.data[packName] = packBuf
	}

	allSlots := make([]int, numChunks)
	for i := range numChunks {
		allSlots[i] = i
	}
	writeGenPack(0, allSlots)

	churnCount := max(1, int(float64(numChunks)*churnRate))
	for gen := 1; gen < generations; gen++ {
		perm := rng.Perm(numChunks)[:churnCount]
		slices.Sort(perm)
		writeGenPack(gen, perm)
	}

	wantSum, totalBytes := sha256Chunks(plains)
	return &Index{Entries: entries}, packs, wantSum, totalBytes
}

func BenchmarkV2RestoreFragmentedIncremental(b *testing.B) {
	key, err := NewKey()
	if err != nil {
		b.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		b.Fatal(err)
	}

	idx, packs, wantSum, totalBytes := buildFragmentedIncrementalFixture(b, keys, 15, 1000, 16<<10, 0.20)
	verifyHash := sha256.New()
	if err := RestoreContext(context.Background(), verifyHash, idx, keys, packs.fetch); err != nil {
		b.Fatalf("parity restore failed: %v", err)
	}
	var gotSum [32]byte
	verifyHash.Sum(gotSum[:0])
	if gotSum != wantSum {
		b.Fatalf("sha256 mismatch: got %x want %x", gotSum, wantSum)
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "RTT0ms", delay: 0},
		{name: "RTT80ms", delay: 80 * time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			packs.delay = rtt.delay
			packs.gets.Store(0)
			packs.bytes.Store(0)
			b.ReportAllocs()
			b.SetBytes(totalBytes)
			b.ResetTimer()
			for range b.N {
				if err := RestoreContext(context.Background(), io.Discard, idx, keys, packs.fetch); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(packs.gets.Load())/float64(b.N), "GETs/op")
			b.ReportMetric(float64(packs.bytes.Load())/float64(b.N), "get-B/op")
		})
	}
}
