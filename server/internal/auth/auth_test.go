package auth

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

// testParams 降低 Argon2 开销，只用于测试。
var testParams = Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

func TestHasherRoundTrip(t *testing.T) {
	h, err := NewHasher(testParams)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := h.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("unexpected encoding %q", encoded)
	}
	if ok, err := h.Verify("correct horse battery", encoded); !ok || err != nil {
		t.Fatalf("correct password: ok=%v err=%v", ok, err)
	}
	if ok, _ := h.Verify("wrong", encoded); ok {
		t.Fatal("wrong password must not verify")
	}
	other, _ := h.Hash("correct horse battery")
	if other == encoded {
		t.Fatal("hashes must be salted")
	}
}

func TestHasherVerifiesOtherParams(t *testing.T) {
	old, _ := NewHasher(testParams)
	encoded, _ := old.Hash("pw-123456789012")
	stronger := testParams
	stronger.Time = 2
	h, _ := NewHasher(stronger)
	if ok, err := h.Verify("pw-123456789012", encoded); !ok || err != nil {
		t.Fatalf("hash created with other params must still verify: ok=%v err=%v", ok, err)
	}
}

func TestHasherRejectsMalformed(t *testing.T) {
	h, _ := NewHasher(testParams)
	for _, s := range []string{"", "plain", "$argon2i$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA", "$argon2id$v=19$m=x$c2FsdA$aGFzaA", "$argon2id$v=19$m=1024,t=1,p=1$!!$aGFzaA"} {
		if _, err := h.Verify("x", s); err == nil {
			t.Errorf("%q must be rejected", s)
		}
	}
}

func TestHasherRejectsZeroCostParameters(t *testing.T) {
	for _, params := range []string{"m=1024,t=0,p=1", "m=1024,t=1,p=0"} {
		t.Run(params, func(t *testing.T) {
			h, err := NewHasher(testParams)
			if err != nil {
				t.Fatal(err)
			}
			encoded := "$argon2id$v=19$" + params + "$c2FsdA$aGFzaA"
			if ok, err := h.Verify("password", encoded); ok || !errors.Is(err, errMalformedHash) {
				t.Fatalf("malformed hash: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestHasherRejectsInvalidParameters(t *testing.T) {
	for _, field := range []string{"time", "threads"} {
		t.Run(field, func(t *testing.T) {
			params := testParams
			if field == "time" {
				params.Time = 0
			} else {
				params.Threads = 0
			}
			if _, err := NewHasher(params); err == nil {
				t.Fatal("invalid parameters must return an error")
			}
		})
	}
}

func newSigner(t *testing.T, c *clocktest.Fake) *TokenSigner {
	t.Helper()
	seed, err := GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewTokenSigner(seed, 15*time.Minute, c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTokenIssueAndVerify(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	s := newSigner(t, c)
	tok, exp, err := s.Issue("usr_1", "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if !exp.Equal(c.Now().Add(15 * time.Minute)) {
		t.Fatalf("expiry %v", exp)
	}
	claims, err := s.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "usr_1" || claims.SessionID != "ses_1" {
		t.Fatalf("claims %+v", claims)
	}

	c.Advance(15*time.Minute + time.Second)
	if _, err := s.Verify(tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token must be rejected, got %v", err)
	}
}

func TestTokenRejectsForeignAndTampered(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC))
	s, other := newSigner(t, c), newSigner(t, c)
	tok, _, _ := other.Issue("usr_1", "ses_1")
	if _, err := s.Verify(tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token signed by another key must be rejected, got %v", err)
	}

	// alg=none 与 HS256（以公钥作为 HMAC 密钥）都必须拒绝。
	claims := Claims{SessionID: "ses_1", RegisteredClaims: jwt.RegisteredClaims{
		Issuer: Issuer, Subject: "usr_1", Audience: jwt.ClaimStrings{Audience},
		ExpiresAt: jwt.NewNumericDate(c.Now().Add(time.Hour)),
	}}
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	hs, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.PublicKey()))
	for name, tok := range map[string]string{"none": none, "hs256": hs} {
		if _, err := s.Verify(tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s token must be rejected, got %v", name, err)
		}
	}

	// 缺少 sid 的令牌无法关联登录会话，必须拒绝。
	claims.SessionID = ""
	noSID, _ := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(ed25519.NewKeyFromSeed(make([]byte, 32)))
	if _, err := s.Verify(noSID); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token without sid must be rejected, got %v", err)
	}
}

func TestRefreshToken(t *testing.T) {
	tok, hash, err := NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if !LooksLikeRefreshToken(tok) || HashRefreshToken(tok) != hash || strings.Contains(hash, tok) {
		t.Fatalf("token %q hash %q", tok, hash)
	}
	tok2, _, _ := NewRefreshToken()
	if tok == tok2 {
		t.Fatal("refresh tokens must be random")
	}
	if LooksLikeRefreshToken("eyJhbGciOi") {
		t.Fatal("non-prefixed token must be rejected")
	}
}
