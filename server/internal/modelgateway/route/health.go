package route

import (
	"math"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// CooldownScope 标明冷却作用范围：整个账户、单个后端模型或单个协议（D-125）。
const (
	CooldownScopeAccount  = "account"
	CooldownScopeModel    = "model"
	CooldownScopeProtocol = "protocol"
)

// CandidateHealthSpec 描述健康面板查询的一个运行态候选（不含凭据与 URL）。
type CandidateHealthSpec struct {
	// UsableIndex 是成员在当前可用成员列表中的序号（与 drainKey 的 Member 字段对齐）；不可用成员传 -1。
	UsableIndex       int
	ProviderID        string
	AccountID         string
	BackendModel      string
	Protocol          wire.Protocol
	ExternalConnector bool
	// Conversion 为 "backend" 且 ExternalConnector 为 true 时检查全部三种协议的 403 协议级冷却。
	Conversion string
}

// Who 返回该候选在冷却、沉底、并发与 RPM 映射中的键，与 Candidate.Who 一致。
func (c CandidateHealthSpec) Who() string { return c.ProviderID + "/" + c.AccountID }

// drainCandidateKey 返回 drain 游标使用的候选键（UsableIndex < 0 时为空）。
func (c CandidateHealthSpec) drainCandidateKey() string {
	if c.UsableIndex < 0 {
		return ""
	}
	return strconv.Itoa(c.UsableIndex) + "|" + c.Who()
}

// CooldownSnapshot 是脱敏后的内存冷却快照（仅固定枚举与时间计数，不含上游错误正文，D-076 / D-125）。
type CooldownSnapshot struct {
	Scope            string
	Reason           modelgateway.ErrorClass
	By               string
	Protocol         wire.Protocol
	Until            time.Time
	RemainingSeconds int64
	Failures         int
}

// CandidateHealthSnapshot 是单个候选在 Gateway 内存中的实时运行态快照（D-125）。
type CandidateHealthSnapshot struct {
	Inflight      int
	Queued        int
	RecentRPM     int
	DecayedTokens int64
	Sunk          bool
	SlowStarts    int
	DrainActive   bool
	TTFTMS        *int64
	TPS           *float64
	Cooldown      *CooldownSnapshot
}

// ResetTarget 指定要清除冷却的单个候选范围。
type ResetTarget struct {
	ProviderID        string
	AccountID         string
	BackendModel      string
	Protocol          wire.Protocol
	ExternalConnector bool
	Conversion        string
}

// Who 返回该重置目标在路由状态中的账户键。
func (t ResetTarget) Who() string { return t.ProviderID + "/" + t.AccountID }

// ResetResult 报告一次冷却重置清理的内存条目计数。
type ResetResult struct {
	ClearedCooldowns  int
	ClearedSunk       int
	ClearedSlowStarts int
	DrainReset        bool
}

// PeekTenant 只读查找租户的路由状态：租户尚无运行态时返回 nil，不分配新条目（防止健康轮询导致空闲租户内存增长，D-125）。
func (r *Registry) PeekTenant(tenantID string) *State {
	if r == nil || tenantID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tenants[tenantID]
}

// SnapshotCandidates 读取一组候选在当前租户 State 中的实时运行态。每个子系统独立加锁、绝不嵌套持锁，保证无死锁且不修改热路径状态。
// s 为 nil（租户尚未发生流量）时全部返回零值健康快照（drain 策略下仍按首个可用候选标注 DrainActive）。
func (s *State) SnapshotCandidates(group, strategy string, specs []CandidateHealthSpec) []CandidateHealthSnapshot {
	out := make([]CandidateHealthSnapshot, len(specs))
	if len(specs) == 0 {
		return out
	}
	if s == nil {
		if strategy == StrategyDrain {
			for i, sp := range specs {
				if sp.UsableIndex >= 0 {
					out[i].DrainActive = true
					break
				}
			}
		}
		return out
	}

	now := s.now()

	// 1. 冷却状态（rests）
	s.rests.mu.Lock()
	if s.rests.m != nil {
		for i, sp := range specs {
			if cd := activeCooldownLocked(s.rests.m, sp, now); cd != nil {
				out[i].Cooldown = cd
			}
		}
	}
	s.rests.mu.Unlock()

	// 2. 在途并发与排队（lanes）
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

	// 3. 近 60 秒 RPM 计数（只读统计，不修改切片）
	cutoff := now.Add(-rpmSpan)
	s.rpms.mu.Lock()
	if s.rpms.m != nil {
		for i, sp := range specs {
			ts := s.rpms.m[sp.Who()]
			cnt := 0
			for _, at := range ts {
				if at.After(cutoff) {
					cnt++
				}
			}
			out[i].RecentRPM = cnt
		}
	}
	s.rpms.mu.Unlock()

	// 4. 衰减 Token 用量（least_used）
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

	// 5. 近期首内容耗时与吞吐（fastest）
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

	// 6. 限流沉底（sunk）
	s.sunk.mu.Lock()
	if s.sunk.m != nil {
		for i, sp := range specs {
			if s.sunk.m[sp.Who()].n > 0 {
				out[i].Sunk = true
			}
		}
	}
	s.sunk.mu.Unlock()

	// 7. 连续慢启动计数（slowRuns）
	s.slowRuns.mu.Lock()
	if s.slowRuns.m != nil {
		for i, sp := range specs {
			out[i].SlowStarts = s.slowRuns.m[modelKey(sp.Who(), sp.BackendModel)]
		}
	}
	s.slowRuns.mu.Unlock()

	// 8. drain 策略游标（drains）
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
			for i, sp := range specs {
				if sp.UsableIndex >= 0 {
					out[i].DrainActive = true
					break
				}
			}
		}
	}

	return out
}

func activeCooldownLocked(m map[string]Rest, sp CandidateHealthSpec, now time.Time) *CooldownSnapshot {
	who := sp.Who()
	var best *CooldownSnapshot
	consider := func(scope string, proto wire.Protocol, r Rest, ok bool) {
		if !ok || !now.Before(r.Until) {
			return
		}
		if best != nil && !r.Until.After(best.Until) {
			return
		}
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

	r, ok := m[who]
	consider(CooldownScopeAccount, "", r, ok)

	if sp.BackendModel != "" {
		r, ok := m[modelKey(who, sp.BackendModel)]
		consider(CooldownScopeModel, "", r, ok)
	}

	if sp.ExternalConnector {
		protos := []wire.Protocol{sp.Protocol}
		if sp.Conversion == "backend" {
			protos = []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic}
		}
		for _, p := range protos {
			if p == "" {
				continue
			}
			r, ok := m[scopedKey(who, p)]
			consider(CooldownScopeProtocol, p, r, ok)
		}
	}

	return best
}

// ResetCooldowns 清除给定目标集合在租户 State 中的冷却（账户级、对应模型级与外部连接协议级）、沉底记录与慢启动计数；
// resetDrain 为 true 且 group 非空时同时清除该发布版本的 drain 游标。各子系统独立加锁，绝不嵌套。
func (s *State) ResetCooldowns(group string, targets []ResetTarget, resetDrain bool) ResetResult {
	var res ResetResult
	if s == nil {
		return res
	}
	now := s.now()

	// 1. 清除冷却与连续失败计数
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
		s.rests.mu.Unlock()

		// 2. 清除限流沉底
		s.sunk.mu.Lock()
		if s.sunk.m != nil {
			for _, t := range targets {
				who := t.Who()
				if _, ok := s.sunk.m[who]; ok {
					delete(s.sunk.m, who)
					res.ClearedSunk++
				}
			}
		}
		s.sunk.mu.Unlock()

		// 3. 清除连续慢启动计数
		s.slowRuns.mu.Lock()
		if s.slowRuns.m != nil {
			for _, t := range targets {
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
	}

	// 4. 可选重置 drain 游标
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
