package gateway

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

type vkClampCall struct {
	tenantID     string
	virtualKeyID string
	dayStart     time.Time
	monthStart   time.Time
	asOf         time.Time
}

type vkClampStore struct {
	mu           sync.Mutex
	calls        []vkClampCall
	dailyUsage   BudgetWindowUsage
	monthlyUsage BudgetWindowUsage
	onFetch      func(call vkClampCall)
}

func (s *vkClampStore) GetProjectBudgetAndUsage(_ context.Context, _, _ string, _, _, _ time.Time) (BudgetLimit, BudgetWindowUsage, error) {
	return BudgetLimit{}, BudgetWindowUsage{}, nil
}

func (s *vkClampStore) GetVirtualKeyUsageWindow(_ context.Context, tenantID, virtualKeyID string, dayStart, monthStart, asOf time.Time) (BudgetWindowUsage, error) {
	call := vkClampCall{
		tenantID:     tenantID,
		virtualKeyID: virtualKeyID,
		dayStart:     dayStart,
		monthStart:   monthStart,
		asOf:         asOf,
	}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	cb := s.onFetch
	daily := s.dailyUsage
	monthly := s.monthlyUsage
	s.mu.Unlock()
	if cb != nil {
		cb(call)
	}
	if monthStart.Equal(dayStart) {
		return daily, nil
	}
	return monthly, nil
}

func (s *vkClampStore) snapshotCalls() []vkClampCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]vkClampCall, len(s.calls))
	copy(out, s.calls)
	return out
}

func TestBudgetGuardVirtualKeyDailyOnlyClampMatrix(t *testing.T) {
	midMonth := time.Date(2027, 1, 15, 14, 30, 0, 0, time.UTC)
	midDayStart := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	midMonthStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	firstOfMonth := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	firstDayStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name           string
		now            time.Time
		caller         ModelCaller
		wantDayStart   time.Time
		wantMonthStart time.Time
		wantHasMonthly bool
	}{
		{
			name: "daily_usd_only_mid_month_clamps_to_day_start",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:       Upstream{TenantID: "tnt_1"},
				VirtualKeyID:   "mvk_1",
				BudgetUSDDaily: f64p(10.0),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midDayStart,
			wantHasMonthly: false,
		},
		{
			name: "daily_tokens_only_mid_month_clamps_to_day_start",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:          Upstream{TenantID: "tnt_1"},
				VirtualKeyID:      "mvk_2",
				BudgetTokensDaily: i64p(100_000),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midDayStart,
			wantHasMonthly: false,
		},
		{
			name: "daily_usd_and_tokens_without_monthly_clamps",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:          Upstream{TenantID: "tnt_1"},
				VirtualKeyID:      "mvk_3",
				BudgetUSDDaily:    f64p(10.0),
				BudgetTokensDaily: i64p(100_000),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midDayStart,
			wantHasMonthly: false,
		},
		{
			name: "zero_monthly_with_positive_daily_clamps",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:         Upstream{TenantID: "tnt_1"},
				VirtualKeyID:     "mvk_4",
				BudgetUSDDaily:   f64p(10.0),
				BudgetUSDMonthly: f64p(0.0),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midDayStart,
			wantHasMonthly: false,
		},
		{
			name: "monthly_only_mid_month_uses_month_start",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:         Upstream{TenantID: "tnt_1"},
				VirtualKeyID:     "mvk_5",
				BudgetUSDMonthly: f64p(200.0),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midMonthStart,
			wantHasMonthly: true,
		},
		{
			name: "daily_and_monthly_mid_month_uses_month_start",
			now:  midMonth,
			caller: ModelCaller{
				Upstream:         Upstream{TenantID: "tnt_1"},
				VirtualKeyID:     "mvk_6",
				BudgetUSDDaily:   f64p(10.0),
				BudgetUSDMonthly: f64p(200.0),
			},
			wantDayStart:   midDayStart,
			wantMonthStart: midMonthStart,
			wantHasMonthly: true,
		},
		{
			name: "daily_only_first_of_month_marks_has_monthly_true",
			now:  firstOfMonth,
			caller: ModelCaller{
				Upstream:       Upstream{TenantID: "tnt_1"},
				VirtualKeyID:   "mvk_7",
				BudgetUSDDaily: f64p(10.0),
			},
			wantDayStart:   firstDayStart,
			wantMonthStart: firstDayStart,
			wantHasMonthly: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &fakeClock{now: tc.now}
			st := &vkClampStore{
				dailyUsage:   BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0, TokensDaily: 100},
				monthlyUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 20.0, TokensDaily: 100},
			}
			guard := NewBudgetGuard(st, clk)
			dec, err := guard.CheckAndAcquire(t.Context(), tc.caller)
			if err != nil || !dec.Allowed {
				t.Fatalf("CheckAndAcquire = (%+v, %v), want allowed", dec, err)
			}
			dec.Release()

			calls := st.snapshotCalls()
			if len(calls) != 1 {
				t.Fatalf("calls = %d, want 1", len(calls))
			}
			if !calls[0].dayStart.Equal(tc.wantDayStart) {
				t.Fatalf("dayStart = %v, want %v", calls[0].dayStart, tc.wantDayStart)
			}
			if !calls[0].monthStart.Equal(tc.wantMonthStart) {
				t.Fatalf("monthStart = %v, want %v", calls[0].monthStart, tc.wantMonthStart)
			}
			key := budgetScopeKey{tenantID: tc.caller.TenantID, scopeID: tc.caller.VirtualKeyID}
			sh := &guard.vk.shards[guard.vk.shardIndex(key)]
			sh.mu.Lock()
			entry := sh.cache.entries[key]
			hasMonthly := entry != nil && entry.hasMonthly
			sh.mu.Unlock()
			if hasMonthly != tc.wantHasMonthly {
				t.Fatalf("cached hasMonthly = %v, want %v", hasMonthly, tc.wantHasMonthly)
			}

			if tc.wantHasMonthly {
				upgraded := tc.caller
				upgraded.BudgetUSDMonthly = f64p(200.0)
				dec2, err := guard.CheckAndAcquire(t.Context(), upgraded)
				if err != nil || !dec2.Allowed {
					t.Fatalf("second CheckAndAcquire = (%+v, %v), want allowed", dec2, err)
				}
				dec2.Release()
				if got := len(st.snapshotCalls()); got != 1 {
					t.Fatalf("calls after monthly check when already hasMonthly = %d, want 1 (cache hit)", got)
				}
			}
		})
	}
}

func TestBudgetGuardVirtualKeyDynamicMonthlyUpgradeAndPendingSpend(t *testing.T) {
	now := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: now}

	st := &vkClampStore{
		dailyUsage:   BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 2.0, TokensDaily: 1000},
		monthlyUsage: BudgetWindowUsage{USDDaily: 2.0, USDMonthly: 48.0, TokensDaily: 1000},
	}
	guard := NewBudgetGuard(st, clk)

	dailyOnly := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1"},
		VirtualKeyID:   "mvk_upgrade",
		BudgetUSDDaily: f64p(10.0),
	}

	d1, err := guard.CheckAndAcquire(t.Context(), dailyOnly)
	if err != nil || !d1.Allowed {
		t.Fatalf("d1 = (%+v, %v), want allowed", d1, err)
	}
	d1.Release()

	clk.now = clk.now.Add(2 * time.Second)
	d2, err := guard.CheckAndAcquire(t.Context(), dailyOnly)
	if err != nil || !d2.Allowed {
		t.Fatalf("d2 = (%+v, %v), want allowed", d2, err)
	}
	d2.Release()
	if got := len(st.snapshotCalls()); got != 1 {
		t.Fatalf("daily-only cache hit expected 1 DB call, got %d", got)
	}

	finishPending := guard.BeginPendingSpend("tnt_1", "", "mvk_upgrade", clk.now, 3.0, 500)
	defer finishPending(true)

	clk.now = clk.now.Add(2 * time.Second)
	withMonthly := dailyOnly
	withMonthly.BudgetUSDMonthly = f64p(50.0)
	d3, err := guard.CheckAndAcquire(t.Context(), withMonthly)
	if err != nil {
		t.Fatalf("d3 error: %v", err)
	}
	if d3.Allowed || d3.HTTPStatus != 429 || d3.ErrCode != errs.CodeQuotaExceeded || d3.Reason != "virtual_key_budget_exceeded" {
		t.Fatalf("d3 = %+v, want virtual_key_budget_exceeded (48.0 DB + 3.0 pending >= 50.0)", d3)
	}

	calls := st.snapshotCalls()
	if len(calls) != 2 {
		t.Fatalf("expected 2 DB calls (daily-only + monthly upgrade miss), got %d", len(calls))
	}
	if !calls[0].monthStart.Equal(dayStart) {
		t.Fatalf("call[0].monthStart = %v, want clamped %v", calls[0].monthStart, dayStart)
	}
	if !calls[1].monthStart.Equal(monthStart) {
		t.Fatalf("call[1].monthStart = %v, want full %v", calls[1].monthStart, monthStart)
	}

	clk.now = clk.now.Add(2 * time.Second)
	d4, err := guard.CheckAndAcquire(t.Context(), dailyOnly)
	if err != nil || !d4.Allowed {
		t.Fatalf("d4 = (%+v, %v), want allowed (2.0+3.0 < 10.0)", d4, err)
	}
	d4.Release()
	if got := len(st.snapshotCalls()); got != 2 {
		t.Fatalf("post-upgrade cache hit expected 2 total DB calls, got %d", got)
	}
}

func TestBudgetGuardVirtualKeyConcurrentDailyAndMonthlySingleflightNonDowngrade(t *testing.T) {
	now := time.Date(2027, 1, 25, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2027, 1, 25, 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := newAtomicBenchClock(now)

	dailyStarted := make(chan struct{})
	releaseDaily := make(chan struct{})
	monthlyDone := make(chan struct{})
	var monthlyCalls atomic.Int32
	var dailyCalls atomic.Int32

	st := &vkClampStore{
		dailyUsage:   BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 1.0, TokensDaily: 100},
		monthlyUsage: BudgetWindowUsage{USDDaily: 1.0, USDMonthly: 95.0, TokensDaily: 100},
		onFetch: func(call vkClampCall) {
			if call.monthStart.Equal(dayStart) {
				if dailyCalls.Add(1) == 1 {
					close(dailyStarted)
					<-releaseDaily
				}
			} else if call.monthStart.Equal(monthStart) {
				monthlyCalls.Add(1)
			}
		},
	}
	guard := NewBudgetGuard(st, clk)

	dailyCaller := ModelCaller{
		Upstream:       Upstream{TenantID: "tnt_1"},
		VirtualKeyID:   "mvk_race",
		BudgetUSDDaily: f64p(10.0),
	}
	monthlyCaller := ModelCaller{
		Upstream:         Upstream{TenantID: "tnt_1"},
		VirtualKeyID:     "mvk_race",
		BudgetUSDDaily:   f64p(10.0),
		BudgetUSDMonthly: f64p(100.0),
	}

	var dailyDec BudgetDecision
	var dailyErr error
	dailyFinished := make(chan struct{})
	go func() {
		defer close(dailyFinished)
		dailyDec, dailyErr = guard.CheckAndAcquire(t.Context(), dailyCaller)
	}()

	<-dailyStarted

	var monthlyDec BudgetDecision
	var monthlyErr error
	go func() {
		defer close(monthlyDone)
		monthlyDec, monthlyErr = guard.CheckAndAcquire(t.Context(), monthlyCaller)
	}()

	<-monthlyDone
	if monthlyErr != nil || !monthlyDec.Allowed || !monthlyDec.ThresholdWarning || monthlyDec.ThresholdScope != "virtual_key" {
		t.Fatalf("monthlyDec = (%+v, %v), want allowed with virtual_key threshold warning (95/100)", monthlyDec, monthlyErr)
	}
	monthlyDec.Release()

	clk.Set(now.Add(10 * time.Millisecond))
	close(releaseDaily)
	<-dailyFinished
	if dailyErr != nil || !dailyDec.Allowed {
		t.Fatalf("dailyDec = (%+v, %v), want allowed", dailyDec, dailyErr)
	}
	dailyDec.Release()

	if dailyCalls.Load() != 1 || monthlyCalls.Load() != 1 {
		t.Fatalf("calls = (daily=%d, monthly=%d), want (1, 1)", dailyCalls.Load(), monthlyCalls.Load())
	}

	clk.Set(now.Add(1 * time.Second))
	dAfter, err := guard.CheckAndAcquire(t.Context(), monthlyCaller)
	if err != nil || !dAfter.Allowed || !dAfter.ThresholdWarning {
		t.Fatalf("post-race monthly check = (%+v, %v), want allowed+warning from non-downgraded cache", dAfter, err)
	}
	dAfter.Release()
	if got := len(st.snapshotCalls()); got != 2 {
		t.Fatalf("total DB calls after non-downgraded cache check = %d, want 2 (no refetch)", got)
	}
}
