package route

import (
	"fmt"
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
