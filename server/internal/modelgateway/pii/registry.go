// Package pii implements tenant opt-in, purely in-memory, rules-only PII masking and
// lossless response restoration for the model gateway (D-122).
//
// Redline invariants (D-078 / D-122):
//   - Rules only: deterministic regex + checksum validators (no ML/ONNX models, no external services).
//   - Stable cache-friendly placeholders: HMAC-SHA256 keyed by a per-tenant ephemeral in-memory
//     secret (Host-injected Registry, bounded capacity, never persisted to disk or database).
//   - Skips historical thinking / reasoning blocks when masking requests.
//   - Request-scoped restoration table is bounded and wiped on request completion.
//   - Masking counts and original PII values never enter logs, errors, audit, or ledger.
package pii

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

const (
	// DefaultMaxTenants bounds how many tenant HMAC keys a Registry retains in memory.
	DefaultMaxTenants = 4096
	// maxSessionEntries bounds distinct PII replacements tracked within a single request.
	maxSessionEntries = 1024
)

// Registry holds per-tenant ephemeral HMAC-SHA256 keys strictly in memory (Host-injected).
type Registry struct {
	mu         sync.Mutex
	maxTenants int
	keys       map[string]*tenantKey
	order      []string
}

type tenantKey struct {
	secret [32]byte
}

// NewRegistry returns a bounded in-memory Registry. maxTenants <= 0 uses DefaultMaxTenants.
func NewRegistry(maxTenants int) *Registry {
	if maxTenants <= 0 {
		maxTenants = DefaultMaxTenants
	}
	return &Registry{
		maxTenants: maxTenants,
		keys:       make(map[string]*tenantKey),
	}
}

// Key returns the tenant's ephemeral 32-byte HMAC secret, creating one if absent.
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

// NewSession starts a request-scoped PII masking/restoration session for tenantID.
func (r *Registry) NewSession(tenantID string) *Session {
	return &Session{key: r.Key(tenantID)}
}

// Session holds the per-request placeholder -> original mapping in memory.
// Callers must defer Session.Clear() to release all original values after the request.
type Session struct {
	key  [32]byte
	orig map[string]string
}

// HasReplacements reports whether at least one PII item was masked in this request.
func (s *Session) HasReplacements() bool {
	return s != nil && len(s.orig) > 0
}

// Clear wipes the session key and all original PII references from memory.
func (s *Session) Clear() {
	if s == nil {
		return
	}
	clear(s.key[:])
	clear(s.orig)
	s.orig = nil
}

// placeholder computes a deterministic ASCII placeholder for (kind, value) under the
// tenant's in-memory HMAC key and records the reverse mapping for this request.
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
		if len(s.orig) >= maxSessionEntries {
			// Cap memory per request: leave excess distinct items untouched.
			return value
		}
		s.orig[token] = value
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
