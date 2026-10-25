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

// ConnectAssertionType 是连接断言的 JWT typ，T3 Runtime 按它区分断言与其他令牌（需求文档 §7.3 受信签发方，R9）。
const ConnectAssertionType = "opengent-connect+jwt"

// MCPAssertionType 是 MCP 连接断言的 JWT typ（M6 M，D-073）。T3 只在 MCP 兑换端点接受它，配对兑换不接受，反之亦然。
const MCPAssertionType = "opengent-mcp+jwt" //nolint:gosec // JWT typ，不是凭据

// DefaultAssertionIssuer 是未配置 http.public_url 时断言的 iss。
const DefaultAssertionIssuer = "urn:opengent:control-plane"

// ConnectAssertionTTL 是连接断言的有效期：客户端拿到后立即兑换，Runtime 拒绝存活超过 5 分钟的断言。
const ConnectAssertionTTL = 2 * time.Minute

// AssertionSigner 签发连接断言：实例内的 T3 Runtime 用平台公钥校验后直接换取会话，不再经 og-init 签发配对凭据。
// 密钥由 auth.signing_key 经 HKDF 派生，与 Access Token 的签名密钥分开；轮换 signing_key 后，实例要重启才能拿到新公钥。
type AssertionSigner struct {
	key    ed25519.PrivateKey
	issuer string
	clock  clock.Clock
}

// NewAssertionSigner 由 Access Token 的密钥种子派生断言密钥。issuer 是平台对外地址。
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

// Issuer 是断言的 iss，也是下发给实例的受信签发方。
func (s *AssertionSigner) Issuer() string { return s.issuer }

// PublicKeyPEM 返回 SPKI PEM 格式的公钥，作为 T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY 下发到实例。
func (s *AssertionSigner) PublicKeyPEM() string {
	der, err := x509.MarshalPKIXPublicKey(s.key.Public())
	if err != nil {
		panic(err) // Ed25519 公钥总能编码
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// ConnectAssertion 是一次连接断言。
type ConnectAssertion struct {
	Token     string
	ID        string
	ExpiresAt time.Time
}

// SignConnect 为实例 audience 签发断言：sub 是平台用户，scopes 是会话的权限范围，label 写入会话标签（受控访问按标签吊销）。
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

// SignMCP 为实例 audience 签发 MCP 连接断言：sub 是实例所有者，access 是 MCP 客户端会话的权限，label 是会话显示名。
// 有效期与连接断言相同；T3 兑换时消费 jti，只能使用一次。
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
