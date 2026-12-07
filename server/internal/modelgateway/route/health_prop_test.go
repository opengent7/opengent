package route

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

var all11Strategies = []string{
	StrategyOrder,
	StrategyWeighted,
	StrategyRotate,
	StrategyLeastUsed,
	StrategyFastest,
	StrategyCheapest,
	StrategyFreeFirst,
	StrategyFreeCheapest,
	StrategySmallContextFirst,
	StrategyDrain,
	StrategyManual,
}

type propCand struct {
	base     Candidate
	spec     CandidateHealthSpec
	external bool
}

type routeHealthMachine struct {
	clk          *fakeClock
	reg          *Registry
	state        *State
	group        string
	cands        []propCand
	specs        []CandidateHealthSpec
	heldReleases map[string][]func()
	rpmReserved  map[string][]time.Time
	peekSeq      int
	activeProto  wire.Protocol
}

func newRouteHealthMachine(g *proptest.Gen) proptest.Machine {
	clk := &fakeClock{now: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{
		Clock:      clk,
		QueueLimit: 4,
		QueueWait:  time.Millisecond,
		RPMWait:    5 * time.Minute,
	})
	s := reg.Tenant("tnt_prop")
	n := g.Int(2, 6)
	protocols := wire.Protocols()

	cands := make([]propCand, n)
	specs := make([]CandidateHealthSpec, n)
	for i := range n {
		// Guarantee candidate 0 is native and candidate 1 is an external connector with conversion=backend;
		// remaining candidates are randomly native or external.
		isExt := false
		if i == 1 || (i >= 2 && g.Bool()) {
			isExt = true
		}

		prio := int32(g.Int(1, 4))   //nolint:gosec // bounded [1,4]
		weight := int32(g.Int(1, 5)) //nolint:gosec // bounded [1,5]
		proto := proptest.OneOf(g, protocols...)
		model := proptest.OneOf(g, "claude-sonnet-4-5", "gpt-5", "gpt-4o-mini")
		ctxTok := proptest.OneOf(g, int64(0), int64(8192), int64(32768), int64(128000))
		hasPrice := g.Bool()
		price := 0.0
		if hasPrice && g.Bool() {
			price = float64(g.Int(1, 30))
		}
		limits := Limits{
			MaxConcurrency: g.Int(0, 3),
			MaxRPM:         g.Int(1, 5),
		}

		var base Candidate
		var spec CandidateHealthSpec
		if isExt {
			provID := fmt.Sprintf("mgw_ext_%d", i)
			base = Candidate{
				Member:           i,
				SnapshotIndex:    i,
				HasSnapshotIndex: true,
				ProviderID:       provID,
				AccountID:        "",
				Conversion:       "backend",
				Protocol:         wire.Chat,
				BackendModel:     model,
				Priority:         prio,
				Weight:           weight,
				Rank:             i,
				Limits:           limits,
				ContextTokens:    ctxTok,
				PricePerMillion:  price,
				HasPrice:         hasPrice,
			}
			spec = CandidateHealthSpec{
				SnapshotIndex:     i,
				Priority:          prio,
				Usable:            true,
				ProviderID:        provID,
				AccountID:         "",
				BackendModel:      model,
				Protocol:          wire.Chat,
				ExternalConnector: true,
				Conversion:        "backend",
			}
		} else {
			provID := fmt.Sprintf("mgw_nat_%d", i)
			acctID := fmt.Sprintf("mga_%d", i)
			base = Candidate{
				Member:           i,
				SnapshotIndex:    i,
				HasSnapshotIndex: true,
				ProviderID:       provID,
				AccountID:        acctID,
				Protocol:         proto,
				BackendModel:     model,
				Priority:         prio,
				Weight:           weight,
				Rank:             i,
				Limits:           limits,
				ContextTokens:    ctxTok,
				PricePerMillion:  price,
				HasPrice:         hasPrice,
			}
			spec = CandidateHealthSpec{
				SnapshotIndex: i,
				Priority:      prio,
				Usable:        true,
				ProviderID:    provID,
				AccountID:     acctID,
				BackendModel:  model,
				Protocol:      proto,
			}
		}
		cands[i] = propCand{base: base, spec: spec, external: isExt}
		specs[i] = spec
	}

	return &routeHealthMachine{
		clk:          clk,
		reg:          reg,
		state:        s,
		group:        "mrg_prop",
		cands:        cands,
		specs:        specs,
		heldReleases: make(map[string][]func()),
		rpmReserved:  make(map[string][]time.Time),
		activeProto:  proptest.OneOf(g, protocols...),
	}
}

func (m *routeHealthMachine) candWithProto(pc propCand, proto wire.Protocol) Candidate {
	c := pc.base
	if pc.external {
		c.ProtocolScope = proto
	}
	return c
}

func (m *routeHealthMachine) viewForProto(proto wire.Protocol) []Candidate {
	out := make([]Candidate, len(m.cands))
	for i, pc := range m.cands {
		out[i] = m.candWithProto(pc, proto)
	}
	return out
}

func (m *routeHealthMachine) rawRest(key string) (Rest, bool) {
	m.state.rests.mu.Lock()
	defer m.state.rests.mu.Unlock()
	if m.state.rests.m == nil {
		return Rest{}, false
	}
	r, ok := m.state.rests.m[key]
	return r, ok
}

func (m *routeHealthMachine) activeRest(key string) bool {
	r, ok := m.rawRest(key)
	return ok && m.clk.Now().Before(r.Until)
}

func (m *routeHealthMachine) rawSunk(who string) (sinking, bool) {
	m.state.sunk.mu.Lock()
	defer m.state.sunk.mu.Unlock()
	if m.state.sunk.m == nil {
		return sinking{}, false
	}
	sk, ok := m.state.sunk.m[who]
	return sk, ok
}

func (m *routeHealthMachine) rawSlow(mk string) int {
	m.state.slowRuns.mu.Lock()
	defer m.state.slowRuns.mu.Unlock()
	if m.state.slowRuns.m == nil {
		return 0
	}
	return m.state.slowRuns.m[mk]
}

func otherProtocol(g *proptest.Gen, p wire.Protocol) wire.Protocol {
	var others []wire.Protocol
	for _, cand := range wire.Protocols() {
		if cand != p {
			others = append(others, cand)
		}
	}
	return proptest.OneOf(g, others...)
}

func (m *routeHealthMachine) Step(g *proptest.Gen) proptest.Action {
	protocols := wire.Protocols()
	switch g.Int(0, 9) {
	case 0: // AdvanceClock
		d := proptest.OneOf(g,
			time.Second,
			5*time.Second,
			15*time.Second,
			61*time.Second,
			5*time.Minute,
			31*time.Minute,
			65*time.Minute,
		)
		return proptest.Action{
			Name: fmt.Sprintf("AdvanceClock(%s)", d),
			Run:  func(*testing.T) { m.clk.advance(d) },
		}

	case 1, 2: // RecordFailure(401|403|429|500, proto)
		pc := proptest.OneOf(g, m.cands...)
		status := proptest.OneOf(g, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError)
		p1 := proptest.OneOf(g, protocols...)
		p2 := otherProtocol(g, p1)
		modelScoped := g.Bool()
		retryAfter := proptest.OneOf(g, time.Duration(0), 5*time.Second, 30*time.Second, 90*time.Second)
		markDrain := status == http.StatusTooManyRequests && g.Int(0, 3) == 0
		return proptest.Action{
			Name: fmt.Sprintf("RecordFailure(%s,status=%d,proto=%s,model=%v)", pc.base.Who(), status, p1, modelScoped),
			Run: func(t *testing.T) {
				cP1 := m.candWithProto(pc, p1)
				var class modelgateway.ErrorClass
				switch status {
				case http.StatusUnauthorized, http.StatusForbidden:
					class = modelgateway.ErrorAuth
				case http.StatusTooManyRequests:
					class = modelgateway.ErrorRateLimited
				default:
					class = modelgateway.ErrorUpstreamHTTP
				}

				// Capture pre-state for external connector 403 isolation invariant.
				p2Before, p2HasBefore := m.rawRest(scopedKey(pc.base.Who(), p2))
				acctBefore, acctHasBefore := m.rawRest(pc.base.Who())

				m.state.failedWithScope(cP1, class, status, retryAfter, modelScoped)

				if pc.external && status == http.StatusForbidden {
					if !m.activeRest(scopedKey(pc.base.Who(), p1)) {
						t.Fatalf("external 403 failed to cool (%s, %s)", pc.base.Who(), p1)
					}
					p2After, p2HasAfter := m.rawRest(scopedKey(pc.base.Who(), p2))
					if p2HasAfter != p2HasBefore || p2After != p2Before {
						t.Fatalf("external 403 on (%s, %s) mutated (%s, %s) rest: before=(%v,%+v) after=(%v,%+v)",
							pc.base.Who(), p1, pc.base.Who(), p2, p2HasBefore, p2Before, p2HasAfter, p2After)
					}
					acctAfter, acctHasAfter := m.rawRest(pc.base.Who())
					if acctHasAfter != acctHasBefore || acctAfter != acctBefore {
						t.Fatalf("external 403 on (%s, %s) mutated account-wide rest: before=(%v,%+v) after=(%v,%+v)",
							pc.base.Who(), p1, acctHasBefore, acctBefore, acctHasAfter, acctAfter)
					}
				}
				if markDrain {
					m.state.MarkQuotaExhausted(m.group, cP1, m.viewForProto(p1))
				}
			},
		}

	case 3: // RecordSuccess(proto, ttft, tps)
		pc := proptest.OneOf(g, m.cands...)
		p2 := proptest.OneOf(g, protocols...)
		p1 := otherProtocol(g, p2)
		ttft := time.Duration(g.Int(20, 1500)) * time.Millisecond
		outTok := int64(g.Int(10, 500))
		streamDur := time.Duration(g.Int(100, 4000)) * time.Millisecond
		usageTok := int64(g.Int(50, 20000))
		return proptest.Action{
			Name: fmt.Sprintf("RecordSuccess(%s,proto=%s,ttft=%s)", pc.base.Who(), p2, ttft),
			Run: func(t *testing.T) {
				p1Before, p1HasBefore := m.rawRest(scopedKey(pc.base.Who(), p1))

				cP2 := m.candWithProto(pc, p2)
				m.state.Served(cP2)
				m.state.RecordSpeed(cP2, ttft, outTok, streamDur)
				m.state.RecordUsage(cP2, usageTok)

				if pc.external {
					// Success on (M, P2) MUST NEVER clear or modify (M, P1).
					p1After, p1HasAfter := m.rawRest(scopedKey(pc.base.Who(), p1))
					if p1HasAfter != p1HasBefore || p1After != p1Before {
						t.Fatalf("external success on (%s, %s) modified (%s, %s) rest: before=(%v,%+v) after=(%v,%+v)",
							pc.base.Who(), p2, pc.base.Who(), p1, p1HasBefore, p1Before, p1HasAfter, p1After)
					}
					if _, hasP2 := m.rawRest(scopedKey(pc.base.Who(), p2)); hasP2 {
						t.Fatalf("external success on (%s, %s) did not clear (%s, %s) rest",
							pc.base.Who(), p2, pc.base.Who(), p2)
					}
				}
			},
		}

	case 4: // AcquireLane / ReleaseLane
		pc := proptest.OneOf(g, m.cands...)
		who := pc.base.Who()
		if len(m.heldReleases[who]) > 0 && g.Bool() {
			idx := g.Int(0, len(m.heldReleases[who])-1)
			return proptest.Action{
				Name: fmt.Sprintf("ReleaseLane(%s)", who),
				Run: func(*testing.T) {
					rel := m.heldReleases[who][idx]
					m.heldReleases[who] = slices.Delete(m.heldReleases[who], idx, idx+1)
					rel()
					// Releasing a second time must be an idempotent no-op (sync.Once).
					rel()
				},
			}
		}
		limit := pc.base.Limits.MaxConcurrency
		return proptest.Action{
			Name: fmt.Sprintf("AcquireLane(%s,limit=%d)", who, limit),
			Run: func(t *testing.T) {
				if m.state.lanes.free(who, limit) {
					rel, err := m.state.lanes.take(context.Background(), who, limit, 4, time.Millisecond)
					if err != nil {
						t.Fatalf("free lane take(%s) unexpected error: %v", who, err)
					}
					m.heldReleases[who] = append(m.heldReleases[who], rel)
					return
				}
				// Lane is full: exercise canceled wait queue path without sleeping.
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				rel, err := m.state.lanes.take(ctx, who, limit, 4, time.Millisecond)
				if err == nil {
					rel()
				}
			},
		}

	case 5: // ReserveRPM (including cancellations/giveBack and prune)
		pc := proptest.OneOf(g, m.cands...)
		who := pc.base.Who()
		limit := max(pc.base.Limits.MaxRPM, 1)
		subOp := g.Int(0, 3)
		return proptest.Action{
			Name: fmt.Sprintf("ReserveRPM(%s,op=%d,limit=%d)", who, subOp, limit),
			Run: func(t *testing.T) {
				now := m.clk.Now()
				switch subOp {
				case 0, 1: // Reserve (possibly multiple bursts to create future slots).
					at, err := m.state.rpms.reserve(who, limit, 10*time.Minute, now)
					if err == nil {
						m.rpmReserved[who] = append(m.rpmReserved[who], at)
					}
				case 2: // Cancel / giveBack a previously reserved slot (including intermediate future slots!).
					if slots := m.rpmReserved[who]; len(slots) > 0 {
						pick := g.Int(0, len(slots)-1)
						at := slots[pick]
						m.rpmReserved[who] = slices.Delete(slots, pick, pick+1)
						m.state.rpms.giveBack(who, at)
					}
				default: // Explicit prune check via free().
					_ = m.state.rpms.free(who, limit, now)
					m.state.rpms.mu.Lock()
					ts := slices.Clone(m.state.rpms.m[who])
					m.state.rpms.mu.Unlock()
					cutoff := now.Add(-rpmSpan)
					for _, elem := range ts {
						if !elem.After(cutoff) {
							t.Fatalf("expired RPM timestamp %v remained after prune(now=%v, cutoff=%v)", elem, now, cutoff)
						}
					}
				}
			},
		}

	case 6: // SnapshotCandidates(strategy)
		strategy := proptest.OneOf(g, all11Strategies...)
		return proptest.Action{
			Name: fmt.Sprintf("SnapshotCandidates(%s)", strategy),
			Run: func(t *testing.T) {
				s1 := m.state.SnapshotCandidates(m.group, strategy, m.specs)
				s2 := m.state.SnapshotCandidates(m.group, strategy, m.specs)
				if !reflect.DeepEqual(s1, s2) {
					t.Fatalf("SnapshotCandidates(%s) not idempotent at same clock:\n  s1=%+v\n  s2=%+v", strategy, s1, s2)
				}
			},
		}

	case 7, 8: // ResetCooldowns(targets, explicitProto, resetDrain)
		explicitProto := g.Bool()
		resetDrain := g.Bool()
		if explicitProto {
			// Pick an external connector candidate to test ProtocolExplicit=true surgical reset.
			var exts []propCand
			for _, pc := range m.cands {
				if pc.external {
					exts = append(exts, pc)
				}
			}
			pc := proptest.OneOf(g, exts...)
			p1 := proptest.OneOf(g, protocols...)
			return proptest.Action{
				Name: fmt.Sprintf("ResetCooldownsExplicit(%s,proto=%s,drain=%v)", pc.base.Who(), p1, resetDrain),
				Run: func(t *testing.T) {
					who := pc.base.Who()
					otherProtos := make(map[wire.Protocol]struct {
						r  Rest
						ok bool
					}, 2)
					for _, p := range protocols {
						if p == p1 {
							continue
						}
						r, ok := m.rawRest(scopedKey(who, p))
						otherProtos[p] = struct {
							r  Rest
							ok bool
						}{r: r, ok: ok}
					}
					acctBefore, acctOk := m.rawRest(who)
					modelBefore, modelOk := m.rawRest(modelKey(who, pc.base.BackendModel))
					sunkBefore, sunkOk := m.rawSunk(who)
					slowBefore := m.rawSlow(modelKey(who, pc.base.BackendModel))

					m.state.ResetCooldowns(m.group, []ResetTarget{{
						ProviderID:        pc.base.ProviderID,
						AccountID:         pc.base.AccountID,
						BackendModel:      pc.base.BackendModel,
						Protocol:          p1,
						ExternalConnector: true,
						Conversion:        "backend",
						ProtocolExplicit:  true,
					}}, resetDrain)

					// (M, P1) must be cleared.
					if _, hasP1 := m.rawRest(scopedKey(who, p1)); hasP1 {
						t.Fatalf("ProtocolExplicit=true reset failed to clear (%s, %s)", who, p1)
					}
					// Every other protocol (M, P2) MUST be untouched.
					for p2, want := range otherProtos {
						got, gotOk := m.rawRest(scopedKey(who, p2))
						if gotOk != want.ok || got != want.r {
							t.Fatalf("ProtocolExplicit=true reset on (%s, %s) touched (%s, %s): before=(%v,%+v) after=(%v,%+v)",
								who, p1, who, p2, want.ok, want.r, gotOk, got)
						}
					}
					// Account-wide rest, model rest, sunk state, and slow-starts MUST be untouched.
					if got, ok := m.rawRest(who); ok != acctOk || got != acctBefore {
						t.Fatalf("ProtocolExplicit=true reset touched account-wide rest of %s", who)
					}
					if got, ok := m.rawRest(modelKey(who, pc.base.BackendModel)); ok != modelOk || got != modelBefore {
						t.Fatalf("ProtocolExplicit=true reset touched model-scoped rest of %s", who)
					}
					if got, ok := m.rawSunk(who); ok != sunkOk || got != sunkBefore {
						t.Fatalf("ProtocolExplicit=true reset touched sunk state of %s", who)
					}
					if got := m.rawSlow(modelKey(who, pc.base.BackendModel)); got != slowBefore {
						t.Fatalf("ProtocolExplicit=true reset touched slow-start state of %s", who)
					}
				},
			}
		}

		// Non-explicit whole-member reset on 1..2 targets.
		picked := proptest.Shuffle(g, m.cands)[:g.Int(1, min(2, len(m.cands)))]
		targets := make([]ResetTarget, len(picked))
		for i, pc := range picked {
			targets[i] = ResetTarget{
				ProviderID:        pc.base.ProviderID,
				AccountID:         pc.base.AccountID,
				BackendModel:      pc.base.BackendModel,
				Protocol:          pc.base.Protocol,
				ExternalConnector: pc.external,
				Conversion:        pc.base.Conversion,
				ProtocolExplicit:  false,
			}
		}
		return proptest.Action{
			Name: fmt.Sprintf("ResetCooldownsWhole(n=%d,drain=%v)", len(targets), resetDrain),
			Run: func(t *testing.T) {
				m.state.ResetCooldowns(m.group, targets, resetDrain)
				for _, pc := range picked {
					if _, active := m.state.RestOf(m.candWithProto(pc, m.activeProto)); active {
						t.Fatalf("whole reset left active cooldown on %s", pc.base.Who())
					}
				}
			},
		}

	default: // Select(all 11 strategies) + occasional slow-start record
		proto := proptest.OneOf(g, protocols...)
		reqTokens := proptest.OneOf(g, int64(0), int64(0), int64(16384))
		doSlow := g.Int(0, 2) == 0
		slowCand := proptest.OneOf(g, m.cands...)
		return proptest.Action{
			Name: fmt.Sprintf("SelectAll11(proto=%s,reqTok=%d,slow=%v)", proto, reqTokens, doSlow),
			Run: func(t *testing.T) {
				if doSlow {
					m.state.recordSlowStart(m.candWithProto(slowCand, proto))
				}
				m.activeProto = proto
				view := m.viewForProto(proto)
				assertAllStrategiesValid(t, m.state, m.group, view, reqTokens)
			},
		}
	}
}

func assertAllStrategiesValid(t *testing.T, s *State, group string, view []Candidate, reqTokens int64) {
	t.Helper()
	wantKeys := make(map[string]struct{}, len(view))
	for _, c := range view {
		wantKeys[c.key()] = struct{}{}
	}
	fits, _ := RoomySplit(view, reqTokens)
	fitsSet := make(map[string]struct{}, len(fits))
	for _, c := range fits {
		fitsSet[c.key()] = struct{}{}
	}

	for _, strategy := range all11Strategies {
		ordered := s.OrderWithPolicy(group, view, "", Policy{
			Strategy:      strategy,
			AffinityMode:  AffinityOff,
			SinkMode:      SinkSink,
			RequestTokens: reqTokens,
		})
		if len(ordered) != len(view) {
			t.Fatalf("strategy %q returned %d candidates, want %d", strategy, len(ordered), len(view))
		}
		seen := make(map[string]struct{}, len(ordered))
		for _, c := range ordered {
			k := c.key()
			if _, dup := seen[k]; dup {
				t.Fatalf("strategy %q returned duplicate candidate %q", strategy, k)
			}
			if _, ok := wantKeys[k]; !ok {
				t.Fatalf("strategy %q returned unknown candidate %q", strategy, k)
			}
			seen[k] = struct{}{}
		}
		// Within the usable (fits) partition, NO cooled candidate may precede ANY uncooled candidate.
		sawResting := false
		for _, c := range ordered {
			if _, inFits := fitsSet[c.key()]; !inFits {
				continue
			}
			_, resting := s.RestOf(c)
			if resting {
				sawResting = true
			} else if sawResting {
				t.Fatalf("strategy %q picked a cooled candidate before uncooled usable candidate %s", strategy, c.key())
			}
		}
	}
}

func (m *routeHealthMachine) Check(t *testing.T) {
	t.Helper()

	// 1. SnapshotCandidates idempotence at same clock + non-negative counters + PartialCooldown consistency.
	for _, strategy := range []string{StrategyOrder, StrategyDrain} {
		snap1 := m.state.SnapshotCandidates(m.group, strategy, m.specs)
		snap2 := m.state.SnapshotCandidates(m.group, strategy, m.specs)
		if !reflect.DeepEqual(snap1, snap2) {
			t.Fatalf("SnapshotCandidates(%s) non-idempotent at same clock:\n  s1=%+v\n  s2=%+v", strategy, snap1, snap2)
		}
		now := m.clk.Now()
		for i, sn := range snap1 {
			if sn.Inflight < 0 || sn.Queued < 0 || sn.RecentRPM < 0 || sn.DecayedTokens < 0 || sn.SlowStarts < 0 {
				t.Fatalf("negative health metric on cand %d: %+v", i, sn)
			}
			if sn.Cooldown != nil {
				if sn.Cooldown.RemainingSeconds < 1 {
					t.Fatalf("active cooldown RemainingSeconds < 1 on cand %d: %+v", i, sn.Cooldown)
				}
				if !now.Before(sn.Cooldown.Until) {
					t.Fatalf("expired cooldown reported active on cand %d: now=%v until=%v", i, now, sn.Cooldown.Until)
				}
			}
			if m.cands[i].external && m.cands[i].base.Conversion == "backend" {
				who := m.cands[i].base.Who()
				acctOrModel := m.activeRest(who) || m.activeRest(modelKey(who, m.cands[i].base.BackendModel))
				coolingProtos := 0
				for _, p := range wire.Protocols() {
					if m.activeRest(scopedKey(who, p)) {
						coolingProtos++
					}
				}
				wantPartial := !acctOrModel && coolingProtos > 0 && coolingProtos < len(wire.Protocols())
				if sn.PartialCooldown != wantPartial {
					t.Fatalf("cand %d PartialCooldown=%v want %v (acctOrModel=%v coolingProtos=%d)",
						i, sn.PartialCooldown, wantPartial, acctOrModel, coolingProtos)
				}
			}
		}
	}

	// 2. PeekTenant must NEVER grow len(reg.tenants).
	m.peekSeq++
	m.reg.mu.Lock()
	beforeTenants := len(m.reg.tenants)
	m.reg.mu.Unlock()
	if got := m.reg.PeekTenant(fmt.Sprintf("tnt_ghost_%d", m.peekSeq)); got != nil {
		t.Fatalf("PeekTenant returned non-nil for unseen tenant: %v", got)
	}
	if got := m.reg.PeekTenant(""); got != nil {
		t.Fatalf("PeekTenant returned non-nil for empty tenant: %v", got)
	}
	if got := m.reg.PeekTenant("tnt_prop"); got != m.state {
		t.Fatalf("PeekTenant did not return existing tenant state")
	}
	m.reg.mu.Lock()
	afterTenants := len(m.reg.tenants)
	m.reg.mu.Unlock()
	if afterTenants != beforeTenants {
		t.Fatalf("PeekTenant grew reg.tenants from %d to %d", beforeTenants, afterTenants)
	}

	// 3. All 11 strategies return a valid duplicate-free ordering and never pick a cooled candidate
	// over an uncooled usable candidate.
	assertAllStrategiesValid(t, m.state, m.group, m.viewForProto(m.activeProto), 0)

	// 4. RPM ts slices stay strictly non-decreasing (sorted) with no empty leaked keys.
	m.state.rpms.mu.Lock()
	for who, ts := range m.state.rpms.m {
		if len(ts) == 0 {
			m.state.rpms.mu.Unlock()
			t.Fatalf("empty RPM slice leaked in map for %q", who)
		}
		if !slices.IsSortedFunc(ts, time.Time.Compare) {
			cp := slices.Clone(ts)
			m.state.rpms.mu.Unlock()
			t.Fatalf("RPM ts slice for %q is unsorted: %v", who, cp)
		}
	}
	m.state.rpms.mu.Unlock()
}

func TestPropRouteHealthStateMachine(t *testing.T) {
	proptest.RunStateMachine(t, 100, 40, newRouteHealthMachine)
}
