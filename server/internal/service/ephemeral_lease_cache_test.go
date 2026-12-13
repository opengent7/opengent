package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
)

func TestDBEphemeralLeaseResolverCacheBehaviorAndBounds(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var nowMu sync.RWMutex
	clock := func() time.Time {
		nowMu.RLock()
		defer nowMu.RUnlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var (
		dbCalls       atomic.Int64
		evalActive    atomic.Bool
		evalCapture   atomic.Bool
		evalEpoch     atomic.Int64
		rvFixture     atomic.Value
		transientFail atomic.Bool
	)
	evalActive.Store(true)
	evalCapture.Store(true)
	evalEpoch.Store(1)
	rvFixture.Store("sha256:fixture-v1")

	r := NewDBEphemeralLeaseResolver(nil).
		WithDurableCache(2*time.Minute, 4).
		WithClock(clock)
	r.lookupFn = func(_ context.Context, _, instanceID string) (*gateway.EphemeralLeaseBinding, error) {
		dbCalls.Add(1)
		if transientFail.Load() {
			return nil, errors.New("temporary db timeout")
		}
		switch instanceID {
		case "ins_eval_1":
			return &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_1",
				TrialID:            "evt_1",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				EvalApprovalID:     "pea_1",
				EvalApprovalActive: evalActive.Load(),
				CaptureEnabled:     evalCapture.Load(),
				EvalCaptureEpoch:   evalEpoch.Load(),
			}, nil
		case "ins_rv_1":
			return &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: rvFixture.Load().(string),
			}, nil
		default:
			return nil, nil
		}
	}

	ctx := t.Context()

	// 1. Durable negative lookup hits DB once, then serves from cache with zero DB queries.
	for i := range 5 {
		b, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_durable_1")
		if err != nil {
			t.Fatalf("durable call %d: unexpected err: %v", i, err)
		}
		if b != nil {
			t.Fatalf("durable call %d: expected nil binding, got %+v", i, b)
		}
	}
	if got := dbCalls.Load(); got != 1 {
		t.Fatalf("expected 1 DB call for 5 durable lookups, got %d", got)
	}
	st := r.CacheStats()
	if st.DurableMisses != 1 || st.DurableHits != 4 || st.CachedDurableEntries != 1 {
		t.Fatalf("unexpected durable stats: %+v", st)
	}

	// 2. TTL expiration triggers exactly one refresh lookup.
	advance(2*time.Minute + time.Second)
	if b, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_durable_1"); err != nil || b != nil {
		t.Fatalf("post-expiry durable lookup: b=%+v err=%v", b, err)
	}
	if got := dbCalls.Load(); got != 2 {
		t.Fatalf("expected 2 DB calls after TTL expiry, got %d", got)
	}

	// 3. AgentEval bindings are NEVER cached: #31 revocation and capture disable take effect immediately.
	b1, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_eval_1")
	if err != nil || b1 == nil || !b1.EvalApprovalActive || !b1.CaptureEnabled || b1.EvalCaptureEpoch != 1 {
		t.Fatalf("initial eval lookup failed: b=%+v err=%v", b1, err)
	}
	evalActive.Store(false)
	evalCapture.Store(false)
	evalEpoch.Store(2)
	b2, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_eval_1")
	if err != nil || b2 == nil {
		t.Fatalf("post-revocation eval lookup failed: b=%+v err=%v", b2, err)
	}
	if b2.EvalApprovalActive || b2.CaptureEnabled || b2.EvalCaptureEpoch != 2 {
		t.Fatalf("expected immediate live observation of #31 revocation & capture toggle, got %+v", b2)
	}

	// 4. RuntimeVerification bindings are NEVER cached: fixture digest update takes effect immediately.
	rv1, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_rv_1")
	if err != nil || rv1 == nil || rv1.FixtureDigest != "sha256:fixture-v1" {
		t.Fatalf("rv1 failed: %+v %v", rv1, err)
	}
	rvFixture.Store("sha256:fixture-v2")
	rv2, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_rv_1")
	if err != nil || rv2 == nil || rv2.FixtureDigest != "sha256:fixture-v2" {
		t.Fatalf("rv2 expected fresh fixture digest: %+v %v", rv2, err)
	}

	// 5. Transient DB errors are NEVER cached (fail-closed, subsequent call retries DB).
	transientFail.Store(true)
	if _, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_durable_err"); err == nil {
		t.Fatal("expected error during transient DB failure")
	}
	transientFail.Store(false)
	beforeRetry := dbCalls.Load()
	if b, err := r.ResolveEphemeralLease(ctx, "tnt_1", "ins_durable_err"); err != nil || b != nil {
		t.Fatalf("retry after transient DB error failed: b=%+v err=%v", b, err)
	}
	if dbCalls.Load() != beforeRetry+1 {
		t.Fatalf("expected DB retry after transient error (not cached as durable)")
	}

	// 6. Capacity bound (maxEntries=4) strictly caps memory under high-cardinality probes.
	for i := range 20 {
		if _, err := r.ResolveEphemeralLease(ctx, "tnt_1", fmt.Sprintf("ins_probe_%d", i)); err != nil {
			t.Fatalf("probe %d: %v", i, err)
		}
	}
	st = r.CacheStats()
	if st.CachedDurableEntries > 4 {
		t.Fatalf("cache exceeded maxEntries=4: got %d", st.CachedDurableEntries)
	}
	if st.Evictions == 0 {
		t.Fatalf("expected evictions > 0 after probing 20 instances with max=4, got %+v", st)
	}
	if st.EphemeralLiveLookups != 4 {
		t.Fatalf("expected 4 ephemeral live lookups (2 eval + 2 rv), got %d", st.EphemeralLiveLookups)
	}

	// 7. Concurrent -race stress mixing durable hits, evictions, and live ephemeral lookups.
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 100 {
				var id string
				switch (worker + i) % 4 {
				case 0:
					id = "ins_eval_1"
				case 1:
					id = "ins_rv_1"
				case 2:
					id = "ins_durable_hot"
				default:
					id = fmt.Sprintf("ins_churn_%d_%d", worker, i%10)
				}
				if _, err := r.ResolveEphemeralLease(ctx, "tnt_1", id); err != nil {
					t.Errorf("concurrent resolve %s: %v", id, err)
				}
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkDBEphemeralLeaseResolverDurableCacheHit(b *testing.B) {
	r := NewDBEphemeralLeaseResolver(nil).WithDurableCache(5*time.Minute, 10000)
	r.lookupFn = func(_ context.Context, _, _ string) (*gateway.EphemeralLeaseBinding, error) {
		return nil, nil
	}
	ctx := b.Context()
	// Warm the single steady-state durable instance entry.
	if _, err := r.ResolveEphemeralLease(ctx, "tnt_bench", "ins_durable_hot"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := r.ResolveEphemeralLease(ctx, "tnt_bench", "ins_durable_hot"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
