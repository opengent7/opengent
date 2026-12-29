package gateway

import (
	"context"
	"errors"
	"fmt"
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

	d1, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || !d1.Allowed {
		t.Fatalf("d1 = (%+v, %v), want allowed", d1, err)
	}
	d2, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || !d2.Allowed {
		t.Fatalf("d2 = (%+v, %v), want allowed", d2, err)
	}
	if st.projQueries.Load() != 1 || st.vkQueries.Load() != 1 {
		t.Fatalf("queries = (proj=%d, vk=%d), want (1, 1)", st.projQueries.Load(), st.vkQueries.Load())
	}

	d3, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || d3.Allowed || d3.HTTPStatus != 429 || d3.ErrCode != errs.CodeRateLimited || d3.Reason != "concurrency_exceeded" {
		t.Fatalf("d3 = (%+v, %v), want concurrency_exceeded 429", d3, err)
	}

	d1.Release()
	d1.Release()
	d2.Release()

	guard.RecordSpend("tnt_1", "prj_1", "mvk_1", 2.5, 1000)
	d4, err := guard.CheckAndAcquire(context.Background(), mc)
	if err != nil || d4.Allowed || d4.HTTPStatus != 429 || d4.ErrCode != errs.CodeQuotaExceeded || d4.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("d4 = (%+v, %v), want virtual_key_budget_exceeded 429", d4, err)
	}

	guard.RecordSpend("tnt_1", "prj_1", "", 6.0, 0)
	instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}
	d5, err := guard.CheckAndAcquire(context.Background(), instCaller)
	if err != nil || d5.Allowed || d5.HTTPStatus != 429 || d5.ErrCode != errs.CodeQuotaExceeded || d5.Reason != "project_budget_exceeded" {
		t.Fatalf("d5 = (%+v, %v), want project_budget_exceeded 429", d5, err)
	}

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
	guard := NewBudgetGuard(st, clk)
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

	revStarted := make(chan struct{}, 1)
	revGate := make(chan struct{})
	st3 := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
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
	guard := NewBudgetGuard(st, clk)
	vkCaller := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		VirtualKeyID:   "mvk_1",
		BudgetUSDDaily: f64p(5.0),
	}
	instCaller := ModelCaller{
		Upstream:   Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
		InstanceID: "ins_1",
	}

	d0, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || !d0.Allowed {
		t.Fatalf("initial CheckAndAcquire = (%+v, %v), want allowed", d0, err)
	}
	d0.Release()

	clk.now = clk.now.Add(time.Second)
	finishA := guard.BeginPendingSpend("tnt_1", "prj_1", "mvk_1", clk.now, 4.5, 400)

	clk.now = clk.now.Add(14 * time.Second)
	dVK, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || dVK.Allowed || dVK.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("refresh with uncommitted VK spend = (%+v, %v), want virtual_key_budget_exceeded", dVK, err)
	}
	dProj, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || dProj.Allowed || dProj.Reason != "project_budget_exceeded" {
		t.Fatalf("refresh with uncommitted project spend = (%+v, %v), want project_budget_exceeded", dProj, err)
	}

	st.projUsage = BudgetWindowUsage{USDDaily: 9.0, USDMonthly: 9.0, TokensDaily: 500}
	st.vkUsage = BudgetWindowUsage{USDDaily: 4.5, USDMonthly: 4.5, TokensDaily: 450}
	clk.now = clk.now.Add(time.Second)
	finishA(true)
	finishA(true)

	clk.now = clk.now.Add(15 * time.Second)
	dAfterCommit, err := guard.CheckAndAcquire(t.Context(), vkCaller)
	if err != nil || !dAfterCommit.Allowed {
		t.Fatalf("refresh after commit must not double-count (vk=4.5<5, proj=9<10), got (%+v, %v)", dAfterCommit, err)
	}
	dAfterCommit.Release()

	st2 := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 8.5, USDMonthly: 8.5},
	}
	guard2 := NewBudgetGuard(st2, clk)
	finishFrozen := guard2.BeginPendingSpend("tnt_1", "prj_1", "", clk.now, 2.0, 0)
	finishFrozen(true)

	dFrozen, err := guard2.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || dFrozen.Allowed || dFrozen.Reason != "project_budget_exceeded" {
		t.Fatalf("same-timestamp committed spend must not be lost (8.5 + 2.0 >= 10.0), got (%+v, %v)", dFrozen, err)
	}
	st2.projLimit = BudgetLimit{BudgetUSDDaily: f64p(12.0)}
	st2.projUsage = BudgetWindowUsage{USDDaily: 10.5, USDMonthly: 10.5}
	clk.now = clk.now.Add(15 * time.Second)
	dPruned, err := guard2.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || !dPruned.Allowed {
		t.Fatalf("committed pending entry must be pruned once cutoff advances (10.5 < 12.0), got (%+v, %v)", dPruned, err)
	}
	dPruned.Release()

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
	if leaked := guard3.pendingScopeCount(); leaked != 0 {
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

func (g *BudgetGuard) pendingScopeCount() int {
	total := 0
	for i := range budgetGuardShards {
		g.proj.shards[i].mu.Lock()
		total += len(g.proj.shards[i].pending)
		g.proj.shards[i].mu.Unlock()
		g.vk.shards[i].mu.Lock()
		total += len(g.vk.shards[i].pending)
		g.vk.shards[i].mu.Unlock()
	}
	return total
}

func (g *BudgetGuard) inflightTotalCount() int32 {
	var total int32
	for i := range budgetGuardShards {
		g.inflight[i].mu.Lock()
		for _, n := range g.inflight[i].counts {
			total += n
		}
		g.inflight[i].mu.Unlock()
	}
	return total
}

func (g *BudgetGuard) refreshingTotalCount() int {
	total := 0
	for i := range budgetGuardShards {
		g.proj.shards[i].mu.Lock()
		total += len(g.proj.shards[i].refreshing)
		g.proj.shards[i].mu.Unlock()
		g.vk.shards[i].mu.Lock()
		total += len(g.vk.shards[i].refreshing)
		g.vk.shards[i].mu.Unlock()
	}
	return total
}

func verifyScopeTableIntegrity(t *testing.T, name string, tbl *budgetScopeTable, maxCap int) int {
	t.Helper()
	sumEntries := 0
	for i := range budgetGuardShards {
		sh := &tbl.shards[i]
		sh.mu.Lock()
		mapLen := len(sh.cache.entries)
		listLen := 0
		var prev *budgetCacheEntry
		for cur := sh.cache.head; cur != nil; cur = cur.next {
			if cur.prev != prev {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d broken prev link", name, i)
			}
			if sh.cache.entries[cur.key] != cur {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d list node %+v missing from map", name, i, cur.key)
			}
			prev = cur
			listLen++
			if listLen > mapLen+1 {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d cycle detected in LRU list", name, i)
			}
		}
		if prev != sh.cache.tail {
			sh.mu.Unlock()
			t.Fatalf("%s shard %d tail pointer mismatch", name, i)
		}
		if listLen != mapLen {
			sh.mu.Unlock()
			t.Fatalf("%s shard %d listLen=%d != mapLen=%d", name, i, listLen, mapLen)
		}
		committedScopesInMap := 0
		for k, sc := range sh.pending {
			if sc.key != k {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d pending scope key mismatch: got %+v want %+v", name, i, sc.key, k)
			}
			for ci := 1; ci < len(sc.committed); ci++ {
				parent := (ci - 1) / 2
				if sc.committed[parent].occurredAtMicros > sc.committed[ci].occurredAtMicros {
					sh.mu.Unlock()
					t.Fatalf("%s shard %d inner committed min-heap violated at %d", name, i, ci)
				}
			}
			if len(sc.committed) > 0 {
				committedScopesInMap++
				if sc.committedHeapIdx < 0 || sc.committedHeapIdx >= len(sh.committedHeap) || sh.committedHeap[sc.committedHeapIdx] != sc {
					sh.mu.Unlock()
					t.Fatalf("%s shard %d scope with committed entries not linked in committedHeap", name, i)
				}
			} else if sc.committedHeapIdx != -1 {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d scope without committed entries still has committedHeapIdx=%d", name, i, sc.committedHeapIdx)
			}
		}
		if len(sh.committedHeap) != committedScopesInMap {
			sh.mu.Unlock()
			t.Fatalf("%s shard %d committedHeap len=%d != committedScopesInMap=%d", name, i, len(sh.committedHeap), committedScopesInMap)
		}
		for hi, sc := range sh.committedHeap {
			if sc == nil || sc.committedHeapIdx != hi || len(sc.committed) == 0 {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d invalid committedHeap entry at %d", name, i, hi)
			}
			if sh.pending[sc.key] != sc {
				sh.mu.Unlock()
				t.Fatalf("%s shard %d committedHeap entry %+v missing from pending map", name, i, sc.key)
			}
			if hi > 0 {
				parent := (hi - 1) / 2
				if sh.committedHeap[parent].committed[0].occurredAtMicros > sc.committed[0].occurredAtMicros {
					sh.mu.Unlock()
					t.Fatalf("%s shard %d outer committedHeap min-heap violated at %d", name, i, hi)
				}
			}
		}
		sumEntries += mapLen
		sh.mu.Unlock()
	}
	if gotTotal := tbl.total.Load(); gotTotal != int64(sumEntries) {
		t.Fatalf("%s atomic total=%d != actual sumEntries=%d", name, gotTotal, sumEntries)
	}
	if sumEntries > maxCap {
		t.Fatalf("%s sumEntries=%d exceeded maxCap=%d", name, sumEntries, maxCap)
	}
	return sumEntries
}

func TestBudgetGuardSQLSnapshotCoversBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cst := time.FixedZone("CST", 8*3600)
	est := time.FixedZone("EST", -5*3600)

	cases := []struct {
		name       string
		occurredAt time.Time
		cutoff     time.Time
		want       bool
	}{
		{
			name:       "exact_equal",
			occurredAt: base,
			cutoff:     base,
			want:       false,
		},
		{
			name:       "same_microsecond_occurred_earlier_ns",
			occurredAt: base.Add(100 * time.Nanosecond),
			cutoff:     base.Add(999 * time.Nanosecond),
			want:       false,
		},
		{
			name:       "same_microsecond_occurred_later_ns",
			occurredAt: base.Add(999 * time.Nanosecond),
			cutoff:     base.Add(100 * time.Nanosecond),
			want:       false,
		},
		{
			name:       "strictly_one_microsecond_earlier",
			occurredAt: base.Add(999 * time.Nanosecond),
			cutoff:     base.Add(1000 * time.Nanosecond),
			want:       true,
		},
		{
			name:       "strictly_one_microsecond_later",
			occurredAt: base.Add(1000 * time.Nanosecond),
			cutoff:     base.Add(999 * time.Nanosecond),
			want:       false,
		},
		{
			name:       "cross_timezone_same_microsecond",
			occurredAt: base.Add(400 * time.Nanosecond).In(cst),
			cutoff:     base.Add(700 * time.Nanosecond).In(est),
			want:       false,
		},
		{
			name:       "cross_timezone_one_microsecond_apart",
			occurredAt: base.Add(999 * time.Nanosecond).In(cst),
			cutoff:     base.Add(1000 * time.Nanosecond).In(est),
			want:       true,
		},
		{
			name:       "midnight_utc_boundary",
			occurredAt: time.Date(2026, 12, 30, 23, 59, 59, 999999999, time.UTC),
			cutoff:     time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
			want:       true,
		},
		{
			name:       "year_rollover_boundary",
			occurredAt: time.Date(2026, 12, 31, 23, 59, 59, 999999500, time.UTC),
			cutoff:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
			want:       true,
		},
		{
			name:       "pre_1970_same_microsecond",
			occurredAt: time.Date(1969, 12, 31, 23, 59, 59, 999999100, time.UTC),
			cutoff:     time.Date(1969, 12, 31, 23, 59, 59, 999999900, time.UTC),
			want:       false,
		},
		{
			name:       "pre_1970_to_epoch",
			occurredAt: time.Date(1969, 12, 31, 23, 59, 59, 999999999, time.UTC),
			cutoff:     time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
			want:       true,
		},
		{
			name:       "zero_time_vs_one_us",
			occurredAt: time.Time{},
			cutoff:     time.Time{}.Add(time.Microsecond),
			want:       true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sqlSnapshotCovers(tc.occurredAt, tc.cutoff)
			ref := tc.occurredAt.UTC().Truncate(time.Microsecond).Before(tc.cutoff.UTC().Truncate(time.Microsecond))
			if got != tc.want || got != ref {
				t.Fatalf("sqlSnapshotCovers(%v, %v) = %v, want %v (ref=%v)", tc.occurredAt, tc.cutoff, got, tc.want, ref)
			}
		})
	}
}

func TestBudgetGuardOutOfOrderCommittedPendingPruning(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: base}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(1000.0)},
		projUsage: BudgetWindowUsage{USDDaily: 0, USDMonthly: 0},
	}
	guard := NewBudgetGuard(st, clk)
	guard.cacheTTL = time.Nanosecond
	instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}

	offsets := []struct {
		offset time.Duration
		usd    float64
	}{
		{5 * time.Second, 50.0},
		{1 * time.Second, 10.0},
		{4 * time.Second, 40.0},
		{2 * time.Second, 20.0},
		{2 * time.Second, 25.0},
		{3 * time.Second, 30.0},
	}
	for _, item := range offsets {
		fin := guard.BeginPendingSpend("tnt_1", "prj_1", "", base.Add(item.offset), item.usd, 0)
		fin(true)
	}

	assertExactProjectDaily := func(cutoff time.Time, wantDaily float64) {
		t.Helper()
		clk.now = cutoff
		st.projLimit = BudgetLimit{BudgetUSDDaily: f64p(wantDaily)}
		dDeny, err := guard.CheckAndAcquire(t.Context(), instCaller)
		if err != nil {
			t.Fatalf("CheckAndAcquire deny probe at %v: %v", cutoff, err)
		}
		if wantDaily > 0 && dDeny.Allowed {
			t.Fatalf("at %v expected denied at limit=%.2f, got allowed", cutoff, wantDaily)
		}
		dDeny.Release()

		clk.now = cutoff
		st.projLimit = BudgetLimit{BudgetUSDDaily: f64p(wantDaily + 0.01)}
		guard.proj.shards[guard.proj.shardIndex(budgetScopeKey{"tnt_1", "prj_1"})].mu.Lock()
		delete(guard.proj.shards[guard.proj.shardIndex(budgetScopeKey{"tnt_1", "prj_1"})].cache.entries, budgetScopeKey{"tnt_1", "prj_1"})
		guard.proj.shards[guard.proj.shardIndex(budgetScopeKey{"tnt_1", "prj_1"})].cache.head = nil
		guard.proj.shards[guard.proj.shardIndex(budgetScopeKey{"tnt_1", "prj_1"})].cache.tail = nil
		guard.proj.total.Store(0)
		guard.proj.shards[guard.proj.shardIndex(budgetScopeKey{"tnt_1", "prj_1"})].mu.Unlock()

		dAllow, err := guard.CheckAndAcquire(t.Context(), instCaller)
		if err != nil || !dAllow.Allowed {
			t.Fatalf("at %v expected allowed at limit=%.2f, got (%+v, %v)", cutoff, wantDaily+0.01, dAllow, err)
		}
		dAllow.Release()
	}

	assertExactProjectDaily(base.Add(1*time.Second), 175.0)
	assertExactProjectDaily(base.Add(1*time.Second+time.Microsecond), 165.0)
	assertExactProjectDaily(base.Add(2*time.Second), 165.0)
	assertExactProjectDaily(base.Add(2*time.Second+time.Microsecond), 120.0)
	assertExactProjectDaily(base.Add(4*time.Second+time.Microsecond), 50.0)
	assertExactProjectDaily(base.Add(5*time.Second), 50.0)
	assertExactProjectDaily(base.Add(5*time.Second+time.Microsecond), 0.0)

	if leaked := guard.pendingScopeCount(); leaked != 0 {
		t.Fatalf("expected 0 pending scopes after pruning all out-of-order commits, got %d", leaked)
	}
}

func TestBudgetGuardPendingSingleSlotUpgradeAndWindowRollover(t *testing.T) {
	base := time.Date(2026, 12, 8, 23, 59, 59, 0, time.UTC)
	clk := &fakeClock{now: base}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0), BudgetUSDMonthly: f64p(20.0)},
		projUsage: BudgetWindowUsage{USDDaily: 0, USDMonthly: 0},
	}
	guard := NewBudgetGuard(st, clk)
	instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}

	f1 := guard.BeginPendingSpend("tnt_1", "prj_1", "", base, 3.0, 100)
	f2 := guard.BeginPendingSpend("tnt_1", "prj_1", "", base, 4.0, 100)
	f1(false)
	f3 := guard.BeginPendingSpend("tnt_1", "prj_1", "", base, 6.5, 100)

	d, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || d.Allowed || d.Reason != "project_budget_exceeded" {
		t.Fatalf("expected project_budget_exceeded (4.0 + 6.5 >= 10.0), got (%+v, %v)", d, err)
	}

	clk.now = time.Date(2026, 12, 9, 0, 0, 1, 0, time.UTC)
	dNextDay, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || !dNextDay.Allowed {
		t.Fatalf("next UTC day should not count yesterday's pending toward daily cap (daily=0<10, monthly=10.5<20), got (%+v, %v)", dNextDay, err)
	}
	dNextDay.Release()

	st.projLimit = BudgetLimit{BudgetUSDDaily: f64p(10.0), BudgetUSDMonthly: f64p(10.0)}
	clk.now = clk.now.Add(20 * time.Second)
	dMonthCap, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || dMonthCap.Allowed || dMonthCap.Reason != "project_budget_exceeded" {
		t.Fatalf("same UTC month must still count yesterday's pending toward monthly cap (10.5 >= 10.0), got (%+v, %v)", dMonthCap, err)
	}

	clk.now = time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)
	dNextMonth, err := guard.CheckAndAcquire(t.Context(), instCaller)
	if err != nil || !dNextMonth.Allowed {
		t.Fatalf("next UTC month should not count prior month's pending toward monthly cap, got (%+v, %v)", dNextMonth, err)
	}
	dNextMonth.Release()

	f2(true)
	f3(true)
	if leaked := guard.pendingScopeCount(); leaked != 0 {
		t.Fatalf("expected 0 pending scopes after draining upgraded scope, got %d", leaked)
	}
}

func TestBudgetGuardLRUEvictionPreservesHotEntriesPastCapacity(t *testing.T) {
	t.Run("small_capacity_cross_shard_eviction_and_cap_1", func(t *testing.T) {
		base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: base}
		st := &fakeBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0},
		}
		guard := NewBudgetGuard(st, clk)
		guard.proj.maxEntries = 10

		for i := range 50 {
			d, err := guard.CheckAndAcquire(t.Context(), ModelCaller{
				Upstream:   Upstream{TenantID: fmt.Sprintf("tnt_%d", i), ProjectID: fmt.Sprintf("prj_%d", i)},
				InstanceID: "ins_1",
			})
			if err != nil || !d.Allowed {
				t.Fatalf("CheckAndAcquire[%d] = (%+v, %v)", i, d, err)
			}
			d.Release()
			verifyScopeTableIntegrity(t, "proj_cap10", &guard.proj, 10)
		}

		guard1 := NewBudgetGuard(st, newAtomicBenchClock(base))
		guard1.proj.maxEntries = 1
		var wg sync.WaitGroup
		for w := range 16 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 25 {
					d, err := guard1.CheckAndAcquire(t.Context(), ModelCaller{
						Upstream:   Upstream{TenantID: fmt.Sprintf("tnt_%d_%d", worker, i), ProjectID: "prj_1"},
						InstanceID: "ins_1",
					})
					if err != nil || !d.Allowed {
						t.Errorf("cap=1 CheckAndAcquire failed: (%+v, %v)", d, err)
						return
					}
					d.Release()
				}
			}(w)
		}
		wg.Wait()
		verifyScopeTableIntegrity(t, "proj_cap1", &guard1.proj, 1)
	})

	t.Run("expired_entries_evicted_before_live_hot_entries", func(t *testing.T) {
		base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: base}
		st := &fakeBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0},
		}
		guard := NewBudgetGuard(st, clk)
		guard.proj.maxEntries = 4

		shard0Keys := make([]ModelCaller, 0, 5)
		for i := range 5000 {
			tid := fmt.Sprintf("tnt_exp_%d", i)
			pid := "prj_1"
			if guard.proj.shardIndex(budgetScopeKey{tenantID: tid, scopeID: pid}) == 0 {
				shard0Keys = append(shard0Keys, ModelCaller{
					Upstream:   Upstream{TenantID: tid, ProjectID: pid},
					InstanceID: "ins_1",
				})
				if len(shard0Keys) == 5 {
					break
				}
			}
		}
		if len(shard0Keys) < 5 {
			t.Fatalf("failed to find 5 keys in shard 0")
		}

		for i := range 2 {
			d, err := guard.CheckAndAcquire(t.Context(), shard0Keys[i])
			if err != nil || !d.Allowed {
				t.Fatalf("warm old[%d] failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		clk.now = base.Add(10 * time.Second)
		for i := 2; i < 4; i++ {
			d, err := guard.CheckAndAcquire(t.Context(), shard0Keys[i])
			if err != nil || !d.Allowed {
				t.Fatalf("warm live[%d] failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		clk.now = base.Add(16 * time.Second)
		dNew, err := guard.CheckAndAcquire(t.Context(), shard0Keys[4])
		if err != nil || !dNew.Allowed {
			t.Fatalf("insert 5th failed: (%+v, %v)", dNew, err)
		}
		dNew.Release()

		queriesBefore := st.projQueries.Load()
		for i := 2; i < 5; i++ {
			d, err := guard.CheckAndAcquire(t.Context(), shard0Keys[i])
			if err != nil || !d.Allowed {
				t.Fatalf("live[%d] recheck failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		if got := st.projQueries.Load(); got != queriesBefore {
			t.Fatalf("live entries should remain cached after expired eviction; extra queries = %d", got-queriesBefore)
		}
		verifyScopeTableIntegrity(t, "proj_expired", &guard.proj, 4)
	})

	t.Run("20001_active_projects_no_full_cache_wipe", func(t *testing.T) {
		base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: base}
		st := &fakeBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0},
		}
		guard := NewBudgetGuard(st, clk)

		callers := make([]ModelCaller, maxBudgetCacheEntries+1)
		for i := range callers {
			callers[i] = ModelCaller{
				Upstream:   Upstream{TenantID: fmt.Sprintf("tnt_%05d", i), ProjectID: fmt.Sprintf("prj_%05d", i)},
				InstanceID: "ins_1",
			}
		}
		for i := range maxBudgetCacheEntries {
			d, err := guard.CheckAndAcquire(t.Context(), callers[i])
			if err != nil || !d.Allowed {
				t.Fatalf("warm[%d] failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		for i := range 100 {
			d, err := guard.CheckAndAcquire(t.Context(), callers[i])
			if err != nil || !d.Allowed {
				t.Fatalf("touch hot[%d] failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		if got := st.projQueries.Load(); got != maxBudgetCacheEntries {
			t.Fatalf("queries after 20000 warmups + 100 hot hits = %d, want %d", got, maxBudgetCacheEntries)
		}

		dOverflow, err := guard.CheckAndAcquire(t.Context(), callers[maxBudgetCacheEntries])
		if err != nil || !dOverflow.Allowed {
			t.Fatalf("overflow[20000] failed: (%+v, %v)", dOverflow, err)
		}
		dOverflow.Release()

		countAfter := verifyScopeTableIntegrity(t, "proj_20001", &guard.proj, maxBudgetCacheEntries)
		if countAfter != maxBudgetCacheEntries {
			t.Fatalf("cache count after 20001st insert = %d, want %d (must not wipe cache)", countAfter, maxBudgetCacheEntries)
		}

		queriesBeforeHot := st.projQueries.Load()
		for i := range 100 {
			d, err := guard.CheckAndAcquire(t.Context(), callers[i])
			if err != nil || !d.Allowed {
				t.Fatalf("hot[%d] after overflow failed: (%+v, %v)", i, d, err)
			}
			d.Release()
		}
		if extra := st.projQueries.Load() - queriesBeforeHot; extra != 0 {
			t.Fatalf("hot entries must survive 20001st insert without miss, got %d extra DB fetches", extra)
		}
	})

	t.Run("eviction_preserves_uncommitted_pending_spend", func(t *testing.T) {
		base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
		clk := &fakeClock{now: base}
		st := &fakeBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0), BudgetTokensDaily: i64p(10000)},
			projUsage: BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0, TokensDaily: 200},
		}
		guard := NewBudgetGuard(st, clk)
		guard.proj.maxEntries = 1

		target := ModelCaller{Upstream: Upstream{TenantID: "tnt_target", ProjectID: "prj_target"}, InstanceID: "ins_1"}
		targetKey := budgetScopeKey{tenantID: target.TenantID, scopeID: target.ProjectID}
		targetShardIdx := guard.proj.shardIndex(targetKey)

		var evictor ModelCaller
		for i := range 5000 {
			cand := ModelCaller{Upstream: Upstream{TenantID: fmt.Sprintf("tnt_evict_%d", i), ProjectID: "prj_x"}, InstanceID: "ins_1"}
			if guard.proj.shardIndex(budgetScopeKey{tenantID: cand.TenantID, scopeID: cand.ProjectID}) != targetShardIdx {
				evictor = cand
				break
			}
		}
		if evictor.TenantID == "" {
			t.Fatalf("failed to find evictor in a different shard")
		}

		d0, err := guard.CheckAndAcquire(t.Context(), target)
		if err != nil || !d0.Allowed {
			t.Fatalf("initial target CheckAndAcquire = (%+v, %v)", d0, err)
		}
		d0.Release()
		if got := st.projQueries.Load(); got != 1 {
			t.Fatalf("projQueries after initial load = %d, want 1", got)
		}

		finishPending := guard.BeginPendingSpend("tnt_target", "prj_target", "", base, 8.5, 500)

		dEvict, err := guard.CheckAndAcquire(t.Context(), evictor)
		if err != nil || !dEvict.Allowed {
			t.Fatalf("evictor CheckAndAcquire = (%+v, %v)", dEvict, err)
		}
		dEvict.Release()
		if got := st.projQueries.Load(); got != 2 {
			t.Fatalf("projQueries after evictor load = %d, want 2", got)
		}

		targetShard := &guard.proj.shards[targetShardIdx]
		targetShard.mu.Lock()
		_, targetCached := targetShard.cache.entries[targetKey]
		targetPending := targetShard.pending[targetKey]
		targetShard.mu.Unlock()
		if targetCached {
			t.Fatalf("expected target cache entry to be evicted at cap=1")
		}
		if targetPending == nil {
			t.Fatalf("expected target pending scope to survive cache eviction")
		}
		verifyScopeTableIntegrity(t, "proj_evict_cap1", &guard.proj, 1)

		dDeniedUSD, err := guard.CheckAndAcquire(t.Context(), target)
		if err != nil || dDeniedUSD.Allowed || dDeniedUSD.Reason != "project_budget_exceeded" {
			t.Fatalf("evicted target with active uncommitted USD pending spend must deny (2.0 + 8.5 >= 10.0), got (%+v, %v)", dDeniedUSD, err)
		}
		if got := st.projQueries.Load(); got != 3 {
			t.Fatalf("projQueries after evicted target reload = %d, want 3", got)
		}

		dEvict2, err := guard.CheckAndAcquire(t.Context(), evictor)
		if err != nil || !dEvict2.Allowed {
			t.Fatalf("second evictor CheckAndAcquire = (%+v, %v)", dEvict2, err)
		}
		dEvict2.Release()

		st.projLimit = BudgetLimit{BudgetUSDDaily: f64p(100.0), BudgetTokensDaily: i64p(600)}
		queriesBeforeTokens := st.projQueries.Load()
		dDeniedTokens, err := guard.CheckAndAcquire(t.Context(), target)
		if err != nil || dDeniedTokens.Allowed || dDeniedTokens.Reason != "project_budget_exceeded" {
			t.Fatalf("evicted target with active uncommitted token pending spend must deny (200 + 500 >= 600), got (%+v, %v)", dDeniedTokens, err)
		}
		if got := st.projQueries.Load(); got != queriesBeforeTokens+1 {
			t.Fatalf("projQueries after token reload = %d, want %d", got, queriesBeforeTokens+1)
		}

		clk.now = base.Add(time.Second)
		finishPending(true)
		if leaked := guard.pendingScopeCount(); leaked != 0 {
			t.Fatalf("expected 0 pending scopes after commit, got %d", leaked)
		}
		verifyScopeTableIntegrity(t, "proj_evict_post", &guard.proj, 1)
	})
}

func TestBudgetGuardScopeKeyIsolationAndEdgeCases(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: base}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
		vkUsage:   BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
	}
	guard := NewBudgetGuard(st, clk)

	callerA := ModelCaller{Upstream: Upstream{TenantID: "a|b", ProjectID: "c"}, InstanceID: "ins_1"}
	callerB := ModelCaller{Upstream: Upstream{TenantID: "a", ProjectID: "b|c"}, InstanceID: "ins_1"}

	for _, c := range []ModelCaller{callerA, callerB} {
		d, err := guard.CheckAndAcquire(t.Context(), c)
		if err != nil || !d.Allowed {
			t.Fatalf("initial %+v = (%+v, %v)", c, d, err)
		}
		d.Release()
	}
	if got := st.projQueries.Load(); got != 2 {
		t.Fatalf("delimiter-distinct scope keys must not collide; projQueries=%d want 2", got)
	}

	guard.RecordSpend("a|b", "c", "", 9.5, 0)
	dA, err := guard.CheckAndAcquire(t.Context(), callerA)
	if err != nil || dA.Allowed || dA.Reason != "project_budget_exceeded" {
		t.Fatalf("callerA should be denied, got (%+v, %v)", dA, err)
	}
	dB, err := guard.CheckAndAcquire(t.Context(), callerB)
	if err != nil || !dB.Allowed {
		t.Fatalf("callerB must remain isolated from callerA spend, got (%+v, %v)", dB, err)
	}
	dB.Release()

	var nilGuard *BudgetGuard
	dNil, err := nilGuard.CheckAndAcquire(t.Context(), callerA)
	if err != nil || !dNil.Allowed || dNil.Release == nil {
		t.Fatalf("nil guard CheckAndAcquire = (%+v, %v)", dNil, err)
	}
	dNil.Release()
	nilGuard.BeginPendingSpend("a", "b", "c", base, 1, 1)(true)
	nilGuard.RecordSpend("a", "b", "c", 1, 1)
	nilGuard.RecordSpendAt("a", "b", "c", base, 1, 1)

	zeroGuard := &BudgetGuard{store: st}
	dZero, err := zeroGuard.CheckAndAcquire(t.Context(), ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_z", ProjectID: "prj_z"},
		VirtualKeyID:   "mvk_z",
		BudgetUSDDaily: f64p(10.0),
		MaxConcurrency: i32p(1),
	})
	if err != nil || !dZero.Allowed {
		t.Fatalf("zero-value BudgetGuard CheckAndAcquire = (%+v, %v)", dZero, err)
	}
	dZero.Release()
	finZero := zeroGuard.BeginPendingSpend("tnt_z", "prj_z", "mvk_z", time.Time{}, 0.5, 10)
	finZero(false)
	if leaked := zeroGuard.pendingScopeCount(); leaked != 0 {
		t.Fatalf("zero-value guard leaked %d pending scopes", leaked)
	}
}

func TestBudgetGuardCanceledContextAndFetchErrorCleanup(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := newAtomicBenchClock(base)
	started := make(chan struct{}, 2)
	gate := make(chan struct{})
	st := &blockingBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0},
		started:   started,
		gate:      gate,
	}
	guard := NewBudgetGuard(st, clk)
	caller := ModelCaller{Upstream: Upstream{TenantID: "tnt_c", ProjectID: "prj_c"}, InstanceID: "ins_1"}

	ctxA, cancelA := context.WithCancel(t.Context())
	errA := make(chan error, 1)
	go func() {
		_, err := guard.CheckAndAcquire(ctxA, caller)
		errA <- err
	}()
	<-started

	resB := make(chan BudgetDecision, 1)
	errB := make(chan error, 1)
	go func() {
		d, err := guard.CheckAndAcquire(t.Context(), caller)
		if err != nil {
			errB <- err
			return
		}
		resB <- d
	}()

	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller err = %v, want context.Canceled", err)
	}
	close(gate)

	select {
	case err := <-errB:
		t.Fatalf("peer caller failed after first caller canceled: %v", err)
	case d := <-resB:
		if !d.Allowed {
			t.Fatalf("peer caller expected allowed, got %+v", d)
		}
		d.Release()
	}

	if leaked := guard.refreshingTotalCount(); leaked != 0 {
		t.Fatalf("refreshing map leaked %d trackers after shared fetch", leaked)
	}

	failOnceStore := &failOnceBudgetStore{
		err:       errors.New("transient db unavailable"),
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0},
	}
	guardErr := NewBudgetGuard(failOnceStore, clk)
	callerWithConc := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_c", ProjectID: "prj_c"},
		VirtualKeyID:   "mvk_c",
		MaxConcurrency: i32p(2),
	}
	if dFail, err := guardErr.CheckAndAcquire(t.Context(), callerWithConc); err == nil {
		dFail.Release()
		t.Fatalf("expected error on first call from failOnceBudgetStore")
	}
	if got := failOnceStore.projFetches.Load(); got != 1 {
		t.Fatalf("projFetches after failed call = %d, want 1", got)
	}
	if cached := verifyScopeTableIntegrity(t, "fail_once_after_err", &guardErr.proj, maxBudgetCacheEntries); cached != 0 {
		t.Fatalf("failed fetch must not populate cache, got %d entries", cached)
	}
	if leaked := guardErr.refreshingTotalCount(); leaked != 0 {
		t.Fatalf("refreshing map leaked %d trackers after fetch error", leaked)
	}
	if inf := guardErr.inflightTotalCount(); inf != 0 {
		t.Fatalf("failed CheckAndAcquire leaked %d inflight reservations", inf)
	}

	d2, err := guardErr.CheckAndAcquire(t.Context(), callerWithConc)
	if err != nil || !d2.Allowed {
		t.Fatalf("second CheckAndAcquire after transient error = (%+v, %v), want allowed", d2, err)
	}
	d2.Release()
	if got := failOnceStore.projFetches.Load(); got != 2 {
		t.Fatalf("projFetches after recovery call = %d, want 2", got)
	}
	if inf := guardErr.inflightTotalCount(); inf != 0 {
		t.Fatalf("inflight after second call release = %d, want 0", inf)
	}

	d3, err := guardErr.CheckAndAcquire(t.Context(), callerWithConc)
	if err != nil || !d3.Allowed {
		t.Fatalf("third CheckAndAcquire warm cache = (%+v, %v), want allowed", d3, err)
	}
	d3.Release()
	if got := failOnceStore.projFetches.Load(); got != 2 {
		t.Fatalf("third call should hit warm cache; projFetches = %d, want 2", got)
	}
	if inf := guardErr.inflightTotalCount(); inf != 0 {
		t.Fatalf("inflight after third call release = %d, want 0", inf)
	}
}

type failOnceBudgetStore struct {
	err         error
	projLimit   BudgetLimit
	projUsage   BudgetWindowUsage
	vkUsage     BudgetWindowUsage
	projFetches atomic.Int32
}

func (s *failOnceBudgetStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	if s.projFetches.Add(1) == 1 {
		return BudgetLimit{}, BudgetWindowUsage{}, s.err
	}
	return s.projLimit, s.projUsage, nil
}

func (s *failOnceBudgetStore) GetVirtualKeyUsageWindow(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
	return s.vkUsage, nil
}

func TestBudgetGuardRecordSpendAtSameMicrosecondNotDropped(t *testing.T) {
	cutoff := time.Date(2026, 12, 30, 10, 0, 0, 999, time.UTC)
	sameMicroEarlierNs := time.Date(2026, 12, 30, 10, 0, 0, 100, time.UTC)
	priorMicro := time.Date(2026, 12, 30, 9, 59, 59, 999999999, time.UTC)

	t.Run("project_same_microsecond_preserved", func(t *testing.T) {
		clk := &fakeClock{now: cutoff}
		started := make(chan struct{}, 1)
		gate := make(chan struct{})
		st := &blockingBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
			projUsage: BudgetWindowUsage{USDDaily: 6.0, USDMonthly: 6.0},
			started:   started,
			gate:      gate,
		}
		guard := NewBudgetGuard(st, clk)
		instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}

		done := make(chan BudgetDecision, 1)
		go func() {
			d, err := guard.CheckAndAcquire(t.Context(), instCaller)
			if err != nil {
				t.Errorf("CheckAndAcquire: %v", err)
				return
			}
			done <- d
		}()
		<-started
		guard.RecordSpendAt("tnt_1", "prj_1", "", sameMicroEarlierNs, 4.5, 100)
		close(gate)

		d := <-done
		if d.Allowed || d.Reason != "project_budget_exceeded" {
			t.Fatalf("same-microsecond RecordSpendAt must not be dropped (6.0 + 4.5 >= 10.0), got %+v", d)
		}
	})

	t.Run("virtual_key_same_microsecond_preserved", func(t *testing.T) {
		clk := &fakeClock{now: cutoff}
		started := make(chan struct{}, 1)
		gate := make(chan struct{})
		st := &blockingBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			vkUsage:   BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0},
			started:   started,
			gate:      gate,
		}
		guard := NewBudgetGuard(st, clk)
		vkCaller := ModelCaller{
			Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
			VirtualKeyID:   "mvk_1",
			BudgetUSDDaily: f64p(5.0),
		}

		done := make(chan BudgetDecision, 1)
		go func() {
			d, err := guard.CheckAndAcquire(t.Context(), vkCaller)
			if err != nil {
				t.Errorf("CheckAndAcquire vk: %v", err)
				return
			}
			done <- d
		}()
		<-started
		guard.RecordSpendAt("tnt_1", "prj_1", "mvk_1", sameMicroEarlierNs, 3.5, 100)
		close(gate)

		d := <-done
		if d.Allowed || d.Reason != "virtual_key_budget_exceeded" {
			t.Fatalf("same-microsecond VK RecordSpendAt must not be dropped (2.0 + 3.5 >= 5.0), got %+v", d)
		}
	})

	t.Run("prior_microsecond_covered_by_sql_not_double_counted", func(t *testing.T) {
		clk := &fakeClock{now: cutoff}
		started := make(chan struct{}, 1)
		gate := make(chan struct{})
		st := &blockingBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(10.0)},
			projUsage: BudgetWindowUsage{USDDaily: 8.0, USDMonthly: 8.0},
			started:   started,
			gate:      gate,
		}
		guard := NewBudgetGuard(st, clk)
		instCaller := ModelCaller{Upstream: Upstream{TenantID: "tnt_1", ProjectID: "prj_1"}, InstanceID: "ins_1"}

		done := make(chan BudgetDecision, 1)
		go func() {
			d, err := guard.CheckAndAcquire(t.Context(), instCaller)
			if err != nil {
				t.Errorf("CheckAndAcquire prior micro: %v", err)
				return
			}
			done <- d
		}()
		<-started
		guard.RecordSpendAt("tnt_1", "prj_1", "", priorMicro, 3.0, 100)
		close(gate)

		d := <-done
		if !d.Allowed {
			t.Fatalf("prior-microsecond RecordSpendAt already covered by SQL must not double-count (8.0 < 10.0), got %+v", d)
		}
		d.Release()
	})
}

func TestBudgetGuardDormantCommittedScopesReclaimedByUnrelatedShardTraffic(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: base}
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(1000.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
	}
	guard := NewBudgetGuard(st, clk)

	const dormantCount = 25
	shardKeys := make([]ModelCaller, 0, dormantCount+3)
	for i := range 20000 {
		tid := fmt.Sprintf("tnt_dormant_%d", i)
		pid := "prj_1"
		if guard.proj.shardIndex(budgetScopeKey{tenantID: tid, scopeID: pid}) == 0 {
			shardKeys = append(shardKeys, ModelCaller{
				Upstream:   Upstream{TenantID: tid, ProjectID: pid},
				InstanceID: "ins_1",
			})
			if len(shardKeys) == dormantCount+3 {
				break
			}
		}
	}
	if len(shardKeys) < dormantCount+3 {
		t.Fatalf("failed to collect %d keys in shard 0", dormantCount+3)
	}

	dormantCallers := shardKeys[:dormantCount]
	uncommittedCaller := shardKeys[dormantCount]
	futureCaller := shardKeys[dormantCount+1]
	probeCaller := shardKeys[dormantCount+2]

	for i, c := range dormantCallers {
		fin := guard.BeginPendingSpend(c.TenantID, c.ProjectID, "", base.Add(time.Duration(i%5)*time.Microsecond), 1.0, 10)
		fin(true)
	}
	finUncommittedCommitted := guard.BeginPendingSpend(uncommittedCaller.TenantID, uncommittedCaller.ProjectID, "", base, 2.0, 10)
	finUncommittedCommitted(true)
	finUncommittedActive := guard.BeginPendingSpend(uncommittedCaller.TenantID, uncommittedCaller.ProjectID, "", base, 3.0, 10)

	finFuture := guard.BeginPendingSpend(futureCaller.TenantID, futureCaller.ProjectID, "", base.Add(10*time.Second), 4.0, 10)
	finFuture(true)

	if got := guard.pendingScopeCount(); got != dormantCount+2 {
		t.Fatalf("pending scopes before clock advance = %d, want %d", got, dormantCount+2)
	}
	verifyScopeTableIntegrity(t, "dormant_before", &guard.proj, maxBudgetCacheEntries)

	clk.now = base.Add(time.Second)
	for range 6 {
		d, err := guard.CheckAndAcquire(t.Context(), probeCaller)
		if err != nil || !d.Allowed {
			t.Fatalf("probe CheckAndAcquire failed: (%+v, %v)", d, err)
		}
		d.Release()
	}

	sh := &guard.proj.shards[0]
	sh.mu.Lock()
	for _, c := range dormantCallers {
		k := budgetScopeKey{tenantID: c.TenantID, scopeID: c.ProjectID}
		if _, exists := sh.pending[k]; exists {
			sh.mu.Unlock()
			t.Fatalf("dormant committed scope %+v was not reclaimed", k)
		}
	}
	uncommittedScope := sh.pending[budgetScopeKey{tenantID: uncommittedCaller.TenantID, scopeID: uncommittedCaller.ProjectID}]
	futureScope := sh.pending[budgetScopeKey{tenantID: futureCaller.TenantID, scopeID: futureCaller.ProjectID}]
	uncommittedHasActive := uncommittedScope != nil && (uncommittedScope.hasSingle || len(uncommittedScope.uncommitted) > 0)
	uncommittedCommittedLen := 0
	if uncommittedScope != nil {
		uncommittedCommittedLen = len(uncommittedScope.committed)
	}
	futureCommittedLen := 0
	if futureScope != nil {
		futureCommittedLen = len(futureScope.committed)
	}
	sh.mu.Unlock()

	if !uncommittedHasActive || uncommittedCommittedLen != 0 {
		t.Fatalf("uncommitted scope must keep active uncommitted spend while pruning covered committed spend (hasActive=%v committedLen=%d)", uncommittedHasActive, uncommittedCommittedLen)
	}
	if futureCommittedLen != 1 {
		t.Fatalf("uncovered future committed scope must be preserved, got committedLen=%d", futureCommittedLen)
	}
	verifyScopeTableIntegrity(t, "dormant_mid", &guard.proj, maxBudgetCacheEntries)

	clk.now = base.Add(11 * time.Second)
	dProbe, err := guard.CheckAndAcquire(t.Context(), probeCaller)
	if err != nil || !dProbe.Allowed {
		t.Fatalf("second probe CheckAndAcquire failed: (%+v, %v)", dProbe, err)
	}
	dProbe.Release()

	if got := guard.pendingScopeCount(); got != 1 {
		t.Fatalf("expected only active uncommitted scope remaining after future commit expires, got %d", got)
	}

	finUncommittedActive(true)
	if got := guard.pendingScopeCount(); got != 0 {
		t.Fatalf("expected 0 pending scopes after finishing last uncommitted spend, got %d", got)
	}
	verifyScopeTableIntegrity(t, "dormant_after", &guard.proj, maxBudgetCacheEntries)
}

type cancelOnFetchBudgetStore struct {
	projLimit BudgetLimit
	projUsage BudgetWindowUsage
	vkUsage   BudgetWindowUsage
	onFetch   func()
}

func (s *cancelOnFetchBudgetStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	if s.onFetch != nil {
		s.onFetch()
	}
	return s.projLimit, s.projUsage, nil
}

func (s *cancelOnFetchBudgetStore) GetVirtualKeyUsageWindow(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
	if s.onFetch != nil {
		s.onFetch()
	}
	return s.vkUsage, nil
}

func TestBudgetGuardCanceledContextNeverAcquiresConcurrency(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	t.Run("pre_canceled_on_warm_cache_hit", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := &fakeBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0},
			vkUsage:   BudgetWindowUsage{USDDaily: 0.5},
		}
		guard := NewBudgetGuard(st, clk)
		mc := ModelCaller{
			Upstream:       Upstream{TenantID: "tnt_1", ProjectID: "prj_1"},
			VirtualKeyID:   "mvk_1",
			BudgetUSDDaily: f64p(50.0),
			MaxConcurrency: i32p(1),
		}

		dWarm, err := guard.CheckAndAcquire(t.Context(), mc)
		if err != nil || !dWarm.Allowed {
			t.Fatalf("warmup failed: (%+v, %v)", dWarm, err)
		}
		dWarm.Release()

		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		dCancel, err := guard.CheckAndAcquire(cctx, mc)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled warm hit err = %v, want context.Canceled", err)
		}
		if dCancel.Release == nil {
			t.Fatalf("expected non-nil noop Release on canceled error")
		}
		dCancel.Release()
		if inf := guard.inflightTotalCount(); inf != 0 {
			t.Fatalf("pre-canceled warm hit acquired %d inflight slots", inf)
		}

		dLive, err := guard.CheckAndAcquire(t.Context(), mc)
		if err != nil || !dLive.Allowed {
			t.Fatalf("subsequent live call must succeed, got (%+v, %v)", dLive, err)
		}
		dLive.Release()
	})

	t.Run("pre_canceled_with_max_concurrency_only", func(t *testing.T) {
		clk := &fakeClock{now: base}
		guard := NewBudgetGuard(nil, clk)
		mc := ModelCaller{
			VirtualKeyID:   "mvk_conc_only",
			MaxConcurrency: i32p(1),
		}

		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		dCancel, err := guard.CheckAndAcquire(cctx, mc)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled max-concurrency-only err = %v, want context.Canceled", err)
		}
		if dCancel.Release == nil {
			t.Fatalf("expected non-nil noop Release on canceled error")
		}
		dCancel.Release()
		if inf := guard.inflightTotalCount(); inf != 0 {
			t.Fatalf("pre-canceled max-concurrency-only acquired %d inflight slots", inf)
		}

		dLive, err := guard.CheckAndAcquire(t.Context(), mc)
		if err != nil || !dLive.Allowed {
			t.Fatalf("subsequent live concurrency-only call must succeed, got (%+v, %v)", dLive, err)
		}
		dLive.Release()
	})

	t.Run("simultaneous_singleflight_completion_and_cancel", func(t *testing.T) {
		clk := newAtomicBenchClock(base)
		var cancelFn atomic.Value
		st := &cancelOnFetchBudgetStore{
			projLimit: BudgetLimit{BudgetUSDDaily: f64p(100.0)},
			projUsage: BudgetWindowUsage{USDDaily: 1.0},
			vkUsage:   BudgetWindowUsage{USDDaily: 0.5},
			onFetch: func() {
				if fn, ok := cancelFn.Load().(context.CancelFunc); ok && fn != nil {
					fn()
				}
			},
		}
		guard := NewBudgetGuard(st, clk)

		for i := range 100 {
			ctx, cancel := context.WithCancel(t.Context())
			cancelFn.Store(cancel)
			mc := ModelCaller{
				Upstream:       Upstream{TenantID: fmt.Sprintf("tnt_race_%d", i), ProjectID: "prj_1"},
				VirtualKeyID:   fmt.Sprintf("mvk_race_%d", i),
				BudgetUSDDaily: f64p(50.0),
				MaxConcurrency: i32p(1),
			}
			d, err := guard.CheckAndAcquire(ctx, mc)
			if !errors.Is(err, context.Canceled) {
				if d.Release != nil {
					d.Release()
				}
				t.Fatalf("iter %d: simultaneous fetch completion + cancel = (%+v, %v), want context.Canceled", i, d, err)
			}
			if inf := guard.inflightTotalCount(); inf != 0 {
				t.Fatalf("iter %d: leaked %d inflight slots after simultaneous cancel", i, inf)
			}
		}
		if ref := guard.refreshingTotalCount(); ref != 0 {
			t.Fatalf("leaked %d refreshing trackers after simultaneous cancels", ref)
		}
	})
}

func TestBudgetGuardConcurrentMultiTenantStress(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := newAtomicBenchClock(base)
	st := &fakeBudgetStore{
		projLimit: BudgetLimit{BudgetUSDDaily: f64p(1_000_000.0), BudgetUSDMonthly: f64p(10_000_000.0)},
		projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0},
		vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5},
	}
	guard := NewBudgetGuard(st, clk)
	guard.proj.maxEntries = 32
	guard.vk.maxEntries = 32
	guard.cacheTTL = 2 * time.Millisecond

	const (
		workers = 24
		iters   = 150
	)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range iters {
				tid := fmt.Sprintf("tnt_%02d", (worker+i)%16)
				pid := fmt.Sprintf("prj_%02d", i%4)
				vkid := fmt.Sprintf("mvk_%02d_%02d", (worker+i)%16, i%3)
				mc := ModelCaller{
					Upstream:       Upstream{TenantID: tid, ProjectID: pid},
					VirtualKeyID:   vkid,
					BudgetUSDDaily: f64p(1_000_000.0),
					MaxConcurrency: i32p(8),
				}
				d, err := guard.CheckAndAcquire(t.Context(), mc)
				if err != nil {
					t.Errorf("CheckAndAcquire error: %v", err)
					return
				}
				now := clk.Now()
				occurredAt := now.Add(time.Duration((i%5)-2) * time.Microsecond)
				fin := guard.BeginPendingSpend(tid, pid, vkid, occurredAt, 0.01, 10)
				if i%7 == 0 {
					clk.Set(now.Add(time.Millisecond))
				}
				if i%5 == 0 {
					guard.RecordSpendAt(tid, pid, vkid, occurredAt, 0.005, 5)
				}
				fin(i%4 != 0)
				fin(true)
				d.Release()
				d.Release()
			}
		}(w)
	}
	wg.Wait()

	if inf := guard.inflightTotalCount(); inf != 0 {
		t.Fatalf("inflight leaked %d active reservations", inf)
	}
	if ref := guard.refreshingTotalCount(); ref != 0 {
		t.Fatalf("refreshing leaked %d trackers", ref)
	}
	verifyScopeTableIntegrity(t, "stress_proj", &guard.proj, 32)
	verifyScopeTableIntegrity(t, "stress_vk", &guard.vk, 32)

	clk.Set(clk.Now().Add(time.Hour))
	for tIdx := range 16 {
		tid := fmt.Sprintf("tnt_%02d", tIdx)
		for pIdx := range 4 {
			pid := fmt.Sprintf("prj_%02d", pIdx)
			for vIdx := range 3 {
				vkid := fmt.Sprintf("mvk_%02d_%02d", tIdx, vIdx)
				d, err := guard.CheckAndAcquire(t.Context(), ModelCaller{
					Upstream:       Upstream{TenantID: tid, ProjectID: pid},
					VirtualKeyID:   vkid,
					BudgetUSDDaily: f64p(1_000_000.0),
				})
				if err != nil || !d.Allowed {
					t.Fatalf("drain CheckAndAcquire failed: (%+v, %v)", d, err)
				}
				d.Release()
			}
		}
	}
	if leaked := guard.pendingScopeCount(); leaked != 0 {
		t.Fatalf("expected 0 pending scopes after advancing clock past all commits and refreshing, got %d", leaked)
	}
	verifyScopeTableIntegrity(t, "stress_proj_post", &guard.proj, 32)
	verifyScopeTableIntegrity(t, "stress_vk_post", &guard.vk, 32)
}
