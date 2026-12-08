// Privacy invariant: per-tenant HMAC keys and request maps stay in bounded memory only; never log, persist, or audit original PII or masking counts.
package pii

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

// Callers must defer Session.Clear() to wipe plaintext PII from memory.
type Session struct {
	key  [32]byte
	orig map[string]string
	cfg  *Config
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
	s.orig = nil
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
	}
	if _, exists := s.orig[token]; !exists {
		if len(s.orig) < maxSessionEntries {
			s.orig[token] = value
		}
		// 达到会话映射上限时仍返回占位符（fail-closed 脱敏），仅停止记录原文以避免内存无界增长。
	}
	return token
}

func (s *Session) lookup(token string) (string, bool) {
	if s == nil || len(s.orig) == 0 {
		return "", false
	}
	v, ok := s.orig[token]
	return v, ok
}
