package route

import (
	"context"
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

	// Record model-scoped rate limit on c1, account-wide speed & usage, slow start on c2, protocol-scoped 403 on ext, and drain cursor.
	s.failedWithScope(c1, modelgateway.ErrorRateLimited, 429, 90*time.Second, true)
	s.sunk.sink(c1.Who(), clk.Now())
	s.RecordUsage(c1, 12500)
	s.RecordSpeed(c1, 350*time.Millisecond, 100, 2*time.Second) // 50.0 tps
	s.recordSlowStart(c2)                                       // 1 slow start (below cooldown threshold 2)
	s.failedWithScope(ext, modelgateway.ErrorAuth, 403, 0, false)
	s.MarkQuotaExhausted("mrr_1", c1, []Candidate{c1, c2, ext})

	// Hold one inflight concurrency slot & one RPM timestamp on c1.
	rel, err := s.acquire(context.Background(), c1)
	if err != nil {
		t.Fatalf("acquire c1: %v", err)
	}
	defer rel()

	specs := []CandidateHealthSpec{
		{UsableIndex: 0, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-sonnet", Protocol: wire.Anthropic},
		{UsableIndex: 1, ProviderID: "mgw_a", AccountID: "mga_1", BackendModel: "claude-haiku", Protocol: wire.Anthropic},
		{UsableIndex: 2, ProviderID: "mgw_ext", AccountID: "", BackendModel: "gpt-5", Protocol: wire.Chat, ExternalConnector: true, Conversion: "backend"},
	}

	snaps := s.SnapshotCandidates("mrr_1", StrategyDrain, specs)
	if len(snaps) != 3 {
		t.Fatalf("got %d snapshots, want 3", len(snaps))
	}

	// c1 checks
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

	// c2 checks: different model on same account must NOT inherit c1's model-scoped cooldown!
	if snaps[1].Cooldown != nil {
		t.Fatalf("c2 unexpectedly inherited c1 model cooldown: %+v", snaps[1].Cooldown)
	}
	if snaps[1].SlowStarts != 1 || !snaps[1].DrainActive {
		t.Fatalf("c2 slow_starts=%d drain_active=%v, want 1 / true", snaps[1].SlowStarts, snaps[1].DrainActive)
	}

	// ext checks: conversion=backend should surface anthropic 403 protocol-scoped cooldown even though member protocol is chat.
	if snaps[2].Cooldown == nil || snaps[2].Cooldown.Scope != CooldownScopeProtocol || snaps[2].Cooldown.Protocol != wire.Anthropic || snaps[2].Cooldown.Reason != modelgateway.ErrorAuth {
		t.Fatalf("ext cooldown = %+v, want protocol/anthropic/auth", snaps[2].Cooldown)
	}

	// Reset ONLY c1 (should clear c1 cooldown & sunk, leave c2 slow_start, drain cursor, and ext cooldown untouched).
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

	// Full reset including drain cursor.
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

	// Advance clock past speedHalfLife (1h) and rpmSpan (61s) — stale speed and RPM must disappear.
	clk.advance(65 * time.Minute)
	aged := s.SnapshotCandidates("mrr_1", StrategyOrder, specs[:1])
	if aged[0].RecentRPM != 0 || aged[0].TTFTMS != nil || aged[0].TPS != nil {
		t.Fatalf("aged snapshot still has stale rpm/speed: %+v", aged[0])
	}
	if aged[0].DecayedTokens >= 12500 {
		t.Fatalf("decayed tokens did not decay after 65m: %d", aged[0].DecayedTokens)
	}
}

func TestSnapshotAndResetRaceSafety(_ *testing.T) {
	reg := NewRegistry(Options{})
	s := reg.Tenant("tnt_race")
	c := Candidate{Member: 0, ProviderID: "mgw_r", AccountID: "mga_r", BackendModel: "m1", Protocol: wire.Chat, Limits: Limits{MaxConcurrency: 4, MaxRPM: 100}}
	specs := []CandidateHealthSpec{{UsableIndex: 0, ProviderID: "mgw_r", AccountID: "mga_r", BackendModel: "m1", Protocol: wire.Chat}}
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
}
