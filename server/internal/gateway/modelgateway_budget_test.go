package gateway

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type fakeClock struct {
	now time.Time
}

func (f *fakeClock) Now() time.Time { return f.now }

type fakeBudgetStore struct {
	projLimit   BudgetLimit
	projUsage   BudgetWindowUsage
	vkUsage     BudgetWindowUsage
	projQueries atomic.Int32
	vkQueries   atomic.Int32
	gate        <-chan struct{}
}

func (s *fakeBudgetStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	if s.gate != nil {
		<-s.gate
	}
	s.projQueries.Add(1)
	return s.projLimit, s.projUsage, nil
}

func (s *fakeBudgetStore) GetVirtualKeyUsageWindow(_ context.Context, _, _ string, _, _ time.Time) (BudgetWindowUsage, error) {
	if s.gate != nil {
		<-s.gate
	}
	s.vkQueries.Add(1)
	return s.vkUsage, nil
}

func f64p(v float64) *float64 { return &v }
func i64p(v int64) *int64     { return &v }
func i32p(v int32) *int32     { return &v }

func TestBudgetGuardConcurrencyAndSpend(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0, TokensDaily: 1000},
		vkUsage:   BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0, TokensDaily: 500},
	}
	guard := NewBudgetGuard(st, clk)

	mc := ModelCaller{
		Upstream:          Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:      "mvk_1",
		BudgetUSDDaily:    f64p(3.0),
		BudgetTokensDaily: i64p(5000),
		MaxConcurrency:    i32p(2),
	}

	// Acquire 2 concurrent slots — both allowed.
	d1, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || !d1.Allowed {
		t.Fatalf("d1 = (%+v, %v), want allowed", d1, err)
	}
	d2, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || !d2.Allowed {
		t.Fatalf("d2 = (%+v, %v), want allowed", d2, err)
	}
	// Cache hit should keep DB calls at 1 each.
	if st.projQueries.Load() != 1 || st.vkQueries.Load() != 1 {
		t.Fatalf("queries = (proj=%d, vk=%d), want (1, 1)", st.projQueries.Load(), st.vkQueries.Load())
	}

	// 3rd concurrent request rejected with 429 RATE_LIMITED.
	d3, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || d3.Allowed || d3.HTTPStatus != 429 || d3.ErrCode != errs.CodeRateLimited || d3.Reason != "concurrency_exceeded" {
		t.Fatalf("d3 = (%+v, %v), want concurrency_exceeded 429", d3, err)
	}

	// Release slots (double-release must be idempotent).
	d1.Release()
	d1.Release()
	d2.Release()

	// Optimistic spend accumulation pushes virtual key over daily USD budget (1.0 + 2.5 >= 3.0).
	guard.RecordSpend("tnt_1", "prj_1", "mvk_1", 2.5, 1000)
	d4, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || d4.Allowed || d4.HTTPStatus != 429 || d4.ErrCode != errs.CodeQuotaExceeded || d4.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("d4 = (%+v, %v), want virtual_key_budget_exceeded 429", d4, err)
	}

	// Project spend pushed over limit (2.0 + 2.5 + 6.0 >= 10.0) blocks even an instance caller with no virtual key.
	guard.RecordSpend("tnt_1", "prj_1", "", 6.0, 0)
	instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}
	d5, err := guard.CheckAndAcquire(context.Background(), instCaller)
	if err != nil || d5.Allowed || d5.HTTPStatus != 429 || d5.ErrCode != errs.CodeQuotaExceeded || d5.Reason != "project_budget_exceeded" {
		t.Fatalf("d5 = (%+v, %v), want project_budget_exceeded 429", d5, err)
	}

	// Advancing to next UTC day invalidates cache immediately and reloads fresh zeroed usage.
	st.projUsage = BudgetWindowUsage{}
	st.vkUsage = BudgetWindowUsage{}
	clk.now = clk.now.Add(24 * time.Hour)
	d6, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || !d6.Allowed {
		t.Fatalf("d6 next UTC day = (%+v, %v), want allowed", d6, err)
	}
	d6.Release()
	if st.projQueries.Load() != 2 || st.vkQueries.Load() != 2 {
		t.Fatalf("queries after UTC rollover = (proj=%d, vk=%d), want (2, 2)", st.projQueries.Load(), st.vkQueries.Load())
	}
}

func TestBudgetGuardThresholdWarning(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 8.5},
	}
	guard := NewBudgetGuard(st, clk)
	d, err := guard.CheckAndAcquire(t.Context(), ModelCaller{
		Upstream:   Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		InstanceID: "ins_1",
	})
	if err != nil || !d.Allowed || !d.ThresholdWarning || d.ThresholdScope != "project" {
		t.Fatalf("expected allowed with project threshold warning, got %+v err=%v", d, err)
	}
}

func TestBudgetGuardSingleflightPreventsStampede(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	gate := make(chan struct{})
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0},
		vkUsage:   BudgetWindowUsage{USDDaily: 0.5},
		gate:      gate,
	}
	guard := NewBudgetGuard(st, clk)
	mc := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:   "mvk_1",
		BudgetUSDDaily: f64p(50.0),
	}

	const workers = 12
	var wg sync.WaitGroup
	errsCh := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := guard.CheckAndAcquire(t.Context(), mc)
			if err != nil {
				errsCh <- err
				return
			}
			if !d.Allowed {
				errsCh <- context.Canceled
				return
			}
			d.Release()
		}()
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errsCh)
	for err := range errsCh {
		t.Fatalf("concurrent CheckAndAcquire failed: %v", err)
	}
	if st.projQueries.Load() != 1 || st.vkQueries.Load() != 1 {
		t.Fatalf("singleflight expected (1, 1) DB calls under %d concurrent misses, got (%d, %d)",
			workers, st.projQueries.Load(), st.vkQueries.Load())
	}
}
