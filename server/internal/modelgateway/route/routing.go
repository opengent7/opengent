// 来源：yetone/magpie internal/gateway/routing.go（restAfter / rateRest / served / clearRest、Ordered 与 Weighted 分支）
// 与 fallback.go（restLast、restingUntil、restOf、fallbackCooldown）@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"net/http"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	cooldown        = time.Minute
	longestRetry    = 10 * time.Minute
	longestRateRest = 30 * time.Minute
	rateForget      = 30 * time.Minute
	authRest        = 30 * time.Minute
	longestWait     = time.Hour
	longestQuotaCap = 7 * 24 * time.Hour
)

type Rest struct {
	Why      modelgateway.ErrorClass
	Until    time.Time
	By       string
	Failures int
	Protocol wire.Protocol
	Model    string
}

type rests struct {
	mu       sync.Mutex
	m        map[string]Rest
	failures map[string]int
}

func scopedKey(who string, p wire.Protocol) string { return who + "\x00" + string(p) }

func modelKey(who, model string) string { return who + "\x00m\x00" + model }

// 仅记录首字节前可切换失败（凭据被拒按整账户冷却；Dispatch 走 failedWithScope）。
func (s *State) Failed(c Candidate, class modelgateway.ErrorClass, retryAfter time.Duration) Rest {
	return s.failedWithScope(c, class, 0, retryAfter, false)
}

// RestUntil places an account into cooldown until an explicit quota-window reset timestamp (e.g. ChatGPT 5h/7d or Copilot 402 reset).
// Never shortens an already longer active cooldown.
func (s *State) RestUntil(c Candidate, why modelgateway.ErrorClass, until time.Time, by string) Rest {
	now := s.now()
	if !until.After(now) {
		return Rest{}
	}
	if maxUntil := now.Add(longestQuotaCap); until.After(maxUntil) {
		until = maxUntil
	}
	if by == "" {
		by = "quota_window"
	}
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	if s.rests.m == nil {
		s.rests.m, s.rests.failures = map[string]Rest{}, map[string]int{}
	}
	key := c.Who()
	r := Rest{Why: why, Until: until, By: by, Failures: 1}
	if prev, ok := s.rests.m[key]; ok && prev.Until.After(r.Until) {
		r.Until = prev.Until
		r.By = prev.By
		r.Failures = max(r.Failures, prev.Failures)
	}
	if _, exists := s.rests.m[key]; !exists && s.opt.MaxRests > 0 && len(s.rests.m) >= s.opt.MaxRests {
		s.evictRestsLocked(now)
	}
	s.rests.m[key] = r
	return r
}

func (s *State) failedWithScope(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped bool) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	s.clearSlowStart(c)
	return s.failedWithScopeLocked(c, class, status, retryAfter, modelScoped)
}

// Caller must hold s.rests.mu (lock order: rests.mu → sunk.mu / slowRuns.mu).
func (s *State) failedWithScopeLocked(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration, modelScoped bool) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	now := s.now()
	who := c.Who()
	key := who
	if s.rests.m == nil {
		s.rests.m, s.rests.failures = map[string]Rest{}, map[string]int{}
	}
	r := Rest{Why: class, By: "cooldown"}
	if modelScoped && class != modelgateway.ErrorAuth && c.BackendModel != "" {
		key, r.Model = modelKey(who, c.BackendModel), c.BackendModel
	}
	var d time.Duration
	switch class {
	case modelgateway.ErrorAuth:
		d, r.By = authRest, "auth"
		if status == http.StatusForbidden && c.ProtocolScope != "" {
			key, r.Protocol = scopedKey(who, c.ProtocolScope), c.ProtocolScope
		}
	case modelgateway.ErrorRateLimited:
		n := 1
		if prev, ok := s.rests.m[key]; ok && prev.Why == modelgateway.ErrorRateLimited {
			switch {
			case now.Before(prev.Until):
				n = max(prev.Failures, 1) // the same burst's retries don't stretch it
			case now.Sub(prev.Until) < rateForget:
				n = max(prev.Failures, 1) + 1
			}
		}
		d, r.Failures = min(cooldown<<min(n-1, 10), longestRateRest), n
		if n > 1 {
			r.By = "backoff"
		}
		if ra := min(retryAfter, longestWait); ra > 0 && ra >= d {
			d, r.By = ra, "retry-after"
		}
		if r.Model == "" {
			s.sunk.sink(who, now)
		}
	default:
		s.rests.failures[key]++
		n := s.rests.failures[key]
		d, r.By, r.Failures = min(cooldown<<min(n-1, 10), longestRetry), "backoff", n
		if ra := min(retryAfter, longestWait); ra > d {
			d, r.By = ra, "retry-after"
		}
	}
	r.Until = now.Add(d)
	// Never shorten an active cooldown (e.g. a later transient error must not override an auth rest).
	if prev, ok := s.rests.m[key]; ok && prev.Until.After(r.Until) {
		r.Until = prev.Until
		r.By = prev.By
		r.Failures = max(r.Failures, prev.Failures)
	}
	if _, exists := s.rests.m[key]; !exists && s.opt.MaxRests > 0 && len(s.rests.m) >= s.opt.MaxRests {
		s.evictRestsLocked(now)
	}
	s.rests.m[key] = r
	return r
}

func (s *State) evictRestsLocked(now time.Time) {
	for k, r := range s.rests.m {
		if !now.Before(r.Until) {
			delete(s.rests.m, k)
			delete(s.rests.failures, k)
		}
	}
	for len(s.rests.m) >= s.opt.MaxRests {
		var oldestKey string
		var oldestUntil time.Time
		first := true
		for k, r := range s.rests.m {
			if first || r.Until.Before(oldestUntil) {
				oldestKey, oldestUntil, first = k, r.Until, false
			}
		}
		if first {
			break
		}
		delete(s.rests.m, oldestKey)
		delete(s.rests.failures, oldestKey)
	}
}

// 仅清除账户级、本次协议与本次模型的冷却，保留其他协议/模型的独立冷却。
func (s *State) Served(c Candidate) {
	s.clearSlowStart(c)
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	who := c.Who()
	delete(s.rests.m, who)
	delete(s.rests.failures, who)
	if c.ProtocolScope != "" {
		pk := scopedKey(who, c.ProtocolScope)
		delete(s.rests.m, pk)
		delete(s.rests.failures, pk)
	}
	if c.BackendModel != "" {
		mk := modelKey(who, c.BackendModel)
		delete(s.rests.m, mk)
		delete(s.rests.failures, mk)
	}
}

func (s *State) RestOf(c Candidate) (Rest, bool) {
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	now := s.now()
	who := c.Who()
	if r, ok := s.rests.m[who]; ok && now.Before(r.Until) {
		return r, true
	}
	if c.ProtocolScope != "" {
		if r, ok := s.rests.m[scopedKey(who, c.ProtocolScope)]; ok && now.Before(r.Until) {
			return r, true
		}
	}
	if c.BackendModel != "" {
		if r, ok := s.rests.m[modelKey(who, c.BackendModel)]; ok && now.Before(r.Until) {
			return r, true
		}
	}
	return Rest{}, false
}

func (s *State) Order(strategy, group string, cs []Candidate, sticky string) []Candidate {
	return s.OrderWithPolicy(group, cs, sticky, Policy{
		Strategy:     strategy,
		AffinityMode: AffinitySession,
		SinkMode:     SinkSink,
	})
}

func (s *State) restLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	ready := make([]Candidate, 0, len(cs))
	var resting []Candidate
	for _, c := range cs {
		if _, ok := s.RestOf(c); ok {
			resting = append(resting, c)
		} else {
			ready = append(ready, c)
		}
	}
	return append(ready, resting...)
}
