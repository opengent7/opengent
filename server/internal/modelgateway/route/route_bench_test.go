package route

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func buildBenchCandidates(n int) []Candidate {
	cs := make([]Candidate, n)
	for i := range n {
		cs[i] = Candidate{
			Priority:      int32(i / 10),
			Member:        i / 5,
			Rank:          i,
			ProviderID:    fmt.Sprintf("prv_%03d", i/5),
			AccountID:     fmt.Sprintf("acc_%04d", i),
			BackendModel:  "claude-sonnet-4-5",
			ContextTokens: 200000,
			Quota: AccountQuota{
				Known:       true,
				UsedPercent: float64(i % 70),
			},
		}
	}
	return cs
}

func BenchmarkOrderWithPolicy(b *testing.B) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, n := range []int{10, 50, 200} {
		cs := buildBenchCandidates(n)
		policy := Policy{
			Strategy:      StrategyOrder,
			AffinityMode:  AffinitySession,
			SinkMode:      SinkSink,
			RequestTokens: 8000,
		}
		b.Run(fmt.Sprintf("SteadyState_Order_%dCands", n), func(b *testing.B) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			st.StickWithUsage("sess_hot", cs[n/2], 4096)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := st.OrderWithPolicy("grp_1", cs, "sess_hot", policy)
				if len(out) != n {
					b.Fatalf("len=%d", len(out))
				}
			}
		})

		b.Run(fmt.Sprintf("SteadyState_Parallel_%dCands", n), func(b *testing.B) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			st.StickWithUsage("sess_hot", cs[n/2], 4096)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					out := st.OrderWithPolicy("grp_1", cs, "sess_hot", policy)
					if len(out) != n {
						b.Fatalf("len=%d", len(out))
					}
				}
			})
		})

		b.Run(fmt.Sprintf("WithSunkAndResting_%dCands", n), func(b *testing.B) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			for i := 0; i < n; i += 20 {
				st.Failed(cs[i], modelgateway.ErrorRateLimited, 0)
			}
			st.StickWithUsage("sess_hot", cs[n/2], 4096)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out := st.OrderWithPolicy("grp_1", cs, "sess_hot", policy)
				if len(out) != n {
					b.Fatalf("len=%d", len(out))
				}
			}
		})
	}
}

func TestOrderWithPolicyFastPathBoundaryAndConcurrency(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("does not mutate caller slice on sticky promotion", func(t *testing.T) {
		cs := buildBenchCandidates(80)
		origFirst := cs[0].AccountID
		origMid := cs[40].AccountID
		st := newState(Options{Clock: fixedClock(now)}.withDefaults())
		st.StickWithUsage("sess_1", cs[40], 4096)

		out := st.OrderWithPolicy("grp_1", cs, "sess_1", Policy{
			Strategy:     StrategyOrder,
			AffinityMode: AffinitySession,
			SinkMode:     SinkSink,
		})
		if out[0].AccountID != origMid {
			t.Fatalf("expected sticky candidate %q first, got %q", origMid, out[0].AccountID)
		}
		if cs[0].AccountID != origFirst || cs[40].AccountID != origMid {
			t.Fatalf("caller slice mutated: cs[0]=%q cs[40]=%q", cs[0].AccountID, cs[40].AccountID)
		}
	})

	t.Run("sunk and resting ordering preserves stability above 64 candidates", func(t *testing.T) {
		cs := buildBenchCandidates(80)
		cs[10].ProtocolScope = wire.Chat
		cs[70].BackendModel = "gpt-5"
		st := newState(Options{Clock: fixedClock(now)}.withDefaults())
		st.sunk.sink(cs[70].Who(), now)
		st.sunk.sink(cs[5].Who(), now)
		st.failedWithScope(cs[10], modelgateway.ErrorAuth, 403, 0, false)
		st.failedWithScope(cs[70], modelgateway.ErrorRateLimited, 429, 0, true)

		out := st.OrderWithPolicy("grp_1", cs, "", Policy{
			Strategy: StrategyOrder,
			SinkMode: SinkSink,
		})
		if len(out) != 80 {
			t.Fatalf("len=%d want 80", len(out))
		}
		if out[78].AccountID != cs[10].AccountID || out[79].AccountID != cs[70].AccountID {
			t.Fatalf("resting tail = [%s, %s], want [%s, %s]",
				out[78].AccountID, out[79].AccountID, cs[10].AccountID, cs[70].AccountID)
		}
		if out[77].AccountID != cs[5].AccountID {
			t.Fatalf("sunk non-resting = %s, want %s", out[77].AccountID, cs[5].AccountID)
		}
	})

	t.Run("concurrent OrderWithPolicy with rest and sticky mutations", func(t *testing.T) {
		cs := buildBenchCandidates(80)
		st := newState(Options{Clock: fixedClock(now)}.withDefaults())
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 200 {
					c := cs[(id*7+i)%len(cs)]
					switch i % 4 {
					case 0:
						st.Failed(c, modelgateway.ErrorRateLimited, 0)
					case 1:
						st.Served(c)
					case 2:
						st.StickWithUsage("sess_race", c, 4096)
					}
					out := st.OrderWithPolicy("grp_1", cs, "sess_race", Policy{
						Strategy:      StrategyOrder,
						AffinityMode:  AffinitySession,
						SinkMode:      SinkSink,
						RequestTokens: 8000,
					})
					if len(out) != len(cs) {
						t.Errorf("unexpected len=%d", len(out))
					}
				}
			}(g)
		}
		wg.Wait()
	})

	t.Run("sunk map stays bounded under high-cardinality churn and preserves active order", func(t *testing.T) {
		st := newState(Options{Clock: fixedClock(now)}.withDefaults())
		total := maxSunkEntries + 128
		for i := range total {
			st.sunk.sink(fmt.Sprintf("prv/acc_%05d", i), now.Add(time.Duration(i)*time.Second))
		}
		st.sunk.mu.RLock()
		gotLen := len(st.sunk.m)
		_, evictedPresent := st.sunk.m["prv/acc_00000"]
		_, newestPresent := st.sunk.m[fmt.Sprintf("prv/acc_%05d", total-1)]
		st.sunk.mu.RUnlock()
		if gotLen != maxSunkEntries {
			t.Fatalf("sunk map len=%d, want %d", gotLen, maxSunkEntries)
		}
		if evictedPresent {
			t.Fatal("expected oldest sunk entry prv/acc_00000 to be evicted")
		}
		if !newestPresent {
			t.Fatal("expected newest sunk entry to be retained")
		}

		cOld := Candidate{Member: 0, Rank: 0, ProviderID: "prv", AccountID: fmt.Sprintf("acc_%05d", total-10)}
		cMid := Candidate{Member: 1, Rank: 1, ProviderID: "prv", AccountID: fmt.Sprintf("acc_%05d", total-5)}
		cFresh := Candidate{Member: 2, Rank: 2, ProviderID: "prv", AccountID: "acc_unsunk"}
		out := st.OrderWithPolicy("grp_1", []Candidate{cMid, cOld, cFresh}, "", Policy{
			Strategy: StrategyOrder,
			SinkMode: SinkSink,
		})
		if out[0].AccountID != cFresh.AccountID || out[1].AccountID != cOld.AccountID || out[2].AccountID != cMid.AccountID {
			t.Fatalf("unexpected sink order: got [%s, %s, %s], want [%s, %s, %s]",
				out[0].AccountID, out[1].AccountID, out[2].AccountID,
				cFresh.AccountID, cOld.AccountID, cMid.AccountID)
		}
	})
}

func BenchmarkSnapshotCandidates(b *testing.B) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	b.Run("FreshState_Order32", func(b *testing.B) {
		st := newState(Options{Clock: fixedClock(now)}.withDefaults())
		specs := make([]CandidateHealthSpec, 32)
		for i := range specs {
			specs[i] = CandidateHealthSpec{
				SnapshotIndex: i,
				Priority:      int32(i / 8),
				Usable:        true,
				ProviderID:    fmt.Sprintf("prv_%03d", i/4),
				AccountID:     fmt.Sprintf("acc_%04d", i),
				BackendModel:  "claude-sonnet-4-5",
				Protocol:      wire.Anthropic,
			}
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			snaps := st.SnapshotCandidates("grp_1", StrategyOrder, specs)
			if len(snaps) != len(specs) {
				b.Fatalf("len=%d", len(snaps))
			}
		}
	})

	cases := []struct {
		name     string
		accounts int
		rpm      int
	}{
		{"Accounts10_RPM50", 10, 50},
		{"Accounts500_RPM5000", 500, 5000},
		{"Accounts500_RPM10000", 500, 10000},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			specs := make([]CandidateHealthSpec, tc.accounts)
			st.rpms.m = make(map[string][]time.Time, tc.accounts)
			for i := range tc.accounts {
				sp := CandidateHealthSpec{
					SnapshotIndex: i,
					Priority:      int32(i / 10),
					Usable:        true,
					ProviderID:    fmt.Sprintf("prv_%03d", i/5),
					AccountID:     fmt.Sprintf("acc_%04d", i),
					BackendModel:  "claude-sonnet-4-5",
					Protocol:      wire.Anthropic,
				}
				specs[i] = sp
				ts := make([]time.Time, tc.rpm)
				step := (65 * time.Second) / time.Duration(max(tc.rpm, 1))
				start := now.Add(-62 * time.Second)
				for j := range tc.rpm {
					ts[j] = start.Add(time.Duration(j) * step)
				}
				st.rpms.m[sp.Who()] = ts
				c := Candidate{
					Member:       i,
					ProviderID:   sp.ProviderID,
					AccountID:    sp.AccountID,
					BackendModel: sp.BackendModel,
					Protocol:     sp.Protocol,
				}
				if i%10 == 0 {
					st.Failed(c, modelgateway.ErrorRateLimited, 60*time.Second)
				}
				st.RecordUsage(c, 1000)
				st.RecordSpeed(c, 250*time.Millisecond, 100, time.Second)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				snaps := st.SnapshotCandidates("grp_1", StrategyOrder, specs)
				if len(snaps) != tc.accounts || snaps[0].RecentRPM == 0 {
					b.Fatalf("unexpected snaps len=%d rpm0=%d", len(snaps), snaps[0].RecentRPM)
				}
			}
		})
	}
}

func BenchmarkRPMGiveBack(b *testing.B) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	who := "prv_001/acc_0001"

	b.Run("RPM50_ReserveAndGiveBack", func(b *testing.B) {
		var l rpms
		l.m = map[string][]time.Time{who: make([]time.Time, 50, 64)}
		for i := range 50 {
			l.m[who][i] = now.Add(-time.Duration(50-i) * time.Second)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			at, err := l.reserve(who, 50, 5*time.Minute, now)
			if err != nil {
				b.Fatalf("reserve: %v", err)
			}
			l.giveBack(who, at)
		}
	})

	b.Run("RPM5000_ReserveAndGiveBack", func(b *testing.B) {
		var l rpms
		l.m = map[string][]time.Time{who: make([]time.Time, 5000, 5064)}
		for i := range 5000 {
			l.m[who][i] = now.Add(-50*time.Second + time.Duration(i)*10*time.Millisecond)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			at, err := l.reserve(who, 5000, 5*time.Minute, now)
			if err != nil {
				b.Fatalf("reserve: %v", err)
			}
			l.giveBack(who, at)
		}
	})

	b.Run("RPM5000_5kCancelledWaits", func(b *testing.B) {
		const activeN = 5000
		const cancelN = 5000
		template := make([]time.Time, activeN+cancelN)
		for i := range activeN {
			template[i] = now.Add(-50*time.Second + time.Duration(i)*10*time.Millisecond)
		}
		cancels := make([]time.Time, cancelN)
		for i := range cancelN {
			t := now.Add(time.Duration(i+1) * time.Millisecond)
			template[activeN+i] = t
			cancels[i] = t
		}
		cancelOrder := make([]time.Time, cancelN)
		for i := range cancelN {
			if i%2 == 0 {
				cancelOrder[i] = cancels[cancelN-1-i/2]
			} else {
				cancelOrder[i] = cancels[i/2]
			}
		}

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			var l rpms
			l.m = map[string][]time.Time{who: slices.Clone(template)}
			b.StartTimer()
			for _, at := range cancelOrder {
				l.giveBack(who, at)
			}
			if len(l.m[who]) != activeN {
				b.Fatalf("len=%d want %d", len(l.m[who]), activeN)
			}
		}
	})
}
