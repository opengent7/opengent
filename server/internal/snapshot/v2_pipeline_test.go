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
