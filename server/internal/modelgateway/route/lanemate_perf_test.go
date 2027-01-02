package route

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

func refLaneMate(s *State, cs []Candidate, i int, gave map[string]bool, reqTokens int64) int {
	who := cs[i].Who()
	if gave[who] || s.ready(cs[i]) {
		return -1
	}
	curFits := reqTokens <= 0 || cs[i].ContextTokens <= 0 || cs[i].ContextTokens >= reqTokens
	for j := i + 1; j < len(cs); j++ {
		if cs[j].Who() != who && s.ready(cs[j]) {
			if curFits && cs[j].ContextTokens > 0 && cs[j].ContextTokens < reqTokens {
				continue
			}
			return j
		}
	}
	return -1
}

func assertZeroLeakedLanes(t *testing.T, s *State) {
	t.Helper()
	s.lanes.mu.Lock()
	defer s.lanes.mu.Unlock()
	for who, ln := range s.lanes.m {
		if ln.busy != 0 || len(ln.queue) != 0 {
			t.Fatalf("leaked lane %q: busy=%d queued=%d", who, ln.busy, len(ln.queue))
		}
	}
	if len(s.lanes.m) != 0 {
		t.Fatalf("leaked empty lane map entries: len=%d", len(s.lanes.m))
	}
}

func TestLaneMateBoundaryMatrixAndDifferentialParity(t *testing.T) {
	baseNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("gave_prevents_second_give_way_same_account", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 10 * time.Millisecond, RPMWait: time.Second}.withDefaults())
		cA := Candidate{Member: 0, ProviderID: "p", AccountID: "a", Limits: Limits{MaxConcurrency: 1}}
		cB := Candidate{Member: 1, ProviderID: "p", AccountID: "b", Limits: Limits{MaxConcurrency: 1}}
		cC := Candidate{Member: 2, ProviderID: "p", AccountID: "c", Limits: Limits{MaxConcurrency: 1}}

		relA, err := st.acquire(context.Background(), cA)
		if err != nil {
			t.Fatal(err)
		}
		var tried []string
		retryErr := modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, http.StatusBadGateway, nil)
		retryErr.NoRest = true
		out := st.DispatchWithOptions(context.Background(), []Candidate{cA, cB, cC}, DispatchOptions{Budget: 3}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
			tried = append(tried, c.AccountID)
			if c.AccountID == "b" {
				relA()
				return false, retryErr
			}
			return true, nil
		})
		if out.Err != nil || !slices.Equal(tried, []string{"b", "a"}) {
			t.Fatalf("tried=%v out=%+v, want [b a]", tried, out)
		}
		assertZeroLeakedLanes(t, st)
	})

	t.Run("same_who_different_limits_skips_same_who_and_preserves_ready_mate_for_later", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 5 * time.Millisecond, RPMWait: time.Second}.withDefaults())
		cABusy := Candidate{Member: 0, ProviderID: "p", AccountID: "a", BackendModel: "m1", Limits: Limits{MaxConcurrency: 1}}
		cCBusy := Candidate{Member: 1, ProviderID: "p", AccountID: "c", BackendModel: "m1", Limits: Limits{MaxConcurrency: 1}}
		cAReady := Candidate{Member: 2, ProviderID: "p", AccountID: "a", BackendModel: "m2", Limits: Limits{MaxConcurrency: 2}}
		cBReady := Candidate{Member: 3, ProviderID: "p", AccountID: "b", BackendModel: "m1", Limits: Limits{MaxConcurrency: 1}}

		relA, err := st.acquire(context.Background(), cABusy)
		if err != nil {
			t.Fatal(err)
		}
		defer relA()
		relC, err := st.acquire(context.Background(), cCBusy)
		if err != nil {
			t.Fatal(err)
		}
		defer relC()

		cands := []Candidate{cABusy, cCBusy, cAReady, cBReady}
		gave := map[string]bool{}
		var pr passReadiness

		j0 := pr.laneMate(st, cands, 0, gave, 0)
		want0 := refLaneMate(st, cands, 0, gave, 0)
		if j0 != want0 || j0 != 3 {
			t.Fatalf("i=0: got=%d want=%d (expected 3=b)", j0, want0)
		}
		gave[cands[0].Who()] = true
		mate := cands[j0]
		copy(cands[1:j0+1], cands[0:j0])
		cands[0] = mate
		pr.onPromote(0, j0)

		j1 := pr.laneMate(st, cands, 1, gave, 0)
		want1 := refLaneMate(st, cands, 1, gave, 0)
		if j1 != want1 || j1 != -1 {
			t.Fatalf("i=1: got=%d want=%d (expected -1 due to gave[p/a])", j1, want1)
		}

		j2 := pr.laneMate(st, cands, 2, gave, 0)
		want2 := refLaneMate(st, cands, 2, gave, 0)
		if j2 != want2 || j2 != 3 {
			t.Fatalf("i=2: got=%d want=%d (expected 3=cAReady)", j2, want2)
		}
	})

	t.Run("same_who_only_ready_mates_returns_no_mate", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 5 * time.Millisecond}.withDefaults())
		cBusy := Candidate{Member: 0, ProviderID: "p", AccountID: "a", BackendModel: "m1", Limits: Limits{MaxConcurrency: 1}}
		cReady := Candidate{Member: 1, ProviderID: "p", AccountID: "a", BackendModel: "m2", Limits: Limits{MaxConcurrency: 2}}
		rel, err := st.acquire(context.Background(), cBusy)
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
		cs := []Candidate{cBusy, cBusy, cReady, cReady}
		var pr passReadiness
		for i := range 2 {
			got := pr.laneMate(st, cs, i, nil, 0)
			want := refLaneMate(st, cs, i, nil, 0)
			if got != want || got != -1 {
				t.Fatalf("i=%d got=%d want=%d", i, got, want)
			}
		}
	})

	t.Run("roomy_split_boundary_matrix", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 5 * time.Millisecond, RPMWait: time.Second}.withDefaults())

		fitBusy := Candidate{Member: 0, ProviderID: "p", AccountID: "fit_busy", ContextTokens: 200_000, Limits: Limits{MaxRPM: 1}}
		smallBusy := Candidate{Member: 1, ProviderID: "p", AccountID: "small_busy", ContextTokens: 8_000, Limits: Limits{MaxRPM: 1}}
		smallReady := Candidate{Member: 2, ProviderID: "p", AccountID: "small_ready", ContextTokens: 8_000, Limits: Limits{MaxRPM: 2}}
		unknownReady := Candidate{Member: 3, ProviderID: "p", AccountID: "unk_ready", ContextTokens: 0, Limits: Limits{MaxRPM: 2}}
		fitReady := Candidate{Member: 4, ProviderID: "p", AccountID: "fit_ready", ContextTokens: 128_000, Limits: Limits{MaxRPM: 2}}

		for _, c := range []Candidate{fitBusy, smallBusy} {
			rel, err := st.acquire(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			rel()
		}

		cases := []struct {
			name      string
			cands     []Candidate
			reqTokens int64
			wantIdx   int
		}{
			{"cur_fits_skips_small_ready_picks_fit_ready", []Candidate{fitBusy, smallReady, fitReady}, 50_000, 2},
			{"cur_fits_accepts_unknown_ctx_zero", []Candidate{fitBusy, smallReady, unknownReady}, 50_000, 2},
			{"cur_fits_no_fitting_mate", []Candidate{fitBusy, smallReady}, 50_000, -1},
			{"cur_too_small_accepts_small_ready_mate", []Candidate{smallBusy, smallReady, fitReady}, 50_000, 1},
			{"req_tokens_zero_accepts_any_ready", []Candidate{fitBusy, smallReady, fitReady}, 0, 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var pr passReadiness
				got := pr.laneMate(st, tc.cands, 0, nil, tc.reqTokens)
				want := refLaneMate(st, tc.cands, 0, nil, tc.reqTokens)
				if got != want || got != tc.wantIdx {
					t.Fatalf("got=%d ref=%d want=%d", got, want, tc.wantIdx)
				}
			})
		}
	})

	t.Run("no_stand_in_protected_across_order_and_dispatch", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 5 * time.Millisecond, RPMWait: time.Second}.withDefaults())
		primary := Candidate{Member: 0, ProviderID: "p", AccountID: "primary", Limits: Limits{MaxRPM: 1}}
		protected := Candidate{Member: 1, ProviderID: "p", AccountID: "protected", NoStandIn: true, Limits: Limits{MaxRPM: 2}}
		fallback := Candidate{Member: 2, ProviderID: "p", AccountID: "fallback", Limits: Limits{MaxRPM: 2}}

		rel, err := st.acquire(context.Background(), primary)
		if err != nil {
			t.Fatal(err)
		}
		rel()

		ordered := st.OrderWithPolicy("grp_nsi", []Candidate{primary, protected, fallback}, "", Policy{
			Strategy:     StrategyOrder,
			AffinityMode: AffinityOff,
		})
		var tried []string
		out := st.DispatchWithOptions(context.Background(), ordered, DispatchOptions{Budget: 2}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
			tried = append(tried, c.AccountID)
			return true, nil
		})
		if out.Err != nil || !slices.Equal(tried, []string{"fallback"}) {
			t.Fatalf("NoStandIn candidate must never be promoted: tried=%v out=%+v", tried, out)
		}
		assertZeroLeakedLanes(t, st)
	})

	t.Run("rpm_window_expiry_and_backward_clock_invalidate_snapshot", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, RPMWait: time.Second}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxRPM: 1}}
		c1 := Candidate{Member: 1, ProviderID: "p", AccountID: "a1", Limits: Limits{MaxRPM: 1}}

		rel0, err := st.acquire(context.Background(), c0)
		if err != nil {
			t.Fatal(err)
		}
		rel0()
		clk.advance(10 * time.Second)
		rel1, err := st.acquire(context.Background(), c1)
		if err != nil {
			t.Fatal(err)
		}
		rel1()

		cands := []Candidate{c0, c1}
		var pr passReadiness
		if got := pr.laneMate(st, cands, 0, nil, 0); got != -1 {
			t.Fatalf("both saturated: got=%d want -1", got)
		}
		clk.advance(rpmSpan - 10*time.Second)
		if got := pr.laneMate(st, cands, 0, nil, 0); got != -1 {
			t.Fatalf("c0 expired first so c0 is ready: got=%d want -1", got)
		}
		if !st.ready(c0) {
			t.Fatal("expected c0 ready after rpmSpan")
		}

		clk.advance(-5 * time.Second)
		if pr.isValid(st, clk.Now()) {
			t.Fatal("backward clock must invalidate passReadiness snapshot")
		}
	})

	t.Run("multi_pass_patience_retry_recovers_after_release", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: 5 * time.Millisecond, RPMWait: time.Second}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxRPM: 1}}
		c1 := Candidate{Member: 1, ProviderID: "p", AccountID: "a1", Limits: Limits{MaxRPM: 1}}

		for _, c := range []Candidate{c0, c1} {
			rel, err := st.acquire(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			rel()
		}

		sleeps := 0
		var tried []string
		out := st.DispatchWithOptions(context.Background(), []Candidate{c0, c1}, DispatchOptions{
			Budget:   2,
			Patience: 2 * time.Minute,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps++
				clk.advance(d)
				return nil
			},
		}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
			tried = append(tried, c.AccountID)
			return true, nil
		})
		if out.Err != nil || sleeps == 0 || !slices.Equal(tried, []string{"a0"}) {
			t.Fatalf("expected recovery on patience pass: sleeps=%d tried=%v out=%+v", sleeps, tried, out)
		}
		assertZeroLeakedLanes(t, st)
	})

	t.Run("concurrent_release_on_later_candidate_invalidates_snapshot_after_wait", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 4, QueueWait: 30 * time.Millisecond}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxConcurrency: 1}}
		c1 := Candidate{Member: 1, ProviderID: "p", AccountID: "a1", Limits: Limits{MaxConcurrency: 1}}
		c2 := Candidate{Member: 2, ProviderID: "p", AccountID: "a2", Limits: Limits{MaxConcurrency: 1}}

		rel0, _ := st.acquire(context.Background(), c0)
		defer rel0()
		rel1, _ := st.acquire(context.Background(), c1)
		defer rel1()
		rel2, _ := st.acquire(context.Background(), c2)

		go func() {
			time.Sleep(10 * time.Millisecond)
			rel2()
		}()

		var tried []string
		out := st.DispatchWithOptions(context.Background(), []Candidate{c0, c1, c2}, DispatchOptions{Budget: 2}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
			tried = append(tried, c.AccountID)
			return true, nil
		})
		if out.Err != nil || !slices.Equal(tried, []string{"a2"}) {
			t.Fatalf("expected c2 to be promoted once released during wait on c0: tried=%v out=%+v", tried, out)
		}
	})

	t.Run("randomized_differential_parity_200_trials", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(20270102, 9001)) //nolint:gosec // deterministic PRNG for differential test
		for trial := range 200 {
			clk := &fakeClock{now: baseNow}
			st := newState(Options{Clock: clk, QueueLimit: 1, QueueWait: time.Millisecond, RPMWait: time.Second}.withDefaults())
			n := 2 + rng.IntN(25)
			numAccts := 2 + rng.IntN(12)
			reqTokens := int64(0)
			if rng.IntN(2) == 0 {
				reqTokens = int64([]int{8_000, 32_000, 128_000}[rng.IntN(3)])
			}
			cs := make([]Candidate, n)
			var rels []func()
			for i := range n {
				acctIdx := rng.IntN(numAccts)
				limConc := []int{0, 1, 2}[rng.IntN(3)]
				limRPM := []int{0, 1, 2}[rng.IntN(3)]
				ctxTok := []int64{0, 4_000, 32_000, 200_000}[rng.IntN(4)]
				cs[i] = Candidate{
					Member:        i,
					ProviderID:    fmt.Sprintf("p%d", acctIdx%3),
					AccountID:     fmt.Sprintf("a%d", acctIdx),
					BackendModel:  fmt.Sprintf("m%d", i%2),
					ContextTokens: ctxTok,
					Limits:        Limits{MaxConcurrency: limConc, MaxRPM: limRPM},
				}
			}
			for i := range n {
				if rng.IntN(3) == 0 && cs[i].Limits.MaxConcurrency > 0 {
					if rel, err := st.lanes.take(context.Background(), cs[i].Who(), cs[i].Limits.MaxConcurrency, 1, time.Millisecond); err == nil {
						rels = append(rels, rel)
					}
				}
				if rng.IntN(3) == 0 && cs[i].Limits.MaxRPM > 0 {
					_, _ = st.rpms.reserve(cs[i].Who(), cs[i].Limits.MaxRPM, time.Second, clk.Now())
				}
			}

			candsFast := slices.Clone(cs)
			candsRef := slices.Clone(cs)
			gaveFast := map[string]bool{}
			gaveRef := map[string]bool{}
			var pr passReadiness

			for i := range n {
				gotJ := pr.laneMate(st, candsFast, i, gaveFast, reqTokens)
				wantJ := refLaneMate(st, candsRef, i, gaveRef, reqTokens)
				if gotJ != wantJ {
					for _, rel := range rels {
						rel()
					}
					t.Fatalf("trial %d step %d: laneMate=%d ref=%d (reqTokens=%d)", trial, i, gotJ, wantJ, reqTokens)
				}
				if gotJ > i {
					gaveFast[candsFast[i].Who()] = true
					mate := candsFast[gotJ]
					copy(candsFast[i+1:gotJ+1], candsFast[i:gotJ])
					candsFast[i] = mate
					pr.onPromote(i, gotJ)

					gaveRef[candsRef[i].Who()] = true
					mateRef := candsRef[wantJ]
					copy(candsRef[i+1:wantJ+1], candsRef[i:wantJ])
					candsRef[i] = mateRef
				}
				if rng.IntN(6) == 0 {
					clk.advance(time.Duration(rng.IntN(70)) * time.Second)
				}
				if rng.IntN(8) == 0 && len(rels) > 0 {
					rels[len(rels)-1]()
					rels = rels[:len(rels)-1]
				}
			}
			for _, rel := range rels {
				rel()
			}
		}
	})
}

func TestDispatchCancelledContextMidWaitAndFallback(t *testing.T) {
	baseNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("pre_cancelled_large_saturated_group", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, RPMWait: time.Second}.withDefaults())
		cs := make([]Candidate, 1000)
		for i := range cs {
			cs[i] = Candidate{
				Member:     i,
				ProviderID: "p",
				AccountID:  fmt.Sprintf("a_%04d", i),
				Limits:     Limits{MaxConcurrency: 1, MaxRPM: 1},
			}
			rel, err := st.acquire(context.Background(), cs[i])
			if err != nil {
				t.Fatal(err)
			}
			rel()
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		out := st.DispatchWithOptions(ctx, cs, DispatchOptions{Budget: 3}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			t.Fatal("must not call try on cancelled context")
			return false, nil
		})
		if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected ErrorClientAborted, got %+v", out)
		}
		assertZeroLeakedLanes(t, st)
	})

	t.Run("cancelled_during_concurrency_queue_wait", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, QueueLimit: 8, QueueWait: 5 * time.Second}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxConcurrency: 1}}
		c1 := Candidate{Member: 1, ProviderID: "p", AccountID: "a1", Limits: Limits{MaxConcurrency: 1}}

		rel0, err := st.acquire(context.Background(), c0)
		if err != nil {
			t.Fatal(err)
		}
		rel1, err := st.acquire(context.Background(), c1)
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		out := st.DispatchWithOptions(ctx, []Candidate{c0, c1}, DispatchOptions{Budget: 2}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			t.Fatal("must not call try when cancelled during queue wait")
			return false, nil
		})
		elapsed := time.Since(start)
		if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected ErrorClientAborted, got %+v", out)
		}
		if elapsed > time.Second {
			t.Fatalf("cancelled queue wait took too long: %v", elapsed)
		}
		rel0()
		rel1()
		assertZeroLeakedLanes(t, st)
	})

	t.Run("cancelled_during_rpm_wait_gives_back_reservation_and_lane", func(t *testing.T) {
		st := newState(Options{QueueLimit: 8, QueueWait: 5 * time.Second, RPMWait: 2 * time.Minute}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxConcurrency: 1, MaxRPM: 1}}

		rel0, err := st.acquire(context.Background(), c0)
		if err != nil {
			t.Fatal(err)
		}
		rel0()

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		out := st.DispatchWithOptions(ctx, []Candidate{c0}, DispatchOptions{Budget: 1}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			t.Fatal("must not call try when cancelled during rpm wait")
			return false, nil
		})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("cancelled rpm wait took too long: %v", elapsed)
		}
		if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected ErrorClientAborted, got %+v", out)
		}
		assertZeroLeakedLanes(t, st)
		st.rpms.mu.Lock()
		rpmLen := len(st.rpms.m[c0.Who()])
		st.rpms.mu.Unlock()
		if rpmLen != 1 {
			t.Fatalf("cancelled rpm wait leaked reservation: len=%d want 1", rpmLen)
		}
	})

	t.Run("cancelled_between_fallback_candidates", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxConcurrency: 1}}
		c1 := Candidate{Member: 1, ProviderID: "p", AccountID: "a1", Limits: Limits{MaxConcurrency: 1}}

		ctx, cancel := context.WithCancel(context.Background())
		tried := 0
		out := st.DispatchWithOptions(ctx, []Candidate{c0, c1}, DispatchOptions{Budget: 2}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			tried++
			cancel()
			return false, modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, http.StatusBadGateway, nil)
		})
		if tried != 1 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected immediate abort before c1: tried=%d out=%+v", tried, out)
		}
		assertZeroLeakedLanes(t, st)
	})

	t.Run("cancelled_during_patience_sleep", func(t *testing.T) {
		clk := &fakeClock{now: baseNow}
		st := newState(Options{Clock: clk, RPMWait: time.Second}.withDefaults())
		c0 := Candidate{Member: 0, ProviderID: "p", AccountID: "a0", Limits: Limits{MaxRPM: 1}}
		rel, err := st.acquire(context.Background(), c0)
		if err != nil {
			t.Fatal(err)
		}
		rel()

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(15 * time.Millisecond)
			cancel()
		}()
		out := st.DispatchWithOptions(ctx, []Candidate{c0}, DispatchOptions{
			Budget:   1,
			Patience: 5 * time.Minute,
		}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
			t.Fatal("must not call try after cancelled sleep")
			return false, nil
		})
		if out.Tried != 0 || modelgateway.Classify(out.Err) != modelgateway.ErrorClientAborted {
			t.Fatalf("expected ErrorClientAborted, got %+v", out)
		}
		assertZeroLeakedLanes(t, st)
	})
}

func TestRegistryLockFreeConcurrencyAndIsolation(t *testing.T) {
	reg := NewRegistry(Options{})
	const numExisting = 32
	for i := range numExisting {
		reg.Tenant(fmt.Sprintf("tnt_init_%02d", i))
	}

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 200 {
				existKey := fmt.Sprintf("tnt_init_%02d", (id+i)%numExisting)
				st1 := reg.Tenant(existKey)
				st2 := reg.PeekTenant(existKey)
				if st1 == nil || st1 != st2 {
					t.Errorf("inconsistent existing tenant %s: %p vs %p", existKey, st1, st2)
				}
				if got := reg.PeekTenant(fmt.Sprintf("tnt_ghost_%d_%d", id, i)); got != nil {
					t.Errorf("PeekTenant allocated ghost tenant")
				}
				dynKey := fmt.Sprintf("tnt_dyn_%02d", (id*7+i)%24)
				stA := reg.Tenant(dynKey)
				stB := reg.Tenant(dynKey)
				if stA == nil || stA != stB {
					t.Errorf("dynamic tenant %s not stable: %p vs %p", dynKey, stA, stB)
				}
			}
		}(g)
	}
	wg.Wait()

	if reg.PeekTenant("tnt_never_created") != nil {
		t.Fatal("PeekTenant leaked entry")
	}
	reg.mu.Lock()
	gotTenants := len(reg.tenants)
	reg.mu.Unlock()
	if gotTenants != numExisting+24 {
		t.Fatalf("tenant count=%d want %d", gotTenants, numExisting+24)
	}
}

func assertUsageListInvariants(t *testing.T, u *usageTrack) {
	t.Helper()
	u.mu.RLock()
	defer u.mu.RUnlock()
	if len(u.m) > maxStatEntries {
		t.Fatalf("usage map len=%d exceeds %d", len(u.m), maxStatEntries)
	}
	seen := 0
	var prev *usageEntry
	for cur := u.head; cur != nil; cur = cur.next {
		if cur.prev != prev {
			t.Fatalf("usage list broken prev pointer at key %q", cur.key)
		}
		if got, ok := u.m[cur.key]; !ok || got != cur {
			t.Fatalf("usage list node %q missing or mismatched in map", cur.key)
		}
		prev = cur
		seen++
		if seen > maxStatEntries+1 {
			t.Fatal("usage list cycle detected")
		}
	}
	if prev != u.tail {
		t.Fatal("usage tail pointer mismatch")
	}
	if seen != len(u.m) {
		t.Fatalf("usage list len=%d != map len=%d", seen, len(u.m))
	}
}

func assertSpeedListInvariants(t *testing.T, st *speedTrack) {
	t.Helper()
	st.mu.RLock()
	defer st.mu.RUnlock()
	if len(st.m) > maxStatEntries {
		t.Fatalf("speed map len=%d exceeds %d", len(st.m), maxStatEntries)
	}
	seen := 0
	var prev *speedEntry
	for cur := st.head; cur != nil; cur = cur.next {
		if cur.prev != prev {
			t.Fatalf("speed list broken prev pointer at key %q", cur.key)
		}
		if got, ok := st.m[cur.key]; !ok || got != cur {
			t.Fatalf("speed list node %q missing or mismatched in map", cur.key)
		}
		prev = cur
		seen++
		if seen > maxStatEntries+1 {
			t.Fatal("speed list cycle detected")
		}
	}
	if prev != st.tail {
		t.Fatal("speed tail pointer mismatch")
	}
	if seen != len(st.m) {
		t.Fatalf("speed list len=%d != map len=%d", seen, len(st.m))
	}
}

func TestStatEvictionLRUInvariantsAndExpiry(t *testing.T) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("usage_lru_bounds_refresh_and_expiry", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		cands := prefillCandidates("u", maxStatEntries+200)

		for i := range maxStatEntries {
			clk.advance(time.Millisecond)
			st.RecordUsage(cands[i], 100)
		}
		assertUsageListInvariants(t, &st.usage)

		clk.advance(time.Millisecond)
		st.RecordUsage(cands[0], 50)
		assertUsageListInvariants(t, &st.usage)

		clk.advance(time.Millisecond)
		st.RecordUsage(cands[maxStatEntries], 100)
		assertUsageListInvariants(t, &st.usage)

		st.usage.mu.RLock()
		_, keptRefreshed := st.usage.m[cands[0].Who()]
		_, evictedOldest := st.usage.m[cands[1].Who()]
		_, insertedNewest := st.usage.m[cands[maxStatEntries].Who()]
		st.usage.mu.RUnlock()
		if !keptRefreshed {
			t.Fatal("recently refreshed usage entry cands[0] was erroneously evicted")
		}
		if evictedOldest {
			t.Fatal("oldest untouched usage entry cands[1] was not evicted")
		}
		if !insertedNewest {
			t.Fatal("newly inserted usage entry missing")
		}

		clk.advance(4*usageHalfLife + time.Minute)
		st.RecordUsage(cands[maxStatEntries+1], 100)
		assertUsageListInvariants(t, &st.usage)
		st.usage.mu.RLock()
		remaining := len(st.usage.m)
		st.usage.mu.RUnlock()
		if remaining != 1 {
			t.Fatalf("expected all expired usage entries pruned, got len=%d", remaining)
		}
	})

	t.Run("speed_lru_bounds_refresh_and_expiry", func(t *testing.T) {
		clk := &fakeClock{now: base}
		st := newState(Options{Clock: clk}.withDefaults())
		cands := prefillCandidates("s", maxStatEntries+200)

		for i := range maxStatEntries {
			clk.advance(time.Millisecond)
			st.RecordSpeed(cands[i], 200*time.Millisecond, 100, time.Second)
		}
		assertSpeedListInvariants(t, &st.speeds)

		clk.advance(time.Millisecond)
		st.RecordSpeed(cands[0], 100*time.Millisecond, 200, time.Second)
		assertSpeedListInvariants(t, &st.speeds)

		clk.advance(time.Millisecond)
		st.RecordSpeed(cands[maxStatEntries], 150*time.Millisecond, 100, time.Second)
		assertSpeedListInvariants(t, &st.speeds)

		st.speeds.mu.RLock()
		_, keptRefreshed := st.speeds.m[modelKey(cands[0].Who(), cands[0].BackendModel)]
		_, evictedOldest := st.speeds.m[modelKey(cands[1].Who(), cands[1].BackendModel)]
		_, insertedNewest := st.speeds.m[modelKey(cands[maxStatEntries].Who(), cands[maxStatEntries].BackendModel)]
		st.speeds.mu.RUnlock()
		if !keptRefreshed {
			t.Fatal("recently refreshed speed entry cands[0] was erroneously evicted")
		}
		if evictedOldest {
			t.Fatal("oldest untouched speed entry cands[1] was not evicted")
		}
		if !insertedNewest {
			t.Fatal("newly inserted speed entry missing")
		}

		clk.advance(2*speedHalfLife + time.Minute)
		st.RecordSpeed(cands[maxStatEntries+1], 120*time.Millisecond, 100, time.Second)
		assertSpeedListInvariants(t, &st.speeds)
		st.speeds.mu.RLock()
		remaining := len(st.speeds.m)
		st.speeds.mu.RUnlock()
		if remaining != 1 {
			t.Fatalf("expected all expired speed entries pruned, got len=%d", remaining)
		}
	})
}

func TestOrderWithPolicyLargeStrategiesParityAndConcurrency(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	const n = 200
	cs := buildBenchCandidates(n)
	for i := range cs {
		cs[i].Weight = int32(1 + (i % 5))
	}
	origCopy := slices.Clone(cs)

	st := newState(Options{Clock: fixedClock(now)}.withDefaults())
	for i := range n {
		st.RecordUsage(cs[i], int64((n-i)*100))
		if i == n-1 {
			st.RecordSpeed(cs[i], 10*time.Millisecond, 1000, time.Second)
		} else {
			st.RecordSpeed(cs[i], time.Duration(500+(n-i)*2)*time.Millisecond, 100, time.Second)
		}
		if i%10 == 0 {
			st.Failed(cs[i], modelgateway.ErrorRateLimited, 10*time.Minute)
		}
	}

	outLeast := st.OrderWithPolicy("g_lu", cs, "", Policy{Strategy: StrategyLeastUsed, AffinityMode: AffinityOff, SinkMode: SinkKeep})
	if len(outLeast) != n || outLeast[0].AccountID != cs[n-1].AccountID {
		t.Fatalf("least_used first=%s want %s", outLeast[0].AccountID, cs[n-1].AccountID)
	}
	if !slices.Equal(cs, origCopy) {
		t.Fatal("OrderWithPolicy mutated input slice for least_used")
	}

	outFast := st.OrderWithPolicy("g_fast", cs, "", Policy{Strategy: StrategyFastest, AffinityMode: AffinityOff, SinkMode: SinkKeep})
	if len(outFast) != n || outFast[0].AccountID != cs[n-1].AccountID {
		t.Fatalf("fastest first=%s want %s", outFast[0].AccountID, cs[n-1].AccountID)
	}
	for i := n - 20; i < n; i++ {
		if _, resting := st.RestOf(outFast[i]); !resting {
			t.Fatalf("expected resting candidate at tail pos %d, got %s", i, outFast[i].AccountID)
		}
	}
	if !slices.Equal(cs, origCopy) {
		t.Fatal("OrderWithPolicy mutated input slice for fastest")
	}

	outRot1 := st.OrderWithPolicy("g_rot", cs, "", Policy{Strategy: StrategyRotate, AffinityMode: AffinityOff, SinkMode: SinkKeep})
	outRot2 := st.OrderWithPolicy("g_rot", cs, "", Policy{Strategy: StrategyRotate, AffinityMode: AffinityOff, SinkMode: SinkKeep})
	if outRot1[0].AccountID == outRot2[0].AccountID {
		t.Fatalf("rotate did not advance: %s == %s", outRot1[0].AccountID, outRot2[0].AccountID)
	}
	for i := n - 20; i < n; i++ {
		if _, resting := st.RestOf(outRot2[i]); !resting {
			t.Fatalf("rotate resting candidate not at tail pos %d: %s", i, outRot2[i].AccountID)
		}
	}
	if !slices.Equal(cs, origCopy) {
		t.Fatal("OrderWithPolicy mutated input slice for rotate")
	}

	outW := st.OrderWithPolicy("g_wrr", cs, "", Policy{Strategy: StrategyWeighted, AffinityMode: AffinityOff, SinkMode: SinkKeep})
	if len(outW) != n {
		t.Fatalf("weighted len=%d want %d", len(outW), n)
	}
	if _, resting := st.RestOf(outW[0]); resting {
		t.Fatalf("weighted picked resting candidate %s", outW[0].AccountID)
	}
	if !slices.Equal(cs, origCopy) {
		t.Fatal("OrderWithPolicy mutated input slice for weighted")
	}

	var wg sync.WaitGroup
	strategies := []string{StrategyFastest, StrategyLeastUsed, StrategyWeighted, StrategyRotate}
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 100 {
				c := cs[(id*13+i)%n]
				switch i % 4 {
				case 0:
					st.RecordUsage(c, 500)
				case 1:
					st.RecordSpeed(c, 150*time.Millisecond, 100, time.Second)
				case 2:
					st.Failed(c, modelgateway.ErrorRateLimited, time.Minute)
				case 3:
					st.Served(c)
				}
				out := st.OrderWithPolicy("g_race", cs, "", Policy{
					Strategy:     strategies[(id+i)%len(strategies)],
					AffinityMode: AffinityOff,
					SinkMode:     SinkSink,
				})
				if len(out) != n {
					t.Errorf("unexpected len=%d", len(out))
				}
			}
		}(g)
	}
	wg.Wait()
}
