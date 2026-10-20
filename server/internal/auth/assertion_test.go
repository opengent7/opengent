package auth

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestAssertionSigner(t *testing.T) {
	seed := make([]byte, 32)
	now := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	s, err := NewAssertionSigner(seed, "https://opengent.example.com/", clocktest.New(now))
	if err != nil {
		t.Fatal(err)
	}
	if s.Issuer() != "https://opengent.example.com" {
		t.Fatalf("issuer %q", s.Issuer())
	}
	block, _ := pem.Decode([]byte(s.PublicKeyPEM()))
	if block == nil || block.Type != "PUBLIC KEY" {
		t.Fatalf("public key PEM: %q", s.PublicKeyPEM())
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	// 断言密钥由种子派生，与 Access Token 的签名密钥不同。
	tokenKey := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if pub.(ed25519.PublicKey).Equal(tokenKey) {
		t.Fatal("the assertion key must differ from the access token key")
	}

	a, err := s.SignConnect("ins_1", "opengent:usr_1", []string{"orchestration:read", "filesystem:read"}, "opengent-break-glass-bg_1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.ID, "asr_") || !a.ExpiresAt.Equal(now.Add(ConnectAssertionTTL)) {
		t.Fatalf("assertion %+v", a)
	}
	claims := jwt.MapClaims{}
	tok, err := jwt.ParseWithClaims(a.Token, claims, func(*jwt.Token) (any, error) { return pub, nil },
		jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithIssuer("https://opengent.example.com"), jwt.WithAudience("ins_1"))
	if err != nil {
		t.Fatal(err)
	}
	if tok.Header["typ"] != ConnectAssertionType || claims["sub"] != "opengent:usr_1" || claims["jti"] != a.ID ||
		claims["scope"] != "orchestration:read filesystem:read" || claims["label"] != "opengent-break-glass-bg_1" {
		t.Fatalf("claims %v header %v", claims, tok.Header)
	}

	// MCP 连接断言：typ 不同，带 access 与 label，没有 scope。
	m, err := s.SignMCP("ins_1", "opengent:usr_1", "approval-required", "Claude Desktop")
	if err != nil {
		t.Fatal(err)
	}
	mc := jwt.MapClaims{}
	mt, err := jwt.ParseWithClaims(m.Token, mc, func(*jwt.Token) (any, error) { return pub, nil },
		jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithTimeFunc(func() time.Time { return now }),
		jwt.WithIssuer("https://opengent.example.com"), jwt.WithAudience("ins_1"))
	if err != nil {
		t.Fatal(err)
	}
	if mt.Header["typ"] != MCPAssertionType || mc["access"] != "approval-required" || mc["label"] != "Claude Desktop" ||
		mc["jti"] != m.ID || mc["scope"] != nil || !m.ExpiresAt.Equal(now.Add(ConnectAssertionTTL)) {
		t.Fatalf("mcp claims %v header %v", mc, mt.Header)
	}

	other, err := NewAssertionSigner(seed, "", clocktest.New(now))
	if err != nil {
		t.Fatal(err)
	}
	if other.Issuer() != DefaultAssertionIssuer || other.PublicKeyPEM() != s.PublicKeyPEM() {
		t.Fatal("the same seed must derive the same key; an empty issuer falls back to the default")
	}
	if _, err := NewAssertionSigner(seed[:16], "", clocktest.New(now)); err == nil {
		t.Fatal("short seeds must be rejected")
	}
}
