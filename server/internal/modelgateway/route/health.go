package route

import (
	"math"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	CooldownScopeAccount  = "account"
	CooldownScopeModel    = "model"
	CooldownScopeProtocol = "protocol"
)

type CandidateHealthSpec struct {
	SnapshotIndex     int
	Priority          int32
	Usable            bool
	ProviderID        string
	AccountID         string
	BackendModel      string
	Protocol          wire.Protocol
	ExternalConnector bool
	Conversion        string
}

func (c CandidateHealthSpec) Who() string { return c.ProviderID + "/" + c.AccountID }

type CooldownSnapshot struct {
	Scope            string
	Reason           modelgateway.ErrorClass
	By               string
	Protocol         wire.Protocol
	Until            time.Time
	RemainingSeconds int64
	Failures         int
}

type CandidateHealthSnapshot struct {
	Inflight        int
	Queued          int
	RecentRPM       int
	DecayedTokens   int64
	Sunk            bool
	SlowStarts      int
	DrainActive     bool
	TTFTMS          *int64
	TPS             *float64
	Cooldown        *CooldownSnapshot
	PartialCooldown bool
}

type ResetTarget struct {
	ProviderID        string
	AccountID         string
	BackendModel      string
	Protocol          wire.Protocol
	ExternalConnector bool
	Conversion        string
	ProtocolExplicit  bool
}

func (t ResetTarget) Who() string { return t.ProviderID + "/" + t.AccountID }

type ResetResult struct {
	ClearedCooldowns  int
	ClearedSunk       int
	ClearedSlowStarts int
	DrainReset        bool
}

func (r *Registry) PeekTenant(tenantID string) *State {
	if r == nil || tenantID == "" {
		return nil
	}
	if m := r.snap.Load(); m != nil {
		return (*m)[tenantID]
	}
	return nil
}

func (s *State) DrainActiveKey(group string) string {
	if s == nil || group == "" {
		return ""
	}
	return s.drainKey(group)
}

func (s *State) SnapshotCandidates(group, strategy string, specs []CandidateHealthSpec) []CandidateHealthSnapshot {
	out := make([]CandidateHealthSnapshot, len(specs))
	if len(specs) == 0 {
		return out
	}
	if s == nil {
		if strategy == StrategyDrain || strategy == StrategyPaceDrain {
			if idx := defaultDrainFallbackIndex(specs); idx >= 0 {
				out[idx].DrainActive = true
			}
		}
		return out
	}

	now := s.now()
	var whoStack [32]string
	var whos []string
	var keyBuf [192]byte

	s.rests.mu.RLock()
	if len(s.rests.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			if cd, partial := activeCooldownLocked(s.rests.m, specs[i], whos[i], now, &keyBuf); cd != nil {
				out[i].Cooldown = cd
				out[i].PartialCooldown = partial
			}
		}
	}
	s.rests.mu.RUnlock()

	s.lanes.mu.Lock()
	if len(s.lanes.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			if ln := s.lanes.m[whos[i]]; ln != nil {
				out[i].Inflight = max(ln.busy, 0)
				out[i].Queued = len(ln.queue)
			}
		}
	}
	s.lanes.mu.Unlock()

	cutoff := now.Add(-rpmWindow)
	s.rpms.mu.Lock()
	if len(s.rpms.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			if ts := s.rpms.m[whos[i]]; len(ts) > 0 {
				out[i].RecentRPM = countRPMWindow(ts, cutoff, now)
			}
		}
	}
	s.rpms.mu.Unlock()

	s.usage.mu.RLock()
	if len(s.usage.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			if e, ok := s.usage.m[whos[i]]; ok {
				if d := e.use.decayed(now); d > 0 {
					out[i].DecayedTokens = int64(math.Round(d))
				}
			}
		}
	}
	s.usage.mu.RUnlock()

	s.speeds.mu.RLock()
	if len(s.speeds.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			mk := appendModelKey(keyBuf[:0], whos[i], specs[i].BackendModel)
			e, exists := s.speeds.m[string(mk)]
			if !exists || now.Sub(e.sample.at) > speedHalfLife || e.sample.ttftMS <= 0 {
				continue
			}
			ttft := int64(math.Round(e.sample.ttftMS))
			out[i].TTFTMS = &ttft
			if e.sample.tps > 0 {
				tps := math.Round(e.sample.tps*10) / 10
				out[i].TPS = &tps
			}
		}
	}
	s.speeds.mu.RUnlock()

	s.sunk.mu.RLock()
	if len(s.sunk.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			if s.sunk.m[whos[i]].n > 0 {
				out[i].Sunk = true
			}
		}
	}
	s.sunk.mu.RUnlock()

	s.slowRuns.mu.Lock()
	if len(s.slowRuns.m) > 0 {
		whos = ensureCandidateWhos(whos, whoStack[:0], specs)
		for i := range specs {
			mk := appendModelKey(keyBuf[:0], whos[i], specs[i].BackendModel)
			out[i].SlowStarts = s.slowRuns.m[string(mk)]
		}
	}
	s.slowRuns.mu.Unlock()

	if (strategy == StrategyDrain || strategy == StrategyPaceDrain) && group != "" {
		activeKey := s.drainKey(group)
		matched := false
		if activeKey != "" {
			whos = ensureCandidateWhos(whos, whoStack[:0], specs)
			for i := range specs {
				if specs[i].Usable && specs[i].SnapshotIndex >= 0 {
					dk := strconv.AppendInt(keyBuf[:0], int64(specs[i].SnapshotIndex), 10)
					dk = append(dk, '|')
					dk = append(dk, whos[i]...)
					if string(dk) == activeKey {
						out[i].DrainActive = true
						matched = true
						break
					}
				}
			}
		}
		if !matched {
			if idx := defaultDrainFallbackIndex(specs); idx >= 0 {
				out[idx].DrainActive = true
			}
		}
	}

	return out
}

func ensureCandidateWhos(whos, stack []string, specs []CandidateHealthSpec) []string {
	if whos != nil {
		return whos
	}
	if len(specs) <= cap(stack) {
		whos = stack[:len(specs)]
	} else {
		whos = make([]string, len(specs))
	}
	for i := range specs {
		whos[i] = specs[i].Who()
	}
	return whos
}

func appendModelKey(dst []byte, who, model string) []byte {
	dst = append(dst, who...)
	dst = append(dst, '\x00', 'm', '\x00')
	return append(dst, model...)
}

func appendScopedKey(dst []byte, who string, p wire.Protocol) []byte {
	dst = append(dst, who...)
	dst = append(dst, '\x00')
	return append(dst, p...)
}

func defaultDrainFallbackIndex(specs []CandidateHealthSpec) int {
	best := -1
	for i, sp := range specs {
		if !sp.Usable || sp.SnapshotIndex < 0 {
			continue
		}
		if best < 0 || sp.Priority < specs[best].Priority {
			best = i
		}
	}
	return best
}

func activeCooldownLocked(m map[string]Rest, sp CandidateHealthSpec, who string, now time.Time, keyBuf *[192]byte) (*CooldownSnapshot, bool) {
	var best *CooldownSnapshot
	consider := func(scope string, proto wire.Protocol, r Rest, ok bool) bool {
		if !ok || !now.Before(r.Until) {
			return false
		}
		if best == nil || r.Until.After(best.Until) {
			rem := int64(math.Ceil(r.Until.Sub(now).Seconds()))
			if rem < 1 {
				rem = 1
			}
			by := r.By
			if by == "" {
				by = "cooldown"
			}
			best = &CooldownSnapshot{
				Scope:            scope,
				Reason:           r.Why,
				By:               by,
				Protocol:         proto,
				Until:            r.Until.UTC(),
				RemainingSeconds: rem,
				Failures:         r.Failures,
			}
		}
		return true
	}

	accountOrModelCooling := false
	if r, ok := m[who]; consider(CooldownScopeAccount, "", r, ok) {
		accountOrModelCooling = true
	}

	if sp.BackendModel != "" {
		mk := appendModelKey(keyBuf[:0], who, sp.BackendModel)
		if r, ok := m[string(mk)]; consider(CooldownScopeModel, "", r, ok) {
			accountOrModelCooling = true
		}
	}

	partial := false
	if sp.ExternalConnector {
		if sp.Conversion == "backend" {
			protos := wire.Protocols()
			coolingProtos := 0
			for _, p := range protos {
				pk := appendScopedKey(keyBuf[:0], who, p)
				if r, ok := m[string(pk)]; consider(CooldownScopeProtocol, p, r, ok) {
					coolingProtos++
				}
			}
			if !accountOrModelCooling && coolingProtos > 0 && coolingProtos < len(protos) {
				partial = true
			}
		} else if sp.Protocol != "" {
			pk := appendScopedKey(keyBuf[:0], who, sp.Protocol)
			r, ok := m[string(pk)]
			consider(CooldownScopeProtocol, sp.Protocol, r, ok)
		}
	}

	return best, partial
}

func (s *State) ResetCooldowns(group string, targets []ResetTarget, resetDrain bool) ResetResult {
	var res ResetResult
	if s == nil {
		return res
	}
	now := s.now()

	if len(targets) > 0 {
		s.rests.mu.Lock()
		if s.rests.m != nil {
			deleteKey := func(k string) {
				if r, ok := s.rests.m[k]; ok {
					if now.Before(r.Until) {
						res.ClearedCooldowns++
					}
					delete(s.rests.m, k)
				}
				delete(s.rests.failures, k)
			}
			for _, t := range targets {
				who := t.Who()
				if t.ExternalConnector && t.Conversion == "backend" && t.ProtocolExplicit {
					if t.Protocol != "" {
						deleteKey(scopedKey(who, t.Protocol))
					}
					continue
				}
				deleteKey(who)
				if t.BackendModel != "" {
					deleteKey(modelKey(who, t.BackendModel))
				}
				if t.ExternalConnector {
					protos := []wire.Protocol{t.Protocol}
					if t.Conversion == "backend" {
						protos = wire.Protocols()
					}
					for _, p := range protos {
						if p != "" {
							deleteKey(scopedKey(who, p))
						}
					}
				}
			}
		}

		s.sunk.mu.Lock()
		if s.sunk.m != nil {
			for _, t := range targets {
				if t.ExternalConnector && t.Conversion == "backend" && t.ProtocolExplicit {
					continue
				}
				who := t.Who()
				if _, ok := s.sunk.m[who]; ok {
					delete(s.sunk.m, who)
					res.ClearedSunk++
				}
			}
		}
		s.sunk.mu.Unlock()

		s.slowRuns.mu.Lock()
		if s.slowRuns.m != nil {
			for _, t := range targets {
				if t.ExternalConnector && t.Conversion == "backend" && t.ProtocolExplicit {
					continue
				}
				if t.BackendModel == "" {
					continue
				}
				mk := modelKey(t.Who(), t.BackendModel)
				if n := s.slowRuns.m[mk]; n > 0 {
					delete(s.slowRuns.m, mk)
					res.ClearedSlowStarts++
				}
			}
		}
		s.slowRuns.mu.Unlock()
		s.rests.mu.Unlock()
	}

	if resetDrain && group != "" {
		s.drains.mu.Lock()
		if s.drains.m != nil {
			if _, ok := s.drains.m[group]; ok {
				delete(s.drains.m, group)
				res.DrainReset = true
			}
		}
		s.drains.mu.Unlock()
	}

	return res
}
