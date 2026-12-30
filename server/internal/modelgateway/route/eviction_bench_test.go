package route

import (
	"fmt"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const benchKeyPoolMask = (1 << 16) - 1

func prefillKeys(prefix string, n int) []string {
	keys := make([]string, n)
	for i := range n {
		keys[i] = fmt.Sprintf("%s_%06d", prefix, i)
	}
	return keys
}

func prefillCandidates(prefix string, n int) []Candidate {
	cands := make([]Candidate, n)
	for i := range n {
		cands[i] = Candidate{
			ProviderID:   "prv_1",
			AccountID:    fmt.Sprintf("%s_%06d", prefix, i),
			BackendModel: "m",
		}
	}
	return cands
}

func BenchmarkStickyEviction(b *testing.B) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const capSize = 10000
	cand := Candidate{
		ProviderID:      "prv_001",
		AccountID:       "acc_001",
		BackendModel:    "claude-sonnet-4-5",
		ReasoningEffort: "medium",
	}

	b.Run("WarmUpdate_10000", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, StickyTTL: time.Hour, MaxSticky: capSize}.withDefaults())
		keys := prefillKeys("sess", capSize)
		for i, k := range keys {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.StickWithUsage(k, cand, 4096)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.StickWithUsage(keys[i%capSize], cand, 4096)
		}
	})

	b.Run("FullTableThrash_10000", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, StickyTTL: 365 * 24 * time.Hour, MaxSticky: capSize}.withDefaults())
		keys := prefillKeys("thrash", benchKeyPoolMask+1)
		for i := range capSize {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.StickWithUsage(keys[i], cand, 4096)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.StickWithUsage(keys[(capSize+i)&benchKeyPoolMask], cand, 4096)
		}
	})

	b.Run("FullTableExpiredPrune_10000", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, StickyTTL: time.Duration(capSize) * time.Millisecond, MaxSticky: capSize}.withDefaults())
		keys := prefillKeys("exp", benchKeyPoolMask+1)
		for i := range capSize {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.StickWithUsage(keys[i], cand, 4096)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.StickWithUsage(keys[(capSize+i)&benchKeyPoolMask], cand, 4096)
		}
	})

	b.Run("ReadHit_10000", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, StickyTTL: time.Hour, MaxSticky: capSize}.withDefaults())
		keys := prefillKeys("sess", capSize)
		for i, k := range keys {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.StickWithUsage(k, cand, 4096)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if _, ok := st.stuckEntry(keys[i%capSize]); !ok {
				b.Fatal("expected sticky hit")
			}
		}
	})
}

func BenchmarkRestEviction(b *testing.B) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const capSize = 4096

	b.Run("WarmUpdate_4096", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: capSize}.withDefaults())
		cands := prefillCandidates("acc", capSize)
		for i := range capSize {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RestUntil(cands[i], modelgateway.ErrorRateLimited, clk.now.Add(2*time.Hour), "quota_window")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.RestUntil(cands[i%capSize], modelgateway.ErrorRateLimited, clk.now.Add(3*time.Hour), "quota_window")
		}
	})

	b.Run("FullTableThrash_4096", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: capSize}.withDefaults())
		cands := prefillCandidates("thrash", benchKeyPoolMask+1)
		for i := range capSize {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RestUntil(cands[i], modelgateway.ErrorRateLimited, clk.now.Add(6*24*time.Hour), "quota_window")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.RestUntil(cands[(capSize+i)&benchKeyPoolMask], modelgateway.ErrorRateLimited, clk.now.Add(6*24*time.Hour), "quota_window")
		}
	})

	b.Run("FullTableExpiredPrune_4096", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: capSize}.withDefaults())
		cands := prefillCandidates("exp", benchKeyPoolMask+1)
		for i := range capSize {
			clk.now = base.Add(time.Duration(i) * time.Millisecond)
			st.RestUntil(cands[i], modelgateway.ErrorRateLimited, clk.now.Add(time.Duration(capSize)*time.Millisecond), "quota_window")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			clk.now = base.Add(time.Duration(capSize+i) * time.Millisecond)
			st.RestUntil(cands[(capSize+i)&benchKeyPoolMask], modelgateway.ErrorRateLimited, clk.now.Add(time.Duration(capSize)*time.Millisecond), "quota_window")
		}
	})

	b.Run("ServedEmpty", func(b *testing.B) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk, MaxRests: capSize}.withDefaults())
		c := Candidate{ProviderID: "prv_1", AccountID: "acc_1", ProtocolScope: wire.Anthropic, BackendModel: "claude-sonnet-4-5"}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			st.Served(c)
		}
	})
}

func BenchmarkSinkEviction(b *testing.B) {
	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	b.Run("WarmUpdate_4096", func(b *testing.B) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		whos := prefillKeys("prv/acc", maxSunkEntries)
		for i, w := range whos {
			st.sunk.sink(w, base.Add(time.Duration(i)*time.Millisecond))
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			st.sunk.sink(whos[i%maxSunkEntries], base.Add(time.Duration(maxSunkEntries+i)*time.Millisecond))
		}
	})

	b.Run("FullTableThrash_4096", func(b *testing.B) {
		st := newState(Options{Clock: fixedClock(base)}.withDefaults())
		whos := prefillKeys("prv/thrash", benchKeyPoolMask+1)
		for i := range maxSunkEntries {
			st.sunk.sink(whos[i], base.Add(time.Duration(i)*time.Millisecond))
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			st.sunk.sink(whos[(maxSunkEntries+i)&benchKeyPoolMask], base.Add(time.Duration(maxSunkEntries+i)*time.Millisecond))
		}
	})
}
