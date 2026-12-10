// 来源：yetone/magpie internal/gateway/affinity.go（affine 的"会话留在上次回答它的账户"）与 gateway.go 的 sessionHeaders /
// conversationID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

var sessionHeaders = []string{
	"x-claude-code-session-id", "x-session-affinity", "x-session-id", "session_id", "session-id", "x-opencode-session",
}

// SessionHeaderValue returns the first non-empty trimmed client session header value
// (truncated to 256 bytes) without logging or storing it.
func SessionHeaderValue(h http.Header) string {
	for _, name := range sessionHeaders {
		if s := strings.TrimSpace(h.Get(name)); s != "" {
			return s[:min(len(s), 256)]
		}
	}
	return ""
}

// 返回 SHA-256 十六进制会话键（含 scope 隔离实例/路由版本），不保存原始会话 ID 或正文；无信号返回空。
func SessionKey(scope string, h http.Header, prefixHash string) string {
	v := ""
	if s := SessionHeaderValue(h); s != "" {
		v = "h:" + s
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

const autoCacheFreshWindow = 5 * time.Minute

const autoCacheMinTokens int64 = 1024

type stickies struct {
	mu sync.Mutex
	m  map[string]stick
}

func (s *State) Stick(key string, c Candidate) {
	s.StickWithUsage(key, c, 0)
}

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

// Caller must hold s.sticky.mu.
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

func (s *State) stuck(key string) (string, bool) {
	st, ok := s.stuckEntry(key)
	return st.who, ok
}

func (s *State) Sticky() int {
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	return len(s.sticky.m)
}

// 预判本次请求是否会被粘连保留，供 rotate 避免浪费或漏推轮询游标。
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
	for i, c := range cs {
		if c.Who() == st.who && c.BackendModel == st.model && c.ReasoningEffort == st.effort {
			return i
		}
	}
	if strict {
		// In strict mode, never silently jump to a different model or reasoning effort.
		return -1
	}
	if st.model != "" {
		for i, c := range cs {
			if c.Who() == st.who && c.BackendModel == st.model {
				return i
			}
		}
		// Never silently jump to a different model on the same account when model was recorded.
		return -1
	}
	for i, c := range cs {
		if c.Who() == st.who {
			return i
		}
	}
	return -1
}

// bool 返回值表示 AffinityStrict 是否已将结果锁定为单一候选。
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
		// strict: 即使处于冷却也不切换。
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
