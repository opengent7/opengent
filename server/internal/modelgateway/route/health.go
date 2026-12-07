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
	SnapshotIndex int
	Priority      int32
	// false 时不匹配也不回退为 DrainActive。
	Usable            bool
	ProviderID        string
	AccountID         string
	BackendModel      string
	Protocol          wire.Protocol
	ExternalConnector bool
	Conversion        string
}

func (c CandidateHealthSpec) Who() string { return c.ProviderID + "/" + c.AccountID }

func (c CandidateHealthSpec) drainCandidateKey() string {
	if !c.Usable || c.SnapshotIndex < 0 {
		return ""
	}
	return strconv.Itoa(c.SnapshotIndex) + "|" + c.Who()
}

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
	// 为 true 时仅清指定协议的 403 冷却，不展开清其他协议、整账户冷却或沉底。
	ProtocolExplicit bool
}

func (t ResetTarget) Who() string { return t.ProviderID + "/" + t.AccountID }

type ResetResult struct {
	ClearedCooldowns  int
	ClearedSunk       int
	ClearedSlowStarts int
	DrainReset        bool
}

// 只读查找且不分配条目，防止健康轮询导致空闲租户内存增长。
func (r *Registry) PeekTenant(tenantID string) *State {
	if r == nil || tenantID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tenants[tenantID]
}

func (s *State) DrainActiveKey(group string) string {
	if s == nil || group == "" {
		return ""
	}
	return s.drainKey(group)
}

// 各子系统独立加锁不嵌套（防死锁），且不修改热路径状态；s==nil 时返回零值快照。
func (s *State) SnapshotCandidates(group, strategy string, specs []CandidateHealthSpec) []CandidateHealthSnapshot {
	out := make([]CandidateHealthSnapshot, len(specs))
	if len(specs) == 0 {
		return out
	}
	if s == nil {
		if strategy == StrategyDrain {
			if idx := defaultDrainFallbackIndex(specs); idx >= 0 {
				out[idx].DrainActive = true
			}
		}
		return out
	}

	now := s.now()

	s.rests.mu.Lock()
	if s.rests.m != nil {
		for i, sp := range specs {
			if cd, partial := activeCooldownLocked(s.rests.m, sp, now); cd != nil {
				out[i].Cooldown = cd
				out[i].PartialCooldown = partial
			}
		}
	}
	s.rests.mu.Unlock()

	s.lanes.mu.Lock()
	if s.lanes.m != nil {
		for i, sp := range specs {
			if ln := s.lanes.m[sp.Who()]; ln != nil {
				out[i].Inflight = max(ln.busy, 0)
				out[i].Queued = len(ln.queue)
			}
		}
	}
	s.lanes.mu.Unlock()

	// 排除未来预约时间戳（at > now）且不修改底层切片。
	cutoff := now.Add(-rpmWindow)
	s.rpms.mu.Lock()
	if s.rpms.m != nil {
		for i, sp := range specs {
			ts := s.rpms.m[sp.Who()]
			cnt := 0
			for _, at := range ts {
				if at.After(cutoff) && !at.After(now) {
					cnt++
				}
			}
			out[i].RecentRPM = cnt
		}
	}
	s.rpms.mu.Unlock()

	s.usage.mu.Lock()
	if s.usage.m != nil {
		for i, sp := range specs {
			if u, ok := s.usage.m[sp.Who()]; ok {
				if d := u.decayed(now); d > 0 {
					out[i].DecayedTokens = int64(math.Round(d))
				}
			}
		}
	}
	s.usage.mu.Unlock()

	s.speeds.mu.Lock()
	if s.speeds.m != nil {
		for i, sp := range specs {
			sm, exists := s.speeds.m[modelKey(sp.Who(), sp.BackendModel)]
			if !exists || now.Sub(sm.at) > speedHalfLife || sm.ttftMS <= 0 {
				continue
			}
			ttft := int64(math.Round(sm.ttftMS))
			out[i].TTFTMS = &ttft
			if sm.tps > 0 {
				tps := math.Round(sm.tps*10) / 10
				out[i].TPS = &tps
			}
		}
	}
	s.speeds.mu.Unlock()

	s.sunk.mu.Lock()
	if s.sunk.m != nil {
		for i, sp := range specs {
			if s.sunk.m[sp.Who()].n > 0 {
				out[i].Sunk = true
			}
		}
	}
	s.sunk.mu.Unlock()

	s.slowRuns.mu.Lock()
	if s.slowRuns.m != nil {
		for i, sp := range specs {
			out[i].SlowStarts = s.slowRuns.m[modelKey(sp.Who(), sp.BackendModel)]
		}
	}
	s.slowRuns.mu.Unlock()

	if strategy == StrategyDrain && group != "" {
		activeKey := s.drainKey(group)
		matched := false
		if activeKey != "" {
			for i, sp := range specs {
				if sp.drainCandidateKey() == activeKey {
					out[i].DrainActive = true
					matched = true
					break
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

func activeCooldownLocked(m map[string]Rest, sp CandidateHealthSpec, now time.Time) (*CooldownSnapshot, bool) {
	who := sp.Who()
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
		if r, ok := m[modelKey(who, sp.BackendModel)]; consider(CooldownScopeModel, "", r, ok) {
			accountOrModelCooling = true
		}
	}

	partial := false
	if sp.ExternalConnector {
		if sp.Conversion == "backend" {
			protos := []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
			coolingProtos := 0
			for _, p := range protos {
				if r, ok := m[scopedKey(who, p)]; consider(CooldownScopeProtocol, p, r, ok) {
					coolingProtos++
				}
			}
			if !accountOrModelCooling && coolingProtos > 0 && coolingProtos < len(protos) {
				partial = true
			}
		} else if sp.Protocol != "" {
			r, ok := m[scopedKey(who, sp.Protocol)]
			consider(CooldownScopeProtocol, sp.Protocol, r, ok)
		}
	}

	return best, partial
}

// 锁序 rests.mu → sunk.mu / slowRuns.mu，防与并发 429 或慢启动升级交错产生残留冷却/缺失沉底。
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
						protos = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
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
