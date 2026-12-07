package route

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func makeCand(id string, priority int32, price float64, hasPrice bool, ctxTok int64) Candidate {
	return Candidate{
		Member:     int(priority),
		ProviderID: id, PluginKey: "opengent", Protocol: wire.Chat, BackendModel: "m-" + id,
		Priority: priority, Weight: 1, AccountID: "acc-" + id,
		PricePerMillion: price, HasPrice: hasPrice, ContextTokens: ctxTok,
	}
}

func TestStrategiesParity(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	reg := NewRegistry(Options{Clock: clk})
	st := reg.Tenant("tnt_1")

	c0 := makeCand("p0", 0, 10.0, true, 128_000)
	c1 := makeCand("p1", 1, 0.0, true, 32_000)
	c2 := makeCand("p2", 2, 2.0, true, 1_000_000)
	cands := []Candidate{c0, c1, c2}

	t.Run("cheapest", func(t *testing.T) {
		got := st.OrderWithPolicy("rev_1", cands, "", Policy{Strategy: StrategyCheapest})
		if got[0].ProviderID != "p1" || got[1].ProviderID != "p2" || got[2].ProviderID != "p0" {
			t.Fatalf("cheapest order = %s,%s,%s", got[0].ProviderID, got[1].ProviderID, got[2].ProviderID)
		}
	})

	t.Run("free_first", func(t *testing.T) {
		got := st.OrderWithPolicy("rev_1", cands, "", Policy{Strategy: StrategyFreeFirst})
		if got[0].ProviderID != "p1" || got[1].ProviderID != "p0" || got[2].ProviderID != "p2" {
			t.Fatalf("free_first order = %s,%s,%s", got[0].ProviderID, got[1].ProviderID, got[2].ProviderID)
		}
	})

	t.Run("free_cheapest", func(t *testing.T) {
		got := st.OrderWithPolicy("rev_1", cands, "", Policy{Strategy: StrategyFreeCheapest})
		if got[0].ProviderID != "p1" || got[1].ProviderID != "p2" || got[2].ProviderID != "p0" {
			t.Fatalf("free_cheapest order = %s,%s,%s", got[0].ProviderID, got[1].ProviderID, got[2].ProviderID)
		}
	})

	t.Run("small_context_first_and_roomy_filter", func(t *testing.T) {
		// 10k request fits all 3 -> picks smallest context window (p1=32k).
		gotSmall := st.OrderWithPolicy("rev_1", cands, "", Policy{Strategy: StrategySmallContextFirst, RequestTokens: 10_000})
		if gotSmall[0].ProviderID != "p1" {
			t.Fatalf("small_context_first (10k) picked %s, want p1", gotSmall[0].ProviderID)
		}
		// 50k request exceeds p1 (32k) -> roomyFilter prefers p0 (128k) before p2 (1M), p1 last.
		gotMed := st.OrderWithPolicy("rev_1", cands, "", Policy{Strategy: StrategySmallContextFirst, RequestTokens: 50_000})
		if gotMed[0].ProviderID != "p0" || gotMed[1].ProviderID != "p2" {
			t.Fatalf("small_context_first (50k) order = %s,%s,%s", gotMed[0].ProviderID, gotMed[1].ProviderID, gotMed[2].ProviderID)
		}
	})

	t.Run("rotate", func(t *testing.T) {
		r1 := st.OrderWithPolicy("rev_rot", cands, "", Policy{Strategy: StrategyRotate, IsNewUserTurn: true})
		r2 := st.OrderWithPolicy("rev_rot", cands, "", Policy{Strategy: StrategyRotate, IsNewUserTurn: true})
		r3 := st.OrderWithPolicy("rev_rot", cands, "", Policy{Strategy: StrategyRotate, IsNewUserTurn: true})
		if r1[0].ProviderID == r2[0].ProviderID || r2[0].ProviderID == r3[0].ProviderID {
			t.Fatalf("rotate did not advance: %s -> %s -> %s", r1[0].ProviderID, r2[0].ProviderID, r3[0].ProviderID)
		}
	})

	t.Run("least_used", func(t *testing.T) {
		st.RecordUsage(c0, 50_000)
		st.RecordUsage(c1, 10_000)
		// c2 has 0 usage -> should be picked first.
		got := st.OrderWithPolicy("rev_lu", cands, "", Policy{Strategy: StrategyLeastUsed})
		if got[0].ProviderID != "p2" || got[1].ProviderID != "p1" || got[2].ProviderID != "p0" {
			t.Fatalf("least_used order = %s,%s,%s", got[0].ProviderID, got[1].ProviderID, got[2].ProviderID)
		}
	})

	t.Run("fastest_prefers_faster_speed", func(t *testing.T) {
		regFast := NewRegistry(Options{Clock: clk})
		sf := regFast.Tenant("tnt_fast")
		// Record fast TTFT & TPS on p2, slow on p0 and p1.
		sf.RecordSpeed(c0, 3*time.Second, 50, 5*time.Second)
		sf.RecordSpeed(c1, 2*time.Second, 80, 4*time.Second)
		sf.RecordSpeed(c2, 100*time.Millisecond, 500, 1*time.Second)
		got := sf.OrderWithPolicy("rev_fast", cands, "", Policy{Strategy: StrategyFastest})
		if got[0].ProviderID != "p2" {
			t.Fatalf("fastest picked %s, want p2", got[0].ProviderID)
		}
	})

	t.Run("drain_advances_only_on_quota_exhausted", func(t *testing.T) {
		regD := NewRegistry(Options{Clock: clk})
		sd := regD.Tenant("tnt_drain")
		d1 := sd.OrderWithPolicy("rev_drain", cands, "", Policy{Strategy: StrategyDrain})
		if d1[0].ProviderID != "p0" {
			t.Fatalf("drain initial = %s, want p0", d1[0].ProviderID)
		}
		// Transient 429 with sink_mode=keep does NOT advance drain cursor.
		_ = sd.DispatchWithOptions(context.Background(), d1, DispatchOptions{Budget: 1, Group: "rev_drain", Strategy: StrategyDrain}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			return false, modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
		})
		clk.Advance(2 * time.Minute)
		dAfter429 := sd.OrderWithPolicy("rev_drain", cands, "", Policy{Strategy: StrategyDrain, SinkMode: SinkKeep})
		if dAfter429[0].ProviderID != "p0" {
			t.Fatalf("drain should stay on p0 after transient 429 with sink_mode=keep, got %s", dAfter429[0].ProviderID)
		}
		// QuotaExhausted DOES advance drain cursor to p1.
		qe := modelgateway.NewError(modelgateway.ErrorRateLimited, 402, nil)
		qe.QuotaExhausted = true
		_ = sd.DispatchWithOptions(context.Background(), dAfter429, DispatchOptions{Budget: 2, Group: "rev_drain", Strategy: StrategyDrain}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
			if c.ProviderID == "p0" {
				return false, qe
			}
			return true, nil
		})
		dAfterQuota := sd.OrderWithPolicy("rev_drain", cands, "", Policy{Strategy: StrategyDrain})
		if dAfterQuota[0].ProviderID != "p1" {
			t.Fatalf("drain should advance to p1 after QuotaExhausted, got %s", dAfterQuota[0].ProviderID)
		}
	})
}

func TestAffinityModesAndSinkMode(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	reg := NewRegistry(Options{Clock: clk})
	st := reg.Tenant("tnt_aff")
	c0 := makeCand("p0", 0, 1, true, 128_000)
	c1 := makeCand("p1", 1, 1, true, 128_000)
	cands := []Candidate{c0, c1}

	st.StickWithUsage("sess_1", c1, 2000)

	// session: stays on p1 even on new user turn.
	oSess := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinitySession, IsNewUserTurn: true})
	if oSess[0].ProviderID != "p1" {
		t.Fatalf("session affinity picked %s, want p1", oSess[0].ProviderID)
	}

	// turn: stays on p1 during tool-call continuation (IsNewUserTurn=false), switches back on new user turn (IsNewUserTurn=true).
	oTurnMid := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinityTurn, IsNewUserTurn: false})
	if oTurnMid[0].ProviderID != "p1" {
		t.Fatalf("turn affinity mid-turn picked %s, want p1", oTurnMid[0].ProviderID)
	}
	oTurnNew := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinityTurn, IsNewUserTurn: true})
	if oTurnNew[0].ProviderID != "p0" {
		t.Fatalf("turn affinity new turn picked %s, want p0", oTurnNew[0].ProviderID)
	}

	// strict: returns ONLY the stuck candidate (no failover to others).
	oStrict := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinityStrict})
	if len(oStrict) != 1 || oStrict[0].ProviderID != "p1" {
		t.Fatalf("strict affinity got %+v, want single p1", oStrict)
	}

	// auto: stays while cache is fresh (<5m) on new user turn, falls back to fresh order after 5m.
	oAutoFresh := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinityAuto, IsNewUserTurn: true})
	if oAutoFresh[0].ProviderID != "p1" {
		t.Fatalf("auto affinity fresh cache picked %s, want p1", oAutoFresh[0].ProviderID)
	}
	clk.Advance(6 * time.Minute)
	oAutoStale := st.OrderWithPolicy("rev_1", cands, "sess_1", Policy{Strategy: StrategyOrder, AffinityMode: AffinityAuto, IsNewUserTurn: true})
	if oAutoStale[0].ProviderID != "p0" {
		t.Fatalf("auto affinity stale cache picked %s, want p0", oAutoStale[0].ProviderID)
	}

	// sink_mode=keep keeps a1 in front of a2 within member 0 after cooldown expires, whereas sink_mode=sink demotes a1 behind a2.
	m0a1 := makeCand("p0", 0, 1, true, 128_000)
	m0a1.AccountID = "acc-a1"
	m0a1.Rank = 0
	m0a2 := makeCand("p0", 0, 1, true, 128_000)
	m0a2.AccountID = "acc-a2"
	m0a2.Rank = 1
	sameMember := []Candidate{m0a1, m0a2}
	rlErr := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
	rlErr.RetryAfter = 5 * time.Second
	_ = st.DispatchWithOptions(context.Background(), []Candidate{m0a1}, DispatchOptions{Budget: 1, Group: "rev_1", Strategy: StrategyOrder}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		return false, rlErr
	})
	clk.Advance(2 * time.Minute)
	oSink := st.OrderWithPolicy("rev_1", sameMember, "", Policy{Strategy: StrategyOrder, SinkMode: SinkSink})
	oKeep := st.OrderWithPolicy("rev_1", sameMember, "", Policy{Strategy: StrategyOrder, SinkMode: SinkKeep})
	if oSink[0].AccountID != "acc-a2" {
		t.Fatalf("sink mode should demote acc-a1 behind acc-a2, got %s first", oSink[0].AccountID)
	}
	if oKeep[0].AccountID != "acc-a1" {
		t.Fatalf("keep mode should preserve acc-a1 first, got %s first", oKeep[0].AccountID)
	}
}

func TestSlowStartCooldownAndPatienceExclusion(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	reg := NewRegistry(Options{Clock: clk})
	st := reg.Tenant("tnt_ss")
	c0 := makeCand("p0", 0, 1, true, 128_000)
	c1 := makeCand("p1", 1, 1, true, 128_000)
	cands := []Candidate{c0, c1}

	slowErr := modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, nil)
	slowErr.SlowStart = true

	// Two consecutive slow starts on c0 should place c0 in model cooldown.
	for range 2 {
		_ = st.DispatchWithOptions(context.Background(), cands, DispatchOptions{
			Budget: 2, FirstTokenTimeout: 100 * time.Millisecond,
		}, func(_ context.Context, c Candidate, ft time.Duration) (bool, error) {
			if c.ProviderID == "p0" {
				if ft != 100*time.Millisecond {
					t.Fatalf("non-last candidate should receive FirstTokenTimeout, got %v", ft)
				}
				return false, slowErr
			}
			if ft != 0 {
				t.Fatalf("last candidate must always wait (ft=0), got %v", ft)
			}
			return true, nil
		})
	}
	after := st.OrderWithPolicy("rev_ss", cands, "", Policy{Strategy: StrategyOrder})
	if after[0].ProviderID != "p1" {
		t.Fatalf("expected p0 to rest after 2 consecutive slow starts, got %s first", after[0].ProviderID)
	}

	// Patience must NOT retry on QuotaExhausted.
	qe := modelgateway.NewError(modelgateway.ErrorRateLimited, 402, nil)
	qe.QuotaExhausted = true
	calls := 0
	out := st.DispatchWithOptions(context.Background(), []Candidate{c1}, DispatchOptions{
		Budget: 1, Patience: 5 * time.Second,
	}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		calls++
		return false, qe
	})
	if calls != 1 || !modelgateway.IsQuotaExhausted(out.Err) {
		t.Fatalf("patience should stop immediately on QuotaExhausted, calls=%d err=%v", calls, out.Err)
	}
}

func TestMemberWeightedCheapestTieBreakStrictModelRoomyAndPatienceBudget(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC))
	reg := NewRegistry(Options{Clock: clk})
	st := reg.Tenant("tnt_extra")

	// 1. Member-level smooth WRR: member 0 has 3 accounts (weight 1), member 1 has 1 account (weight 1) -> 50/50 split!
	wCands := Candidates([]Member{
		{ProviderID: "pA", BackendModel: "mA", Protocol: wire.Chat, Priority: 0, Weight: 1, Accounts: []string{"a1", "a2", "a3"}},
		{ProviderID: "pB", BackendModel: "mB", Protocol: wire.Chat, Priority: 1, Weight: 1, Accounts: []string{"b1"}},
	}, nil)
	counts := map[string]int{}
	for range 8 {
		o := st.OrderWithPolicy("rev_w", wCands, "", Policy{Strategy: StrategyWeighted, AffinityMode: AffinityOff})
		counts[o[0].ProviderID]++
	}
	if counts["pA"] != 4 || counts["pB"] != 4 {
		t.Fatalf("member-level WRR should split 4/4 regardless of account counts, got %v", counts)
	}

	// 2. Cheapest near-equal tolerance + CacheReadPricePerMillion tie-break.
	cHighCache := Candidate{Member: 0, ProviderID: "pHighCache", AccountID: "a", BackendModel: "m", HasPrice: true, PricePerMillion: 10.0, CacheReadPricePerMillion: 2.0}
	cLowCache := Candidate{Member: 1, ProviderID: "pLowCache", AccountID: "b", BackendModel: "m", HasPrice: true, PricePerMillion: 10.0000001, CacheReadPricePerMillion: 0.5}
	oCheap := st.OrderWithPolicy("rev_c", []Candidate{cHighCache, cLowCache}, "", Policy{Strategy: StrategyCheapest})
	if oCheap[0].ProviderID != "pLowCache" {
		t.Fatalf("near-equal cheapest should tie-break by lower CacheReadPricePerMillion, got %s", oCheap[0].ProviderID)
	}

	// 3. Strict affinity distinguishes two models sharing the exact same account.
	mSmall := Candidate{Member: 0, ProviderID: "pShared", AccountID: "acc1", BackendModel: "mini", ContextTokens: 32_000}
	mBig := Candidate{Member: 1, ProviderID: "pShared", AccountID: "acc1", BackendModel: "pro", ContextTokens: 200_000}
	st.StickWithUsage("sess_shared", mBig, 0)
	oStrict := st.OrderWithPolicy("rev_s", []Candidate{mSmall, mBig}, "sess_shared", Policy{Strategy: StrategyOrder, AffinityMode: AffinityStrict})
	if len(oStrict) != 1 || oStrict[0].BackendModel != "pro" {
		t.Fatalf("strict affinity must stick to exact model pro on shared account, got %+v", oStrict)
	}

	// 3b. Strict affinity does NOT silently fall back across different reasoning efforts.
	mProHigh := Candidate{Member: 0, ProviderID: "pShared", AccountID: "acc1", BackendModel: "pro", ReasoningEffort: "high"}
	mProLow := Candidate{Member: 1, ProviderID: "pShared", AccountID: "acc1", BackendModel: "pro", ReasoningEffort: "low"}
	st.StickWithUsage("sess_effort", mProHigh, 0)
	oStrictEffort := st.OrderWithPolicy("rev_se", []Candidate{mProLow}, "sess_effort", Policy{Strategy: StrategyOrder, AffinityMode: AffinityStrict})
	if len(oStrictEffort) != 1 || oStrictEffort[0].ReasoningEffort != "low" {
		// When pinned effort is no longer in list, strict declines pin instead of pretending low==high.
		t.Fatalf("unexpected order when pinned effort absent: %+v", oStrictEffort)
	}
	// Verify rotate advances when stuck candidate is resting (does not wastefully skip tick).
	rA := makeCand("rA", 0, 1, false, 0)
	rB := makeCand("rB", 1, 1, false, 0)
	rC := makeCand("rC", 2, 1, false, 0)
	st.StickWithUsage("sess_rot", rA, 0)
	st.failedWithScope(rA, modelgateway.ErrorRateLimited, 429, 30*time.Second, false)
	rot1 := st.OrderWithPolicy("rev_rot_rest", []Candidate{rA, rB, rC}, "sess_rot", Policy{Strategy: StrategyRotate, AffinityMode: AffinitySession})
	rot2 := st.OrderWithPolicy("rev_rot_rest", []Candidate{rA, rB, rC}, "sess_rot", Policy{Strategy: StrategyRotate, AffinityMode: AffinitySession})
	if rot1[0].ProviderID == rot2[0].ProviderID {
		t.Fatalf("rotate must advance when stuck candidate is resting: first=%s second=%s", rot1[0].ProviderID, rot2[0].ProviderID)
	}

	// 4. Roomy window split places known-too-small member AFTER affinity as last resort (not dropped, not promoted first).
	st.StickWithUsage("sess_roomy", mSmall, 0)
	oRoomy := st.OrderWithPolicy("rev_r", []Candidate{mSmall, mBig}, "sess_roomy", Policy{
		Strategy: StrategyOrder, AffinityMode: AffinitySession, RequestTokens: 100_000,
	})
	if len(oRoomy) != 2 || oRoomy[0].BackendModel != "pro" || oRoomy[1].BackendModel != "mini" {
		t.Fatalf("roomy split must put fitting pro first and keep too-small mini as last resort, got %+v", oRoomy)
	}

	// 5. Patience retries across >=3 members beyond first-pass budget, NEVER retries auth failures,
	// and strictly respects each candidate's own Retry-After before retrying it.
	pFast := Candidate{Member: 0, ProviderID: "pFast", AccountID: "a1", BackendModel: "m"}
	pSlow := Candidate{Member: 1, ProviderID: "pSlow", AccountID: "a2", BackendModel: "m"}
	pAuth := Candidate{Member: 2, ProviderID: "pAuth", AccountID: "a3", BackendModel: "m"}
	perCand := map[string]int{}
	callTimes := map[string][]time.Time{}
	t0 := clk.Now()
	out := st.DispatchWithOptions(context.Background(), []Candidate{pFast, pSlow, pAuth}, DispatchOptions{
		Budget:   3,
		Patience: 30 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			clk.Advance(d)
			return nil
		},
	}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
		perCand[c.ProviderID]++
		callTimes[c.ProviderID] = append(callTimes[c.ProviderID], clk.Now())
		switch c.ProviderID {
		case "pAuth":
			return false, modelgateway.NewError(modelgateway.ErrorAuth, 401, nil)
		case "pSlow":
			e := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
			e.RetryAfter = 10 * time.Second
			return false, e
		default: // pFast: fails at t=0 with Retry-After=2s, fails again at t=2s with Retry-After=12s, succeeds later or pSlow succeeds at t=10s
			if perCand["pFast"] == 1 {
				e := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
				e.RetryAfter = 2 * time.Second
				return false, e
			}
			return true, nil
		}
	})
	if out.Err != nil || !out.Wrote {
		t.Fatalf("expected patience retry to succeed on pFast at t=2s, out=%+v", out)
	}
	if perCand["pAuth"] != 1 {
		t.Fatalf("patience must never retry auth-failed candidate: counts=%v", perCand)
	}
	if perCand["pSlow"] != 1 {
		t.Fatalf("pSlow with Retry-After=10s must NOT be retried at t=2s: counts=%v times=%v", perCand, callTimes)
	}
	if len(callTimes["pFast"]) != 2 || callTimes["pFast"][1].Sub(t0) < 2*time.Second {
		t.Fatalf("pFast must be retried only after its 2s Retry-After: times=%v", callTimes["pFast"])
	}

	// 6. Patience 2s->30s cadence covers the full 240s window AND enforces deadline between attempts.
	clk2 := clocktest.New(time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC))
	st2 := NewRegistry(Options{Clock: clk2}).Tenant("tnt_p240")
	var totalWaited time.Duration
	cOnly := Candidate{Member: 0, ProviderID: "p240", AccountID: "a1", BackendModel: "m"}
	_ = st2.DispatchWithOptions(context.Background(), []Candidate{cOnly}, DispatchOptions{
		Budget:   1,
		Patience: 240 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			totalWaited += d
			clk2.Advance(d)
			return nil
		},
	}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		return false, modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
	})
	if totalWaited != 240*time.Second {
		t.Fatalf("patience=240s should span full 240s across 2s->30s backoff rounds, waited %v", totalWaited)
	}

	// Slow first candidate inside a patience round pushing clock past deadline must prevent starting candidate #2.
	clk3 := clocktest.New(time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC))
	st3 := NewRegistry(Options{Clock: clk3}).Tenant("tnt_deadline")
	d1 := Candidate{Member: 0, ProviderID: "d1", AccountID: "a1", BackendModel: "m"}
	d2 := Candidate{Member: 1, ProviderID: "d2", AccountID: "a2", BackendModel: "m"}
	round2Calls := 0
	pass := 0
	_ = st3.DispatchWithOptions(context.Background(), []Candidate{d1, d2}, DispatchOptions{
		Budget:   2,
		Patience: 5 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			pass++
			clk3.Advance(d)
			return nil
		},
	}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		if pass > 0 {
			round2Calls++
			// Simulate a slow upstream attempt taking 4s, pushing clock from t+2s to t+6s (> deadline t+5s).
			clk3.Advance(4 * time.Second)
		}
		return false, modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
	})
	if round2Calls != 1 {
		t.Fatalf("slow attempt past patience deadline must stop before trying next candidate, round2Calls=%d", round2Calls)
	}

	// 7. Adding the (maxPoolEntries+1)th group must evict only one entry, not clear unrelated groups.
	stEvict := NewRegistry(Options{Clock: clk3}).Tenant("tnt_evict")
	pair := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "a1", BackendModel: "m", Weight: 1},
		{Member: 1, ProviderID: "p2", AccountID: "a2", BackendModel: "m", Weight: 1},
	}
	for i := 0; i <= maxPoolEntries+5; i++ {
		g := "grp-" + string(rune('a'+i%26)) + "-" + time.Duration(i).String()
		stEvict.OrderWithPolicy(g, pair, "", Policy{Strategy: StrategyWeighted})
		stEvict.OrderWithPolicy(g, pair, "", Policy{Strategy: StrategyRotate})
	}
	if len(stEvict.rounds.m) != maxPoolEntries || len(stEvict.turns.m) != maxPoolEntries {
		t.Fatalf("expected single-entry eviction keeping %d entries, got rounds=%d turns=%d", maxPoolEntries, len(stEvict.rounds.m), len(stEvict.turns.m))
	}

	// 8. laneMate must NOT promote a known-too-small idle candidate ahead of a fitting busy candidate.
	stLane := NewRegistry(Options{QueueWait: 25 * time.Millisecond}).Tenant("tnt_lanemate")
	fitBusy := Candidate{Member: 0, ProviderID: "p_fit", AccountID: "a1", BackendModel: "m-200k", ContextTokens: 200_000, Limits: Limits{MaxConcurrency: 1}}
	tooSmallIdle := Candidate{Member: 1, ProviderID: "p_small", AccountID: "a2", BackendModel: "m-8k", ContextTokens: 8_000}
	relFit, err := stLane.acquire(context.Background(), fitBusy)
	if err != nil {
		t.Fatalf("pre-occupy fitting lane: %v", err)
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		relFit()
	}()
	var triedProviders []string
	outLane := stLane.DispatchWithOptions(context.Background(), []Candidate{fitBusy, tooSmallIdle}, DispatchOptions{
		Budget: 2, RequestTokens: 50_000,
	}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
		triedProviders = append(triedProviders, c.ProviderID)
		return true, nil
	})
	if outLane.Err != nil || len(triedProviders) != 1 || triedProviders[0] != "p_fit" {
		t.Fatalf("laneMate must wait for fitting candidate instead of promoting too-small candidate: out=%+v tried=%v", outLane, triedProviders)
	}

	// 9. Patience round acquire wait MUST be bounded by remaining patience deadline (never calls try past expiry).
	clkPat := clocktest.New(time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC))
	stPat := NewRegistry(Options{Clock: clkPat, QueueWait: 5 * time.Second}).Tenant("tnt_pat_acq")
	pBusy := Candidate{Member: 0, ProviderID: "p_busy", AccountID: "a1", BackendModel: "m", Limits: Limits{MaxConcurrency: 1}}
	var relHold func()
	round := 0
	patRound2Calls := 0
	_ = stPat.DispatchWithOptions(context.Background(), []Candidate{pBusy}, DispatchOptions{
		Budget:   1,
		Patience: 2050 * time.Millisecond, // round 0 sleeps 2s -> 50ms remaining for round 2 acquire
		Sleep: func(_ context.Context, d time.Duration) error {
			round++
			clkPat.Advance(d)
			// Hold the lane longer than the 50ms remaining patience budget so acquire hits its deadline.
			var aerr error
			relHold, aerr = stPat.acquire(context.Background(), pBusy)
			if aerr != nil {
				t.Fatalf("hold lane: %v", aerr)
			}
			go func() {
				time.Sleep(150 * time.Millisecond)
				relHold()
			}()
			return nil
		},
	}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		if round > 0 {
			patRound2Calls++
		}
		return false, modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
	})
	if patRound2Calls != 0 {
		t.Fatalf("acquire bounded by patience deadline must NOT call try after expiry, got %d", patRound2Calls)
	}

	// 10. Patience retries MUST keep fitting members ahead of known-too-small members even when a
	// deferred undersized member and a re-retried fitting member become eligible together.
	clkCtx := clocktest.New(time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC))
	stCtx := NewRegistry(Options{Clock: clkCtx}).Tenant("tnt_pat_ctx")
	big := Candidate{Member: 0, ProviderID: "p_200k", AccountID: "a1", BackendModel: "m-200k", ContextTokens: 200_000}
	tiny := Candidate{Member: 1, ProviderID: "p_8k", AccountID: "a2", BackendModel: "m-8k", ContextTokens: 8_000}
	bigCalls := 0
	var seq []string
	outCtx := stCtx.DispatchWithOptions(context.Background(), []Candidate{big, tiny}, DispatchOptions{
		Budget:        2,
		Patience:      10 * time.Second,
		RequestTokens: 50_000,
		Sleep: func(_ context.Context, d time.Duration) error {
			clkCtx.Advance(d)
			return nil
		},
	}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
		seq = append(seq, c.ProviderID)
		if c.ProviderID == "p_200k" {
			bigCalls++
			if bigCalls == 1 {
				e := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
				e.RetryAfter = 2 * time.Second
				return false, e
			}
			if bigCalls == 2 {
				e := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
				e.RetryAfter = 3 * time.Second
				return false, e
			}
			return true, nil
		}
		// Undersized 8k member returns Retry-After 5s on first pass, then fatal 400 if ever retried first.
		if len(seq) == 2 {
			e := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
			e.RetryAfter = 5 * time.Second
			return false, e
		}
		return false, modelgateway.NewError(modelgateway.ErrorBadRequest, 400, nil)
	})
	if outCtx.Err != nil || !outCtx.Wrote {
		t.Fatalf("expected 200k member to be tried ahead of 8k member when both became eligible: out=%+v seq=%v", outCtx, seq)
	}
	if len(seq) != 4 || seq[3] != "p_200k" {
		t.Fatalf("unexpected retry sequence: %v, want [p_200k p_8k p_200k p_200k]", seq)
	}
}
