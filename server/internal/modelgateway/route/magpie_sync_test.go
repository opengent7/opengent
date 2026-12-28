package route

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

type fixedClock time.Time

func (f fixedClock) Now() time.Time { return time.Time(f) }

func TestSmartStrategyOrdersUseFirstHealthyAndSpentCredits(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())

	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "exhausted", Quota: AccountQuota{Known: true, UsedPercent: 100}},
		{Member: 1, ProviderID: "p2", AccountID: "credits", Quota: AccountQuota{Known: true, UsedPercent: 100, HasCredits: true}},
		{Member: 2, ProviderID: "p3", AccountID: "near98", Quota: AccountQuota{Known: true, UsedPercent: 98}},
		{Member: 3, ProviderID: "p4", AccountID: "healthy", Quota: AccountQuota{Known: true, UsedPercent: 30}},
		{Member: 4, ProviderID: "p5", AccountID: "lead", UseFirst: true, Quota: AccountQuota{Known: true, UsedPercent: 40}},
	}
	got := st.OrderWithPolicy("g1", cs, "", Policy{Strategy: StrategySmart, AffinityMode: AffinityOff})
	want := []string{"lead", "healthy", "near98", "credits", "exhausted"}
	for i, w := range want {
		if got[i].AccountID != w {
			t.Fatalf("pos %d: got %s want %s (full order: %+v)", i, got[i].AccountID, w, got)
		}
	}
}

func TestPaceStrategyPrefersHighestRemainingPerHour(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())

	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "weekly", Quota: AccountQuota{Known: true, UsedPercent: 20, ResetsAt: now.Add(100 * time.Hour)}},
		{Member: 1, ProviderID: "p2", AccountID: "fivehour", Quota: AccountQuota{Known: true, UsedPercent: 50, ResetsAt: now.Add(2 * time.Hour)}},
		{Member: 2, ProviderID: "p3", AccountID: "exhausted", Quota: AccountQuota{Known: true, UsedPercent: 100, ResetsAt: now.Add(1 * time.Hour)}},
	}
	got := st.OrderWithPolicy("g1", cs, "", Policy{Strategy: StrategyPace, AffinityMode: AffinityOff})
	if got[0].AccountID != "fivehour" || got[1].AccountID != "weekly" || got[2].AccountID != "exhausted" {
		t.Fatalf("unexpected pace order: %s, %s, %s", got[0].AccountID, got[1].AccountID, got[2].AccountID)
	}
}

func TestFreeExpiringStrategy(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())

	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "paid", HasPrice: true, PricePerMillion: 5.0},
		{Member: 1, ProviderID: "p2", AccountID: "sub", Quota: AccountQuota{Known: true, IsSubscription: true, UsedPercent: 20, ResetsAt: now.Add(3 * time.Hour)}},
		{Member: 2, ProviderID: "p3", AccountID: "free", HasPrice: true, PricePerMillion: 0},
	}
	got := st.OrderWithPolicy("g1", cs, "", Policy{Strategy: StrategyFreeExpiring, AffinityMode: AffinityOff})
	if got[0].AccountID != "free" || got[1].AccountID != "sub" || got[2].AccountID != "paid" {
		t.Fatalf("unexpected free_expiring order: %s, %s, %s", got[0].AccountID, got[1].AccountID, got[2].AccountID)
	}
}

func TestNoStandInProtectsSecondarySubscription(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())

	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "primary"},
		{Member: 1, ProviderID: "p2", AccountID: "protected", NoStandIn: true},
		{Member: 2, ProviderID: "p3", AccountID: "fallback"},
	}
	got := st.OrderWithPolicy("g1", cs, "", Policy{Strategy: StrategyOrder, AffinityMode: AffinityOff})
	if len(got) != 2 || got[0].AccountID != "primary" || got[1].AccountID != "fallback" {
		t.Fatalf("expected NoStandIn candidate filtered when primary is not NoStandIn, got %+v", got)
	}

	csProtectedFirst := []Candidate{
		{Member: 0, ProviderID: "p2", AccountID: "protected", NoStandIn: true},
		{Member: 1, ProviderID: "p3", AccountID: "fallback"},
	}
	got2 := st.OrderWithPolicy("g1", csProtectedFirst, "", Policy{Strategy: StrategyOrder, AffinityMode: AffinityOff})
	if len(got2) != 2 || got2[0].AccountID != "protected" {
		t.Fatalf("expected primary NoStandIn candidate kept, got %+v", got2)
	}
}

func TestFastestProbesUnmeasuredWhenNoneMeasured(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())

	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "a1", BackendModel: "m1"},
		{Member: 1, ProviderID: "p2", AccountID: "a2", BackendModel: "m1"},
	}
	var pickedSecond bool
	for i := 0; i < speedProbeEvery; i++ {
		got := st.OrderWithPolicy("g-unmeasured", cs, "", Policy{Strategy: StrategyFastest, AffinityMode: AffinityOff})
		if got[0].AccountID == "a2" {
			pickedSecond = true
		}
	}
	if !pickedSecond {
		t.Fatal("expected StrategyFastest to probe second unmeasured candidate within ProbeEvery turns")
	}
}

func TestRestUntilCooldownAndNeverShortens(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())
	c := Candidate{Member: 0, ProviderID: "p1", AccountID: "sub1"}

	r1 := st.RestUntil(c, modelgateway.ErrorRateLimited, now.Add(3*time.Hour), "quota_window")
	if !r1.Until.Equal(now.Add(3 * time.Hour)) {
		t.Fatalf("unexpected rest until: %v", r1.Until)
	}
	r2 := st.RestUntil(c, modelgateway.ErrorRateLimited, now.Add(10*time.Minute), "quota_window")
	if !r2.Until.Equal(now.Add(3 * time.Hour)) {
		t.Fatalf("shorter RestUntil shortened existing cooldown: %v", r2.Until)
	}
	got, ok := st.RestOf(c)
	if !ok || !got.Until.Equal(now.Add(3*time.Hour)) {
		t.Fatalf("RestOf=%+v ok=%v", got, ok)
	}
}

func TestOrderMovesHardExhaustedAccountsBehindRoomAcrossStrategies(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, strategy := range []string{StrategyOrder, StrategyWeighted, StrategyRotate, StrategyLeastUsed, StrategyCheapest} {
		t.Run(strategy, func(t *testing.T) {
			st := newState(Options{Clock: fixedClock(now)}.withDefaults())
			cs := []Candidate{
				{Member: 0, ProviderID: "p1", AccountID: "exhausted", Weight: 10, HasPrice: true, PricePerMillion: 0.1, Quota: AccountQuota{Known: true, UsedPercent: 100}},
				{Member: 1, ProviderID: "p2", AccountID: "room", Weight: 1, HasPrice: true, PricePerMillion: 5.0, Quota: AccountQuota{Known: true, UsedPercent: 20}},
			}
			got := st.OrderWithPolicy("g-spent", cs, "", Policy{Strategy: strategy, AffinityMode: AffinityOff})
			if got[0].AccountID != "room" || got[1].AccountID != "exhausted" {
				t.Fatalf("strategy=%s got order %s,%s want room,exhausted", strategy, got[0].AccountID, got[1].AccountID)
			}
		})
	}
}

func TestWeightedAutoAffinityYieldsWhenFarAhead(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())
	cs := []Candidate{
		{Member: 0, ProviderID: "p1", AccountID: "a1", BackendModel: "m1", Weight: 1},
		{Member: 1, ProviderID: "p2", AccountID: "a2", BackendModel: "m1", Weight: 1},
	}
	st.StickWithUsage("sess1", cs[0], 4096)
	policy := Policy{Strategy: StrategyWeighted, AffinityMode: AffinityAuto, IsNewUserTurn: true}
	moved := false
	for i := 0; i < weightSlack+10; i++ {
		got := st.OrderWithPolicy("g-wrr", cs, "sess1", policy)
		if got[0].AccountID == "a2" {
			moved = true
			break
		}
	}
	if !moved {
		t.Fatal("expected weighted auto affinity to yield to under-served sibling once slack exceeded")
	}
}

func TestDispatchHonorsNoRestNoRetryAndRestricted(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	st := newState(Options{Clock: fixedClock(now)}.withDefaults())
	c1 := Candidate{Member: 0, ProviderID: "p1", AccountID: "a1"}
	c2 := Candidate{Member: 1, ProviderID: "p2", AccountID: "a2"}

	out := st.DispatchWithOptions(t.Context(), []Candidate{c1, c2}, DispatchOptions{Budget: 2}, func(_ context.Context, c Candidate, _ time.Duration) (bool, error) {
		if c.AccountID == "a1" {
			e := modelgateway.NewError(modelgateway.ErrorUpstreamHTTP, 400, nil)
			e.NoRest = true
			return false, e
		}
		return true, nil
	})
	if out.Err != nil || out.Last.AccountID != "a2" {
		t.Fatalf("expected failover to a2, got %+v", out)
	}
	if _, resting := st.RestOf(c1); resting {
		t.Fatal("expected NoRest error not to cool down a1")
	}

	c3 := Candidate{Member: 2, ProviderID: "p3", AccountID: "a3"}
	_ = st.DispatchWithOptions(t.Context(), []Candidate{c3}, DispatchOptions{Budget: 1}, func(_ context.Context, _ Candidate, _ time.Duration) (bool, error) {
		e := modelgateway.NewError(modelgateway.ErrorAuth, 403, nil)
		e.Restricted = true
		return false, e
	})
	r, resting := st.RestOf(c3)
	if !resting || r.By != "restricted" || !r.Until.Equal(now.Add(restrictedRest)) {
		t.Fatalf("expected restricted 2h cooldown, got %+v resting=%v", r, resting)
	}
}
