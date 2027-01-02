package route

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

func buildSaturatedDispatchFixture(b *testing.B, n int, satPercent int, mode string) (*State, []Candidate, func()) {
	b.Helper()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	st := newState(Options{
		Clock:      fixedClock(now),
		QueueLimit: 1,
		QueueWait:  5 * time.Second,
		RPMWait:    30 * time.Second,
	}.withDefaults())

	satCount := (n * satPercent) / 100
	cs := make([]Candidate, n)
	var cleanups []func()

	for i := range n {
		c := Candidate{
			Priority:      int32(i / 10),
			Member:        i / 5,
			Rank:          i,
			ProviderID:    fmt.Sprintf("prv_%03d", i/5),
			AccountID:     fmt.Sprintf("acc_%04d", i),
			BackendModel:  "claude-sonnet-4-5",
			ContextTokens: 200_000,
		}
		if i < satCount {
			if mode == "conc" {
				c.Limits = Limits{MaxConcurrency: 1}
				rel, err := st.acquire(context.Background(), c)
				if err != nil {
					b.Fatalf("pre-acquire %d: %v", i, err)
				}
				waitCtx, waitCancel := context.WithCancel(context.Background())
				waitDone := make(chan struct{})
				go func(who string) {
					defer close(waitDone)
					r, err := st.lanes.take(waitCtx, who, 1, 1, time.Hour)
					if err == nil {
						r()
					}
				}(c.Who())
				for {
					st.lanes.mu.Lock()
					ln := st.lanes.m[c.Who()]
					queued := ln != nil && len(ln.queue) == 1
					st.lanes.mu.Unlock()
					if queued {
						break
					}
					time.Sleep(time.Microsecond)
				}
				cleanups = append(cleanups, func() {
					waitCancel()
					<-waitDone
					rel()
				})
			} else {
				c.Limits = Limits{MaxConcurrency: 1, MaxRPM: 1}
				rel, err := st.acquire(context.Background(), c)
				if err != nil {
					b.Fatalf("pre-acquire rpm %d: %v", i, err)
				}
				rel()
			}
		} else {
			c.Limits = Limits{MaxConcurrency: 4}
		}
		cs[i] = c
	}

	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	return st, cs, cleanup
}

func BenchmarkDispatchSaturatedLaneMate(b *testing.B) {
	for _, n := range []int{100, 500, 1000} {
		b.Run(fmt.Sprintf("RPM_100PctSaturated_%d", n), func(b *testing.B) {
			st, cs, cleanup := buildSaturatedDispatchFixture(b, n, 100, "rpm")
			defer cleanup()
			opt := DispatchOptions{Budget: 3}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := st.DispatchWithOptions(ctx, cs, opt, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
					b.Fatal("saturated candidate must not be tried")
					return false, nil
				})
				if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorRateLimited {
					b.Fatalf("unexpected outcome: %+v", out)
				}
			}
		})

		b.Run(fmt.Sprintf("Conc_100PctSaturated_%d", n), func(b *testing.B) {
			st, cs, cleanup := buildSaturatedDispatchFixture(b, n, 100, "conc")
			defer cleanup()
			opt := DispatchOptions{Budget: 3}
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := st.DispatchWithOptions(ctx, cs, opt, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
					b.Fatal("saturated candidate must not be tried")
					return false, nil
				})
				if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorRateLimited {
					b.Fatalf("unexpected outcome: %+v", out)
				}
			}
		})

		b.Run(fmt.Sprintf("RPM_90PctSaturated_%d", n), func(b *testing.B) {
			st, cs, cleanup := buildSaturatedDispatchFixture(b, n, 90, "rpm")
			defer cleanup()
			opt := DispatchOptions{Budget: 5}
			ctx := context.Background()
			retryErr := modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, http.StatusBadGateway, nil)
			retryErr.NoRest = true
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				calls := 0
				out := st.DispatchWithOptions(ctx, cs, opt, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
					calls++
					if calls < 5 {
						return false, retryErr
					}
					return true, nil
				})
				if out.Err != nil || out.Tried != 5 {
					b.Fatalf("unexpected outcome: %+v", out)
				}
			}
		})
	}
}

func BenchmarkRegistryTenantParallel(b *testing.B) {
	reg := NewRegistry(Options{})
	const numTenants = 64
	ids := make([]string, numTenants)
	for i := range numTenants {
		ids[i] = fmt.Sprintf("tnt_%03d", i)
		reg.Tenant(ids[i])
	}

	b.Run("Tenant_Hit", func(b *testing.B) {
		var seq atomic.Uint64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			idx := seq.Add(1)
			for pb.Next() {
				if reg.Tenant(ids[idx%numTenants]) == nil {
					b.Fatal("nil state")
				}
				idx++
			}
		})
	})

	b.Run("PeekTenant_Hit", func(b *testing.B) {
		var seq atomic.Uint64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			idx := seq.Add(1)
			for pb.Next() {
				if reg.PeekTenant(ids[idx%numTenants]) == nil {
					b.Fatal("nil state")
				}
				idx++
			}
		})
	})
}

func BenchmarkOrderWithPolicyLarge(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	const n = 1000
	cs := buildBenchCandidates(n)
	for i := range cs {
		cs[i].Weight = int32(1 + (i % 5))
	}

	strategies := []struct {
		name     string
		strategy string
	}{
		{"Fastest_1000", StrategyFastest},
		{"LeastUsed_1000", StrategyLeastUsed},
		{"Weighted_1000", StrategyWeighted},
		{"Rotate_1000", StrategyRotate},
	}

	for _, sc := range strategies {
		b.Run(sc.name, func(b *testing.B) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			for i := range n {
				st.RecordUsage(cs[i], int64((i%50+1)*100))
				st.RecordSpeed(cs[i], time.Duration(100+(i%400))*time.Millisecond, 200, time.Duration(1+i%5)*time.Second)
				if i%10 == 0 {
					st.Failed(cs[i], modelgateway.ErrorRateLimited, 10*time.Minute)
				}
			}
			policy := Policy{
				Strategy:     sc.strategy,
				AffinityMode: AffinityOff,
				SinkMode:     SinkSink,
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := st.OrderWithPolicy("grp_large", cs, "", policy)
				if len(out) != n {
					b.Fatalf("len=%d want %d", len(out), n)
				}
			}
		})
	}
}

func BenchmarkStatEviction(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	cands := prefillCandidates("stat", benchKeyPoolMask+1)

	b.Run("RecordUsage_FullTableThrash_2048", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		for i := range maxStatEntries {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RecordUsage(cands[i], 1000)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(maxStatEntries+i) * time.Millisecond)
			st.RecordUsage(cands[(maxStatEntries+i)&benchKeyPoolMask], 1000)
		}
	})

	b.Run("RecordUsage_WarmUpdate_2048", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		for i := range maxStatEntries {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RecordUsage(cands[i], 1000)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(maxStatEntries+i) * time.Millisecond)
			st.RecordUsage(cands[i%maxStatEntries], 1000)
		}
	})

	b.Run("RecordSpeed_FullTableThrash_2048", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		for i := range maxStatEntries {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RecordSpeed(cands[i], 200*time.Millisecond, 100, time.Second)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(maxStatEntries+i) * time.Millisecond)
			st.RecordSpeed(cands[(maxStatEntries+i)&benchKeyPoolMask], 200*time.Millisecond, 100, time.Second)
		}
	})

	b.Run("RecordSpeed_WarmUpdate_2048", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		for i := range maxStatEntries {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RecordSpeed(cands[i], 200*time.Millisecond, 100, time.Second)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(maxStatEntries+i) * time.Millisecond)
			st.RecordSpeed(cands[i%maxStatEntries], 200*time.Millisecond, 100, time.Second)
		}
	})
}

func BenchmarkDispatchCancelledContext(b *testing.B) {
	st, cs, cleanup := buildSaturatedDispatchFixture(b, 1000, 100, "rpm")
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opt := DispatchOptions{Budget: 3}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := st.DispatchWithOptions(ctx, cs, opt, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			b.Fatal("cancelled context must not call try")
			return false, nil
		})
		if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			b.Fatalf("expected ErrorClientAborted, got %+v", out)
		}
	}
	b.StopTimer()
	for i := range cs {
		if got := st.lanes.busy(cs[i].Who()); got != 0 {
			b.Fatalf("leaked lane slot for %s: busy=%d", cs[i].Who(), got)
		}
	}
}
