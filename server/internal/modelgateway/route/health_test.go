package route

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestRegistryPeekTenantDoesNotAllocate(t *testing.T) {
	reg := NewRegistry(Options{})
	if got := reg.PeekTenant("tnt_idle"); got != nil {
		t.Fatalf("PeekTenant on unseen tenant = %v, want nil", got)
	}
	if len(reg.tenants) != 0 {
		t.Fatalf("PeekTenant allocated tenant entry: len=%d", len(reg.tenants))
	}
	st := reg.Tenant("tnt_active")
	if reg.PeekTenant("tnt_active") != st {
		t.Fatal("PeekTenant did not return active tenant state")
	}
	if reg.PeekTenant("tnt_other") != nil {
		t.Fatal("PeekTenant leaked across tenants")
	}
}

func TestSnapshotAndResetCooldowns(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_1")

	c1 := Candidate{Member: 0, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic, Limits: Limits{MaxConcurrency: 2, MaxRPM: 10}}
	c2 := Candidate{Member: 1, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-haiku", Protocol: wire.Anthropic, Limits: Limits{MaxConcurrency: 2, MaxRPM: 10}}
	ext := Candidate{Member: 2, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ProtocolScope: wire.Anthropic, Conversion: "backend"}

	s.failedWithScope(c1, modelgateway.ErrorRateLimited, 429, 90*time.Second, true)
	s.sunk.sink(c1.Who(), clk.Now())
	s.RecordUsage(c1, 12500)
	s.RecordSpeed(c1, 350*time.Millisecond, 100, 2*time.Second)
	s.recordSlowStart(c2)
	s.failedWithScope(ext, modelgateway.ErrorAuth, 403, 0, false)
	s.MarkQuotaExhausted("mrr_1", c1, []Candidate{c1, c2, ext})

	rel, err := s.acquire(context.Background(), c1)
	if err != nil {
		t.Fatalf("acquire c1: %v", err)
	}
	defer rel()

	specs := []CandidateHealthSpec{
		{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic},
		{SnapshotIndex: 1, Usable: true, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-haiku", Protocol: wire.Anthropic},
		{SnapshotIndex: 2, Usable: true, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ExternalConnector: true, Conversion: "backend"},
	}

	snaps := s.SnapshotCandidates("mrr_1", StrategyDrain, specs)
	if len(snaps) != 3 {
		t.Fatalf("got %d snapshots, want 3", len(snaps))
	}

	if snaps[0].Cooldown == nil || snaps[0].Cooldown.Scope != CooldownScopeModel || snaps[0].Cooldown.Reason != modelgateway.ErrorRateLimited || snaps[0].Cooldown.RemainingSeconds != 90 {
		t.Fatalf("c1 cooldown = %+v, want model-scoped rate_limited 90s", snaps[0].Cooldown)
	}
	if snaps[0].Inflight != 1 || snaps[0].RecentRPM != 1 || snaps[0].DecayedTokens != 12500 || !snaps[0].Sunk {
		t.Fatalf("c1 metrics mismatch: %+v", snaps[0])
	}
	if snaps[0].TTFTMS == nil || *snaps[0].TTFTMS != 350 || snaps[0].TPS == nil || *snaps[0].TPS != 50.0 {
		t.Fatalf("c1 speed mismatch: ttft=%v tps=%v", snaps[0].TTFTMS, snaps[0].TPS)
	}
	if snaps[0].DrainActive {
		t.Fatal("c1 should not be drain active after MarkQuotaExhausted advanced to c2")
	}

	if snaps[1].Cooldown != nil {
		t.Fatalf("c2 unexpectedly inherited c1 model cooldown: %+v", snaps[1].Cooldown)
	}
	if snaps[1].SlowStarts != 1 || !snaps[1].DrainActive {
		t.Fatalf("c2 slow_starts=%d drain_active=%v, want 1 / true", snaps[1].SlowStarts, snaps[1].DrainActive)
	}

	if snaps[2].Cooldown == nil || snaps[2].Cooldown.Scope != CooldownScopeProtocol || snaps[2].Cooldown.Protocol != wire.Anthropic || snaps[2].Cooldown.Reason != modelgateway.ErrorAuth {
		t.Fatalf("ext cooldown = %+v, want protocol/anthropic/auth", snaps[2].Cooldown)
	}
	if !snaps[2].PartialCooldown {
		t.Fatal("ext with 1 of 3 protocols cooling on conversion=backend must set PartialCooldown=true")
	}

	res := s.ResetCooldowns("mrr_1", []ResetTarget{
		{ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic},
	}, false)
	if res.ClearedCooldowns != 1 || res.ClearedSunk != 1 || res.ClearedSlowStarts != 0 || res.DrainReset {
		t.Fatalf("partial reset result = %+v", res)
	}

	afterPartial := s.SnapshotCandidates("mrr_1", StrategyDrain, specs)
	if afterPartial[0].Cooldown != nil || afterPartial[0].Sunk {
		t.Fatalf("c1 not cleared: %+v", afterPartial[0])
	}
	if afterPartial[1].SlowStarts != 1 || !afterPartial[1].DrainActive {
		t.Fatalf("c2 state unexpectedly cleared: %+v", afterPartial[1])
	}
	if afterPartial[2].Cooldown == nil {
		t.Fatal("ext cooldown unexpectedly cleared by c1-only reset")
	}

	resAll := s.ResetCooldowns("mrr_1", []ResetTarget{
		{ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-haiku", Protocol: wire.Anthropic},
		{ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ExternalConnector: true, Conversion: "backend"},
	}, true)
	if resAll.ClearedCooldowns != 1 || resAll.ClearedSlowStarts != 1 || !resAll.DrainReset {
		t.Fatalf("full reset result = %+v", resAll)
	}
	afterFull := s.SnapshotCandidates("mrr_1", StrategyDrain, specs)
	if afterFull[1].SlowStarts != 0 || afterFull[2].Cooldown != nil || !afterFull[0].DrainActive {
		t.Fatalf("after full reset unexpected state: %+v", afterFull)
	}

	clk.advance(65 * time.Minute)
	aged := s.SnapshotCandidates("mrr_1", StrategyOrder, specs[:1])
	if aged[0].RecentRPM != 0 || aged[0].TTFTMS != nil || aged[0].TPS != nil {
		t.Fatalf("aged snapshot still has stale rpm/speed: %+v", aged[0])
	}
	if aged[0].DecayedTokens >= 12500 {
		t.Fatalf("decayed tokens did not decay after 65m: %d", aged[0].DecayedTokens)
	}
}

func TestSnapshotAndResetRaceSafety(t *testing.T) {
	reg := NewRegistry(Options{})
	s := reg.Tenant("tnt_race")
	c := Candidate{Member: 0, ProviderID: "mgw_r", AccountID: "mga_r", BackendModel: "m1", Protocol: wire.Chat, Limits: Limits{MaxConcurrency: 4, MaxRPM: 100}}
	specs := []CandidateHealthSpec{{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_r", AccountID: "mga_r", BackendModel: "m1", Protocol: wire.Chat}}
	targets := []ResetTarget{{ProviderID: "mgw_r", AccountID: "mga_r", BackendModel: "m1", Protocol: wire.Chat}}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				s.Failed(c, modelgateway.ErrorRateLimited, 5*time.Second)
				s.RecordUsage(c, 500)
				s.RecordSpeed(c, 120*time.Millisecond, 50, time.Second)
				_ = s.SnapshotCandidates("mrr_race", StrategyFastest, specs)
				_ = s.ResetCooldowns("mrr_race", targets, true)
				s.Served(c)
			}
		}()
	}
	wg.Wait()

	s2 := reg.Tenant("tnt_atomic")
	stop := make(chan struct{})
	var wg2 sync.WaitGroup
	wg2.Add(2)
	go func() {
		defer wg2.Done()
		for range 500 {
			s2.Failed(c, modelgateway.ErrorRateLimited, 5*time.Second)
		}
		close(stop)
	}()
	go func() {
		defer wg2.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = s2.ResetCooldowns("mrr_atomic", targets, false)
			}
		}
	}()
	wg2.Wait()
	s2.rests.mu.Lock()
	r, hasRest := s2.rests.m[c.Who()]
	s2.sunk.mu.Lock()
	_, hasSunk := s2.sunk.m[c.Who()]
	s2.sunk.mu.Unlock()
	s2.rests.mu.Unlock()
	if hasRest && r.Why == modelgateway.ErrorRateLimited && !hasSunk {
		t.Fatal("torn state: active account-wide rate_limited cooldown exists without sunk record")
	}
}

func TestSnapshotPartialCooldownDrainStabilityUnlimitedInflightAndFutureRPM(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_v2")

	extChat := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "m", Protocol: wire.Chat, ProtocolScope: wire.Chat, Conversion: "backend"}
	extResp := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "m", Protocol: wire.Chat, ProtocolScope: wire.Responses, Conversion: "backend"}
	extAnth := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "m", Protocol: wire.Chat, ProtocolScope: wire.Anthropic, Conversion: "backend"}
	extGem := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "m", Protocol: wire.Chat, ProtocolScope: wire.Gemini, Conversion: "backend"}
	extSpec := []CandidateHealthSpec{{
		SnapshotIndex: 0, Usable: true, ProviderID: "mgw_ext", AccountID: "", BackendModel: "m",
		Protocol: wire.Chat, ExternalConnector: true, Conversion: "backend",
	}}
	s.failedWithScope(extAnth, modelgateway.ErrorAuth, 403, 0, false)
	sn := s.SnapshotCandidates("mrr_ext", StrategyOrder, extSpec)
	if sn[0].Cooldown == nil || !sn[0].PartialCooldown {
		t.Fatalf("1/4 protocol cooling must be partial: %+v", sn[0])
	}
	s.failedWithScope(extChat, modelgateway.ErrorAuth, 403, 0, false)
	sn = s.SnapshotCandidates("mrr_ext", StrategyOrder, extSpec)
	if sn[0].Cooldown == nil || !sn[0].PartialCooldown {
		t.Fatalf("2/4 protocols cooling must still be partial: %+v", sn[0])
	}
	s.failedWithScope(extResp, modelgateway.ErrorAuth, 403, 0, false)
	sn = s.SnapshotCandidates("mrr_ext", StrategyOrder, extSpec)
	if sn[0].Cooldown == nil || !sn[0].PartialCooldown {
		t.Fatalf("3/4 protocols cooling must still be partial: %+v", sn[0])
	}
	s.failedWithScope(extGem, modelgateway.ErrorAuth, 403, 0, false)
	sn = s.SnapshotCandidates("mrr_ext", StrategyOrder, extSpec)
	if sn[0].Cooldown == nil || sn[0].PartialCooldown {
		t.Fatalf("4/4 protocols cooling must NOT be partial: %+v", sn[0])
	}

	filteredMembers := []Member{
		{SnapshotIndex: 1, HasSnapshotIndex: true, ProviderID: "mgw_b", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"acct_b"}},
		{SnapshotIndex: 2, HasSnapshotIndex: true, ProviderID: "mgw_c", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"acct_c"}},
	}
	runtimeCands := Candidates(filteredMembers, nil)
	if len(runtimeCands) != 2 || runtimeCands[0].Member != 0 || runtimeCands[1].Member != 1 {
		t.Fatalf("runtime Member slice indices must stay 0,1 for Prices/MemberIndexes: %+v", runtimeCands)
	}
	s.MarkQuotaExhausted("mrr_vis", runtimeCands[0], runtimeCands)
	if got := s.DrainActiveKey("mrr_vis"); got != "2|mgw_c/acct_c" {
		t.Fatalf("drain key = %q, want 2|mgw_c/acct_c", got)
	}
	fullSpecs := []CandidateHealthSpec{
		{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_a", AccountID: "acct_a", BackendModel: "m", Protocol: wire.Chat},
		{SnapshotIndex: 1, Priority: 2, Usable: true, ProviderID: "mgw_b", AccountID: "acct_b", BackendModel: "m", Protocol: wire.Chat},
		{SnapshotIndex: 2, Priority: 3, Usable: true, ProviderID: "mgw_c", AccountID: "acct_c", BackendModel: "m", Protocol: wire.Chat},
	}
	visSnaps := s.SnapshotCandidates("mrr_vis", StrategyDrain, fullSpecs)
	if visSnaps[0].DrainActive || visSnaps[1].DrainActive || !visSnaps[2].DrainActive {
		t.Fatalf("drain active mismatch across filtered visibility: A=%v B=%v C=%v", visSnaps[0].DrainActive, visSnaps[1].DrainActive, visSnaps[2].DrainActive)
	}
	s.Failed(runtimeCands[1], modelgateway.ErrorRateLimited, 60*time.Second)
	dRes := s.ResetCooldowns("mrr_vis", nil, true)
	if !dRes.DrainReset || dRes.ClearedCooldowns != 0 || dRes.ClearedSunk != 0 {
		t.Fatalf("drain-only reset must not touch cooldowns/sunk: %+v", dRes)
	}
	fullSpecs[0].Usable = false
	afterDrainReset := s.SnapshotCandidates("mrr_vis", StrategyDrain, fullSpecs)
	if afterDrainReset[0].DrainActive || !afterDrainReset[1].DrainActive || afterDrainReset[2].DrainActive {
		t.Fatalf("drain fallback must pick first usable member B: A=%v B=%v C=%v", afterDrainReset[0].DrainActive, afterDrainReset[1].DrainActive, afterDrainReset[2].DrainActive)
	}
	if afterDrainReset[2].Cooldown == nil {
		t.Fatal("drain-only reset unexpectedly cleared C's cooldown")
	}

	unlim := Candidate{Member: 0, ProviderID: "mgw_unlim", AccountID: "acct_u", BackendModel: "m", Protocol: wire.Chat, Limits: Limits{MaxConcurrency: 0, MaxRPM: 0}}
	rel1, err := s.acquire(context.Background(), unlim)
	if err != nil {
		t.Fatalf("acquire unlimited 1: %v", err)
	}
	rel2, err := s.acquire(context.Background(), unlim)
	if err != nil {
		t.Fatalf("acquire unlimited 2: %v", err)
	}
	uSpecs := []CandidateHealthSpec{{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_unlim", AccountID: "acct_u", BackendModel: "m", Protocol: wire.Chat}}
	uSnap := s.SnapshotCandidates("mrr_u", StrategyOrder, uSpecs)
	if uSnap[0].Inflight != 2 {
		t.Fatalf("unlimited inflight = %d, want 2", uSnap[0].Inflight)
	}
	rel1()
	rel2()
	uSnapAfter := s.SnapshotCandidates("mrr_u", StrategyOrder, uSpecs)
	if uSnapAfter[0].Inflight != 0 {
		t.Fatalf("unlimited inflight after release = %d, want 0", uSnapAfter[0].Inflight)
	}
	s.lanes.mu.Lock()
	_, stillAllocated := s.lanes.m[unlim.Who()]
	s.lanes.mu.Unlock()
	if stillAllocated {
		t.Fatal("unlimited lane leaked in map after all releases")
	}

	s.rpms.mu.Lock()
	s.rpms.m = map[string][]time.Time{
		unlim.Who(): {
			clk.Now().Add(-60500 * time.Millisecond),
			clk.Now().Add(-59500 * time.Millisecond),
			clk.Now().Add(-10 * time.Second),
			clk.Now(),
			clk.Now().Add(15 * time.Second),
		},
	}
	s.rpms.mu.Unlock()
	rpmSnap := s.SnapshotCandidates("mrr_u", StrategyOrder, uSpecs)
	if rpmSnap[0].RecentRPM != 3 {
		t.Fatalf("RecentRPM = %d, want 3 (exact 60s rpmWindow, excluding 60.5s old and future reservations)", rpmSnap[0].RecentRPM)
	}
}

func TestResetCooldownAtomicWithSecondSlowStartPromotion(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_slow_atomic")

	c := Candidate{Member: 0, ProviderID: "mgw_s", AccountID: "mga_s", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}
	specs := []CandidateHealthSpec{{SnapshotIndex: 0, Usable: true, ProviderID: "mgw_s", AccountID: "mga_s", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}}
	targets := []ResetTarget{{ProviderID: "mgw_s", AccountID: "mga_s", BackendModel: "claude-sonnet", Protocol: wire.Anthropic}}

	s.recordSlowStart(c)

	resetStarted := make(chan struct{})
	resetDone := make(chan ResetResult, 1)
	s.onSlowStartPromote = func() {
		go func() {
			close(resetStarted)
			resetDone <- s.ResetCooldowns("mrr_slow", targets, false)
		}()
		<-resetStarted
		time.Sleep(15 * time.Millisecond)
		select {
		case res := <-resetDone:
			t.Errorf("ResetCooldowns completed mid-promotion without waiting for rests.mu: %+v", res)
		default:
		}
	}

	s.recordSlowStart(c)
	res := <-resetDone
	if res.ClearedCooldowns != 1 {
		t.Fatalf("ResetCooldowns after atomic promotion = %+v, want ClearedCooldowns=1", res)
	}
	after := s.SnapshotCandidates("mrr_slow", StrategyOrder, specs)
	if after[0].Cooldown != nil || after[0].SlowStarts != 0 {
		t.Fatalf("after atomic slow-start/reset, expected clean candidate, got %+v", after[0])
	}
}

func TestResetCooldownExplicitProtocolOnBackendExternalConnector(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_ext_proto")

	extChat := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ProtocolScope: wire.Chat, Conversion: "backend"}
	extAnth := Candidate{Member: 0, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ProtocolScope: wire.Anthropic, Conversion: "backend"}

	s.failedWithScope(extChat, modelgateway.ErrorAuth, 403, 0, false)
	s.failedWithScope(extAnth, modelgateway.ErrorAuth, 403, 0, false)

	res := s.ResetCooldowns("mrr_ext", []ResetTarget{{
		ProviderID:        "mgw_ext",
		AccountID:         "",
		BackendModel:      "gpt-5",
		Protocol:          wire.Chat,
		ExternalConnector: true,
		Conversion:        "backend",
		ProtocolExplicit:  true,
	}}, false)
	if res.ClearedCooldowns != 1 {
		t.Fatalf("explicit Chat reset cleared %d cooldowns, want 1", res.ClearedCooldowns)
	}
	if _, resting := s.RestOf(extChat); resting {
		t.Fatal("Chat protocol cooldown should have been cleared")
	}
	if _, resting := s.RestOf(extAnth); !resting {
		t.Fatal("Anthropic protocol cooldown must remain active after Chat-only reset")
	}

	resAll := s.ResetCooldowns("mrr_ext", []ResetTarget{{
		ProviderID:        "mgw_ext",
		AccountID:         "",
		BackendModel:      "gpt-5",
		Protocol:          wire.Chat,
		ExternalConnector: true,
		Conversion:        "backend",
		ProtocolExplicit:  false,
	}}, false)
	if resAll.ClearedCooldowns != 1 {
		t.Fatalf("whole-member reset cleared %d cooldowns, want 1", resAll.ClearedCooldowns)
	}
	if _, resting := s.RestOf(extAnth); resting {
		t.Fatal("Anthropic protocol cooldown should be cleared after whole-member reset")
	}
}

func TestPaceDrainSnapshotMarksDrainActive(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_pace_drain")

	specs := []CandidateHealthSpec{
		{SnapshotIndex: 0, Priority: 1, Usable: true, ProviderID: "mgw_a", AccountID: "acct_a", BackendModel: "m", Protocol: wire.Chat},
		{SnapshotIndex: 1, Priority: 2, Usable: true, ProviderID: "mgw_b", AccountID: "acct_b", BackendModel: "m", Protocol: wire.Chat},
	}
	snaps := s.SnapshotCandidates("mrr_pd", StrategyPaceDrain, specs)
	if !snaps[0].DrainActive || snaps[1].DrainActive {
		t.Fatalf("expected first usable candidate active in pace_drain, got %+v", snaps)
	}

	cands := Candidates([]Member{
		{SnapshotIndex: 0, HasSnapshotIndex: true, ProviderID: "mgw_a", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"acct_a"}},
		{SnapshotIndex: 1, HasSnapshotIndex: true, ProviderID: "mgw_b", Protocol: wire.Chat, BackendModel: "m", Accounts: []string{"acct_b"}},
	}, nil)
	s.MarkQuotaExhausted("mrr_pd", cands[0], cands)
	snaps = s.SnapshotCandidates("mrr_pd", StrategyPaceDrain, specs)
	if snaps[0].DrainActive || !snaps[1].DrainActive {
		t.Fatalf("expected pace_drain to advance active candidate after exhaustion, got %+v", snaps)
	}
}

func TestSnapshotCandidatesLargePoolLongKeysAndRPMBoundaries(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	s := reg.Tenant("tnt_large")

	const n = 48
	specs := make([]CandidateHealthSpec, n)
	cands := make([]Candidate, n)
	longProv := "mgw_" + strings.Repeat("p", 120)
	longModel := "model_" + strings.Repeat("m", 120)
	now := clk.Now()
	cutoff := now.Add(-rpmWindow)

	s.rpms.mu.Lock()
	s.rpms.m = make(map[string][]time.Time, n)
	s.rpms.mu.Unlock()

	for i := range n {
		prov := fmt.Sprintf("mgw_%02d", i/4)
		model := "claude-sonnet-4-5"
		if i == n-1 {
			prov = longProv
			model = longModel
		}
		acct := fmt.Sprintf("acc_%03d", i)
		specs[i] = CandidateHealthSpec{
			SnapshotIndex: i,
			Priority:      int32(i + 1),
			Usable:        true,
			ProviderID:    prov,
			AccountID:     acct,
			BackendModel:  model,
			Protocol:      wire.Anthropic,
		}
		cands[i] = Candidate{
			Member:           i,
			SnapshotIndex:    i,
			HasSnapshotIndex: true,
			ProviderID:       prov,
			AccountID:        acct,
			BackendModel:     model,
			Protocol:         wire.Anthropic,
		}

		ts := []time.Time{
			cutoff.Add(-time.Second),
			cutoff,
			cutoff.Add(time.Nanosecond),
			now.Add(-time.Duration(i+1) * time.Millisecond),
			now,
			now.Add(time.Nanosecond),
		}
		s.rpms.mu.Lock()
		s.rpms.m[specs[i].Who()] = ts
		s.rpms.mu.Unlock()

		s.RecordUsage(cands[i], int64((i+1)*100))
		s.RecordSpeed(cands[i], time.Duration(100+i)*time.Millisecond, 100, time.Second)
		if i == n-1 {
			s.failedWithScope(cands[i], modelgateway.ErrorRateLimited, 429, 45*time.Second, true)
			s.recordSlowStart(cands[i])
		}
	}

	s.MarkQuotaExhausted("mrr_large", cands[0], cands)
	snaps := s.SnapshotCandidates("mrr_large", StrategyDrain, specs)
	if len(snaps) != n {
		t.Fatalf("len=%d want %d", len(snaps), n)
	}
	for i := range n {
		if snaps[i].RecentRPM != 3 {
			t.Fatalf("cand %d RecentRPM=%d want 3", i, snaps[i].RecentRPM)
		}
		if snaps[i].DecayedTokens != int64((i+1)*100) {
			t.Fatalf("cand %d DecayedTokens=%d want %d", i, snaps[i].DecayedTokens, (i+1)*100)
		}
		if snaps[i].TTFTMS == nil || *snaps[i].TTFTMS != int64(100+i) {
			t.Fatalf("cand %d TTFTMS=%v want %d", i, snaps[i].TTFTMS, 100+i)
		}
	}
	if !snaps[1].DrainActive || snaps[0].DrainActive {
		t.Fatalf("drain did not advance to candidate 1: c0=%v c1=%v", snaps[0].DrainActive, snaps[1].DrainActive)
	}
	last := snaps[n-1]
	if last.Cooldown == nil || last.Cooldown.Scope != CooldownScopeModel || last.SlowStarts != 1 {
		t.Fatalf("long-key candidate health mismatch: %+v", last)
	}
}

func TestSnapshotCandidatesFreshStateZeroWhoAllocs(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)}
	s := NewRegistry(Options{Clock: clk}).Tenant("tnt_fresh_zero_who")

	specs := make([]CandidateHealthSpec, 32)
	for i := range specs {
		specs[i] = CandidateHealthSpec{
			SnapshotIndex: i,
			Priority:      int32(i + 1),
			Usable:        true,
			ProviderID:    fmt.Sprintf("mgw_%02d", i/4),
			AccountID:     fmt.Sprintf("acc_%03d", i),
			BackendModel:  "claude-sonnet-4-5",
			Protocol:      wire.Anthropic,
		}
	}

	orderAllocs := testing.AllocsPerRun(50, func() {
		snaps := s.SnapshotCandidates("grp_fresh", StrategyOrder, specs)
		if len(snaps) != len(specs) {
			t.Fatalf("len=%d want %d", len(snaps), len(specs))
		}
	})
	if orderAllocs != 1 {
		t.Fatalf("fresh State StrategyOrder allocated %.1f allocs/run, want 1 (output slice only)", orderAllocs)
	}

	drainAllocs := testing.AllocsPerRun(50, func() {
		snaps := s.SnapshotCandidates("grp_fresh", StrategyDrain, specs)
		if len(snaps) != len(specs) || !snaps[0].DrainActive {
			t.Fatalf("unexpected fresh drain snapshot: len=%d drain0=%v", len(snaps), snaps[0].DrainActive)
		}
	})
	if drainAllocs != 1 {
		t.Fatalf("fresh State StrategyDrain (empty drains) allocated %.1f allocs/run, want 1 (output slice only)", drainAllocs)
	}
}
