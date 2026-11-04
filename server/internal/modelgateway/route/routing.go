// 来源：yetone/magpie internal/gateway/routing.go（restAfter / rateRest / served / clearRest、Ordered 与 Weighted 分支）
// 与 fallback.go（restLast、restingUntil、restOf、fallbackCooldown）@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：冷却状态从包级 routed / restingUntil 移到租户 State；时间来自注入的时钟；失败原因只取插件的错误类别
// （modelgateway.ErrorClass）与 Retry-After，去掉 creditWords / quotaWords / resetsWhen 等读取错误正文的正则、订阅窗口
// （allowance）、验证链接与 OpenRouter 共享池判断；认证失败的账户冷却 30 分钟（停用故障凭据而不是反复重试，plan §4.4），
// 外部 connector 的 403 只冷却该账户在所收协议上的请求（Candidate.ProtocolScope，确认事项 194）；
// 只保留 order（按 priority，同一成员内按账户顺序）与 weighted 两种排序，smart / rotate / least-used / pace 是 P1。

package route

import (
	"cmp"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 候选失败后的冷却时长。
const (
	// cooldown 是首次失败（或限流而上游没说多久）的冷却。
	cooldown = time.Minute
	// longestRetry 是反复失败时指数退避的上限。
	longestRetry = 10 * time.Minute
	// longestRateRest 是反复限流时退避的上限。
	longestRateRest = 30 * time.Minute
	// rateForget：上次限流的冷却结束这么久之后再被限流，按新的一次计。
	rateForget = 30 * time.Minute
	// authRest 是凭据被拒的冷却：需要管理员处理，不反复尝试。
	authRest = 30 * time.Minute
	// longestWait 是上游 Retry-After 最多被相信的时长。
	longestWait = time.Hour
)

// Rest 是一个账户失败后的冷却：原因（错误类别）、截止时间与时长的来由。
type Rest struct {
	Why   modelgateway.ErrorClass
	Until time.Time
	// By 为 retry-after（上游的 Retry-After）、cooldown（首次）、backoff（连续失败加倍）或 auth（凭据被拒）。
	By       string
	Failures int
	// Protocol 不为空时冷却只作用于账户收到这个协议的请求（外部 connector 的 403，见 Candidate.ProtocolScope）；为空时作用于
	// 整个账户。
	Protocol wire.Protocol
}

type rests struct {
	mu       sync.Mutex
	m        map[string]Rest // 账户（或"账户 × 协议"，见 scopedKey）→ 冷却
	failures map[string]int  // 账户 → 上次成功以来的失败次数
}

// scopedKey is the rest key of who's requests on protocol p alone.
func scopedKey(who string, p wire.Protocol) string { return who + "\x00" + string(p) }

// Failed 记录候选的一次可切换失败（首字节之前），让它的账户冷却：限流按 Retry-After（没有时一分钟，紧接着再被限流时加倍，
// 最长 30 分钟）并沉到同一成员的末尾；凭据被拒冷却 30 分钟；其他失败一分钟起指数退避，最长 10 分钟。不可切换的错误
// （请求不合法、客户端中止、流中断）不冷却。不知道上游状态码，凭据被拒按整个账户冷却；Dispatch 用 failedStatus。
func (s *State) Failed(c Candidate, class modelgateway.ErrorClass, retryAfter time.Duration) Rest {
	return s.failedStatus(c, class, 0, retryAfter)
}

// failedStatus is Failed knowing the upstream's status code: a 403 refusal of a candidate with a protocol scope
// (an external connector) rests the account on that protocol only — the backend may refuse one protocol (Sub2API's
// messages dispatch) and serve the others with the same key, and the error body that would tell the two apart is
// never read. 401 and a refusal without a status code (the credential gone before the call) rest the whole account.
func (s *State) failedStatus(c Candidate, class modelgateway.ErrorClass, status int, retryAfter time.Duration) Rest {
	if !class.Retryable() {
		return Rest{}
	}
	now := s.now()
	who := c.Who()
	key := who
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	if s.rests.m == nil {
		s.rests.m, s.rests.failures = map[string]Rest{}, map[string]int{}
	}
	r := Rest{Why: class, By: "cooldown"}
	var d time.Duration
	switch class {
	case modelgateway.ErrorAuth:
		d, r.By = authRest, "auth"
		if status == http.StatusForbidden && c.ProtocolScope != "" {
			key, r.Protocol = scopedKey(who, c.ProtocolScope), c.ProtocolScope
		}
	case modelgateway.ErrorRateLimited:
		n := 1
		if prev, ok := s.rests.m[who]; ok && prev.Why == modelgateway.ErrorRateLimited {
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
		s.sunk.sink(who, now)
	default:
		s.rests.failures[who]++
		n := s.rests.failures[who]
		d, r.By, r.Failures = min(cooldown<<min(n-1, 10), longestRetry), "backoff", n
		if ra := min(retryAfter, longestWait); ra > d {
			d, r.By = ra, "retry-after"
		}
	}
	r.Until = now.Add(d)
	// Keep the longer existing rest. A later, shorter failure must not make a
	// credential available before the cooldown already in force expires.
	if prev, ok := s.rests.m[key]; ok && prev.Until.After(r.Until) {
		r.Until = prev.Until
		r.By = prev.By
		r.Failures = max(r.Failures, prev.Failures)
	}
	s.rests.m[key] = r
	return r
}

// Served 记录候选成功回答：结束其账户的冷却（与它在本次协议上的冷却）并清零连续失败次数。账户在其他协议上的冷却保留：
// 一个协议的成功不说明另一个协议已被允许。
func (s *State) Served(c Candidate) {
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	delete(s.rests.m, c.Who())
	if c.ProtocolScope != "" {
		delete(s.rests.m, scopedKey(c.Who(), c.ProtocolScope))
	}
	delete(s.rests.failures, c.Who())
}

// RestOf 返回候选当前的冷却（没有冷却时 false）：整个账户的冷却，或候选有协议范围时该账户在这个协议上的冷却。
func (s *State) RestOf(c Candidate) (Rest, bool) {
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	now := s.now()
	if r, ok := s.rests.m[c.Who()]; ok && now.Before(r.Until) {
		return r, true
	}
	if c.ProtocolScope != "" {
		if r, ok := s.rests.m[scopedKey(c.Who(), c.ProtocolScope)]; ok && now.Before(r.Until) {
			return r, true
		}
	}
	return Rest{}, false
}

// Order 返回本次请求尝试候选的顺序（不修改 cs）：
//
//  1. 按 priority、同一成员内按账户顺序排列；weighted 策略再把平滑加权轮转选中的候选放到最前（group 是轮转的范围，
//     通常是路由组版本 ID）；order 策略中被限流过的账户沉到同一成员的末尾（sink）。
//  2. 冷却中的候选排到所有可用候选之后（仍可作为最后的选择）。
//  3. 会话粘连：sticky 不为空且上次回答该会话的账户仍在候选中、没有冷却时，放到最前。
func (s *State) Order(strategy, group string, cs []Candidate, sticky string) []Candidate {
	out := slices.Clone(cs)
	slices.SortStableFunc(out, func(a, b Candidate) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Member, b.Member), cmp.Compare(a.Rank, b.Rank))
	})
	if strategy == StrategyWeighted {
		out = s.weightedFirst(group, out)
	} else {
		out = s.sinkLast(out)
	}
	out = s.restLast(out)
	if sticky != "" {
		out = s.affine(strategy, group, sticky, out)
	}
	return out
}

// restLast moves those resting after a recent failure behind the rest, each part in its order.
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
