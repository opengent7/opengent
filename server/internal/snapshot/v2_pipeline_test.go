package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitGoroutinesSettled(t *testing.T, baseline int, tolerance int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+tolerance {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak detected: baseline=%d current=%d", baseline, runtime.NumGoroutine())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestV2WireFormatAndInstanceKeyIsolation(t *testing.T) {
	keyA, _ := NewKey()
	keyB, _ := NewKey()
	keysA, err := DeriveKeys(keyA)
	if err != nil {
		t.Fatal(err)
	}
	keysB, err := DeriveKeys(keyB)
	if err != nil {
		t.Fatal(err)
	}

	plain := pseudoRandom(256<<10, 11)
	if keysA.ChunkID(plain) == keysB.ChunkID(plain) {
		t.Fatal("different instance keys must not produce identical chunk IDs")
	}

	packs := &memPacks{data: map[string][]byte{}}
	res := backup(t, keysA, packs, "snp_wire", nil, plain)
	if len(res.Index.Entries) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(res.Index.Entries))
	}

	for _, e := range res.Index.Entries {
		packs.mu.RLock()
		blob := append([]byte(nil), packs.data[e.Pack][e.Offset:e.Offset+uint64(e.Length)]...)
		packs.mu.RUnlock()
		if _, err := keysA.OpenChunk(e.ID, blob, int(e.PlainLength)); err != nil {
			t.Fatalf("standalone OpenChunk failed on parallel Backup output: %v", err)
		}
		if _, err := keysB.OpenChunk(e.ID, blob, int(e.PlainLength)); !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("cross-instance OpenChunk = %v, want ErrChunkCorrupt", err)
		}
	}

	manualPack := &memPacks{data: map[string][]byte{}}
	chunks := chunksOf(t, plain)
	var packBuf []byte
	idx := &Index{}
	for _, ch := range chunks {
		id := keysA.ChunkID(ch)
		blob, err := keysA.SealChunk(id, ch)
		if err != nil {
			t.Fatal(err)
		}
		idx.Entries = append(idx.Entries, IndexEntry{
			ID:          id,
			Pack:        "legacy-pack",
			Offset:      uint64(len(packBuf)),
			Length:      uint32(len(blob)), //nolint:gosec // test chunk size fits uint32
			PlainLength: uint32(len(ch)),   //nolint:gosec // test chunk size fits uint32
		})
		packBuf = append(packBuf, blob...)
	}
	manualPack.data["legacy-pack"] = packBuf

	var restored bytes.Buffer
	if err := Restore(&restored, idx, keysA, manualPack.fetch); err != nil {
		t.Fatalf("parallel Restore failed on legacy SealChunk output: %v", err)
	}
	if !bytes.Equal(restored.Bytes(), plain) {
		t.Fatal("restored data mismatch against legacy SealChunk pack")
	}
}

func TestV2BackupDeterministicOrderAndIntraSnapshotDedup(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	block := pseudoRandom(64<<10, 123)
	var stream []byte
	for range 8 {
		stream = append(stream, block...)
	}

	packs1 := &memPacks{data: map[string][]byte{}}
	packs2 := &memPacks{data: map[string][]byte{}}
	res1 := backup(t, keys, packs1, "snp_det", nil, stream)
	res2 := backup(t, keys, packs2, "snp_det", nil, stream)

	if len(res1.Index.Entries) != len(res2.Index.Entries) {
		t.Fatalf("entry counts differ: %d vs %d", len(res1.Index.Entries), len(res2.Index.Entries))
	}
	for i := range res1.Index.Entries {
		if res1.Index.Entries[i].ID != res2.Index.Entries[i].ID ||
			res1.Index.Entries[i].PlainLength != res2.Index.Entries[i].PlainLength {
			t.Fatalf("entry %d mismatch: %+v vs %+v", i, res1.Index.Entries[i], res2.Index.Entries[i])
		}
	}
	if res1.NewBytes >= int64(len(stream))/3 {
		t.Fatalf("intra-snapshot duplicates were not deduplicated: uploaded %d bytes for %d logical bytes", res1.NewBytes, len(stream))
	}
	var out bytes.Buffer
	if err := Restore(&out, res1.Index, keys, packs1.fetch); err != nil || !bytes.Equal(out.Bytes(), stream) {
		t.Fatalf("restore repeated stream failed: err=%v eq=%v", err, bytes.Equal(out.Bytes(), stream))
	}
}

func TestV2EmptyWorkspace(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	packs := &memPacks{data: map[string][]byte{}}
	res := backup(t, keys, packs, "snp_empty", nil, nil)
	if res.LogicalBytes != 0 || res.NewBytes != 0 || len(res.NewPacks) != 0 || len(res.Index.Entries) != 0 {
		t.Fatalf("unexpected non-empty backup result: %+v", res)
	}
	var out bytes.Buffer
	if err := Restore(&out, res.Index, keys, packs.fetch); err != nil || out.Len() != 0 {
		t.Fatalf("restore empty index failed: err=%v len=%d", err, out.Len())
	}
}

func TestV2HugeSingleStream(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	data := pseudoRandom(20<<20+313, 55)
	names := make([]string, 8)
	for i := range names {
		names[i] = fmt.Sprintf("huge-%02d", i)
	}
	packs := &memPacks{data: map[string][]byte{}}
	res, err := Backup(bytes.NewReader(data), BackupOptions{
		Keys:       keys,
		SnapshotID: "snp_huge",
		Packs:      names,
		PutPack:    packs.put(names),
		PackSize:   8 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Restore(&out, res.Index, keys, packs.fetch); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), data) {
		t.Fatal("huge stream round-trip mismatch")
	}
}

func TestV2BackupPutPackFailureCancelsAndNoLeak(t *testing.T) {
	baseline := runtime.NumGoroutine()
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	data := pseudoRandom(2<<20, 17)
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("failpack-%03d", i)
	}

	uploadErr := errors.New("simulated object store 503")
	var cancelled atomic.Bool
	siblingStarted := make(chan struct{})
	var startOnce sync.Once
	_, err := BackupContext(context.Background(), bytes.NewReader(data), BackupOptions{
		Keys:       keys,
		SnapshotID: "snp_fail_put",
		Packs:      names,
		PackSize:   64 << 10,
		Chunker:    smallChunker,
		PutPackContext: func(ctx context.Context, i int, _ []byte) error {
			if i == 1 {
				<-siblingStarted
				return uploadErr
			}
			startOnce.Do(func() { close(siblingStarted) })
			select {
			case <-ctx.Done():
				cancelled.Store(true)
				return ctx.Err()
			case <-time.After(2 * time.Second):
				return nil
			}
		},
	})
	if !errors.Is(err, uploadErr) {
		t.Fatalf("err = %v, want %v", err, uploadErr)
	}
	if !cancelled.Load() {
		t.Fatal("sibling PutPackContext was not cancelled on upload error")
	}
	waitGoroutinesSettled(t, baseline, 4)
}

func TestV2RestoreTruncatedAndStalledFetchCancelsAndNoLeak(t *testing.T) {
	baseline := runtime.NumGoroutine()
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	data := pseudoRandom(600<<10, 29)
	packs := &memPacks{data: map[string][]byte{}}
	res := backup(t, keys, packs, "snp_bad_restore", nil, data)
	if len(res.NewPacks) < 4 {
		t.Fatalf("expected >= 4 packs, got %d", len(res.NewPacks))
	}

	t.Run("truncated span mid-restore", func(t *testing.T) {
		err := RestoreContext(context.Background(), io.Discard, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == res.NewPacks[1].Name {
				return io.NopCloser(bytes.NewReader(make([]byte, max(1, n/2)))), nil
			}
			return packs.fetch(pack, off, n)
		})
		if err == nil {
			t.Fatal("truncated span must fail restore")
		}
	})

	t.Run("failing span cancels stalled siblings", func(t *testing.T) {
		fetchErr := errors.New("network reset on span")
		var siblingCancelled atomic.Bool
		siblingStarted := make(chan struct{})
		var startOnce sync.Once
		start := time.Now()
		err := RestoreContext(context.Background(), io.Discard, res.Index, keys, func(ctx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == res.NewPacks[0].Name {
				<-siblingStarted
				return nil, fetchErr
			}
			startOnce.Do(func() { close(siblingStarted) })
			select {
			case <-ctx.Done():
				siblingCancelled.Store(true)
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				return packs.fetch(pack, off, n)
			}
		})
		if !errors.Is(err, fetchErr) {
			t.Fatalf("err = %v, want %v", err, fetchErr)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("restore waited %v instead of cancelling stalled siblings immediately", elapsed)
		}
		if !siblingCancelled.Load() {
			t.Fatal("stalled sibling fetch was not cancelled")
		}
	})

	t.Run("corrupted chunk mid-restore cancels siblings", func(t *testing.T) {
		midPack := res.NewPacks[len(res.NewPacks)/2].Name
		packs.mu.Lock()
		orig := append([]byte(nil), packs.data[midPack]...)
		packs.data[midPack][len(orig)/2] ^= 0xff
		packs.mu.Unlock()
		defer func() {
			packs.mu.Lock()
			packs.data[midPack] = orig
			packs.mu.Unlock()
		}()

		err := RestoreContext(context.Background(), io.Discard, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
	})

	waitGoroutinesSettled(t, baseline, 4)
}

func TestV2HighConcurrencyRace(t *testing.T) {
	const jobs = 8
	var wg sync.WaitGroup
	errs := make(chan error, jobs)

	for i := range jobs {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			key, err := NewKey()
			if err != nil {
				errs <- err
				return
			}
			keys, err := DeriveKeys(key)
			if err != nil {
				errs <- err
				return
			}
			packs := &memPacks{data: map[string][]byte{}}
			data := pseudoRandom(256<<10, uint64(100+id)) //nolint:gosec // non-negative loop index
			names := make([]string, 32)
			for j := range names {
				names[j] = fmt.Sprintf("c%d-p%02d", id, j)
			}
			res, err := BackupContext(context.Background(), bytes.NewReader(data), BackupOptions{
				Keys:       keys,
				SnapshotID: fmt.Sprintf("snp_conc_%d", id),
				Packs:      names,
				PackSize:   32 << 10,
				Chunker:    smallChunker,
				PutPackContext: func(_ context.Context, idx int, b []byte) error {
					return packs.put(names)(idx, b)
				},
			})
			if err != nil {
				errs <- err
				return
			}
			var out bytes.Buffer
			if err := RestoreContext(context.Background(), &out, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
				return packs.fetch(pack, off, n)
			}); err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(out.Bytes(), data) {
				errs <- fmt.Errorf("job %d data mismatch", id)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestV2BackupStalledPipeAbortsPromptly(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	t.Run("put_pack_failure", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()

		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			_, _ = pw.Write(pseudoRandom(160<<10, 401))
			_, _ = pw.Write(pseudoRandom(160<<10, 402))
		}()

		uploadErr := errors.New("put pack 503 on stalled pipe")
		var aborted atomic.Bool
		names := []string{"p0", "p1", "p2", "p3", "p4"}
		start := time.Now()
		_, err := BackupContext(context.Background(), pr, BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_stalled_put",
			Packs:      names,
			PackSize:   32 << 10,
			Chunker:    smallChunker,
			PutPackContext: func(_ context.Context, i int, _ []byte) error {
				if i == 0 {
					return uploadErr
				}
				return nil
			},
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pr.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, uploadErr) {
			t.Fatalf("err = %v, want %v", err, uploadErr)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled pipe backup took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on PutPack failure")
		}
		<-writerDone
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("pack_exhausted", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()

		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			_, _ = pw.Write(pseudoRandom(96<<10, 403))
		}()

		var aborted atomic.Bool
		start := time.Now()
		_, err := BackupContext(context.Background(), pr, BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_stalled_exhausted",
			Packs:      []string{"only-one"},
			PackSize:   32 << 10,
			Chunker:    smallChunker,
			PutPack:    func(int, []byte) error { return nil },
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pr.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, ErrPackExhausted) {
			t.Fatalf("err = %v, want ErrPackExhausted", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled pipe ErrPackExhausted took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on ErrPackExhausted")
		}
		<-writerDone
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("external_context_cancel_before_first_chunk", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		var aborted atomic.Bool
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		_, err := BackupContext(ctx, pr, BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_stalled_cancel_pre",
			Packs:      []string{"p0", "p1"},
			PackSize:   32 << 10,
			Chunker:    smallChunker,
			PutPack:    func(int, []byte) error { return nil },
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pr.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled pipe pre-chunk cancel took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on external context cancel")
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("external_context_cancel_mid_backup", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pw.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		packZeroStarted := make(chan struct{})
		var startOnce sync.Once
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			_, _ = pw.Write(pseudoRandom(96<<10, 405))
			<-packZeroStarted
			cancel()
		}()

		var aborted atomic.Bool
		start := time.Now()
		_, err := BackupContext(ctx, pr, BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_stalled_cancel_mid",
			Packs:      []string{"p0", "p1", "p2", "p3"},
			PackSize:   32 << 10,
			Chunker:    smallChunker,
			PutPackContext: func(uCtx context.Context, _ int, _ []byte) error {
				startOnce.Do(func() { close(packZeroStarted) })
				<-uCtx.Done()
				return uCtx.Err()
			},
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pr.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled pipe mid-backup cancel took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on mid-backup context cancel")
		}
		<-writerDone
		waitGoroutinesSettled(t, baseline, 4)
	})
}

func TestV2BackupPackSizeLimitAndUnifiedBudget(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	for _, badSize := range []int{-1, MaxPackSize + 1} {
		_, err := BackupContext(context.Background(), bytes.NewReader([]byte("x")), BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_bad_size",
			Packs:      []string{"p0"},
			PackSize:   badSize,
			PutPack:    func(int, []byte) error { return nil },
		})
		if !errors.Is(err, ErrPackSizeTooLarge) {
			t.Fatalf("PackSize=%d err = %v, want ErrPackSizeTooLarge", badSize, err)
		}
	}

	oldBudget := backupPackBudgetBytes
	backupPackBudgetBytes = 128 << 10
	t.Cleanup(func() { backupPackBudgetBytes = oldBudget })

	incompressible := pseudoRandom(640<<10, 888)
	names := make([]string, 32)
	for i := range names {
		names[i] = fmt.Sprintf("budget-%02d", i)
	}
	packs := &memPacks{data: map[string][]byte{}}
	var activeUploads atomic.Int32
	var peakUploads atomic.Int32

	res, err := BackupContext(context.Background(), bytes.NewReader(incompressible), BackupOptions{
		Keys:       keys,
		SnapshotID: "snp_budget",
		Packs:      names,
		PackSize:   64 << 10,
		Chunker:    smallChunker,
		PutPackContext: func(_ context.Context, i int, b []byte) error {
			cur := activeUploads.Add(1)
			for {
				prev := peakUploads.Load()
				if cur <= prev || peakUploads.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			err := packs.put(names)(i, b)
			activeUploads.Add(-1)
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if peak := peakUploads.Load(); peak > 2 {
		t.Fatalf("unified pack budget exceeded: peak concurrent uploads = %d, want <= 2 for 128KiB budget / 64KiB pack", peak)
	}
	if len(res.NewPacks) < 6 {
		t.Fatalf("expected >= 6 packs for incompressible stream, got %d", len(res.NewPacks))
	}
	var out bytes.Buffer
	if err := Restore(&out, res.Index, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), incompressible) {
		t.Fatalf("restore failed: err=%v eq=%v", err, bytes.Equal(out.Bytes(), incompressible))
	}
}

func TestV2BackupExactPackCapacityAccounting(t *testing.T) {
	t.Run("nextExactPackCap_never_overshoots_pack_size", func(t *testing.T) {
		for _, packSize := range []int{64 << 20, MaxPackSize, 50 << 20, 64 << 10} {
			cur := 0
			for needed := 4 << 10; needed <= packSize; needed += max(packSize/17, 1) {
				next := nextExactPackCap(cur, needed, packSize)
				if next < needed || next > packSize {
					t.Fatalf("packSize=%d cur=%d needed=%d -> next=%d out of bounds", packSize, cur, needed, next)
				}
				cur = next
			}
			if got := nextExactPackCap(0, packSize+4096, packSize); got != packSize+4096 {
				t.Fatalf("oversized single chunk cap = %d, want exact %d", got, packSize+4096)
			}
		}
		buf64 := make([]byte, 0, nextExactPackCap(32<<20, 60<<20, 64<<20))
		if cap(buf64) != 64<<20 {
			t.Fatalf("64MiB pack cap = %d, want exact %d", cap(buf64), 64<<20)
		}
	})

	key, _ := NewKey()
	keys, _ := DeriveKeys(key)

	t.Run("active_plus_uploading_cap_stays_within_budget", func(t *testing.T) {
		oldBudget := backupPackBudgetBytes
		backupPackBudgetBytes = 128 << 10
		t.Cleanup(func() { backupPackBudgetBytes = oldBudget })

		const packSize = 64 << 10
		incompressible := pseudoRandom(512<<10, 901)
		names := make([]string, 32)
		for i := range names {
			names[i] = fmt.Sprintf("cap-%02d", i)
		}
		packs := &memPacks{data: map[string][]byte{}}
		var (
			mu            sync.Mutex
			liveUploadCap int64
			peakUploadCap int64
		)
		res, err := BackupContext(context.Background(), bytes.NewReader(incompressible), BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_cap_acct",
			Packs:      names,
			PackSize:   packSize,
			Chunker:    smallChunker,
			PutPackContext: func(_ context.Context, i int, b []byte) error {
				if cap(b) > packSize {
					return fmt.Errorf("pack %d cap=%d exceeds PackSize=%d", i, cap(b), packSize)
				}
				mu.Lock()
				liveUploadCap += int64(cap(b))
				if liveUploadCap > peakUploadCap {
					peakUploadCap = liveUploadCap
				}
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				err := packs.put(names)(i, b)
				mu.Lock()
				liveUploadCap -= int64(cap(b))
				mu.Unlock()
				return err
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if peakUploadCap > 128<<10 {
			t.Fatalf("peak live upload cap = %d, want <= %d", peakUploadCap, 128<<10)
		}
		var out bytes.Buffer
		if err := Restore(&out, res.Index, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), incompressible) {
			t.Fatalf("restore failed: err=%v eq=%v", err, bytes.Equal(out.Bytes(), incompressible))
		}
	})

	t.Run("single_chunk_larger_than_pack_size", func(t *testing.T) {
		oldBudget := backupPackBudgetBytes
		backupPackBudgetBytes = 32 << 10
		t.Cleanup(func() { backupPackBudgetBytes = oldBudget })

		incompressible := pseudoRandom(128<<10, 902)
		names := make([]string, 32)
		for i := range names {
			names[i] = fmt.Sprintf("oversize-%02d", i)
		}
		packs := &memPacks{data: map[string][]byte{}}
		bigChunker := func(r io.Reader) *Chunker { return NewChunkerSizes(r, 24<<10, 32<<10, 48<<10) }
		var sawOversized atomic.Bool
		res, err := BackupContext(context.Background(), bytes.NewReader(incompressible), BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_oversize_chunk",
			Packs:      names,
			PackSize:   8 << 10,
			Chunker:    bigChunker,
			PutPackContext: func(_ context.Context, i int, b []byte) error {
				if len(b) > 8<<10 {
					sawOversized.Store(true)
					if cap(b) > len(b)+(8<<10) {
						return fmt.Errorf("oversized pack %d cap=%d overshot len=%d", i, cap(b), len(b))
					}
				}
				return packs.put(names)(i, b)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !sawOversized.Load() {
			t.Fatal("expected at least one chunk larger than PackSize")
		}
		var out bytes.Buffer
		if err := Restore(&out, res.Index, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), incompressible) {
			t.Fatalf("restore failed: err=%v eq=%v", err, bytes.Equal(out.Bytes(), incompressible))
		}
	})

	t.Run("pack_size_equals_max_pack_size", func(t *testing.T) {
		data := pseudoRandom(256<<10, 903)
		packs := &memPacks{data: map[string][]byte{}}
		names := []string{"max-00", "max-01"}
		var gotCap int
		res, err := BackupContext(context.Background(), bytes.NewReader(data), BackupOptions{
			Keys:       keys,
			SnapshotID: "snp_max_pack_size",
			Packs:      names,
			PackSize:   MaxPackSize,
			Chunker:    smallChunker,
			PutPackContext: func(_ context.Context, i int, b []byte) error {
				gotCap = cap(b)
				return packs.put(names)(i, b)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if gotCap == 0 || gotCap > MaxPackSize {
			t.Fatalf("pack cap = %d, want in (0, %d]", gotCap, MaxPackSize)
		}
		var out bytes.Buffer
		if err := Restore(&out, res.Index, keys, packs.fetch); err != nil || !bytes.Equal(out.Bytes(), data) {
			t.Fatalf("restore failed: err=%v eq=%v", err, bytes.Equal(out.Bytes(), data))
		}
	})
}

func TestV2RestoreStalledOutputPipeAbortsPromptly(t *testing.T) {
	key, _ := NewKey()
	keys, _ := DeriveKeys(key)
	data := pseudoRandom(600<<10, 950)
	packs := &memPacks{data: map[string][]byte{}}
	res := backup(t, keys, packs, "snp_stalled_out", nil, data)
	if len(res.NewPacks) < 4 {
		t.Fatalf("expected >= 4 packs, got %d", len(res.NewPacks))
	}

	t.Run("async_fetch_failure_unblocks_stalled_pipe", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()

		fetchErr := errors.New("span 1 fetch 503 while pipe stalled")
		span0Delivered := make(chan struct{})
		var span0Once sync.Once
		var aborted atomic.Bool
		start := time.Now()
		err := RestoreContextWithOptions(context.Background(), pw, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == res.NewPacks[0].Name {
				rc, err := packs.fetch(pack, off, n)
				span0Once.Do(func() { close(span0Delivered) })
				return rc, err
			}
			if pack == res.NewPacks[1].Name {
				<-span0Delivered
				time.Sleep(30 * time.Millisecond)
				return nil, fetchErr
			}
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pw.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, fetchErr) {
			t.Fatalf("err = %v, want %v", err, fetchErr)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled output pipe restore took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on async fetch failure")
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("async_decode_corrupt_unblocks_stalled_pipe", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()

		span0Delivered := make(chan struct{})
		var span0Once sync.Once
		var aborted atomic.Bool
		start := time.Now()
		err := RestoreContextWithOptions(context.Background(), pw, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			if pack == res.NewPacks[0].Name {
				rc, err := packs.fetch(pack, off, n)
				span0Once.Do(func() { close(span0Delivered) })
				return rc, err
			}
			if pack == res.NewPacks[1].Name {
				<-span0Delivered
				time.Sleep(30 * time.Millisecond)
				rc, err := packs.fetch(pack, off, n)
				if err != nil {
					return nil, err
				}
				raw, _ := io.ReadAll(rc)
				_ = rc.Close()
				raw[len(raw)/2] ^= 0xff
				return io.NopCloser(bytes.NewReader(raw)), nil
			}
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pw.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, ErrChunkCorrupt) {
			t.Fatalf("err = %v, want ErrChunkCorrupt", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled output pipe corrupt decode took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on async decode error")
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("external_context_cancel_unblocks_stalled_pipe_multi", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		var aborted atomic.Bool
		go func() {
			time.Sleep(40 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		err := RestoreContextWithOptions(ctx, pw, res.Index, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pw.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled output pipe cancel took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on external cancel")
		}
		waitGoroutinesSettled(t, baseline, 4)
	})

	t.Run("external_context_cancel_unblocks_stalled_pipe_single_entry", func(t *testing.T) {
		baseline := runtime.NumGoroutine()
		singleIdx := &Index{Entries: res.Index.Entries[:1]}
		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()

		ctx, cancel := context.WithCancel(context.Background())
		var aborted atomic.Bool
		go func() {
			time.Sleep(40 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		err := RestoreContextWithOptions(ctx, pw, singleIdx, keys, func(_ context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			return packs.fetch(pack, off, n)
		}, RestoreOptions{
			OnAbort: func(abortErr error) {
				aborted.Store(true)
				_ = pw.CloseWithError(abortErr)
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("stalled single-entry output pipe cancel took %v, want < 500ms", elapsed)
		}
		if !aborted.Load() {
			t.Fatal("OnAbort was not invoked on single-entry external cancel")
		}
		waitGoroutinesSettled(t, baseline, 4)
	})
}
