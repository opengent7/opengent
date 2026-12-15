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

func (s *fakeBudgetStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	if s.gate != nil {
		<-s.gate
	}
	s.projQueries.Add(1)
	return s.projLimit, s.projUsage, nil
}

func (s *fakeBudgetStore) GetVirtualKeyUsageWindow(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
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

func TestBudgetGuardNilClockDoesNotPanic(t *testing.T) {
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0},
		vkUsage:   BudgetWindowUsage{USDDaily: 0.5},
	}
	guard := NewBudgetGuard(st, nil)
	mc := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:   "mvk_1",
		BudgetUSDDaily: f64p(5.0),
	}
	d, err := guard.CheckAndAcquire(t.Context(), mc)
	if err != nil || !d.Allowed {
		t.Fatalf("nil clock CheckAndAcquire = (%+v, %v), want allowed", d, err)
	}
	d.Release()
}

func TestBudgetGuardRefreshPreservesInFlightSpend(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	started := make(chan struct{}, 2)
	gate := make(chan struct{})
	st := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 6.0, USDMonthly: 6.0, TokensDaily: 100},
		vkUsage:   BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0, TokensDaily: 50},
		started:   started,
		gate:      gate,
	}
	guard := NewBudgetGuard(st, clk).WithCacheTTL(10 * time.Second)
	mc := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:   "mvk_1",
		BudgetUSDDaily: f64p(5.0),
	}

	done := make(chan BudgetDecision, 1)
	go func() {
		d, err := guard.CheckAndAcquire(t.Context(), mc)
		if err != nil {
			t.Errorf("CheckAndAcquire: %v", err)
			return
		}
		done <- d
	}()

	// Wait until VK fetch enters DB, record spend in flight, release VK fetch and wait for project fetch.
	<-started
	guard.RecordSpend("tnt_1", "prj_1", "mvk_1", 3.5, 400)
	close(gate)

	d := <-done
	if d.Allowed {
		d.Release()
		t.Fatalf("expected virtual key budget exceeded (2.0 + 3.5 >= 5.0), got allowed: %+v", d)
	}
	if d.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("reason = %q, want virtual_key_budget_exceeded", d.Reason)
	}

	// Verify project refresh also preserves in-flight spend when triggered directly.
	projStarted := make(chan struct{}, 1)
	projGate := make(chan struct{})
	st2 := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 7.0, USDMonthly: 7.0},
		started:   projStarted,
		gate:      projGate,
	}
	guard2 := NewBudgetGuard(st2, clk)
	instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}
	done2 := make(chan BudgetDecision, 1)
	go func() {
		d2, err := guard2.CheckAndAcquire(t.Context(), instCaller)
		if err != nil {
			t.Errorf("CheckAndAcquire project: %v", err)
			return
		}
		done2 <- d2
	}()
	<-projStarted
	guard2.RecordSpend("tnt_1", "prj_1", "", 3.5, 100)
	close(projGate)
	d2 := <-done2
	if d2.Allowed || d2.Reason != "project_budget_exceeded" {
		t.Fatalf("expected project_budget_exceeded (7.0 + 3.5 >= 10.0), got %+v", d2)
	}

	// Reverse test (R1-04): spend with occurredAt < cutoff (already included in SQL < before) must NOT be double-counted.
	revStarted := make(chan struct{}, 1)
	revGate := make(chan struct{})
	st3 := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		// Suppose DB snapshot (< cutoff) already includes a 3.0 request at cutoff-1s, totaling 8.0 (< 10.0).
		projUsage: BudgetWindowUsage{USDDaily: 8.0, USDMonthly: 8.0},
		started:   revStarted,
		gate:      revGate,
	}
	guard3 := NewBudgetGuard(st3, clk)
	done3 := make(chan BudgetDecision, 1)
	go func() {
		d3, err := guard3.CheckAndAcquire(t.Context(), instCaller)
		if err != nil {
			t.Errorf("CheckAndAcquire reverse: %v", err)
			return
		}
		done3 <- d3
	}()
	<-revStarted
	guard3.RecordSpendAt("tnt_1", "prj_1", "", clk.now.Add(-time.Second), 3.0, 100)
	close(revGate)
	d3 := <-done3
	if !d3.Allowed {
		t.Fatalf("spend before refresh cutoff must not be double-counted (8.0 < 10.0), got %+v", d3)
	}
	d3.Release()
}

func TestBudgetGuardRefreshPreservesUncommittedSpendBeforeCutoff(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 6.0, USDMonthly: 6.0, TokensDaily: 100},
		vkUsage:   BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0, TokensDaily: 50},
	}
	guard := NewBudgetGuard(st, clk).WithCacheTTL(10 * time.Second)
	vkCaller := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:   "mvk_1",
		BudgetUSDDaily: f64p(5.0),
	}
	instCaller := ModelCaller{
		Upstream:   Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		InstanceID: "ins_1",
	}

	// 1. Prime cache at T0.
	d0, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || !d0.Allowed {
		t.Fatalf("initial CheckAndAcquire = (%+v, %v), want allowed", d0, err)
	}
	d0.Release()

	// 2. Request A records pending spend at T0+1s while its Postgres ledger commit is still blocked.
	clk.now = clk.now.Add(time.Second)
	finishA := guard.BeginPendingSpend("tnt_1", "prj_1", "mvk_1", clk.now, 4.5, 400)

	// 3. Cache expires at T0+15s (cutoff > A.occurredAt), DB still does not see A's uncommitted row.
	//    Both VK (2.0 + 4.5 >= 5.0) and project (6.0 + 4.5 >= 10.0) must still deny.
	clk.now = clk.now.Add(14 * time.Second)
	dVK, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || dVK.Allowed || dVK.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("refresh with uncommitted VK spend = (%+v, %v), want virtual_key_budget_exceeded", dVK, err)
	}
	dProj, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || dProj.Allowed || dProj.Reason != "project_budget_exceeded" {
		t.Fatalf("refresh with uncommitted project spend = (%+v, %v), want project_budget_exceeded", dProj, err)
	}

	// 4. Request A finally commits to DB; advance TTL and verify no double-counting.
	//    Use a lower committed total (9.0 < 10.0) so double-counting (+4.5 -> 13.5) would falsely deny.
	st.projUsage = BudgetWindowUsage{USDDaily: 9.0, USDMonthly: 9.0, TokensDaily: 500}
	st.vkUsage = BudgetWindowUsage{USDDaily: 4.5, USDMonthly: 4.5, TokensDaily: 450}
	clk.now = clk.now.Add(time.Second)
	finishA(true)
	finishA(true) // idempotent

	clk.now = clk.now.Add(15 * time.Second)
	dAfterCommit, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || !dAfterCommit.Allowed {
		t.Fatalf("refresh after commit must not double-count (vk=4.5<5, proj=9<10), got (%+v, %v)", dAfterCommit, err)
	}
	dAfterCommit.Release()

	// 5. Same-microsecond commit (frozen clock: occurredAt == cutoff): SQL `< cutoff` excludes the row,
	//    so committed pending entry must still be carried at T, then pruned once clock advances.
	st2 := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 8.5, USDMonthly: 8.5},
	}
	guard2 := NewBudgetGuard(st2, clk).WithCacheTTL(10 * time.Second)
	finishFrozen := guard2.BeginPendingSpend("tnt_1", "prj_1", "", clk.now, 2.0, 0)
	finishFrozen(true) // committed at exact same timestamp as next refresh cutoff

	dFrozen, err := guard2.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || dFrozen.Allowed || dFrozen.Reason != "project_budget_exceeded" {
		t.Fatalf("same-timestamp committed spend must not be lost (8.5 + 2.0 >= 10.0), got (%+v, %v)", dFrozen, err)
	}
	// Advance clock past TTL; DB now includes the 2.0 row (total 9.5 < 10.0 after limit raised to 12.0).
	st2.projLimit = BudgetLimit{BudgetUSDDaily: f64p(12.0)}
	st2.projUsage = BudgetWindowUsage{USDDaily: 10.5, USDMonthly: 10.5}
	clk.now = clk.now.Add(15 * time.Second)
	dPruned, err := guard2.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || !dPruned.Allowed {
		t.Fatalf("committed pending entry must be pruned once cutoff advances (10.5 < 12.0), got (%+v, %v)", dPruned, err)
	}
	dPruned.Release()

	// 6. Uncommitted BeginPendingSpend arriving mid-refresh with occurredAt < cutoff must still be carried,
	//    and finish(false) must remove it from pending maps without leaking.
	midStarted := make(chan struct{}, 1)
	midGate := make(chan struct{})
	st3 := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 6.0, USDMonthly: 6.0},
		started:   midStarted,
		gate:      midGate,
	}
	guard3 := NewBudgetGuard(st3, clk)
	doneMid := make(chan BudgetDecision, 1)
	go func() {
		d, err := guard3.CheckAndAcquire(t.Context(), instCaller)
		if err != nil {
			t.Errorf("CheckAndAcquire mid-refresh: %v", err)
			return
		}
		doneMid <- d
	}()
	<-midStarted
	finishMid := guard3.BeginPendingSpend("tnt_1", "prj_1", "", clk.now.Add(-time.Second), 4.5, 0)
	close(midGate)
	dMid := <-doneMid
	if dMid.Allowed || dMid.Reason != "project_budget_exceeded" {
		t.Fatalf("mid-refresh uncommitted spend before cutoff must still deny (6.0 + 4.5 >= 10.0), got %+v", dMid)
	}
	finishMid(false)
	guard3.mu.Lock()
	leaked := len(guard3.projPending) + len(guard3.vkPending)
	guard3.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("pending maps leaked %d entries after finish(false)", leaked)
	}
}

type blockingBudgetStore struct {
	projLimit BudgetLimit
	projUsage BudgetWindowUsage
	vkUsage   BudgetWindowUsage
	started   chan<- struct{}
	gate      <-chan struct{}
}

func (s *blockingBudgetStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-s.gate
	return s.projLimit, s.projUsage, nil
}

func (s *blockingBudgetStore) GetVirtualKeyUsageWindow(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-s.gate
	return s.vkUsage, nil
}
