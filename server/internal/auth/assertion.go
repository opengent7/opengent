package auth

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const ConnectAssertionType = "opengent-connect+jwt"

// 仅 T3 MCP 兑换端点接受，与配对断言严格隔离。
const MCPAssertionType = "opengent-mcp+jwt" //nolint:gosec // JWT typ，不是凭据

const DefaultAssertionIssuer = "urn:opengent:control-plane"

// Runtime 拒绝存活超过 5 分钟的断言。
const ConnectAssertionTTL = 2 * time.Minute

// 密钥经 HKDF 与 Access Token 隔离派生；轮换 signing_key 后须重启实例更新公钥。
type AssertionSigner struct {
	key    ed25519.PrivateKey
	issuer string
	clock  clock.Clock
}

func NewAssertionSigner(seed []byte, issuer string, c clock.Clock) (*AssertionSigner, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("assertion signer needs a 32-byte seed")
	}
	derived, err := hkdf.Key(sha256.New, seed, nil, "opengent connect assertion v1", ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("derive assertion key: %w", err)
	}
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		issuer = DefaultAssertionIssuer
	}
	return &AssertionSigner{key: ed25519.NewKeyFromSeed(derived), issuer: issuer, clock: c}, nil
}

func (s *AssertionSigner) Issuer() string { return s.issuer }

func (s *AssertionSigner) PublicKeyPEM() string {
	der, err := x509.MarshalPKIXPublicKey(s.key.Public())
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

type ConnectAssertion struct {
	Token     string
	ID        string
	ExpiresAt time.Time
}

func (s *AssertionSigner) SignConnect(audience, subject string, scopes []string, label string) (ConnectAssertion, error) {
	now := s.clock.Now().UTC().Truncate(time.Second)
	exp := now.Add(ConnectAssertionTTL)
	jti := ids.New(ids.ConnectAssertion)
	claims := jwt.MapClaims{
		"iss": s.issuer, "aud": audience, "sub": subject, "jti": jti,
		"iat": now.Unix(), "exp": exp.Unix(), "scope": strings.Join(scopes, " "),
	}
	if label != "" {
		claims["label"] = label
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["typ"] = ConnectAssertionType
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return ConnectAssertion{}, fmt.Errorf("sign connect assertion: %w", err)
	}
	return ConnectAssertion{Token: signed, ID: jti, ExpiresAt: exp}, nil
}

// 单次使用，T3 兑换时消费 jti。
func (s *AssertionSigner) SignMCP(audience, subject, access, label string) (ConnectAssertion, error) {
	now := s.clock.Now().UTC().Truncate(time.Second)
	exp := now.Add(ConnectAssertionTTL)
	jti := ids.New(ids.ConnectAssertion)
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": s.issuer, "aud": audience, "sub": subject, "jti": jti,
		"iat": now.Unix(), "exp": exp.Unix(), "access": access, "label": label,
	})
	tok.Header["typ"] = MCPAssertionType
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return ConnectAssertion{}, fmt.Errorf("sign mcp assertion: %w", err)
	}
	return ConnectAssertion{Token: signed, ID: jti, ExpiresAt: exp}, nil
}
