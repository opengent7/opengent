package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	// Issuer 是 Access Token 的签发方，Gateway 校验时使用相同取值。
	Issuer = "opengent"
	// Audience 是 Access Token 的受众，Gateway 校验时使用相同取值。
	Audience = "opengent-api"

	refreshTokenPrefix = "ogr_"
	// InvitationTokenPrefix 是邀请令牌的前缀。
	InvitationTokenPrefix = "ogi_"
)

// ErrInvalidToken 表示令牌无效（签名、格式、过期或声明不符）。
var ErrInvalidToken = errors.New("invalid token")

// Claims 是 Access Token 的声明。sid 为登录会话（族）ID，用于吊销。
type Claims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

// TokenSigner 签发与校验 Access Token。使用 Ed25519（EdDSA），
// Gateway 等组件只需公钥即可校验（见 decisions.md D-014）。
type TokenSigner struct {
	key   ed25519.PrivateKey
	keyID string
	ttl   time.Duration
	clock clock.Clock
}

// NewTokenSigner 用 32 字节种子创建签发器。
func NewTokenSigner(seed []byte, ttl time.Duration, c clock.Clock) (*TokenSigner, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	key := ed25519.NewKeyFromSeed(seed)
	return &TokenSigner{key: key, keyID: KeyID(key.Public().(ed25519.PublicKey)), ttl: ttl, clock: c}, nil
}

// GenerateSeed 生成新的签名密钥种子。
func GenerateSeed() ([]byte, error) {
	seed := make([]byte, ed25519.SeedSize)
	_, err := rand.Read(seed)
	return seed, err
}

// KeyID 返回公钥指纹，写入 JWT 头部 kid，便于日后轮换密钥。
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// PublicKey 返回校验用公钥。
func (s *TokenSigner) PublicKey() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

// TTL 返回 Access Token 有效期。
func (s *TokenSigner) TTL() time.Duration { return s.ttl }

// Issue 为用户与登录会话签发 Access Token。
func (s *TokenSigner) Issue(userID, sessionID string) (string, time.Time, error) {
	now := s.clock.Now()
	exp := now.Add(s.ttl)
	claims := Claims{
		SessionID: sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    Issuer,
			Subject:   userID,
			Audience:  jwt.ClaimStrings{Audience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
	tok.Header["kid"] = s.keyID
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign access token: %w", err)
	}
	return signed, exp, nil
}

// Verify 校验 Access Token 并返回声明。
func (s *TokenSigner) Verify(token string) (*Claims, error) {
	var claims Claims
	_, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return s.PublicKey(), nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(Issuer), jwt.WithAudience(Audience),
		jwt.WithExpirationRequired(), jwt.WithTimeFunc(s.clock.Now))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if claims.Subject == "" || claims.SessionID == "" {
		return nil, fmt.Errorf("%w: missing sub or sid", ErrInvalidToken)
	}
	return &claims, nil
}

// NewOpaqueToken 生成带前缀的不透明令牌（256 位随机数），返回明文与用于存储的哈希。
func NewOpaqueToken(prefix string) (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	token = prefix + base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken 返回不透明令牌的存储哈希。令牌本身有 256 位随机熵，因此用 SHA-256 即可，无需加盐慢哈希。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewRefreshToken 生成不透明的 Refresh Token，返回明文与用于存储的哈希。
func NewRefreshToken() (token, hash string, err error) { return NewOpaqueToken(refreshTokenPrefix) }

// HashRefreshToken 返回 Refresh Token 的存储哈希。
func HashRefreshToken(token string) string { return HashToken(token) }

// LooksLikeRefreshToken 粗略判断格式，避免对明显无效的输入查库。
func LooksLikeRefreshToken(token string) bool {
	return strings.HasPrefix(token, refreshTokenPrefix) && len(token) <= 256
}
