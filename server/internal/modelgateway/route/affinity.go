// 来源：yetone/magpie internal/gateway/affinity.go（affine 的"会话留在上次回答它的账户"）与 gateway.go 的 sessionHeaders /
// conversationID@f0b99745ed059c3e7da5e21afcbd3d17b17aed46（MIT，见 ../LICENSE.magpie）。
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
	who   string
	until time.Time
}

type stickies struct {
	mu sync.Mutex
	m  map[string]stick // 会话键（哈希）→ 上次回答的账户
}

// Stick 记录 c 的账户回答了会话 key（SessionKey 的结果）：在 StickyTTL 内同一会话的请求先尝试这个账户。
func (s *State) Stick(key string, c Candidate) {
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
	s.sticky.m[key] = stick{who: c.Who(), until: now.Add(s.opt.StickyTTL)}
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

// stuck is the account that answered key last, while its stick lasts.
func (s *State) stuck(key string) (string, bool) {
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	st, ok := s.sticky.m[key]
	if !ok {
		return "", false
	}
	if !s.now().Before(st.until) {
		delete(s.sticky.m, key)
		return "", false
	}
	return st.who, true
}

// Sticky 返回租户当前保存的会话粘连数（测试与指标用）。
func (s *State) Sticky() int {
	s.sticky.mu.Lock()
	defer s.sticky.mu.Unlock()
	return len(s.sticky.m)
}

// affine puts first the candidate whose account answered the conversation last, while its stick lasts and
// the account isn't resting.
func (s *State) affine(strategy, group, key string, cs []Candidate) []Candidate {
	who, ok := s.stuck(key)
	if !ok {
		return cs
	}
	at := -1
	for i, c := range cs {
		if c.Who() == who {
			at = i
			break
		}
	}
	if at <= 0 {
		return cs
	}
	if _, resting := s.RestOf(cs[at]); resting {
		return cs
	}
	if strategy == StrategyWeighted {
		s.weightedKept(group, cs[0], cs[at])
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[at])
	out = append(out, cs[:at]...)
	return append(out, cs[at+1:]...)
}
