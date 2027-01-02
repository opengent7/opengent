package snapshot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type trackingReadCloser struct {
	r      io.Reader
	closed atomic.Bool
	open   *atomic.Int64
}

func newTrackingReadCloser(r io.Reader, open *atomic.Int64) *trackingReadCloser {
	open.Add(1)
	return &trackingReadCloser{r: r, open: open}
}

func (t *trackingReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }

func (t *trackingReadCloser) Close() error {
	if t.closed.CompareAndSwap(false, true) {
		t.open.Add(-1)
	}
	return nil
}

type failingAfterReader struct {
	data      []byte
	failAfter int
	read      int
	err       error
}

func (f *failingAfterReader) Read(p []byte) (int, error) {
	if f.read >= f.failAfter {
		return 0, f.err
	}
	rem := f.failAfter - f.read
	if len(p) > rem {
		p = p[:rem]
	}
	n := copy(p, f.data[f.read:])
	f.read += n
	if n == 0 {
		return 0, f.err
	}
	return n, nil
}

func TestV2RestoreCoalescePlanMatrix(t *testing.T) {
	const kiB = 1024
	mk := func(pack string, off uint64, l uint32) IndexEntry {
		return IndexEntry{Pack: pack, Offset: off, Length: l, PlainLength: l}
	}

	cases := []struct {
		name        string
		entries     []IndexEntry
		maxGap      uint64
		wantBatches int
		wantRanges  [][2]uint64
	}{
		{
			name: "contiguous_same_pack_single_batch",
			entries: []IndexEntry{
				mk("p0", 0, 100*kiB),
				mk("p0", 100*kiB, 100*kiB),
				mk("p0", 200*kiB, 100*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 1,
			wantRanges:  [][2]uint64{{0, 300 * kiB}},
		},
		{
			name: "gapped_within_max_gap_and_ratio_ge_half_coalesces",
			entries: []IndexEntry{
				mk("p0", 0, 200*kiB),
				mk("p0", 300*kiB, 200*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 1,
			wantRanges:  [][2]uint64{{0, 500 * kiB}},
		},
		{
			name: "gapped_exact_half_ratio_coalesces",
			entries: []IndexEntry{
				mk("p0", 0, 100*kiB),
				mk("p0", 300*kiB, 100*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 1,
			wantRanges:  [][2]uint64{{0, 400 * kiB}},
		},
		{
			name: "gapped_ratio_below_half_splits",
			entries: []IndexEntry{
				mk("p0", 0, 100*kiB),
				mk("p0", 301*kiB, 100*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 2,
			wantRanges:  [][2]uint64{{0, 100 * kiB}, {301 * kiB, 100 * kiB}},
		},
		{
			name: "gapped_exceeds_max_gap_splits",
			entries: []IndexEntry{
				mk("p0", 0, 1024*kiB),
				mk("p0", (1024+513)*kiB, 1024*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 2,
			wantRanges:  [][2]uint64{{0, 1024 * kiB}, {(1024 + 513) * kiB, 1024 * kiB}},
		},
		{
			name: "interleaved_multi_pack_and_out_of_order_offsets_coalesce_per_pack",
			entries: []IndexEntry{
				mk("p0", 200*kiB, 100*kiB),
				mk("p1", 100*kiB, 100*kiB),
				mk("p0", 0, 100*kiB),
				mk("p1", 0, 100*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 2,
			wantRanges:  [][2]uint64{{0, 300 * kiB}, {0, 200 * kiB}},
		},
		{
			name: "overlapping_uncached_duplicate_never_underflows",
			entries: []IndexEntry{
				mk("p0", 0, 100*kiB),
				mk("p0", 0, 100*kiB),
				mk("p0", 100*kiB, 100*kiB),
			},
			maxGap:      512 * kiB,
			wantBatches: 2,
			wantRanges:  [][2]uint64{{0, 100 * kiB}, {0, 200 * kiB}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildRestoreSpans(tc.entries)
			batches := buildCoalescedFetchBatches(tc.entries, raw, false, tc.maxGap, maxRestoreCoalesceSpanBytes)
			if len(batches) != tc.wantBatches {
				t.Fatalf("batches = %d, want %d (%+v)", len(batches), tc.wantBatches, batches)
			}
			for i, want := range tc.wantRanges {
				if batches[i].offset != want[0] || batches[i].length != want[1] {
					t.Fatalf("batch[%d] = [%d, len=%d], want [%d, len=%d]", i, batches[i].offset, batches[i].length, want[0], want[1])
				}
			}
			covered := make([]int, len(tc.entries))
			for _, b := range batches {
				for _, item := range b.items {
					covered[item.idx]++
				}
			}
			for i, c := range covered {
				if c != 1 {
					t.Fatalf("entry %d covered %d times, want 1", i, c)
				}
			}
		})
	}
}

func TestV2RestoreCoalesceRuntimeEdgeCases(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("gapped_multi_pack_interleaved_and_corrupted_gap_ignored", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		p0Chunks := make([][]byte, 8)
		p1Chunks := make([][]byte, 8)
		for i := range 8 {
			p0Chunks[i] = pseudoRandom(40<<10+i*128, uint64(8100+i)) //nolint:gosec // test seed
			p1Chunks[i] = pseudoRandom(40<<10+i*128, uint64(8200+i)) //nolint:gosec // test seed
		}
		e0 := makeManualPackEntries(t, keys, packs, "pack-gap-0", p0Chunks)
		e1 := makeManualPackEntries(t, keys, packs, "pack-gap-1", p1Chunks)

		for _, gapIdx := range []int{1, 3, 5} {
			g := e0[gapIdx]
			for pos := g.Offset; pos < g.Offset+uint64(g.Length); pos++ {
				packs.data["pack-gap-0"][pos] ^= 0xaa
			}
		}

		idx := &Index{Entries: []IndexEntry{
			e0[6], e1[4], e0[0], e1[2], e0[4], e1[6], e0[2], e1[0],
		}}
		want := bytes.Join([][]byte{
			p0Chunks[6], p1Chunks[4], p0Chunks[0], p1Chunks[2],
			p0Chunks[4], p1Chunks[6], p0Chunks[2], p1Chunks[0],
		}, nil)

		var gets atomic.Int64
		var openStreams atomic.Int64
		var out bytes.Buffer
		err := RestoreContext(context.Background(), &out, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			rc, ferr := packs.fetch(pack, off, n)
			if ferr != nil {
				return nil, ferr
			}
			return newTrackingReadCloser(rc, &openStreams), nil
		})
		if err != nil {
			t.Fatalf("RestoreContext failed: %v", err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want) {
			t.Fatal("sha256 mismatch on gapped multi-pack coalesced restore")
		}
		if gets.Load() != 2 {
			t.Fatalf("GETs = %d, want 2 (1 coalesced GET per pack)", gets.Load())
		}
		if openStreams.Load() != 0 {
			t.Fatalf("leaked %d open streams", openStreams.Load())
		}
	})

	t.Run("mixed_dedup_and_coalesced_across_multiple_windows", func(t *testing.T) {
		packs := &memPacks{data: map[string][]byte{}}
		const numPacks = 6
		const chunksPerPack = 60
		packEntries := make([][]IndexEntry, numPacks)
		packPlain := make([][][]byte, numPacks)
		for p := range numPacks {
			plain := make([][]byte, chunksPerPack)
			for c := range chunksPerPack {
				plain[c] = pseudoRandom(12<<10+(c%5)*512, uint64(9000+p*100+c)) //nolint:gosec // test seed
			}
			packPlain[p] = plain
			packEntries[p] = makeManualPackEntries(t, keys, packs, "mix-pack-"+string(rune('a'+p)), plain)
		}

		idx := &Index{}
		var want bytes.Buffer
		for i := range 340 {
			p := i % numPacks
			c := (i / numPacks) % chunksPerPack
			if i%7 == 0 {
				p = 0
				c = 0
			} else if i%2 == 1 {
				c = (c * 2) % chunksPerPack
			}
			idx.Entries = append(idx.Entries, packEntries[p][c])
			want.Write(packPlain[p][c])
		}

		var gets atomic.Int64
		var out bytes.Buffer
		err := RestoreContext(context.Background(), &out, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(pack, off, n)
		})
		if err != nil {
			t.Fatalf("RestoreContext failed: %v", err)
		}
		if sha256Bytes(out.Bytes()) != sha256Bytes(want.Bytes()) {
			t.Fatal("sha256 mismatch on mixed dedup+coalesced multi-window restore")
		}
		rawSpans := int64(len(buildRestoreSpans(idx.Entries)))
		if gets.Load() >= rawSpans/5 {
			t.Fatalf("expected >=5x GET reduction: got %d, rawSpans=%d", gets.Load(), rawSpans)
		}
	})

	t.Run("corrupted_chunk_in_coalesced_span_fails_auth_and_aborts", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunks := [][]byte{
			pseudoRandom(32<<10, 9501),
			pseudoRandom(32<<10, 9502),
			pseudoRandom(32<<10, 9503),
		}
		e := makeManualPackEntries(t, keys, packs, "pack-bad-chunk", chunks)
		packs.data["pack-bad-chunk"][e[2].Offset+uint64(e[2].Length)/2] ^= 0xff

		idx := &Index{Entries: []IndexEntry{e[2], e[0]}}
		var aborted atomic.Int32
		var openStreams atomic.Int64
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			rc, ferr := packs.fetch(pack, off, n)
			if ferr != nil {
				return nil, ferr
			}
			return newTrackingReadCloser(rc, &openStreams), nil
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		if openStreams.Load() != 0 {
			t.Fatalf("leaked %d open streams", openStreams.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("dropped_connection_during_gap_skip_aborts_without_leaks", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		chunks := [][]byte{
			pseudoRandom(32<<10, 9601),
			pseudoRandom(32<<10, 9602),
			pseudoRandom(32<<10, 9603),
		}
		e := makeManualPackEntries(t, keys, packs, "pack-drop-gap", chunks)
		idx := &Index{Entries: []IndexEntry{e[0], e[2]}}

		dropErr := errors.New("connection reset by peer during gap skip")
		var aborted atomic.Int32
		var openStreams atomic.Int64
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			b := packs.data[pack][off : off+n]
			cutAt := int(e[0].Length) + int(e[1].Length)/2
			return newTrackingReadCloser(&failingAfterReader{data: b, failAfter: cutAt, err: dropErr}, &openStreams), nil
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, dropErr) {
			t.Fatalf("err = %v, want %v", err, dropErr)
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		if openStreams.Load() != 0 {
			t.Fatalf("leaked %d open streams", openStreams.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("dropped_connection_mid_multi_pack_cancels_siblings_and_closes_streams", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		packs := &memPacks{data: map[string][]byte{}}
		p0 := makeManualPackEntries(t, keys, packs, "pack-drop-a", [][]byte{
			pseudoRandom(24<<10, 9701),
			pseudoRandom(24<<10, 9702),
			pseudoRandom(24<<10, 9703),
		})
		p1 := makeManualPackEntries(t, keys, packs, "pack-drop-b", [][]byte{
			pseudoRandom(24<<10, 9704),
			pseudoRandom(24<<10, 9705),
			pseudoRandom(24<<10, 9706),
		})
		idx := &Index{Entries: []IndexEntry{p0[0], p1[0], p0[2], p1[2]}}

		dropErr := errors.New("egress tunnel dropped")
		siblingStarted := make(chan struct{})
		var once sync.Once
		var siblingCancelled atomic.Bool
		var aborted atomic.Int32
		var openStreams atomic.Int64

		start := time.Now()
		err := RestoreContextWithOptions(context.Background(), io.Discard, idx, keys, func(ctx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == "pack-drop-a" {
				<-siblingStarted
				b := packs.data[pack][off : off+n]
				return newTrackingReadCloser(&failingAfterReader{data: b, failAfter: int(p0[0].Length) / 2, err: dropErr}, &openStreams), nil
			}
			once.Do(func() { close(siblingStarted) })
			select {
			case <-ctx.Done():
				siblingCancelled.Store(true)
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				return packs.fetch(pack, off, n)
			}
		}, RestoreOptions{
			OnAbort: func(error) { aborted.Add(1) },
		})
		if !errors.Is(err, dropErr) {
			t.Fatalf("err = %v, want %v", err, dropErr)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("abort took too long: %v", time.Since(start))
		}
		if !siblingCancelled.Load() {
			t.Fatal("stalled sibling fetch was not cancelled")
		}
		if aborted.Load() != 1 {
			t.Fatalf("OnAbort calls = %d, want 1", aborted.Load())
		}
		if openStreams.Load() != 0 {
			t.Fatalf("leaked %d open streams", openStreams.Load())
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("exact_sha256_parity_on_15_gen_fragmented_incremental", func(t *testing.T) {
		idx, packs, wantSum, _ := buildFragmentedIncrementalFixture(t, keys, 15, 600, 16<<10, 0.20)
		var out bytes.Buffer
		var gets atomic.Int64
		err := RestoreContext(context.Background(), &out, idx, keys, func(ctx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			gets.Add(1)
			return packs.fetch(ctx, pack, off, n)
		})
		if err != nil {
			t.Fatalf("RestoreContext failed: %v", err)
		}
		if got := sha256.Sum256(out.Bytes()); got != wantSum {
			t.Fatalf("sha256 mismatch: got %x want %x", got, wantSum)
		}
		rawSpans := int64(len(buildRestoreSpans(idx.Entries)))
		if gets.Load() > rawSpans/3 {
			t.Fatalf("expected >=3x GET reduction on uniform 15-gen fragmented incremental: got %d, rawSpans=%d", gets.Load(), rawSpans)
		}
	})
}

func TestV2RestoreFetchRangeValidationMatrix(t *testing.T) {
	t.Run("validateFetchRange_boundaries", func(t *testing.T) {
		cases := []struct {
			name    string
			offset  uint64
			length  uint64
			wantOK  bool
			wantOff int64
			wantLen int64
		}{
			{name: "zero_length_at_zero", offset: 0, length: 0, wantOK: false},
			{name: "zero_length_nonzero_off", offset: 128, length: 0, wantOK: false},
			{name: "normal_range", offset: 1024, length: 4096, wantOK: true, wantOff: 1024, wantLen: 4096},
			{name: "max_valid_end_exact", offset: math.MaxInt64 - 1, length: 1, wantOK: true, wantOff: math.MaxInt64 - 1, wantLen: 1},
			{name: "max_int64_offset_len_1_overflows_end", offset: math.MaxInt64, length: 1, wantOK: false},
			{name: "crosses_max_int64", offset: math.MaxInt64 - 4, length: 16, wantOK: false},
			{name: "unsigned_wraparound", offset: math.MaxUint64, length: 16, wantOK: false},
			{name: "unsigned_near_wraparound", offset: math.MaxUint64 - 4, length: 16, wantOK: false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				off, length, err := validateFetchRange("pack-test", tc.offset, tc.length)
				if tc.wantOK {
					if err != nil || off != tc.wantOff || length != tc.wantLen {
						t.Fatalf("validateFetchRange(%d, %d) = (%d, %d, %v), want (%d, %d, nil)",
							tc.offset, tc.length, off, length, err, tc.wantOff, tc.wantLen)
					}
					return
				}
				if err == nil {
					t.Fatalf("validateFetchRange(%d, %d) succeeded with (%d, %d), want error",
						tc.offset, tc.length, off, length)
				}
			})
		}
	})

	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		t.Fatal(err)
	}

	invalidEntries := []struct {
		name  string
		entry IndexEntry
	}{
		{name: "max_int64_len_1", entry: IndexEntry{Pack: "p0", Offset: math.MaxInt64, Length: 1, PlainLength: 1}},
		{name: "crosses_max_int64", entry: IndexEntry{Pack: "p0", Offset: math.MaxInt64 - 4, Length: 16, PlainLength: 16}},
		{name: "unsigned_wraparound", entry: IndexEntry{Pack: "p0", Offset: math.MaxUint64, Length: 16, PlainLength: 16}},
		{name: "zero_length", entry: IndexEntry{Pack: "p0", Offset: 0, Length: 0, PlainLength: 0}},
	}

	for _, tc := range invalidEntries {
		t.Run("single_entry/"+tc.name, func(t *testing.T) {
			var fetchCalls atomic.Int64
			var aborts atomic.Int64
			err := RestoreContextWithOptions(context.Background(), io.Discard, &Index{Entries: []IndexEntry{tc.entry}}, keys,
				func(_ context.Context, _ string, _, _ int64) (io.ReadCloser, error) {
					fetchCalls.Add(1)
					return nil, errors.New("fetcher must not be called")
				},
				RestoreOptions{OnAbort: func(error) { aborts.Add(1) }},
			)
			if err == nil {
				t.Fatal("expected invalid range error on single-entry restore")
			}
			if fetchCalls.Load() != 0 {
				t.Fatalf("fetchCalls = %d, want 0", fetchCalls.Load())
			}
			if aborts.Load() != 1 {
				t.Fatalf("OnAbort calls = %d, want 1", aborts.Load())
			}
		})

		t.Run("batched_entries/"+tc.name, func(t *testing.T) {
			var fetchCalls atomic.Int64
			var aborts atomic.Int64
			e2 := tc.entry
			e2.Pack = "p1"
			err := RestoreContextWithOptions(context.Background(), io.Discard, &Index{Entries: []IndexEntry{tc.entry, e2}}, keys,
				func(_ context.Context, _ string, _, _ int64) (io.ReadCloser, error) {
					fetchCalls.Add(1)
					return nil, errors.New("fetcher must not be called")
				},
				RestoreOptions{OnAbort: func(error) { aborts.Add(1) }},
			)
			if err == nil {
				t.Fatal("expected invalid range error on batched restore")
			}
			if fetchCalls.Load() != 0 {
				t.Fatalf("fetchCalls = %d, want 0", fetchCalls.Load())
			}
			if aborts.Load() != 1 {
				t.Fatalf("OnAbort calls = %d, want 1", aborts.Load())
			}
		})
	}
}
