// 来源：yetone/magpie internal/gateway/affinity.go（affine 的"会话留在上次回答它的账户"）与 gateway.go 的 sessionHeaders /
// conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动（D-078）：粘连状态从包级 sticks 移到租户 State，只在进程内存中、带过期时间，不写 affinity.json；保存的键是
// 会话键的 SHA-256（作用域 + 会话请求头或会话前缀的哈希），值只有账户，不保存会话 ID、请求头原文或任何正文；会话前缀的哈希由
// modelgateway/translate.PrefixHash 计算。去掉按轮次 / 缓存命中 Token 决定是否保持（session / turn / cache 模式）、
// leastHeld 与 opening：P0 只在粘连有效期内保持。

package route

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

// sessionHeaders 是 Agent 自己报告会话 ID 的请求头（上游 sessionHeaders）。
var sessionHeaders = []string{
	"x-claude-code-session-id", "x-session-affinity", "x-session-id", "session_id", "session-id", "x-opencode-session",
}

// SessionKey 返回会话粘连的键：Agent 报告了会话 ID 时取会话请求头，否则取会话前缀的哈希（prefixHash，可为空）；两者都没有时
// 返回空串（不粘连）。scope 限定粘连的范围（Host 传入实例与路由组版本：同一会话换了实例或路由版本不沿用）。返回值是 SHA-256
// 摘要的十六进制，不含会话 ID 或正文。
func SessionKey(scope string, h http.Header, prefixHash string) string {
	v := ""
	for _, name := range sessionHeaders {
		if s := strings.TrimSpace(h.Get(name)); s != "" {
			v = "h:" + s[:min(len(s), 256)]
			break
		}
	}
	if v == "" && prefixHash != "" {
		v = "p:" + prefixHash
	}
	if v == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(scope + "\x00" + v))
	return hex.EncodeToString(sum[:])
}

type stick struct {
	who          string
	model        string
	effort       string
	until        time.Time
	cachedAt     time.Time
	cachedTokens int64
}

// autoCacheFreshWindow 是 auto 粘连跨轮保持的缓存新鲜窗口（与 Magpie 5 分钟窗口对齐，D-124）。
const autoCacheFreshWindow = 5 * time.Minute

// autoCacheMinTokens 是 auto 粘连判定值得跨轮保持的最低缓存命中/写入 Token 数（D-124）。
const autoCacheMinTokens int64 = 1024

type stickies struct {
	mu sync.Mutex
	m  map[string]stick // 会话键（哈希）→ 上次回答的账户
}

// Stick 记录 c 的账户回答了会话 key（SessionKey 的结果）：在 StickyTTL 内同一会话的请求先尝试这个账户。
func (s *State) Stick(key string, c Candidate) {
	s.StickWithUsage(key, c, 0)
}

// StickWithUsage 记录 c 回答了会话 key 以及本次回复的白名单缓存命中/写入 Token 合计（供 auto 粘连判断新鲜度，D-124）。
func (s *State) StickWithUsage(key string, c Candidate, cacheTokens int64) {
	if key == "" {
		return
	}
	now := s.now()
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	if s.sticky.m == nil {
		s.sticky.m = map[string]stick{}
	}
	if _, ok := s.sticky.m[key]; !ok && len(s.sticky.m) >= s.opt.MaxSticky {
		s.evict(now)
	}
	st := stick{
		who:    c.Who(),
		model:  c.BackendModel,
		effort: c.ReasoningEffort,
		until:  now.Add(s.opt.StickyTTL),
	}
	if cacheTokens >= autoCacheMinTokens {
		st.cachedAt = now
		st.cachedTokens = cacheTokens
	}
	s.sticky.m[key] = st
}

// evict drops the expired sticks, and when none had expired the one closest to expiring. Called with
// sticky held.
func (s *State) evict(now time.Time) {
	oldest, at := "", time.Time{}
	for k, st := range s.sticky.m {
		if !now.Before(st.until) {
			delete(s.sticky.m, k)
			continue
		}
		if oldest == "" || st.until.Before(at) {
			oldest, at = k, st.until
		}
	}
	if len(s.sticky.m) >= s.opt.MaxSticky && oldest != "" {
		delete(s.sticky.m, oldest)
	}
}

// stuckEntry returns the full stick record while unexpired.
func (s *State) stuckEntry(key string) (stick, bool) {
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	st, ok := s.sticky.m[key]
	if !ok {
		return stick{}, false
	}
	if !s.now().Before(st.until) {
		delete(s.sticky.m, key)
		return stick{}, false
	}
	return st, true
}

// stuck is the account that answered key last, while its stick lasts.
func (s *State) stuck(key string) (string, bool) {
	st, ok := s.stuckEntry(key)
	return st.who, ok
}

// Sticky 返回租户当前保存的会话粘连数（测试与指标用）。
func (s *State) Sticky() int {
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	return len(s.sticky.m)
}

// willKeepSticky reports whether key currently has an unexpired stick that affineWithPolicy will honor
// for this request AND whose stuck candidate is present (and not resting, unless strict), so rotate
// does not waste a rotation tick on an already-stuck turn nor skip a tick when affinity will decline.
func (s *State) willKeepSticky(key string, policy Policy, cs []Candidate) bool {
	if key == "" {
		return false
	}
	mode := policy.AffinityMode
	if mode == "" {
		mode = AffinitySession
	}
	if mode == AffinityOff {
		return false
	}
	st, ok := s.stuckEntry(key)
	if !ok {
		return false
	}
	switch mode {
	case AffinityTurn:
		if policy.IsNewUserTurn {
			return false
		}
	case AffinityAuto:
		if policy.IsNewUserTurn && (st.cachedTokens < autoCacheMinTokens || st.cachedAt.IsZero() || s.now().Sub(st.cachedAt) >= autoCacheFreshWindow) {
			return false
		}
	}
	at := matchStuckCandidate(cs, st, mode == AffinityStrict)
	if at < 0 {
		return false
	}
	if mode == AffinityStrict {
		return true
	}
	_, resting := s.RestOf(cs[at])
	return !resting
}

func matchStuckCandidate(cs []Candidate, st stick, strict bool) int {
	// 1. Exact account + model + effort match (distinguishes two members sharing one account).
	for i, c := range cs {
		if c.Who() == st.who && c.BackendModel == st.model && c.ReasoningEffort == st.effort {
			return i
		}
	}
	if strict {
		// In strict mode, never silently jump to a different model or reasoning effort.
		return -1
	}
	// 2. Account + model match (if effort override changed across revisions).
	if st.model != "" {
		for i, c := range cs {
			if c.Who() == st.who && c.BackendModel == st.model {
				return i
			}
		}
		// Never silently jump to a different model on the same account when model was recorded.
		return -1
	}
	// 3. Legacy fallback when no model was recorded.
	for i, c := range cs {
		if c.Who() == st.who {
			return i
		}
	}
	return -1
}

// affineWithPolicy applies Magpie's 5 affinity modes (auto / session / turn / off / strict, D-124).
// The bool return indicates whether AffinityStrict actively pinned the session to a single candidate.
func (s *State) affineWithPolicy(strategy, group, key string, cs []Candidate, policy Policy) ([]Candidate, bool) {
	mode := policy.AffinityMode
	if mode == "" {
		mode = AffinitySession
	}
	if mode == AffinityOff {
		return cs, false
	}
	st, ok := s.stuckEntry(key)
	if !ok {
		return cs, false
	}
	switch mode {
	case AffinityTurn:
		if policy.IsNewUserTurn {
			return cs, false
		}
	case AffinityAuto:
		if policy.IsNewUserTurn {
			if st.cachedTokens < autoCacheMinTokens || st.cachedAt.IsZero() || s.now().Sub(st.cachedAt) >= autoCacheFreshWindow {
				return cs, false
			}
		}
	}
	at := matchStuckCandidate(cs, st, mode == AffinityStrict)
	if at < 0 {
		return cs, false
	}
	if mode == AffinityStrict {
		// strict: 始终锁定上次回答该会话的候选，即使处于冷却也不切换到其他候选；新会话仍按策略正常路由。
		if strategy == StrategyWeighted && at > 0 {
			s.weightedKept(group, cs[0], cs[at])
		}
		return []Candidate{cs[at]}, true
	}
	if at == 0 {
		return cs, false
	}
	if _, resting := s.RestOf(cs[at]); resting {
		return cs, false
	}
	if strategy == StrategyWeighted {
		s.weightedKept(group, cs[0], cs[at])
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[at])
	out = append(out, cs[:at]...)
	return append(out, cs[at+1:]...), false
}
