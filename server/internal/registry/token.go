// Package registry 是平台镜像仓库（CNCF Distribution，token 鉴权）的控制面侧实现（PRD §9.6，D-081，
// plan-custom-images.md 第五节）：签发 Docker Registry v2 token（JWT，头部带 x5c 证书链，仓库以 rootcertbundle
// 校验），以及回收任务使用的最小 HTTP 客户端。谁能得到哪些权限由 domain.GrantRegistryPull 等决定。
package registry

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// Claims 是仓库令牌的声明（Docker token 协议）：标准声明 + access。
type Claims struct {
	jwt.RegisteredClaims
	Access []domain.RegistryAccess `json:"access"`
}

// Signer 签发仓库令牌。令牌头部带签名证书（x5c），仓库只信任 rootcertbundle 中的这张证书；它与平台内部 CA 无关，
// 节点或实例持有的 CA 签发证书不能用来伪造仓库令牌。
type Signer struct {
	key     crypto.Signer
	method  jwt.SigningMethod
	x5c     []string
	issuer  string
	service string
	clk     clock.Clock
}

// NewSigner 从 PEM 私钥（PKCS#1 / PKCS#8 / SEC 1，ECDSA P-256 或 RSA）与对应的证书创建 Signer。
func NewSigner(keyPEM, certPEM []byte, issuer, service string, clk clock.Clock) (*Signer, error) {
	if issuer == "" || service == "" {
		return nil, errors.New("registry token issuer and service are required")
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("registry token certificate: no PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("registry token certificate: %w", err)
	}
	pub, ok := cert.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(key.Public()) {
		return nil, errors.New("registry token certificate does not match the private key")
	}
	var method jwt.SigningMethod
	switch k := key.(type) {
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() {
			return nil, errors.New("registry token key: only ECDSA P-256 is supported")
		}
		method = jwt.SigningMethodES256
	case *rsa.PrivateKey:
		method = jwt.SigningMethodRS256
	default:
		return nil, fmt.Errorf("registry token key: unsupported key type %T", key)
	}
	if clk == nil {
		clk = clock.Real{}
	}
	return &Signer{
		key: key, method: method, x5c: []string{base64.StdEncoding.EncodeToString(cert.Raw)},
		issuer: issuer, service: service, clk: clk,
	}, nil
}

// Service 是令牌的受众（仓库配置 auth.token.service）。
func (s *Signer) Service() string { return s.service }

// Issue 为 subject 签发包含 access 的令牌，有效期 ttl。access 为空时令牌不授予任何仓库权限（仓库返回 denied）。
func (s *Signer) Issue(subject string, access []domain.RegistryAccess, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 {
		return "", time.Time{}, errors.New("registry token ttl must be positive")
	}
	now := s.clk.Now().UTC().Truncate(time.Second)
	exp := now.Add(ttl)
	if access == nil {
		access = []domain.RegistryAccess{}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", time.Time{}, err
	}
	jti := hex.EncodeToString(nonce[:])
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: s.issuer, Subject: subject, Audience: jwt.ClaimStrings{s.service},
			IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(exp),
			ID: jti,
		},
		Access: access,
	}
	tok := jwt.NewWithClaims(s.method, claims)
	tok.Header["x5c"] = s.x5c
	signed, err := tok.SignedString(s.key)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign registry token: %w", err)
	}
	return signed, exp, nil
}

// Verify 校验令牌签名、签发方、受众与有效期并返回声明（测试与排障用；仓库自己校验令牌）。
func (s *Signer) Verify(token string) (*Claims, error) {
	claims := &Claims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) { return s.key.Public(), nil },
		jwt.WithValidMethods([]string{s.method.Alg()}), jwt.WithIssuer(s.issuer), jwt.WithAudience(s.service),
		jwt.WithTimeFunc(s.clk.Now), jwt.WithExpirationRequired())
	if err != nil {
		return nil, err
	}
	return claims, nil
}

func parsePrivateKey(keyPEM []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("registry token key: no PEM block")
	}
	switch block.Type {
	case "EC PRIVATE KEY":
		return x509.ParseECPrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("registry token key: %w", err)
		}
		s, ok := k.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("registry token key: unsupported key type %T", k)
		}
		return s, nil
	}
	return nil, fmt.Errorf("registry token key: unsupported PEM type %q", block.Type)
}

// GenerateKeyPair 生成 ECDSA P-256 私钥与自签名证书（仓库 rootcertbundle 只包含它）。
func GenerateKeyPair(commonName string, validity time.Duration, now time.Time) (keyPEM, certPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: commonName},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(validity),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		return nil, nil, err
	}
	raw, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// LoadKeyPair 读取签名私钥与证书；两个文件都不存在且 generate 为 true 时生成并写入（单机部署：与仓库共享的卷中，
// 仓库只读挂载证书）。只存在其中一个时报错，避免静默替换已被仓库信任的证书。
func LoadKeyPair(keyFile, certFile string, generate bool, now time.Time) (keyPEM, certPEM []byte, err error) {
	keyPEM, kerr := os.ReadFile(keyFile)   //nolint:gosec // 部署配置给出的路径
	certPEM, cerr := os.ReadFile(certFile) //nolint:gosec // 部署配置给出的路径
	switch {
	case kerr == nil && cerr == nil:
		return keyPEM, certPEM, nil
	case errors.Is(kerr, os.ErrNotExist) && errors.Is(cerr, os.ErrNotExist) && generate:
	case kerr != nil:
		return nil, nil, fmt.Errorf("read registry token key: %w", kerr)
	default:
		return nil, nil, fmt.Errorf("read registry token certificate: %w", cerr)
	}
	keyPEM, certPEM, err = GenerateKeyPair("opengent-registry-token", 10*365*24*time.Hour, now)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{{keyFile, keyPEM, 0o600}, {certFile, certPEM, 0o644}} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil { //nolint:gosec // 证书目录需要仓库容器读取
			return nil, nil, err
		}
		if err := os.WriteFile(f.path, f.data, f.mode); err != nil {
			return nil, nil, fmt.Errorf("write %s: %w", f.path, err)
		}
	}
	return keyPEM, certPEM, nil
}
