package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type atomicBenchClock struct {
	unixNano atomic.Int64
}

func newAtomicBenchClock(t time.Time) *atomicBenchClock {
	c := &atomicBenchClock{}
	c.unixNano.Store(t.UTC().UnixNano())
	return c
}

func (c *atomicBenchClock) Now() time.Time {
	return time.Unix(0, c.unixNano.Load()).UTC()
}

func (c *atomicBenchClock) Set(t time.Time) {
	c.unixNano.Store(t.UTC().UnixNano())
}

type benchBudgetStore struct {
	projLimit   BudgetLimit
	projUsage   BudgetWindowUsage
	vkUsage     BudgetWindowUsage
	projFetches atomic.Int64
	vkFetches   atomic.Int64
	delayNanos  atomic.Int64
}

func (s *benchBudgetStore) maybeDelay(ctx context.Context) error {
	d := time.Duration(s.delayNanos.Load())
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *benchBudgetStore) GetProjectBudgetAndUsage(ctx context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	if err := s.maybeDelay(ctx); err != nil {
		return BudgetLimit{}, BudgetWindowUsage{}, err
	}
	s.projFetches.Add(1)
	return s.projLimit, s.projUsage, nil
}

func (s *benchBudgetStore) GetVirtualKeyUsageWindow(ctx context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
	if err := s.maybeDelay(ctx); err != nil {
		return BudgetWindowUsage{}, err
	}
	s.vkFetches.Add(1)
	return s.vkUsage, nil
}

func BenchmarkBudgetGuardBeginPendingSpend_Serial(b *testing.B) {
	for _, inflight := range []int{0, 100, 1000, 5000} {
		b.Run(fmt.Sprintf("inflight=%d", inflight), func(b *testing.B) {
			baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			clk := newAtomicBenchClock(baseNow)
			st := &benchBudgetStore{
				projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
				projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
				vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
			}
			guard := NewBudgetGuard(st, clk)
			mc := ModelCaller{
				Upstream:       Upstream{TenantID: "tnt_hot", ProjectID: "prj_hot"},
				VirtualKeyID:   "mvk_hot",
				BudgetUSDDaily: f64p(1_000_000),
			}
			dec, err := guard.CheckAndAcquire(context.Background(), mc)
			if err != nil || !dec.Allowed {
				b.Fatalf("warmup CheckAndAcquire failed: (%+v, %v)", dec, err)
			}
			dec.Release()

			finishes := make([]func(bool), inflight)
			for i := range inflight {
				finishes[i] = guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", baseNow, 0.0001, 10)
			}
			clk.Set(baseNow.Add(time.Millisecond))
			occurredAt := baseNow

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				finish := guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", occurredAt, 0.0001, 10)
				finish(true)
			}
			b.StopTimer()
			for _, f := range finishes {
				f(true)
			}
		})
	}
}

func BenchmarkBudgetGuardBeginPendingSpend_ParallelWithCheckAndAcquire(b *testing.B) {
	for _, inflight := range []int{0, 100, 1000, 5000} {
		b.Run(fmt.Sprintf("inflight=%d", inflight), func(b *testing.B) {
			baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			clk := newAtomicBenchClock(baseNow)
			st := &benchBudgetStore{
				projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
				projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
				vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
			}
			guard := NewBudgetGuard(st, clk)

			hotCaller := ModelCaller{
				Upstream:       Upstream{TenantID: "tnt_hot", ProjectID: "prj_hot"},
				VirtualKeyID:   "mvk_hot",
				BudgetUSDDaily: f64p(1_000_000),
			}
			dec, err := guard.CheckAndAcquire(context.Background(), hotCaller)
			if err != nil || !dec.Allowed {
				b.Fatalf("warmup hot caller failed: (%+v, %v)", dec, err)
			}
			dec.Release()

			const otherTenants = 64
			otherCallers := make([]ModelCaller, otherTenants)
			for i := range otherTenants {
				otherCallers[i] = ModelCaller{
					Upstream:       Upstream{TenantID: fmt.Sprintf("tnt_%03d", i), ProjectID: fmt.Sprintf("prj_%03d", i)},
					VirtualKeyID:   fmt.Sprintf("mvk_%03d", i),
					BudgetUSDDaily: f64p(1_000_000),
				}
				d, err := guard.CheckAndAcquire(context.Background(), otherCallers[i])
				if err != nil || !d.Allowed {
					b.Fatalf("warmup other caller %d failed: (%+v, %v)", i, d, err)
				}
				d.Release()
			}

			finishes := make([]func(bool), inflight)
			for i := range inflight {
				finishes[i] = guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", baseNow, 0.0001, 10)
			}
			clk.Set(baseNow.Add(time.Millisecond))
			occurredAt := baseNow

			var workerSeq atomic.Uint64
			ctx := context.Background()

			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				id := workerSeq.Add(1)
				idx := int(id % otherTenants)
				for pb.Next() {
					if id&1 == 0 {
						finish := guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", occurredAt, 0.0001, 10)
						finish(true)
					} else {
						d, err := guard.CheckAndAcquire(ctx, otherCallers[idx])
						if err != nil || !d.Allowed {
							b.Errorf("CheckAndAcquire failed: (%+v, %v)", d, err)
							return
						}
						d.Release()
					}
				}
			})
			b.StopTimer()
			for _, f := range finishes {
				f(true)
			}
		})
	}
}

func BenchmarkBudgetGuardCacheCapacityCliff(b *testing.B) {
	type cliffCase struct {
		name    string
		active  int
		dbDelay time.Duration
		checkVK bool
	}
	cases := []cliffCase{
		{name: "projects=19999_db=0ms", active: 19_999, dbDelay: 0, checkVK: false},
		{name: "projects=20001_db=0ms", active: 20_001, dbDelay: 0, checkVK: false},
		{name: "projects=19999_db=1ms", active: 19_999, dbDelay: time.Millisecond, checkVK: false},
		{name: "projects=20001_db=1ms", active: 20_001, dbDelay: time.Millisecond, checkVK: false},
		{name: "vks=19999_db=0ms", active: 19_999, dbDelay: 0, checkVK: true},
		{name: "vks=20001_db=0ms", active: 20_001, dbDelay: 0, checkVK: true},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			clk := newAtomicBenchClock(baseNow)
			st := &benchBudgetStore{
				projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
				projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
				vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
			}
			guard := NewBudgetGuard(st, clk)
			ctx := context.Background()

			callers := make([]ModelCaller, tc.active)
			for i := range tc.active {
				mc := ModelCaller{
					Upstream:   Upstream{TenantID: fmt.Sprintf("tnt_%05d", i), ProjectID: fmt.Sprintf("prj_%05d", i)},
					InstanceID: "ins_1",
				}
				if tc.checkVK {
					mc.VirtualKeyID = fmt.Sprintf("mvk_%05d", i)
					mc.BudgetUSDDaily = f64p(1_000_000)
					mc.ProjectID = ""
				}
				callers[i] = mc
			}

			warmCount := min(tc.active, maxBudgetCacheEntries)
			for i := range warmCount {
				d, err := guard.CheckAndAcquire(ctx, callers[i])
				if err != nil || !d.Allowed {
					b.Fatalf("warmup[%d] failed: (%+v, %v)", i, d, err)
				}
				d.Release()
			}

			st.projFetches.Store(0)
			st.vkFetches.Store(0)
			st.delayNanos.Store(int64(tc.dbDelay))

			const hotSet = 1000
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				var idx int
				if tc.active > maxBudgetCacheEntries {
					if i == 0 || i%256 == 0 {
						idx = tc.active - 1
					} else if i%10 != 0 {
						idx = (i * 2654435761) % hotSet
					} else {
						idx = hotSet + ((i * 7919) % (tc.active - hotSet - 1))
					}
				} else {
					idx = (i * 7919) % tc.active
				}
				d, err := guard.CheckAndAcquire(ctx, callers[idx])
				if err != nil || !d.Allowed {
					b.Fatalf("CheckAndAcquire[%d] failed: (%+v, %v)", idx, d, err)
				}
				d.Release()
			}
			b.StopTimer()
			st.delayNanos.Store(0)

			fetches := st.projFetches.Load() + st.vkFetches.Load()
			fetchesPerOp := float64(fetches) / float64(b.N)
			hitRate := (1.0 - fetchesPerOp) * 100.0
			if hitRate < 0 {
				hitRate = 0
			}
			b.ReportMetric(fetchesPerOp, "db_fetches/op")
			b.ReportMetric(hitRate, "hit_rate_%")
		})
	}
}

func BenchmarkBudgetGuardMultiTenantConcurrent(b *testing.B) {
	baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := newAtomicBenchClock(baseNow)
	st := &benchBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
		vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
	}
	guard := NewBudgetGuard(st, clk)
	ctx := context.Background()

	const (
		tenants        = 64
		projectsPerTnt = 4
		vksPerProject  = 2
		totalCallers   = tenants * projectsPerTnt * vksPerProject
	)
	callers := make([]ModelCaller, 0, totalCallers)
	maxConc := int32(1024)
	for t := range tenants {
		tid := fmt.Sprintf("tnt_%03d", t)
		for p := range projectsPerTnt {
			pid := fmt.Sprintf("prj_%02d", p)
			for v := range vksPerProject {
				vkid := fmt.Sprintf("mvk_%03d_%02d_%d", t, p, v)
				mc := ModelCaller{
					Upstream:       Upstream{TenantID: tid, ProjectID: pid},
					VirtualKeyID:   vkid,
					BudgetUSDDaily: f64p(1_000_000),
					MaxConcurrency: &maxConc,
				}
				d, err := guard.CheckAndAcquire(ctx, mc)
				if err != nil || !d.Allowed {
					b.Fatalf("warmup failed: (%+v, %v)", d, err)
				}
				d.Release()
				callers = append(callers, mc)
			}
		}
	}
	clk.Set(baseNow.Add(time.Millisecond))
	occurredAt := baseNow

	var seq atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := int(seq.Add(1))
		for pb.Next() {
			mc := callers[i%len(callers)]
			i++
			d, err := guard.CheckAndAcquire(ctx, mc)
			if err != nil || !d.Allowed {
				b.Errorf("CheckAndAcquire failed: (%+v, %v)", d, err)
				return
			}
			finish := guard.BeginPendingSpend(mc.TenantID, mc.ProjectID, mc.VirtualKeyID, occurredAt, 0.0001, 10)
			finish(true)
			d.Release()
		}
	})
}

func BenchmarkBudgetGuardBadConditions(b *testing.B) {
	b.Run("slow_db_10ms_write_backlog_1000", func(b *testing.B) {
		baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := newAtomicBenchClock(baseNow)
		st := &benchBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
			vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
		}
		guard := NewBudgetGuard(st, clk)
		ctx := context.Background()

		const backlog = 1000
		hot := ModelCaller{
			Upstream:       Upstream{TenantID: "tnt_hot", ProjectID: "prj_hot"},
			VirtualKeyID:   "mvk_hot",
			BudgetUSDDaily: f64p(1_000_000),
		}
		d, err := guard.CheckAndAcquire(ctx, hot)
		if err != nil || !d.Allowed {
			b.Fatalf("warmup hot failed: (%+v, %v)", d, err)
		}
		d.Release()

		const peers = 32
		peerCallers := make([]ModelCaller, peers)
		for i := range peers {
			peerCallers[i] = ModelCaller{
				Upstream:       Upstream{TenantID: fmt.Sprintf("tnt_peer_%02d", i), ProjectID: "prj_1"},
				VirtualKeyID:   fmt.Sprintf("mvk_peer_%02d", i),
				BudgetUSDDaily: f64p(1_000_000),
			}
			pd, err := guard.CheckAndAcquire(ctx, peerCallers[i])
			if err != nil || !pd.Allowed {
				b.Fatalf("warmup peer %d failed: (%+v, %v)", i, pd, err)
			}
			pd.Release()
		}

		stopCh := make(chan struct{})
		var bgWG sync.WaitGroup
		ready := make(chan struct{}, backlog)
		for range backlog {
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				fin := guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", baseNow, 0.0001, 10)
				ready <- struct{}{}
				timer := time.NewTimer(10 * time.Millisecond)
				defer timer.Stop()
				for {
					select {
					case <-stopCh:
						fin(true)
						return
					case <-timer.C:
						fin(true)
						fin = guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", baseNow, 0.0001, 10)
						timer.Reset(10 * time.Millisecond)
					}
				}
			}()
		}
		for range backlog {
			<-ready
		}
		clk.Set(baseNow.Add(time.Millisecond))

		var seq atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			idx := int(seq.Add(1))
			for pb.Next() {
				if idx&1 == 0 {
					fin := guard.BeginPendingSpend("tnt_hot", "prj_hot", "mvk_hot", baseNow, 0.0001, 10)
					fin(true)
				} else {
					pd, err := guard.CheckAndAcquire(ctx, peerCallers[idx%peers])
					if err != nil || !pd.Allowed {
						b.Errorf("peer CheckAndAcquire failed: (%+v, %v)", pd, err)
						return
					}
					pd.Release()
				}
				idx++
			}
		})
		b.StopTimer()
		close(stopCh)
		bgWG.Wait()
	})

	b.Run("canceled_ctx_during_slow_budget_fetch", func(b *testing.B) {
		baseNow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := newAtomicBenchClock(baseNow)
		st := &benchBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
			vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
		}
		st.delayNanos.Store(int64(20 * time.Millisecond))
		guard := NewBudgetGuard(st, clk)
		mc := ModelCaller{
			Upstream:       Upstream{TenantID: "tnt_cancel", ProjectID: "prj_cancel"},
			VirtualKeyID:   "mvk_cancel",
			BudgetUSDDaily: f64p(1_000_000),
		}

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			cctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := guard.CheckAndAcquire(cctx, mc)
			if !errors.Is(err, context.Canceled) {
				clk.Set(clk.Now().Add(defaultBudgetCacheTTL + time.Second))
			}
		}
		b.StopTimer()
		st.delayNanos.Store(0)
	})
}
