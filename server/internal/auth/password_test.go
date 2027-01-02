package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHasherParseBoundaryMatrix(t *testing.T) {
	t.Parallel()

	h, err := NewHasher(testParams)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawStdEncoding
	validSalt := b64.EncodeToString(make([]byte, 16))
	validHash := b64.EncodeToString(make([]byte, 32))
	maxSalt := b64.EncodeToString(make([]byte, maxVerifySaltLen))
	overSalt := b64.EncodeToString(make([]byte, maxVerifySaltLen+1))
	maxKey := b64.EncodeToString(make([]byte, maxVerifyKeyLen))
	overKey := b64.EncodeToString(make([]byte, maxVerifyKeyLen+1))

	cases := []struct {
		name    string
		encoded string
		wantOK  bool
	}{
		{"empty", "", false},
		{"plain", "plain", false},
		{"leading_prefix", "junk$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"trailing_dollar", "$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$" + validHash + "$", false},
		{"wrong_variant_2i", "$argon2i$v=19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"wrong_variant_2d", "$argon2d$v=19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"wrong_version_18", "$argon2id$v=18$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"version_trailing_junk", "$argon2id$v=19x$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"version_leading_space", "$argon2id$v= 19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"version_plus", "$argon2id$v=+19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"params_reordered", "$argon2id$v=19$t=1,m=1024,p=1$" + validSalt + "$" + validHash, false},
		{"params_extra_comma", "$argon2id$v=19$m=1024,t=1,p=1,x=2$" + validSalt + "$" + validHash, false},
		{"params_trailing_junk", "$argon2id$v=19$m=1024,t=1,p=1x$" + validSalt + "$" + validHash, false},
		{"params_negative_m", "$argon2id$v=19$m=-1,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"params_plus_m", "$argon2id$v=19$m=+1024,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"zero_memory", "$argon2id$v=19$m=0,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"zero_time", "$argon2id$v=19$m=1024,t=0,p=1$" + validSalt + "$" + validHash, false},
		{"zero_threads", "$argon2id$v=19$m=1024,t=1,p=0$" + validSalt + "$" + validHash, false},
		{"overflow_memory_uint32", "$argon2id$v=19$m=4294967296,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"overflow_time_uint32", "$argon2id$v=19$m=1024,t=4294967296,p=1$" + validSalt + "$" + validHash, false},
		{"overflow_threads_uint8", "$argon2id$v=19$m=1024,t=1,p=256$" + validSalt + "$" + validHash, false},
		{"memory_over_cap", "$argon2id$v=19$m=262145,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"memory_4gib_dos", "$argon2id$v=19$m=4194304,t=1,p=1$" + validSalt + "$" + validHash, false},
		{"time_over_cap", "$argon2id$v=19$m=1024,t=17,p=1$" + validSalt + "$" + validHash, false},
		{"threads_over_cap", "$argon2id$v=19$m=1024,t=1,p=17$" + validSalt + "$" + validHash, false},
		{"invalid_salt_b64", "$argon2id$v=19$m=1024,t=1,p=1$!!$" + validHash, false},
		{"invalid_hash_b64", "$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$!!", false},
		{"padded_salt_b64", "$argon2id$v=19$m=1024,t=1,p=1$c2FsdA==$" + validHash, false},
		{"empty_hash", "$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$", false},
		{"oversized_salt", "$argon2id$v=19$m=1024,t=1,p=1$" + overSalt + "$" + validHash, false},
		{"oversized_key", "$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$" + overKey, false},
		{"exact_upper_bounds", "$argon2id$v=19$m=262144,t=16,p=16$" + maxSalt + "$" + maxKey, true},
		{"minimal_valid", "$argon2id$v=19$m=1024,t=1,p=1$" + validSalt + "$" + validHash, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := h.parseHash(tc.encoded)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("parseHash(%q) unexpected err = %v", tc.encoded, err)
				}
				if parsed.keyLen == 0 || parsed.memoryKiB == 0 || parsed.time == 0 || parsed.threads == 0 {
					t.Fatalf("parseHash(%q) returned invalid struct: %+v", tc.encoded, parsed)
				}
				return
			}
			if !errors.Is(err, errMalformedHash) {
				t.Fatalf("parseHash(%q) err = %v, want errMalformedHash", tc.encoded, err)
			}
			ok, verr := h.VerifyContext(context.Background(), "pw", tc.encoded)
			if ok || !errors.Is(verr, errMalformedHash) {
				t.Fatalf("VerifyContext(%q) = (%v, %v), want (false, errMalformedHash)", tc.encoded, ok, verr)
			}
		})
	}

	custom := &Hasher{params: Argon2Params{MemoryKiB: 300 * 1024, Time: 20, Threads: 20, SaltLen: 16, KeyLen: 32}}
	if _, err := custom.parseHash("$argon2id$v=19$m=307200,t=20,p=20$" + validSalt + "$" + validHash); err != nil {
		t.Fatalf("custom higher params must be allowed up to configured params: %v", err)
	}
	if _, err := custom.parseHash("$argon2id$v=19$m=307201,t=20,p=20$" + validSalt + "$" + validHash); !errors.Is(err, errMalformedHash) {
		t.Fatalf("exceeding custom memory cap must fail, got %v", err)
	}
}

func TestHasherRejectsZeroMemoryOrKeyLen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params Argon2Params
	}{
		{"zero_memory", Argon2Params{MemoryKiB: 0, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}},
		{"zero_keylen", Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewHasher(tc.params); err == nil {
				t.Fatalf("NewHasher(%s) expected error", tc.name)
			}
		})
	}
}

func TestHasherMaxConcurrentOptionsAndSemaphoreBound(t *testing.T) {
	t.Parallel()

	wantDefault := defaultMaxConcurrent()
	for _, tc := range []struct {
		name    string
		opts    []HasherOption
		wantCap int
	}{
		{"default", nil, wantDefault},
		{"nil_option", []HasherOption{nil}, wantDefault},
		{"zero_uses_default", []HasherOption{WithMaxConcurrent(0)}, wantDefault},
		{"negative_uses_default", []HasherOption{WithMaxConcurrent(-3)}, wantDefault},
		{"explicit_1", []HasherOption{WithMaxConcurrent(1)}, 1},
		{"explicit_2", []HasherOption{WithMaxConcurrent(2)}, 2},
		{"explicit_6", []HasherOption{WithMaxConcurrent(6)}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, err := NewHasher(testParams, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if got := cap(h.semaphore()); got != tc.wantCap {
				t.Fatalf("cap(sem) = %d, want %d", got, tc.wantCap)
			}
		})
	}

	h, err := NewHasher(testParams, WithMaxConcurrent(2))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := h.Hash("pw-concurrency-test")
	if err != nil {
		t.Fatal(err)
	}

	var (
		inFlight atomic.Int64
		peak     atomic.Int64
		wg       sync.WaitGroup
	)
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			release, err := h.acquire(context.Background())
			if err != nil {
				t.Errorf("acquire err: %v", err)
				return
			}
			cur := inFlight.Add(1)
			for {
				prev := peak.Load()
				if cur <= prev || peak.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			inFlight.Add(-1)
			release()

			switch idx % 3 {
			case 0:
				ok, err := h.VerifyContext(context.Background(), "pw-concurrency-test", encoded)
				if err != nil || !ok {
					t.Errorf("VerifyContext = (%v, %v)", ok, err)
				}
			case 1:
				if err := h.VerifyDummyContext(context.Background(), "wrong"); err != nil {
					t.Errorf("VerifyDummyContext err = %v", err)
				}
			case 2:
				if _, err := h.HashContext(context.Background(), "new-pw"); err != nil {
					t.Errorf("HashContext err = %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("peak concurrent holders = %d, want <= 2", peak.Load())
	}
	if len(h.semaphore()) != 0 {
		t.Fatalf("leaked semaphore slots: len=%d", len(h.semaphore()))
	}
}

func TestHasherContextCancellationZeroAllocAndWaitUnblock(t *testing.T) {
	t.Parallel()

	h, err := NewHasher(DefaultArgon2Params, WithMaxConcurrent(1))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := h.Hash("CorrectPassword-123!")
	if err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	expiredCtx, expireCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expireCancel()

	for _, tc := range []struct {
		name    string
		ctx     context.Context
		wantErr error
	}{
		{"canceled", canceledCtx, context.Canceled},
		{"deadline_exceeded", expiredCtx, context.DeadlineExceeded},
	} {
		t.Run("immediate_"+tc.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)

			if _, err := h.HashContext(tc.ctx, "pw"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("HashContext err = %v, want %v", err, tc.wantErr)
			}
			if ok, err := h.VerifyContext(tc.ctx, "CorrectPassword-123!", encoded); ok || !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyContext = (%v, %v), want (false, %v)", ok, err, tc.wantErr)
			}
			if err := h.VerifyDummyContext(tc.ctx, "wrong"); !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyDummyContext err = %v, want %v", err, tc.wantErr)
			}

			runtime.ReadMemStats(&after)
			allocDelta := after.TotalAlloc - before.TotalAlloc
			if allocDelta > 1<<20 {
				t.Fatalf("canceled context allocated %d bytes (>1 MiB); Argon2id must not run", allocDelta)
			}
		})
	}

	t.Run("waiting_caller_unblocks_on_timeout_without_leaking_slot", func(t *testing.T) {
		release, err := h.acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer waitCancel()
		start := time.Now()
		ok, err := h.VerifyContext(waitCtx, "CorrectPassword-123!", encoded)
		elapsed := time.Since(start)
		if ok || !errors.Is(err, context.DeadlineExceeded) {
			release()
			t.Fatalf("VerifyContext waiting = (%v, %v), want (false, DeadlineExceeded)", ok, err)
		}
		if elapsed > 500*time.Millisecond {
			release()
			t.Fatalf("waiting caller took %v to abort on 20ms timeout", elapsed)
		}

		waitDummyCtx, waitDummyCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer waitDummyCancel()
		if err := h.VerifyDummyContext(waitDummyCtx, "wrong"); !errors.Is(err, context.DeadlineExceeded) {
			release()
			t.Fatalf("VerifyDummyContext waiting err = %v, want DeadlineExceeded", err)
		}

		waitHashCtx, waitHashCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer waitHashCancel()
		if _, err := h.HashContext(waitHashCtx, "new-pw"); !errors.Is(err, context.DeadlineExceeded) {
			release()
			t.Fatalf("HashContext waiting err = %v, want DeadlineExceeded", err)
		}

		release()
		if len(h.semaphore()) != 0 {
			t.Fatalf("semaphore leaked after canceled waiters: len=%d", len(h.semaphore()))
		}
		ok, err = h.VerifyContext(context.Background(), "CorrectPassword-123!", encoded)
		if err != nil || !ok {
			t.Fatalf("VerifyContext after slot release = (%v, %v), want (true, nil)", ok, err)
		}
	})
}

func TestHasherDummyPreparsedMutatedAndZeroLiteralFallbacks(t *testing.T) {
	t.Parallel()

	t.Run("preparsed_dummy_and_mutated_fallback", func(t *testing.T) {
		h, err := NewHasher(testParams, WithMaxConcurrent(2))
		if err != nil {
			t.Fatal(err)
		}
		if !h.hasDummy || h.dummy == "" || h.dummy != h.dummyRaw {
			t.Fatalf("expected pre-parsed dummy state, got hasDummy=%v", h.hasDummy)
		}
		if err := h.VerifyDummyContext(context.Background(), "wrong"); err != nil {
			t.Fatalf("VerifyDummyContext err = %v", err)
		}

		otherHash, err := h.Hash("mutated-dummy")
		if err != nil {
			t.Fatal(err)
		}
		h.dummy = otherHash
		if err := h.VerifyDummyContext(context.Background(), "wrong"); err != nil {
			t.Fatalf("mutated valid dummy err = %v", err)
		}

		h.dummy = "corrupted-dummy"
		if err := h.VerifyDummyContext(context.Background(), "wrong"); !errors.Is(err, errMalformedHash) {
			t.Fatalf("mutated invalid dummy err = %v, want errMalformedHash", err)
		}
	})

	t.Run("struct_literal_hasher_concurrent_safe", func(t *testing.T) {
		ref, err := NewHasher(testParams)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := ref.Hash("literal-pw")
		if err != nil {
			t.Fatal(err)
		}

		literal := &Hasher{params: testParams}
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				switch idx % 3 {
				case 0:
					ok, err := literal.VerifyContext(context.Background(), "literal-pw", encoded)
					if err != nil || !ok {
						t.Errorf("literal VerifyContext = (%v, %v)", ok, err)
					}
				case 1:
					if err := literal.VerifyDummyContext(context.Background(), "wrong"); err != nil {
						t.Errorf("literal VerifyDummyContext err = %v", err)
					}
				case 2:
					if _, err := literal.HashContext(context.Background(), "abc"); err != nil {
						t.Errorf("literal HashContext err = %v", err)
					}
				}
			}(i)
		}
		wg.Wait()

		zero := &Hasher{}
		ok, err := zero.VerifyContext(context.Background(), "literal-pw", encoded)
		if err != nil || !ok {
			t.Fatalf("zero literal VerifyContext = (%v, %v)", ok, err)
		}
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := zero.VerifyDummyContext(canceled, "wrong"); !errors.Is(err, context.Canceled) {
			t.Fatalf("zero literal canceled VerifyDummyContext = %v, want context.Canceled", err)
		}
	})
}

func TestHasherDefaultConcurrencyHonorsGOMAXPROCS1(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	h, err := NewHasher(testParams)
	if err != nil {
		t.Fatal(err)
	}
	if got := cap(h.semaphore()); got != 1 {
		t.Fatalf("GOMAXPROCS=1 cap(sem) = %d, want 1", got)
	}
}

func runAuthBurstMeasurement(b *testing.B, workers int, useDummy bool, cancelAll bool) {
	b.Helper()
	h, err := NewHasher(DefaultArgon2Params)
	if err != nil {
		b.Fatal(err)
	}
	encoded, err := h.Hash("CorrectPassword-12345!")
	if err != nil {
		b.Fatal(err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var (
		sumPeakHeapDeltaMiB float64
		sumTotalAllocMiB    float64
		sumHandlerP99MS     float64
		iters               int64
	)

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		runtime.GC()
		var mBefore runtime.MemStats
		runtime.ReadMemStats(&mBefore)

		var (
			peakHeapInuse atomic.Uint64
			stopSample    = make(chan struct{})
			sampleDone    = make(chan struct{})
		)
		peakHeapInuse.Store(mBefore.HeapInuse)
		go func() {
			defer close(sampleDone)
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			var ms runtime.MemStats
			for {
				select {
				case <-stopSample:
					return
				case <-ticker.C:
					runtime.ReadMemStats(&ms)
					for {
						prev := peakHeapInuse.Load()
						if ms.HeapInuse <= prev || peakHeapInuse.CompareAndSwap(prev, ms.HeapInuse) {
							break
						}
					}
				}
			}
		}()

		var (
			latMu       sync.Mutex
			handlerLats []time.Duration
			stopHandler = make(chan struct{})
			handlerDone = make(chan struct{})
		)
		go func() {
			defer close(handlerDone)
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			payload := map[string]any{"status": "ok", "items": []string{"a", "b", "c", "d"}}
			for {
				select {
				case <-stopHandler:
					return
				case tickTime := <-ticker.C:
					raw, _ := json.Marshal(payload)
					var out map[string]any
					_ = json.Unmarshal(raw, &out)
					lat := time.Since(tickTime)
					latMu.Lock()
					handlerLats = append(handlerLats, lat)
					latMu.Unlock()
				}
			}
		}()

		startGate := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				<-startGate
				ctx := context.Background()
				if cancelAll {
					ctx = canceledCtx
				}
				if useDummy {
					_ = h.VerifyDummyContext(ctx, "WrongPassword-99999!")
				} else {
					_, _ = h.VerifyContext(ctx, "CorrectPassword-12345!", encoded)
				}
			}()
		}

		b.StartTimer()
		close(startGate)
		wg.Wait()
		b.StopTimer()

		close(stopHandler)
		<-handlerDone
		close(stopSample)
		<-sampleDone

		var mAfter runtime.MemStats
		runtime.ReadMemStats(&mAfter)

		slices.Sort(handlerLats)
		var p99 time.Duration
		if len(handlerLats) > 0 {
			p99 = handlerLats[min(len(handlerLats)-1, (len(handlerLats)*99)/100)]
		}
		var peakDeltaBytes uint64
		if peak := peakHeapInuse.Load(); peak > mBefore.HeapInuse {
			peakDeltaBytes = peak - mBefore.HeapInuse
		}
		peakDelta := float64(peakDeltaBytes) / (1024 * 1024)
		totalAlloc := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024)
		sumPeakHeapDeltaMiB += peakDelta
		sumTotalAllocMiB += totalAlloc
		sumHandlerP99MS += float64(p99) / float64(time.Millisecond)
		iters++
	}

	if iters > 0 {
		b.ReportMetric(sumPeakHeapDeltaMiB/float64(iters), "peak_heap_delta_MiB")
		b.ReportMetric(sumTotalAllocMiB/float64(iters), "total_alloc_MiB")
		b.ReportMetric(sumHandlerP99MS/float64(iters), "handler_p99_ms")
	}
}

func BenchmarkHasher_VerifyBurst32(b *testing.B) {
	runAuthBurstMeasurement(b, 32, false, false)
}

func BenchmarkHasher_VerifyDummyBurst32(b *testing.B) {
	runAuthBurstMeasurement(b, 32, true, false)
}

func BenchmarkHasher_VerifyBurst64(b *testing.B) {
	runAuthBurstMeasurement(b, 64, false, false)
}

func BenchmarkHasher_CancelledBurst32(b *testing.B) {
	runAuthBurstMeasurement(b, 32, false, true)
}

func BenchmarkHasher_VerifyDummyPreparsed_FastParams(b *testing.B) {
	h, err := NewHasher(testParams)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := h.VerifyDummyContext(context.Background(), "wrong"); err != nil {
			b.Fatal(err)
		}
	}
}
