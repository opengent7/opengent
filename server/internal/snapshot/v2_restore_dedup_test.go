package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sha256Bytes(b []byte) [32]byte {
	return sha256.Sum256(b)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func makeManualPackEntries(t *testing.T, keys *Keys, packs *memPacks, packName string, chunks [][]byte) []IndexEntry {
	t.Helper()
	var packBuf []byte
	entries := make([]IndexEntry, 0, len(chunks))
	for _, ch := range chunks {
		id := keys.ChunkID(ch)
		blob, err := keys.SealChunk(id, ch)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, IndexEntry{
			ID:          id,
			Pack:        packName,
			Offset:      uint64(len(packBuf)),
			Length:      uint32(len(blob)), //nolint:gosec // test chunk fits uint32
			PlainLength: uint32(len(ch)),   //nolint:gosec // test chunk fits uint32
		})
		packBuf = append(packBuf, blob...)
	}
	packs.mu.Lock()
	packs.data[packName] = packBuf
	packs.mu.Unlock()
	return entries
}

func TestV2RestorePlanMatrix(t *testing.T) {
	mk := func(pack string, off uint64, l uint32) IndexEntry {
		return IndexEntry{Pack: pack, Offset: off, Length: l, PlainLength: l}
	}

	c0 := mk("p0", 0, 100)
	c1 := mk("p0", 100, 200)
	c2 := mk("p0", 300, 300)
	u0 := mk("p1", 0, 150)
	u1 := mk("p1", 150, 250)

	cases := []struct {
		name           string
		entries        []IndexEntry
		maxBytes       int64
		maxEntryBytes  int64
		wantFetchSpans int
		wantCacheNil   bool
		wantCacheBytes int64
	}{
		{
			name:           "single_entry_no_cache",
			entries:        []IndexEntry{c0},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 1,
			wantCacheNil:   true,
		},
		{
			name:           "all_unique_no_cache",
			entries:        []IndexEntry{c0, c1, u0, u1},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 2,
			wantCacheNil:   true,
		},
		{
			name:           "zero_budget_disables_cache",
			entries:        []IndexEntry{c0, c0, c0},
			maxBytes:       0,
			maxEntryBytes:  1024,
			wantFetchSpans: 3,
			wantCacheNil:   true,
		},
		{
			name:           "zero_max_entry_disables_cache",
			entries:        []IndexEntry{c0, c0, c0},
			maxBytes:       1024,
			maxEntryBytes:  0,
			wantFetchSpans: 3,
			wantCacheNil:   true,
		},
		{
			name:           "entry_exceeds_max_entry_cap",
			entries:        []IndexEntry{c2, c2, c2},
			maxBytes:       1024,
			maxEntryBytes:  250,
			wantFetchSpans: 3,
			wantCacheNil:   true,
		},
		{
			name:           "single_chunk_repeated_5x",
			entries:        []IndexEntry{c0, c0, c0, c0, c0},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 1,
			wantCacheBytes: 100,
		},
		{
			name:           "contiguous_multi_chunk_repeated",
			entries:        []IndexEntry{c0, c1, c2, c0, c1, c2, c0, c1, c2},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 1,
			wantCacheBytes: 600,
		},
		{
			name:           "partial_span_overlap_populates_cache_for_later_standalone",
			entries:        []IndexEntry{c0, c1, c2, u0, c1, u1, c1},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 3,
			wantCacheBytes: 200,
		},
		{
			name:           "leading_hit_trimmed_from_contiguous_span",
			entries:        []IndexEntry{c0, c0, c1},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 2,
			wantCacheBytes: 100,
		},
		{
			name:           "trailing_hit_trimmed_from_contiguous_span",
			entries:        []IndexEntry{c1, c0, c1},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 2,
			wantCacheBytes: 200,
		},
		{
			name:           "trapped_interior_hit_never_splits_span_and_drops_unused_cache",
			entries:        []IndexEntry{c1, c0, c1, c2},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 2,
			wantCacheNil:   true,
		},
		{
			name:           "trapped_interior_plus_external_hit_keeps_exact_refcount",
			entries:        []IndexEntry{c1, c0, c1, c2, c1},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 2,
			wantCacheBytes: 200,
		},
		{
			name:           "budget_prioritizes_highest_savings_and_packs_smaller_fit",
			entries:        []IndexEntry{c2, c2, c1, c1, c0, c0},
			maxBytes:       400,
			maxEntryBytes:  1024,
			wantFetchSpans: 4,
			wantCacheBytes: 400,
		},
		{
			name:           "zero_length_entries_never_cached",
			entries:        []IndexEntry{mk("p0", 0, 0), mk("p0", 0, 0)},
			maxBytes:       1024,
			maxEntryBytes:  1024,
			wantFetchSpans: 1,
			wantCacheNil:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildRestoreSpans(tc.entries)
			plan := planRestore(tc.entries, tc.maxBytes, tc.maxEntryBytes)
			if len(plan.fetchSpans) > len(raw) {
				t.Fatalf("fetchSpans (%d) exceeded raw spans (%d)", len(plan.fetchSpans), len(raw))
			}
			if len(plan.fetchSpans) != tc.wantFetchSpans {
				t.Fatalf("fetchSpans = %d, want %d", len(plan.fetchSpans), tc.wantFetchSpans)
			}
			if tc.wantCacheNil {
				if plan.cache != nil || len(plan.cacheSpans) != 0 || plan.entryCache != nil {
					t.Fatalf("expected nil cache, got cache=%v cacheSpans=%d", plan.cache != nil, len(plan.cacheSpans))
				}
				return
			}
			if plan.cache == nil {
				t.Fatal("expected non-nil cache")
			}
			if plan.cacheBytes != tc.wantCacheBytes {
				t.Fatalf("cacheBytes = %d, want %d", plan.cacheBytes, tc.wantCacheBytes)
			}
			if plan.cacheBytes > tc.maxBytes {
				t.Fatalf("cacheBytes (%d) exceeded maxBytes (%d)", plan.cacheBytes, tc.maxBytes)
			}

			covered := make([]int, len(tc.entries))
			for _, sp := range plan.fetchSpans {
				for i := sp.start; i < sp.end; i++ {
					covered[i]++
				}
			}
			for _, sp := range plan.cacheSpans {
				for i := sp.start; i < sp.end; i++ {
					covered[i]++
					if plan.entryCache[i] == nil {
						t.Fatalf("cacheSpan entry %d missing entryCache pointer", i)
					}
				}
			}
			for i, cnt := range covered {
				if cnt != 1 {
					t.Fatalf("entry %d covered %d times, want 1", i, cnt)
				}
			}
		})
	}
}

func TestV2RestoreDedupParityAndGETReduction(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unique_only_zero_cache_parity", func(t *testing.T) {
		data := pseudoRandom(600<<10, 1001)
		packs := &memPacks{data: map[string][]byte{}}
		res := backup(t, keys, packs, "snp_unique", nil, data)
		plan := planRestore(res.Index.Entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
		if plan.cache != nil {
			t.Fatal("unique-only restore must not allocate cache")
		}
		var out bytes.Buffer
		if err := Restore(&out, res.Index, keys, packs.fetch); err != nil {
			t.Fatal(err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(data) {
			t.Fatal("sha256 mismatch on unique-only restore")
		}
	})

	t.Run("192_identical_cdc_chunks_single_get", func(t *testing.T) {
		chunk := extractRealCDCChunks(t, 1, 512<<10, 640<<10, 777)[0]
		chunks := make([][]byte, 192)
		for i := range chunks {
			chunks[i] = chunk
		}
		wantSum, _ := sha256Chunks(chunks)

		packs := &countingMemPacks{data: map[string][]byte{}}
		names := []string{"dup-0000", "dup-0001"}
		res, err := Backup(&multiChunkStream{chunks: chunks}, BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_dup192",
			Packs:      names,
			PutPack:    packs.put(names),
			PackSize:   DefaultPackSize,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Index.Entries) != 192 {
			t.Fatalf("entries = %d, want 192", len(res.Index.Entries))
		}

		h := sha256.New()
		if err := RestoreContext(context.Background(), h, res.Index, keys, packs.fetch); err != nil {
			t.Fatal(err)
		}
		var gotSum [32]byte
		h.Sum(gotSum[:0])
		if gotSum != wantSum {
			t.Fatalf("sha256 mismatch: got %x want %x", gotSum, wantSum)
		}
		if gets := packs.gets.Load(); gets != 1 {
			t.Fatalf("GETs = %d, want 1", gets)
		}
	})

	t.Run("interleaved_repeated_and_unique_across_multiple_packs", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		p0Chunks := [][]byte{
			pseudoRandom(12<<10, 2001),
			pseudoRandom(16<<10, 2002),
			pseudoRandom(14<<10, 2003),
		}
		p1Chunks := [][]byte{
			pseudoRandom(10<<10, 2004),
			pseudoRandom(18<<10, 2005),
		}
		p0 := makeManualPackEntries(t, keys, packs, "pack-a", p0Chunks)
		p1 := makeManualPackEntries(t, keys, packs, "pack-b", p1Chunks)

		seq := []int{0, 1, 2, 3, 1, 4, 0, 1, 2, 1, 0, 1, 3, 4, 1, 2, 0}
		allEntries := append(append([]IndexEntry(nil), p0...), p1...)
		allPlain := append(append([][]byte(nil), p0Chunks...), p1Chunks...)

		idx := &Index{Entries: make([]IndexEntry, 0, len(seq))}
		var want bytes.Buffer
		for _, pos := range seq {
			idx.Entries = append(idx.Entries, allEntries[pos])
			want.Write(allPlain[pos])
		}

		var gets atomic.Int64
		plan := planRestore(idx.Entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
		var out bytes.Buffer
		err := restoreContextWithPlan(context.Background(), &out, idx.Entries, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		}, RestoreOptions{}, plan)
		if err != nil {
			t.Fatal(err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want.Bytes()) {
			t.Fatal("sha256 mismatch on interleaved multi-pack restore")
		}
		rawSpans := len(buildRestoreSpans(idx.Entries))
		if gets.Load() >= int64(rawSpans) {
			t.Fatalf("expected GET reduction: got %d, raw spans %d", gets.Load(), rawSpans)
		}
		if plan.cache.liveBytes.Load() != 0 {
			t.Fatalf("cache liveBytes = %d after restore, want 0", plan.cache.liveBytes.Load())
		}
		for k, ce := range plan.cache.entries {
			if ce.data != nil {
				t.Fatalf("cache entry %+v retained ciphertext bytes after restore", k)
			}
		}
	})

	t.Run("window_crossing_over_256_chunks_no_deadlock", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		distinct := make([][]byte, 20)
		for i := range distinct {
			distinct[i] = pseudoRandom(4<<10+i*128, uint64(3000+i)) //nolint:gosec // test seed
		}
		baseEntries := makeManualPackEntries(t, keys, packs, "pack-win", distinct)

		const totalEntries = restoreWindowChunks*2 + 37
		idx := &Index{Entries: make([]IndexEntry, 0, totalEntries)}
		var want bytes.Buffer
		for i := range totalEntries {
			pos := (i * 7) % len(distinct)
			idx.Entries = append(idx.Entries, baseEntries[pos])
			want.Write(distinct[pos])
		}

		var gets atomic.Int64
		var out bytes.Buffer
		err := RestoreContext(context.Background(), &out, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		})
		if err != nil {
			t.Fatal(err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want.Bytes()) {
			t.Fatal("sha256 mismatch across >256-chunk window restore")
		}
		if gets.Load() > int64(len(distinct)) {
			t.Fatalf("GETs = %d, want <= %d", gets.Load(), len(distinct))
		}
	})
}

func TestV2RestoreDedupBudgetAndImmediateEviction(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	t.Run("over_budget_bounded_peak_and_graceful_fallback", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		distinct := make([][]byte, 12)
		for i := range distinct {
			distinct[i] = pseudoRandom(32<<10, uint64(4000+i)) //nolint:gosec // test seed
		}
		baseEntries := makeManualPackEntries(t, keys, packs, "pack-budget", distinct)

		idx := &Index{}
		var want bytes.Buffer
		for i := range distinct {
			repeats := 2 + (i % 5)
			for range repeats {
				idx.Entries = append(idx.Entries, baseEntries[i])
				want.Write(distinct[i])
			}
		}

		const smallBudget = 128 << 10
		oldBudget := restoreCacheBudgetBytes
		restoreCacheBudgetBytes = smallBudget
		t.Cleanup(func() { restoreCacheBudgetBytes = oldBudget })

		plan := planRestore(idx.Entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
		if plan.cache == nil {
			t.Fatal("expected partial cache admission within budget")
		}
		if plan.cacheBytes > smallBudget {
			t.Fatalf("planned cacheBytes = %d, exceeds budget %d", plan.cacheBytes, smallBudget)
		}

		var gets atomic.Int64
		var out bytes.Buffer
		err := restoreContextWithPlan(context.Background(), &out, idx.Entries, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		}, RestoreOptions{}, plan)
		if err != nil {
			t.Fatal(err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want.Bytes()) {
			t.Fatal("sha256 mismatch on over-budget restore")
		}
		if peak := plan.cache.peakBytes.Load(); peak > smallBudget {
			t.Fatalf("peak live cache bytes = %d, exceeds budget %d", peak, smallBudget)
		}
		if live := plan.cache.liveBytes.Load(); live != 0 {
			t.Fatalf("live cache bytes after restore = %d, want 0", live)
		}
		rawSpans := int64(len(buildRestoreSpans(idx.Entries)))
		if gets.Load() >= rawSpans {
			t.Fatalf("expected partial GET savings: gets=%d raw=%d", gets.Load(), rawSpans)
		}
	})

	t.Run("max_entry_cap_skips_oversized_repeated_chunk", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		big := pseudoRandom(64<<10, 4100)
		small := pseudoRandom(8<<10, 4101)
		p0 := makeManualPackEntries(t, keys, packs, "pack-big", [][]byte{big})
		p1 := makeManualPackEntries(t, keys, packs, "pack-small", [][]byte{small})

		idx := &Index{Entries: []IndexEntry{p0[0], p0[0], p0[0], p1[0], p1[0], p1[0]}}
		want := bytes.Join([][]byte{big, big, big, small, small, small}, nil)

		oldMaxEntry := restoreCacheMaxEntryBytes
		restoreCacheMaxEntryBytes = 16 << 10
		t.Cleanup(func() { restoreCacheMaxEntryBytes = oldMaxEntry })

		plan := planRestore(idx.Entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
		if len(plan.fetchSpans) != 4 {
			t.Fatalf("fetchSpans = %d, want 4 (3 big + 1 small)", len(plan.fetchSpans))
		}
		var out bytes.Buffer
		if err := RestoreContext(context.Background(), &out, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}); err != nil {
			t.Fatal(err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want) {
			t.Fatal("sha256 mismatch with max entry cap")
		}
	})

	t.Run("refcount_reaches_zero_frees_memory_mid_restore", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		repeated := pseudoRandom(24<<10, 4200)
		tail := pseudoRandom(16<<10, 4201)
		eRep := makeManualPackEntries(t, keys, packs, "pack-rep", [][]byte{repeated})[0]
		eTail := makeManualPackEntries(t, keys, packs, "pack-tail", [][]byte{tail})[0]

		idx := &Index{Entries: []IndexEntry{eRep, eRep, eRep, eTail}}
		want := bytes.Join([][]byte{repeated, repeated, repeated, tail}, nil)

		plan := planRestore(idx.Entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
		repKey := restoreChunkKey{pack: eRep.Pack, offset: eRep.Offset, length: eRep.Length}
		ce := plan.cache.entries[repKey]
		if ce == nil {
			t.Fatal("expected repeated chunk to be cached")
		}

		var freedBeforeTail atomic.Bool
		var out bytes.Buffer
		err := restoreContextWithPlan(context.Background(), &out, idx.Entries, keys, func(ctx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == "pack-tail" {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					if ce.remaining.Load() == 0 && plan.cache.liveBytes.Load() == 0 {
						if ce.data == nil {
							freedBeforeTail.Store(true)
						}
						break
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(5 * time.Millisecond):
					}
				}
			}
			return packs.fetch(pack, off, n)
		}, RestoreOptions{}, plan)
		if err != nil {
			t.Fatal(err)
		}
		if !freedBeforeTail.Load() {
			t.Fatal("cached ciphertext entry was not freed mid-restore after remaining refCount reached 0")
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want) {
			t.Fatal("sha256 mismatch")
		}
	})
}

func TestV2RestoreDedupSecurityAndIsolation(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	t.Run("corrupted_cached_ciphertext_fails_aead_and_aborts", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 5001)
		e := makeManualPackEntries(t, keys, packs, "pack-corrupt", [][]byte{chunk})[0]
		packs.data["pack-corrupt"][len(packs.data["pack-corrupt"])/2] ^= 0xff

		idx := &Index{Entries: []IndexEntry{e, e, e, e, e, e}}
		var aborted atomic.Int32
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("same_physical_range_with_tampered_second_entry_id_fails_aead", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 5002)
		e := makeManualPackEntries(t, keys, packs, "pack-aad", [][]byte{chunk})[0]
		tampered := e
		tampered.ID[0] ^= 0x01

		idx := &Index{Entries: []IndexEntry{e, tampered}}
		err := RestoreContext(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
	})

	t.Run("same_physical_range_with_tampered_second_entry_plain_length_fails", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 5003)
		e := makeManualPackEntries(t, keys, packs, "pack-plen", [][]byte{chunk})[0]
		tampered := e
		tampered.PlainLength--

		idx := &Index{Entries: []IndexEntry{e, tampered}}
		err := RestoreContext(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
	})

	t.Run("no_cross_restore_or_cross_instance_cache_sharing", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 5004)
		e := makeManualPackEntries(t, keys, packs, "pack-iso", [][]byte{chunk})[0]
		idx := &Index{Entries: []IndexEntry{e, e, e}}

		var gets atomic.Int64
		var out1 bytes.Buffer
		if err := RestoreContext(context.Background(), &out1, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		}); err != nil {
			t.Fatal(err)
		}
		if gets.Load() != 1 {
			t.Fatalf("first restore GETs = %d, want 1", gets.Load())
		}

		packs.data["pack-iso"][len(packs.data["pack-iso"])/2] ^= 0xff
		err := RestoreContext(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("second restore after pack corruption = %v, want ErrChunkCorrupt (must not reuse prior restore cache)", err)
		}
		if gets.Load() != 2 {
			t.Fatalf("total GETs across 2 restores = %d, want 2", gets.Load())
		}
	})

	t.Run("wrong_instance_key_fails_aead_on_duplicated_entries", func(t *testing.T) {
		otherKey, _ := NewKey()
		otherKeys, _ := DeriveKeys(otherKey)
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 5005)
		e := makeManualPackEntries(t, keys, packs, "pack-xkey", [][]byte{chunk})[0]
		idx := &Index{Entries: []IndexEntry{e, e, e, e}}

		err := RestoreContext(context.Background(), io.Discard, idx, otherKeys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("wrong instance key err = %v, want ErrChunkCorrupt", err)
		}
	})
}

func TestV2RestoreDedupCancellationErrorsAndRace(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	t.Run("leader_fetch_error_unblocks_waiters_and_calls_on_abort", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 6001)
		e := makeManualPackEntries(t, keys, packs, "pack-fail", [][]byte{chunk})[0]
		idx := &Index{Entries: []IndexEntry{e, e, e, e, e, e, e, e}}

		fetchErr := errors.New("s3 503 on leader fetch")
		var aborted atomic.Int32
		start := time.Now()
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(_ context.Context, _ string, _, _ int64) (io.ReadCloser, error) {
			time.Sleep(20 * time.Millisecond)
			return nil, fetchErr
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, fetchErr) {
			t.Fatalf("err = %v, want %v", err, fetchErr)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("took too long: %v", time.Since(start))
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("leader_short_read_unblocks_waiters_and_calls_on_abort", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 6002)
		e := makeManualPackEntries(t, keys, packs, "pack-short", [][]byte{chunk})[0]
		idx := &Index{Entries: []IndexEntry{e, e, e, e}}

		var aborted atomic.Int32
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(_ context.Context, _ string, _, n int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(make([]byte, max(1, n/2)))), nil
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("mid_restore_context_cancel_while_leader_stalled", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 6003)
		e := makeManualPackEntries(t, keys, packs, "pack-cancel", [][]byte{chunk})[0]
		idx := &Index{Entries: []IndexEntry{e, e, e, e, e, e}}

		ctx, cancel := context.WithCancel(context.Background())
		var aborted atomic.Int32
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		err := RestoreContextWithOptions(ctx, io.Discard, idx, keys, func(fCtx context.Context, _ string, _, _ int64) (io.ReadCloser, error) {
			<-fCtx.Done()
			return nil, fCtx.Err()
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("cancel took too long: %v", time.Since(start))
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("stalled_output_pipe_with_duplicates_aborts_on_cancel", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(32<<10, 6004)
		e := makeManualPackEntries(t, keys, packs, "pack-pipe", [][]byte{chunk})[0]
		idx := &Index{Entries: make([]IndexEntry, 32)}
		for i := range idx.Entries {
			idx.Entries[i] = e
		}

		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(40 * time.Millisecond)
			cancel()
		}()

		var aborted atomic.Int32
		start := time.Now()
		err := RestoreContextWithOptions(ctx, pw, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(abortErr error) {
				aborted.Add(1)
				_ = pw.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("stalled pipe cancel took too long: %v", time.Since(start))
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("writer_error_mid_restore_unblocks_cache_feeder_no_leak", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunk := pseudoRandom(16<<10, 6005)
		e := makeManualPackEntries(t, keys, packs, "pack-werr", [][]byte{chunk})[0]
		idx := &Index{Entries: make([]IndexEntry, 64)}
		for i := range idx.Entries {
			idx.Entries[i] = e
		}

		writeErr := errors.New("disk full on restore writer")
		var writes int
		var aborted atomic.Int32
		err := RestoreContextWithOptions(context.Background(), writerFunc(func(p []byte) (int, error) {
			writes++
			if writes == 3 {
				return 0, writeErr
			}
			return len(p), nil
		}), idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, writeErr) {
			t.Fatalf("err = %v, want %v", err, writeErr)
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("concurrent_restores_and_heavy_dup_race_stress", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		chunks := make([][]byte, 10)
		for i := range chunks {
			chunks[i] = pseudoRandom(16<<10+i*512, uint64(7000+i)) //nolint:gosec // test seed
		}
		pA := makeManualPackEntries(t, keys, packs, "race-a", chunks[:5])
		pB := makeManualPackEntries(t, keys, packs, "race-b", chunks[5:])
		allEntries := append(append([]IndexEntry(nil), pA...), pB...)

		idx := &Index{Entries: make([]IndexEntry, 0, 200)}
		var want bytes.Buffer
		for i := range 200 {
			pos := (i * 3) % len(allEntries)
			idx.Entries = append(idx.Entries, allEntries[pos])
			want.Write(chunks[pos])
		}
		wantSum := sha256Bytes(want.Bytes())

		const workers = 8
		var wg sync.WaitGroup
		errCh := make(chan error, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var gets atomic.Int64
				h := sha256.New()
				err := RestoreContext(context.Background(), h, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
					gets.Add(1)
					return packs.fetch(pack, off, n)
				})
				if err != nil {
					errCh <- err
					return
				}
				var got [32]byte
				h.Sum(got[:0])
				if got != wantSum {
					errCh <- fmt.Errorf("sha256 mismatch: got %x want %x", got, wantSum)
					return
				}
				if g := gets.Load(); g != int64(len(allEntries)) {
					errCh <- fmt.Errorf("GETs = %d, want %d", g, len(allEntries))
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}
