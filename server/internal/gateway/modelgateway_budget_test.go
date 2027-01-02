package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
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

func assertShardCommittedHeapInvariantsLocked(t *testing.T, name string, shardIdx int, sh *budgetScopeShard) {
	t.Helper()
	committedScopesInMap := 0
	for k, sc := range sh.pending {
		if sc.key != k {
			t.Errorf("%s shard %d pending scope key mismatch: got %+v want %+v", name, shardIdx, sc.key, k)
			return
		}
		if sc.hasSingle && (sc.singleEntry.usd < 0 || sc.singleEntry.tokens < 0) {
			t.Errorf("%s shard %d negative single uncommitted entry: %+v", name, shardIdx, sc.singleEntry)
			return
		}
		for _, u := range sc.uncommitted {
			if u.usd < 0 || u.tokens < 0 {
				t.Errorf("%s shard %d negative map uncommitted entry: %+v", name, shardIdx, u)
				return
			}
		}
		for ci := range sc.committed {
			if sc.committed[ci].usd < 0 || sc.committed[ci].tokens < 0 {
				t.Errorf("%s shard %d negative committed entry at %d: %+v", name, shardIdx, ci, sc.committed[ci])
				return
			}
			if ci > 0 {
				parent := (ci - 1) / 2
				if sc.committed[parent].occurredAtMicros > sc.committed[ci].occurredAtMicros {
					t.Errorf("%s shard %d inner committed min-heap violated at %d", name, shardIdx, ci)
					return
				}
			}
		}
		if len(sc.committed) > 0 {
			committedScopesInMap++
			if sc.committedHeapIdx < 0 || sc.committedHeapIdx >= len(sh.committedHeap) || sh.committedHeap[sc.committedHeapIdx] != sc {
				t.Errorf("%s shard %d scope with committed entries not linked in committedHeap", name, shardIdx)
				return
			}
		} else if sc.committedHeapIdx != -1 {
			t.Errorf("%s shard %d scope without committed entries still has committedHeapIdx=%d", name, shardIdx, sc.committedHeapIdx)
			return
		}
	}
	if len(sh.committedHeap) != committedScopesInMap {
		t.Errorf("%s shard %d committedHeap len=%d != committedScopesInMap=%d", name, shardIdx, len(sh.committedHeap), committedScopesInMap)
		return
	}
	for hi, sc := range sh.committedHeap {
		if sc == nil || sc.committedHeapIdx != hi || len(sc.committed) == 0 {
			t.Errorf("%s shard %d invalid committedHeap entry at %d", name, shardIdx, hi)
			return
		}
		if sh.pending[sc.key] != sc {
			t.Errorf("%s shard %d committedHeap entry %+v missing from pending map", name, shardIdx, sc.key)
			return
		}
		if hi > 0 {
			parent := (hi - 1) / 2
			if sh.committedHeap[parent].committed[0].occurredAtMicros > sc.committed[0].occurredAtMicros {
				t.Errorf("%s shard %d outer committedHeap min-heap violated at %d", name, shardIdx, hi)
				return
			}
		}
	}
}

func assertCommittedHeapInvariants(t *testing.T, name string, tbl *budgetScopeTable) {
	t.Helper()
	for i := range budgetGuardShards {
		sh := &tbl.shards[i]
		sh.mu.Lock()
		assertShardCommittedHeapInvariantsLocked(t, name, i, sh)
		sh.mu.Unlock()
	}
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
		assertShardCommittedHeapInvariantsLocked(t, name, i, sh)
		sumEntries += mapLen
		sh.mu.Unlock()
	}
	if t.Failed() {
		t.FailNow()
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
		deadline := time.Now().Add(500 * time.Millisecond)
		for guard.refreshingTotalCount() != 0 && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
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

type oracleSQLEvent struct {
	tenantID         string
	projectID        string
	virtualKeyID     string
	occurredAtMicros int64
	usd              float64
	tokens           int64
}

type oraclePending struct {
	tenantID         string
	projectID        string
	virtualKeyID     string
	occurredAtMicros int64
	dayKey           int64
	monthKey         int64
	usd              float64
	tokens           int64
}

type oracleScopeSum struct {
	count  int
	usd    float64
	tokens int64
}

type referenceBudgetOracle struct {
	mu          sync.Mutex
	projLimits  map[budgetScopeKey]BudgetLimit
	sqlEvents   []oracleSQLEvent
	nextID      uint64
	uncommitted map[uint64]oraclePending
	committed   []oraclePending
	inflight    map[string]int32
}

func newReferenceBudgetOracle(projLimits map[budgetScopeKey]BudgetLimit) *referenceBudgetOracle {
	return &referenceBudgetOracle{
		projLimits:  projLimits,
		uncommitted: map[uint64]oraclePending{},
		inflight:    map[string]int32{},
	}
}

func (o *referenceBudgetOracle) GetProjectBudgetAndUsage(_ context.Context, tenantID, projectID string, dayStart, monthStart, asOf time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	lim := o.projLimits[budgetScopeKey{tenantID: tenantID, scopeID: projectID}]
	usage := o.querySQLLocked(tenantID, projectID, false, dayStart.UTC().UnixMicro(), monthStart.UTC().UnixMicro(), asOf.UTC().UnixMicro())
	return lim, usage, nil
}

func (o *referenceBudgetOracle) GetVirtualKeyUsageWindow(_ context.Context, tenantID, virtualKeyID string, dayStart, monthStart, asOf time.Time) (BudgetWindowUsage, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.querySQLLocked(tenantID, virtualKeyID, true, dayStart.UTC().UnixMicro(), monthStart.UTC().UnixMicro(), asOf.UTC().UnixMicro()), nil
}

func (o *referenceBudgetOracle) querySQLLocked(tenantID, scopeID string, isVK bool, dayStartMicros, monthStartMicros, cutoffMicros int64) BudgetWindowUsage {
	var u BudgetWindowUsage
	for _, ev := range o.sqlEvents {
		if ev.tenantID != tenantID {
			continue
		}
		if isVK {
			if ev.virtualKeyID != scopeID {
				continue
			}
		} else if ev.projectID != scopeID {
			continue
		}
		if ev.occurredAtMicros < monthStartMicros || ev.occurredAtMicros >= cutoffMicros {
			continue
		}
		u.USDMonthly += ev.usd
		if ev.occurredAtMicros >= dayStartMicros {
			u.USDDaily += ev.usd
			u.TokensDaily += ev.tokens
		}
	}
	return u
}

func (o *referenceBudgetOracle) effectiveUsageLocked(tenantID, scopeID string, isVK bool, now time.Time) BudgetWindowUsage {
	dayStart, monthStart := utcBudgetWindowStarts(now)
	dayKey, monthKey := utcBudgetWindowKeys(now)
	cutoffMicros := now.UTC().UnixMicro()
	u := o.querySQLLocked(tenantID, scopeID, isVK, dayStart.UnixMicro(), monthStart.UnixMicro(), cutoffMicros)
	addPending := func(p oraclePending) {
		if p.tenantID != tenantID {
			return
		}
		if isVK {
			if p.virtualKeyID != scopeID {
				return
			}
		} else if p.projectID != scopeID {
			return
		}
		if p.dayKey == dayKey {
			u.USDDaily += p.usd
			u.TokensDaily += p.tokens
		}
		if p.monthKey == monthKey {
			u.USDMonthly += p.usd
		}
	}
	for _, p := range o.uncommitted {
		addPending(p)
	}
	for _, p := range o.committed {
		if !sqlSnapshotCoversMicros(p.occurredAtMicros, cutoffMicros) {
			addPending(p)
		}
	}
	return u
}

func (o *referenceBudgetOracle) checkAndAcquire(mc ModelCaller, now time.Time) BudgetDecision {
	o.mu.Lock()
	defer o.mu.Unlock()
	var thresholdWarning bool
	var thresholdScope string

	vkLimit := BudgetLimit{
		BudgetUSDDaily:    mc.BudgetUSDDaily,
		BudgetUSDMonthly:  mc.BudgetUSDMonthly,
		BudgetTokensDaily: mc.BudgetTokensDaily,
	}
	if mc.VirtualKeyID != "" && vkLimit.hasSpendLimit() {
		usage := o.effectiveUsageLocked(mc.TenantID, mc.VirtualKeyID, true, now)
		if budgetExceeded(vkLimit, usage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "virtual_key_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "model API key budget exceeded",
				Release:    noopRelease,
			}
		}
		if budgetNearThreshold(vkLimit, usage) {
			thresholdWarning = true
			thresholdScope = "virtual_key"
		}
	}

	if mc.TenantID != "" && mc.ProjectID != "" {
		projLimit := o.projLimits[budgetScopeKey{tenantID: mc.TenantID, scopeID: mc.ProjectID}]
		projUsage := o.effectiveUsageLocked(mc.TenantID, mc.ProjectID, false, now)
		if projLimit.hasSpendLimit() && budgetExceeded(projLimit, projUsage) {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "project_budget_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeQuotaExceeded,
				Message:    "project LLM budget exceeded",
				Release:    noopRelease,
			}
		}
		if !thresholdWarning && projLimit.hasSpendLimit() && budgetNearThreshold(projLimit, projUsage) {
			thresholdWarning = true
			thresholdScope = "project"
		}
	}

	release := noopRelease
	if mc.VirtualKeyID != "" && mc.MaxConcurrency != nil && *mc.MaxConcurrency > 0 {
		limit := *mc.MaxConcurrency
		cur := o.inflight[mc.VirtualKeyID]
		if cur >= limit {
			return BudgetDecision{
				Allowed:    false,
				Reason:     "concurrency_exceeded",
				HTTPStatus: 429,
				ErrCode:    errs.CodeRateLimited,
				Message:    "model API key max concurrency exceeded",
				Release:    noopRelease,
			}
		}
		o.inflight[mc.VirtualKeyID] = cur + 1
		released := false
		vkID := mc.VirtualKeyID
		release = func() {
			o.mu.Lock()
			defer o.mu.Unlock()
			if released {
				return
			}
			released = true
			if n := o.inflight[vkID]; n <= 1 {
				delete(o.inflight, vkID)
			} else {
				o.inflight[vkID] = n - 1
			}
		}
	}

	return BudgetDecision{
		Allowed:          true,
		ThresholdWarning: thresholdWarning,
		ThresholdScope:   thresholdScope,
		Release:          release,
	}
}

func (o *referenceBudgetOracle) beginPending(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.nextID++
	id := o.nextID
	dayKey, monthKey := utcBudgetWindowKeys(occurredAt)
	o.uncommitted[id] = oraclePending{
		tenantID:         tenantID,
		projectID:        projectID,
		virtualKeyID:     virtualKeyID,
		occurredAtMicros: occurredAt.UTC().UnixMicro(),
		dayKey:           dayKey,
		monthKey:         monthKey,
		usd:              usd,
		tokens:           tokens,
	}
	return id
}

func (o *referenceBudgetOracle) finishPending(id uint64, committed bool, doneAt time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	p, ok := o.uncommitted[id]
	if !ok {
		return
	}
	delete(o.uncommitted, id)
	if !committed {
		return
	}
	o.sqlEvents = append(o.sqlEvents, oracleSQLEvent{
		tenantID:         p.tenantID,
		projectID:        p.projectID,
		virtualKeyID:     p.virtualKeyID,
		occurredAtMicros: p.occurredAtMicros,
		usd:              p.usd,
		tokens:           p.tokens,
	})
	if !sqlSnapshotCoversMicros(p.occurredAtMicros, doneAt.UTC().UnixMicro()) {
		o.committed = append(o.committed, p)
	}
}

func (o *referenceBudgetOracle) recordCommittedSQL(tenantID, projectID, virtualKeyID string, occurredAt time.Time, usd float64, tokens int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sqlEvents = append(o.sqlEvents, oracleSQLEvent{
		tenantID:         tenantID,
		projectID:        projectID,
		virtualKeyID:     virtualKeyID,
		occurredAtMicros: occurredAt.UTC().UnixMicro(),
		usd:              usd,
		tokens:           tokens,
	})
}

func (o *referenceBudgetOracle) pendingScopeSums(isVK bool, nowMicros int64) (uncommitted, uncoveredCommitted map[budgetScopeKey]oracleScopeSum) {
	o.mu.Lock()
	defer o.mu.Unlock()
	uncommitted = map[budgetScopeKey]oracleScopeSum{}
	uncoveredCommitted = map[budgetScopeKey]oracleScopeSum{}
	scopeKey := func(p oraclePending) (budgetScopeKey, bool) {
		if p.tenantID == "" {
			return budgetScopeKey{}, false
		}
		if isVK {
			if p.virtualKeyID == "" {
				return budgetScopeKey{}, false
			}
			return budgetScopeKey{tenantID: p.tenantID, scopeID: p.virtualKeyID}, true
		}
		if p.projectID == "" {
			return budgetScopeKey{}, false
		}
		return budgetScopeKey{tenantID: p.tenantID, scopeID: p.projectID}, true
	}
	for _, p := range o.uncommitted {
		if k, ok := scopeKey(p); ok {
			s := uncommitted[k]
			s.count++
			s.usd += p.usd
			s.tokens += p.tokens
			uncommitted[k] = s
		}
	}
	for _, p := range o.committed {
		if sqlSnapshotCoversMicros(p.occurredAtMicros, nowMicros) {
			continue
		}
		if k, ok := scopeKey(p); ok {
			s := uncoveredCommitted[k]
			s.count++
			s.usd += p.usd
			s.tokens += p.tokens
			uncoveredCommitted[k] = s
		}
	}
	return uncommitted, uncoveredCommitted
}

func tablePendingScopeSums(tbl *budgetScopeTable, nowMicros int64) (uncommitted, uncoveredCommitted map[budgetScopeKey]oracleScopeSum, totalCommittedCount int, totalCommittedUSD float64, totalCommittedTokens int64) {
	uncommitted = map[budgetScopeKey]oracleScopeSum{}
	uncoveredCommitted = map[budgetScopeKey]oracleScopeSum{}
	for i := range budgetGuardShards {
		sh := &tbl.shards[i]
		sh.mu.Lock()
		for k, sc := range sh.pending {
			var us oracleScopeSum
			if sc.hasSingle {
				us.count++
				us.usd += sc.singleEntry.usd
				us.tokens += sc.singleEntry.tokens
			}
			for _, e := range sc.uncommitted {
				us.count++
				us.usd += e.usd
				us.tokens += e.tokens
			}
			if us.count > 0 {
				uncommitted[k] = us
			}
			var cs oracleScopeSum
			for _, e := range sc.committed {
				totalCommittedCount++
				totalCommittedUSD += e.usd
				totalCommittedTokens += e.tokens
				if !sqlSnapshotCoversMicros(e.occurredAtMicros, nowMicros) {
					cs.count++
					cs.usd += e.usd
					cs.tokens += e.tokens
				}
			}
			if cs.count > 0 {
				uncoveredCommitted[k] = cs
			}
		}
		sh.mu.Unlock()
	}
	return uncommitted, uncoveredCommitted, totalCommittedCount, totalCommittedUSD, totalCommittedTokens
}

func assertScopeSumMapsEqual(t *testing.T, label string, got, want map[budgetScopeKey]oracleScopeSum) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s scope count mismatch: got %d (%+v), want %d (%+v)", label, len(got), got, len(want), want)
	}
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			t.Fatalf("%s missing scope %+v (want %+v)", label, k, w)
		}
		if g.count != w.count || math.Abs(g.usd-w.usd) > 1e-9 || g.tokens != w.tokens {
			t.Fatalf("%s scope %+v mismatch: got %+v, want %+v", label, k, g, w)
		}
	}
}

func invalidateScopeCacheEntry(tbl *budgetScopeTable, key budgetScopeKey) {
	sh := &tbl.shards[tbl.shardIndex(key)]
	sh.mu.Lock()
	if e := sh.cache.entries[key]; e != nil {
		sh.cache.unlink(e)
		delete(sh.cache.entries, key)
		tbl.total.Add(-1)
	}
	sh.mu.Unlock()
}

func totalCommittedHeapEntries(tbl *budgetScopeTable) int {
	total := 0
	for i := range budgetGuardShards {
		sh := &tbl.shards[i]
		sh.mu.Lock()
		total += len(sh.committedHeap)
		sh.mu.Unlock()
	}
	return total
}

func drainDormantCommittedShards(t *testing.T, guard *BudgetGuard) {
	t.Helper()
	probeKeys := make([]ModelCaller, 0, budgetGuardShards)
	found := make([]bool, budgetGuardShards)
	remaining := budgetGuardShards
	for i := range 50000 {
		if remaining == 0 {
			break
		}
		tid := fmt.Sprintf("tnt_drain_%d", i)
		pid := "prj_drain"
		idx := guard.proj.shardIndex(budgetScopeKey{tenantID: tid, scopeID: pid})
		if !found[idx] {
			found[idx] = true
			remaining--
			probeKeys = append(probeKeys, ModelCaller{
				Upstream:       Upstream{TenantID: tid, ProjectID: pid},
				VirtualKeyID:   fmt.Sprintf("mvk_drain_%d", i),
				BudgetUSDDaily: f64p(1_000_000.0),
			})
		}
	}
	vkFound := make([]bool, budgetGuardShards)
	vkRemaining := budgetGuardShards
	for i := range 50000 {
		if vkRemaining == 0 {
			break
		}
		tid := fmt.Sprintf("tnt_vkdrain_%d", i)
		vkid := fmt.Sprintf("mvk_vkdrain_%d", i)
		idx := guard.vk.shardIndex(budgetScopeKey{tenantID: tid, scopeID: vkid})
		if !vkFound[idx] {
			vkFound[idx] = true
			vkRemaining--
			probeKeys = append(probeKeys, ModelCaller{
				Upstream:       Upstream{TenantID: tid, ProjectID: ""},
				VirtualKeyID:   vkid,
				BudgetUSDDaily: f64p(1_000_000.0),
			})
		}
	}
	for round := range 32 {
		if guard.pendingScopeCount() == 0 && totalCommittedHeapEntries(&guard.proj) == 0 && totalCommittedHeapEntries(&guard.vk) == 0 {
			return
		}
		for _, mc := range probeKeys {
			d, err := guard.CheckAndAcquire(t.Context(), mc)
			if err != nil {
				t.Fatalf("drain round %d CheckAndAcquire(%+v): %v", round, mc, err)
			}
			d.Release()
		}
	}
}

func TestBudgetGuardDifferentialOracle(t *testing.T) {
	caps := []int{1, 4, 16, 64, maxBudgetCacheEntries}
	for _, includeFailedPersist := range []bool{false, true} {
		modeName := "exact_parity"
		opsPerCap := 2500
		if includeFailedPersist {
			modeName = "with_finish_false_fail_closed"
			opsPerCap = 800
		}
		for _, capVal := range caps {
			t.Run(fmt.Sprintf("%s/cap=%d", modeName, capVal), func(t *testing.T) {
				rng := rand.New(rand.NewPCG(uint64(0xB0D6E700+capVal), uint64(opsPerCap+1))) //nolint:gosec // deterministic PRNG for differential proof
				base := time.Date(2026, 12, 30, 23, 58, 0, 0, time.UTC)
				clk := &fakeClock{now: base}

				tenants := []string{"tnt_a", "tnt_b", "tnt_c"}
				projects := []string{"prj_1", "prj_2", "prj_3"}
				vks := []string{"", "mvk_1", "mvk_2", "mvk_3"}

				projLimits := map[budgetScopeKey]BudgetLimit{}
				for ti, tid := range tenants {
					for pi, pid := range projects {
						daily := float64(10 + ((ti+pi)%3)*5)
						monthly := daily * 2.5
						tokDaily := int64(400 + ((ti+pi)%3)*200)
						projLimits[budgetScopeKey{tenantID: tid, scopeID: pid}] = BudgetLimit{
							BudgetUSDDaily:    f64p(daily),
							BudgetUSDMonthly:  f64p(monthly),
							BudgetTokensDaily: i64p(tokDaily),
						}
					}
				}

				oracle := newReferenceBudgetOracle(projLimits)
				guard := NewBudgetGuard(oracle, clk)
				guard.proj.maxEntries = capVal
				guard.vk.maxEntries = capVal

				type activePending struct {
					oracleID         uint64
					sutFinish        func(bool)
					occurredAtMicros int64
				}
				type activeLease struct {
					sutRelease    func()
					oracleRelease func()
				}
				var pendingList []activePending
				var leases []activeLease
				maxOccurredAt := base

				makeCaller := func() ModelCaller {
					tid := tenants[rng.IntN(len(tenants))]
					pid := projects[rng.IntN(len(projects))]
					vk := vks[rng.IntN(len(vks))]
					mc := ModelCaller{
						Upstream:   Upstream{TenantID: tid, ProjectID: pid},
						InstanceID: "ins_1",
					}
					if vk != "" {
						mc.VirtualKeyID = tid + "_" + vk
						mc.BudgetUSDDaily = f64p(10.0)
						mc.BudgetUSDMonthly = f64p(25.0)
						mc.BudgetTokensDaily = i64p(500)
						mc.MaxConcurrency = i32p(3)
					}
					return mc
				}

				usdIncrements := []float64{0.25, 0.5, 0.75, 1.25, 2.0}
				tokenIncrements := []int64{10, 25, 50, 100}
				jitterOffsets := []time.Duration{
					-5 * time.Microsecond,
					-500 * time.Nanosecond,
					0,
					500 * time.Nanosecond,
					time.Microsecond,
					2 * time.Second,
					10 * time.Second,
				}
				clockSteps := []time.Duration{
					0,
					400 * time.Nanosecond,
					time.Microsecond,
					500 * time.Microsecond,
					2 * time.Second,
					16 * time.Second,
					3 * time.Minute,
					24 * time.Hour,
				}

				for step := range opsPerCap {
					op := rng.IntN(100)
					switch {
					case op < 35:
						mc := makeCaller()
						now := clk.now
						sutDec, err := guard.CheckAndAcquire(t.Context(), mc)
						if err != nil {
							t.Fatalf("step %d: CheckAndAcquire unexpected error: %v", step, err)
						}
						oraDec := oracle.checkAndAcquire(mc, now)
						if !includeFailedPersist {
							if sutDec.Allowed != oraDec.Allowed ||
								sutDec.Reason != oraDec.Reason ||
								sutDec.HTTPStatus != oraDec.HTTPStatus ||
								sutDec.ErrCode != oraDec.ErrCode ||
								sutDec.ThresholdWarning != oraDec.ThresholdWarning ||
								sutDec.ThresholdScope != oraDec.ThresholdScope {
								t.Fatalf("step %d (cap=%d): decision mismatch for %+v at %v:\n  SUT   = %+v\n  ORACLE= %+v",
									step, capVal, mc, now, sutDec, oraDec)
							}
							if sutDec.Allowed {
								if rng.IntN(2) == 0 && len(leases) < 16 {
									leases = append(leases, activeLease{sutRelease: sutDec.Release, oracleRelease: oraDec.Release})
								} else {
									sutDec.Release()
									oraDec.Release()
								}
							}
						} else {
							if !oraDec.Allowed && sutDec.Allowed {
								t.Fatalf("step %d (cap=%d): fail-closed violation: oracle denied (%+v) while SUT allowed (%+v)",
									step, capVal, oraDec, sutDec)
							}
							if sutDec.Allowed {
								sutDec.Release()
							}
							if oraDec.Allowed {
								oraDec.Release()
							}
						}

					case op < 60:
						mc := makeCaller()
						occurredAt := clk.now.Add(jitterOffsets[rng.IntN(len(jitterOffsets))])
						if occurredAt.After(maxOccurredAt) {
							maxOccurredAt = occurredAt
						}
						usd := usdIncrements[rng.IntN(len(usdIncrements))]
						tok := tokenIncrements[rng.IntN(len(tokenIncrements))]
						oid := oracle.beginPending(mc.TenantID, mc.ProjectID, mc.VirtualKeyID, occurredAt, usd, tok)
						sfin := guard.BeginPendingSpend(mc.TenantID, mc.ProjectID, mc.VirtualKeyID, occurredAt, usd, tok)
						pendingList = append(pendingList, activePending{
							oracleID:         oid,
							sutFinish:        sfin,
							occurredAtMicros: occurredAt.UTC().UnixMicro(),
						})

					case op < 80:
						if len(pendingList) == 0 {
							continue
						}
						idx := rng.IntN(len(pendingList))
						item := pendingList[idx]
						pendingList[idx] = pendingList[len(pendingList)-1]
						pendingList = pendingList[:len(pendingList)-1]
						committed := true
						if includeFailedPersist && rng.IntN(3) == 0 {
							committed = false
						}
						doneAt := clk.now
						oracle.finishPending(item.oracleID, committed, doneAt)
						item.sutFinish(committed)
						item.sutFinish(committed)

					case op < 86:
						if len(leases) > 0 {
							idx := rng.IntN(len(leases))
							l := leases[idx]
							leases[idx] = leases[len(leases)-1]
							leases = leases[:len(leases)-1]
							l.sutRelease()
							l.sutRelease()
							l.oracleRelease()
						}

					case op < 91:
						clk.now = clk.now.Add(2 * time.Microsecond)
						mc := makeCaller()
						occurredAt := clk.now.Add(-time.Microsecond)
						if occurredAt.After(maxOccurredAt) {
							maxOccurredAt = occurredAt
						}
						usd := usdIncrements[rng.IntN(len(usdIncrements))]
						tok := tokenIncrements[rng.IntN(len(tokenIncrements))]
						oracle.recordCommittedSQL(mc.TenantID, mc.ProjectID, mc.VirtualKeyID, occurredAt, usd, tok)
						guard.RecordSpendAt(mc.TenantID, mc.ProjectID, mc.VirtualKeyID, occurredAt, usd, tok)

					case op < 95:
						mc := makeCaller()
						invalidateScopeCacheEntry(&guard.proj, budgetScopeKey{tenantID: mc.TenantID, scopeID: mc.ProjectID})
						if mc.VirtualKeyID != "" {
							invalidateScopeCacheEntry(&guard.vk, budgetScopeKey{tenantID: mc.TenantID, scopeID: mc.VirtualKeyID})
						}

					default:
						delta := clockSteps[rng.IntN(len(clockSteps))]
						clk.now = clk.now.Add(delta)
					}

					nowMicros := clk.now.UTC().UnixMicro()
					gotProjUnc, gotProjCom, _, _, _ := tablePendingScopeSums(&guard.proj, nowMicros)
					wantProjUnc, wantProjCom := oracle.pendingScopeSums(false, nowMicros)
					assertScopeSumMapsEqual(t, fmt.Sprintf("step=%d proj.uncommitted", step), gotProjUnc, wantProjUnc)
					assertScopeSumMapsEqual(t, fmt.Sprintf("step=%d proj.uncovered_committed", step), gotProjCom, wantProjCom)

					gotVKUnc, gotVKCom, _, _, _ := tablePendingScopeSums(&guard.vk, nowMicros)
					wantVKUnc, wantVKCom := oracle.pendingScopeSums(true, nowMicros)
					assertScopeSumMapsEqual(t, fmt.Sprintf("step=%d vk.uncommitted", step), gotVKUnc, wantVKUnc)
					assertScopeSumMapsEqual(t, fmt.Sprintf("step=%d vk.uncovered_committed", step), gotVKCom, wantVKCom)

					if step%25 == 0 {
						verifyScopeTableIntegrity(t, fmt.Sprintf("diff_proj_step%d", step), &guard.proj, capVal)
						verifyScopeTableIntegrity(t, fmt.Sprintf("diff_vk_step%d", step), &guard.vk, capVal)
					}
				}

				for _, l := range leases {
					l.sutRelease()
					l.oracleRelease()
				}
				for _, item := range pendingList {
					oracle.finishPending(item.oracleID, true, clk.now)
					item.sutFinish(true)
				}
				if inf := guard.inflightTotalCount(); inf != 0 {
					t.Fatalf("cap=%d leaked %d inflight slots after draining leases", capVal, inf)
				}
				if ref := guard.refreshingTotalCount(); ref != 0 {
					t.Fatalf("cap=%d leaked %d refreshing trackers", capVal, ref)
				}

				drainTime := maxOccurredAt.Add(time.Hour)
				if clk.now.After(drainTime) {
					drainTime = clk.now.Add(time.Hour)
				}
				clk.now = drainTime

				if includeFailedPersist {
					for _, tid := range tenants {
						for _, pid := range projects {
							for _, vk := range vks {
								mc := ModelCaller{Upstream: Upstream{TenantID: tid, ProjectID: pid}, InstanceID: "ins_1"}
								if vk != "" {
									mc.VirtualKeyID = tid + "_" + vk
									mc.BudgetUSDDaily = f64p(10.0)
									mc.BudgetUSDMonthly = f64p(25.0)
									mc.BudgetTokensDaily = i64p(500)
									mc.MaxConcurrency = i32p(3)
								}
								sutDec, err := guard.CheckAndAcquire(t.Context(), mc)
								if err != nil {
									t.Fatalf("post-TTL CheckAndAcquire error: %v", err)
								}
								oraDec := oracle.checkAndAcquire(mc, clk.now)
								if sutDec.Allowed != oraDec.Allowed || sutDec.Reason != oraDec.Reason {
									t.Fatalf("post-TTL convergence mismatch for %+v: SUT=%+v ORACLE=%+v", mc, sutDec, oraDec)
								}
								sutDec.Release()
								oraDec.Release()
							}
						}
					}
				}

				drainDormantCommittedShards(t, guard)
				if leaked := guard.pendingScopeCount(); leaked != 0 {
					t.Fatalf("cap=%d leaked %d pending scopes after drain", capVal, leaked)
				}
				if h := totalCommittedHeapEntries(&guard.proj) + totalCommittedHeapEntries(&guard.vk); h != 0 {
					t.Fatalf("cap=%d leaked %d committedHeap entries after drain", capVal, h)
				}
				assertCommittedHeapInvariants(t, "diff_final_proj", &guard.proj)
				assertCommittedHeapInvariants(t, "diff_final_vk", &guard.vk)
				verifyScopeTableIntegrity(t, "diff_final_proj_table", &guard.proj, capVal)
				verifyScopeTableIntegrity(t, "diff_final_vk_table", &guard.vk, capVal)
			})
		}
	}
}

type chaosBudgetStore struct {
	projLimit    BudgetLimit
	projUsage    BudgetWindowUsage
	vkUsage      BudgetWindowUsage
	calls        atomic.Int64
	disableChaos atomic.Bool
}

func (s *chaosBudgetStore) GetProjectBudgetAndUsage(ctx context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	n := s.calls.Add(1)
	if !s.disableChaos.Load() {
		if n%29 == 0 {
			return BudgetLimit{}, BudgetWindowUsage{}, errors.New("injected transient project store error")
		}
		if n%11 == 0 {
			timer := time.NewTimer(50 * time.Microsecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return BudgetLimit{}, BudgetWindowUsage{}, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return s.projLimit, s.projUsage, nil
}

func (s *chaosBudgetStore) GetVirtualKeyUsageWindow(ctx context.Context, _, _ string, _, _, _ time.Time) (BudgetWindowUsage, error) {
	n := s.calls.Add(1)
	if !s.disableChaos.Load() {
		if n%31 == 0 {
			return BudgetWindowUsage{}, errors.New("injected transient vk store error")
		}
		if n%13 == 0 {
			timer := time.NewTimer(50 * time.Microsecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return BudgetWindowUsage{}, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return s.vkUsage, nil
}

func TestBudgetGuardConcurrentChaosAndRaceStress(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clk := newAtomicBenchClock(base)
	st := &chaosBudgetStore{
		projLimit: BudgetLimit{
			BudgetUSDDaily:    f64p(50_000.0),
			BudgetUSDMonthly:  f64p(200_000.0),
			BudgetTokensDaily: i64p(50_000_000),
		},
		projUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0, TokensDaily: 100},
		vkUsage:   BudgetWindowUsage{USDDaily: 0.5, USDMonthly: 0.5, TokensDaily: 50},
	}
	guard := NewBudgetGuard(st, clk)
	const smallCap = 8
	guard.proj.maxEntries = smallCap
	guard.vk.maxEntries = smallCap
	guard.cacheTTL = time.Millisecond

	tenants := []string{"tnt_0", "tnt_1", "tnt_2", "tnt_3"}
	projects := []string{"prj_0", "prj_1", "prj_2"}
	vks := []string{"mvk_0", "mvk_1", "mvk_2"}

	stopObserver := make(chan struct{})
	observerDone := make(chan struct{})
	go func() {
		defer close(observerDone)
		for {
			select {
			case <-stopObserver:
				return
			default:
				if guard.inflightTotalCount() < 0 {
					t.Errorf("observed negative inflight count")
					return
				}
				assertCommittedHeapInvariants(t, "chaos_live_proj", &guard.proj)
				assertCommittedHeapInvariants(t, "chaos_live_vk", &guard.vk)
				if totalProj := guard.proj.total.Load(); totalProj < 0 || totalProj > smallCap {
					t.Errorf("observed out-of-bounds proj total=%d (cap=%d)", totalProj, smallCap)
					return
				}
				if totalVK := guard.vk.total.Load(); totalVK < 0 || totalVK > smallCap {
					t.Errorf("observed out-of-bounds vk total=%d (cap=%d)", totalVK, smallCap)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
	}()

	const (
		workers = 32
		iters   = 300
	)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(worker+1)*9973, 0xC4A05)) //nolint:gosec // deterministic PRNG for chaos stress test
			var openPending []func(bool)
			defer func() {
				for _, fin := range openPending {
					fin(true)
				}
			}()

			for i := range iters {
				tid := tenants[rng.IntN(len(tenants))]
				pid := projects[rng.IntN(len(projects))]
				vkid := tid + "_" + vks[rng.IntN(len(vks))]
				mc := ModelCaller{
					Upstream:          Upstream{TenantID: tid, ProjectID: pid},
					VirtualKeyID:      vkid,
					BudgetUSDDaily:    f64p(50_000.0),
					BudgetUSDMonthly:  f64p(200_000.0),
					BudgetTokensDaily: i64p(50_000_000),
					MaxConcurrency:    i32p(6),
				}

				switch rng.IntN(10) {
				case 0, 1, 2:
					d, err := guard.CheckAndAcquire(t.Context(), mc)
					if err == nil {
						if i%3 == 0 {
							var relWG sync.WaitGroup
							relWG.Add(2)
							go func() { defer relWG.Done(); d.Release() }()
							go func() { defer relWG.Done(); d.Release() }()
							relWG.Wait()
						} else {
							d.Release()
						}
					} else if d.Release != nil {
						d.Release()
					}

				case 3:
					cctx, cancel := context.WithCancel(t.Context())
					var cancelDone chan struct{}
					if rng.IntN(2) == 0 {
						cancel()
					} else {
						cancelDone = make(chan struct{})
						go func() {
							defer close(cancelDone)
							time.Sleep(15 * time.Microsecond)
							cancel()
						}()
					}
					d, err := guard.CheckAndAcquire(cctx, mc)
					cancel()
					if cancelDone != nil {
						<-cancelDone
					}
					if err == nil && d.Release != nil {
						d.Release()
					}

				case 4, 5:
					now := clk.Now()
					jitter := time.Duration(rng.IntN(7)-2) * time.Millisecond
					fin := guard.BeginPendingSpend(tid, pid, vkid, now.Add(jitter), 0.25, 25)
					openPending = append(openPending, fin)
					if len(openPending) > 4 {
						pop := openPending[0]
						openPending = openPending[1:]
						committed := rng.IntN(4) != 0
						if i%5 == 0 {
							var finWG sync.WaitGroup
							finWG.Add(2)
							go func() { defer finWG.Done(); pop(committed) }()
							go func() { defer finWG.Done(); pop(!committed) }()
							finWG.Wait()
						} else {
							pop(committed)
						}
					}

				case 6:
					if len(openPending) > 0 {
						idx := rng.IntN(len(openPending))
						pop := openPending[idx]
						openPending[idx] = openPending[len(openPending)-1]
						openPending = openPending[:len(openPending)-1]
						pop(rng.IntN(3) != 0)
					}

				case 7:
					guard.RecordSpendAt(tid, pid, vkid, clk.Now().Add(-time.Microsecond), 0.25, 10)

				case 8:
					invalidateScopeCacheEntry(&guard.proj, budgetScopeKey{tenantID: tid, scopeID: pid})
					invalidateScopeCacheEntry(&guard.vk, budgetScopeKey{tenantID: tid, scopeID: vkid})

				case 9:
					clk.Set(clk.Now().Add(2 * time.Millisecond))
				}
			}
		}(w)
	}
	wg.Wait()
	close(stopObserver)
	<-observerDone

	st.disableChaos.Store(true)
	endNow := clk.Now().UTC()
	for dayCursor := base.UTC(); ; dayCursor = dayCursor.Add(24 * time.Hour) {
		dayKey, monthKey := utcBudgetWindowKeys(dayCursor)
		for _, tid := range tenants {
			for _, pid := range projects {
				key := budgetScopeKey{tenantID: tid, scopeID: pid}
				sh := &guard.proj.shards[guard.proj.shardIndex(key)]
				_, _, _ = sh.flight.Do(budgetFlightKey(key, dayKey, monthKey, false), func() (any, error) { return nil, nil })
			}
			for _, vk := range vks {
				key := budgetScopeKey{tenantID: tid, scopeID: tid + "_" + vk}
				sh := &guard.vk.shards[guard.vk.shardIndex(key)]
				_, _, _ = sh.flight.Do(budgetFlightKey(key, dayKey, monthKey, false), func() (any, error) { return nil, nil })
				_, _, _ = sh.flight.Do(budgetFlightKey(key, dayKey, monthKey, true), func() (any, error) { return nil, nil })
			}
		}
		if dayCursor.Year() == endNow.Year() && dayCursor.YearDay() == endNow.YearDay() {
			break
		}
	}

	if inf := guard.inflightTotalCount(); inf != 0 {
		t.Fatalf("chaos stress leaked %d inflight reservations", inf)
	}
	if ref := guard.refreshingTotalCount(); ref != 0 {
		t.Fatalf("chaos stress leaked %d refreshing trackers", ref)
	}
	verifyScopeTableIntegrity(t, "chaos_post_proj", &guard.proj, smallCap)
	verifyScopeTableIntegrity(t, "chaos_post_vk", &guard.vk, smallCap)

	nowMicros := clk.Now().UTC().UnixMicro()
	projUnc, _, _, _, _ := tablePendingScopeSums(&guard.proj, nowMicros)
	vkUnc, _, _, _, _ := tablePendingScopeSums(&guard.vk, nowMicros)
	if len(projUnc) != 0 || len(vkUnc) != 0 {
		t.Fatalf("expected 0 uncommitted entries after workers finished, got proj=%d vk=%d", len(projUnc), len(vkUnc))
	}

	clk.Set(clk.Now().Add(24 * time.Hour))
	drainDormantCommittedShards(t, guard)

	finalMicros := clk.Now().UTC().UnixMicro()
	projUnc2, _, projComCount, projComUSD, projComTokens := tablePendingScopeSums(&guard.proj, finalMicros)
	vkUnc2, _, vkComCount, vkComUSD, vkComTokens := tablePendingScopeSums(&guard.vk, finalMicros)
	if len(projUnc2) != 0 || len(vkUnc2) != 0 ||
		projComCount != 0 || projComUSD != 0 || projComTokens != 0 ||
		vkComCount != 0 || vkComUSD != 0 || vkComTokens != 0 {
		t.Fatalf("chaos stress pending totals did not converge to 0: proj(unc=%d com=%d usd=%.4f tok=%d) vk(unc=%d com=%d usd=%.4f tok=%d)",
			len(projUnc2), projComCount, projComUSD, projComTokens,
			len(vkUnc2), vkComCount, vkComUSD, vkComTokens)
	}
	if leaked := guard.pendingScopeCount(); leaked != 0 {
		t.Fatalf("chaos stress leaked %d pending scopes after drain", leaked)
	}
	if heaps := totalCommittedHeapEntries(&guard.proj) + totalCommittedHeapEntries(&guard.vk); heaps != 0 {
		t.Fatalf("chaos stress leaked %d committedHeap entries after drain", heaps)
	}
	verifyScopeTableIntegrity(t, "chaos_final_proj", &guard.proj, smallCap)
	verifyScopeTableIntegrity(t, "chaos_final_vk", &guard.vk, smallCap)
}
