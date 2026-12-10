// Privacy invariant: per-tenant HMAC keys and request maps stay in bounded memory only; never log, persist, or audit original PII or masking counts.
package pii

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
)

const (
	DefaultMaxTenants = 4096
	maxSessionEntries = 1024
)

type Registry struct {
	mu         sync.Mutex
	maxTenants int
	keys       map[string]*tenantKey
	order      []string
}

type tenantKey struct {
	secret [32]byte
}

func NewRegistry(maxTenants int) *Registry {
	if maxTenants <= 0 {
		maxTenants = DefaultMaxTenants
	}
	return &Registry{
		maxTenants: maxTenants,
		keys:       make(map[string]*tenantKey),
	}
}

func (r *Registry) Key(tenantID string) [32]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if k, ok := r.keys[tenantID]; ok {
		return k.secret
	}
	for len(r.keys) >= r.maxTenants && len(r.order) > 0 {
		evict := r.order[0]
		r.order = r.order[1:]
		delete(r.keys, evict)
	}
	var k tenantKey
	_, _ = rand.Read(k.secret[:])
	r.keys[tenantID] = &k
	r.order = append(r.order, tenantID)
	return k.secret
}

func (r *Registry) NewSession(tenantID string) *Session {
	return &Session{key: r.Key(tenantID)}
}

// AuditRecord 是 D-129 开启 pii_audit_records 时生成的脱敏对照元数据（严禁包含 SECRET 类或未掩码原文）。
type AuditRecord struct {
	Category       string `json:"category"`
	Placeholder    string `json:"placeholder"`
	MaskedOriginal string `json:"masked_original"`
	Count          int    `json:"count"`
}

// Callers must defer Session.Clear() to wipe plaintext PII from memory.
type Session struct {
	key    [32]byte
	orig   map[string]string
	kinds  map[string]string
	counts map[string]int
	cfg    *Config
}

func (s *Session) HasReplacements() bool {
	return s != nil && len(s.orig) > 0
}

func (s *Session) Clear() {
	if s == nil {
		return
	}
	clear(s.key[:])
	clear(s.orig)
	clear(s.kinds)
	clear(s.counts)
	s.orig = nil
	s.kinds = nil
	s.counts = nil
}

func (s *Session) placeholder(kind, value string) string {
	mac := hmac.New(sha256.New, s.key[:])
	_, _ = mac.Write([]byte(kind))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(value))
	sum := mac.Sum(nil)
	token := "__OG_PII_" + kind + "_" + hex.EncodeToString(sum[:6]) + "__"
	if s.orig == nil {
		s.orig = make(map[string]string)
		s.kinds = make(map[string]string)
		s.counts = make(map[string]int)
	}
	if _, exists := s.orig[token]; !exists {
		if len(s.orig) < maxSessionEntries {
			s.orig[token] = value
			s.kinds[token] = kind
			s.counts[token] = 1
		}
		// 达到会话映射上限时仍返回占位符（fail-closed 脱敏），仅停止记录原文以避免内存无界增长。
	} else {
		s.counts[token]++
	}
	return token
}

// AuditRecords 返回本次会话的 PII 脱敏对照元数据（严格排除 SECRET 类别，且原文经过掩码处理）。
func (s *Session) AuditRecords() []AuditRecord {
	if s == nil || len(s.orig) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(s.orig))
	for tok := range s.orig {
		tokens = append(tokens, tok)
	}
	slices.Sort(tokens)
	out := make([]AuditRecord, 0, len(tokens))
	for _, tok := range tokens {
		kind := s.kinds[tok]
		if strings.EqualFold(kind, "SECRET") {
			continue
		}
		cnt := s.counts[tok]
		if cnt < 1 {
			cnt = 1
		}
		out = append(out, AuditRecord{
			Category:       kind,
			Placeholder:    tok,
			MaskedOriginal: maskOriginalPII(kind, s.orig[tok]),
			Count:          cnt,
		})
	}
	return out
}

func maskOriginalPII(kind, val string) string {
	val = strings.TrimSpace(val)
	if strings.EqualFold(kind, "EMAIL") {
		if at := strings.IndexByte(val, '@'); at > 0 && at < len(val)-1 {
			local := []rune(val[:at])
			domainPart := val[at:]
			if len(local) <= 1 {
				return "***" + domainPart
			}
			return string(local[:1]) + "***" + domainPart
		}
	}
	runes := []rune(val)
	n := len(runes)
	if n <= 4 {
		return "***"
	}
	if n <= 8 {
		return string(runes[:1]) + "***" + string(runes[n-2:])
	}
	return string(runes[:3]) + "****" + string(runes[n-4:])
}

func (s *Session) lookup(token string) (string, bool) {
	if s == nil || len(s.orig) == 0 {
		return "", false
	}
	v, ok := s.orig[token]
	return v, ok
}
