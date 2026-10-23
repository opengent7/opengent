// Package pki 实现平台内部 CA：为节点签发 mTLS 客户端证书、为 Tunnel Hub 签发服务端证书（需求文档 §7.5）。
//
// 节点身份写在证书的 CommonName（节点 ID，如 nod_…）与 URI SAN（opengent://node/<节点 ID>）中。
// 节点私钥由节点自己生成，平台只接收 CSR；CA 私钥只存在于控制面配置中。
package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const nodeURIScheme = "opengent"

// clockSkew 是签发证书时 NotBefore 的回拨量，容忍节点与平台之间的时钟偏差。
const clockSkew = 5 * time.Minute

// ErrNotNodeCertificate 表示证书没有合法的节点身份。
var ErrNotNodeCertificate = errors.New("certificate does not identify a node")

// ErrNotInstanceCertificate 表示证书没有合法的实例身份（实例主动隧道）。
var ErrNotInstanceCertificate = errors.New("certificate does not identify an instance")

// CA 是平台内部证书颁发机构。
type CA struct {
	cert  *x509.Certificate
	key   crypto.Signer
	clock clock.Clock
}

// GenerateCA 生成新的自签名 CA（ECDSA P-256，10 年有效），返回 CA 与 PEM 编码的证书、私钥。
func GenerateCA(commonName string, c clock.Clock) (*CA, []byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generate CA key: %w", err)
	}
	now := c.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          randomSerial(),
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"OpenGent"}},
		NotBefore:             now.Add(-clockSkew),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create CA certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	ca, err := LoadCA(certPEM, keyPEM, c)
	return ca, certPEM, keyPEM, err
}

// LoadCA 从 PEM 编码的证书与 PKCS#8 私钥加载 CA。
func LoadCA(certPEM, keyPEM []byte, c clock.Clock) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil || cb.Type != "CERTIFICATE" {
		return nil, errors.New("CA certificate: no PEM certificate block")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("CA certificate is not a CA")
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("CA key: no PEM block")
	}
	parsed, err := parsePrivateKey(kb)
	if err != nil {
		return nil, fmt.Errorf("parse CA key: %w", err)
	}
	key, ok := parsed.(crypto.Signer)
	if !ok || !publicKeysEqual(key.Public(), cert.PublicKey) {
		return nil, errors.New("CA key does not match CA certificate")
	}
	return &CA{cert: cert, key: key, clock: c}, nil
}

// Certificate 返回 CA 证书。
func (ca *CA) Certificate() *x509.Certificate { return ca.cert }

// Pool 返回只包含本 CA 的证书池，用于校验对端证书。
func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// SignNode 校验 CSR 的签名，并为节点签发客户端证书。证书身份只取 nodeID，忽略 CSR 中的主题与扩展。
func (ca *CA) SignNode(csrDER []byte, nodeID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return nil, fmt.Errorf("invalid node id %q", nodeID)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: nodeID, Organization: []string{"OpenGent Node"}},
		URIs:         []*url.URL{NodeURI(nodeID)},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	return ca.sign(tmpl, csr.PublicKey)
}

// IssueServer 签发 TLS 服务端证书（Tunnel Hub、注册服务），私钥在本地生成，证书链附带 CA 证书。
func (ca *CA) IssueServer(dnsNames []string, ttl time.Duration) (tls.Certificate, error) {
	if len(dnsNames) == 0 || dnsNames[0] == "" {
		return tls.Certificate{}, errors.New("at least one DNS name is required")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: dnsNames[0], Organization: []string{"OpenGent"}},
		DNSNames:     dnsNames,
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := ca.sign(tmpl, key.Public())
	if err != nil {
		return tls.Certificate{}, err
	}
	// 证书链附带 CA 证书，节点注册时可凭 CA 指纹校验（见 tunnel.PinnedTLSConfig）。
	return tls.Certificate{Certificate: [][]byte{cert.Raw, ca.cert.Raw}, PrivateKey: key, Leaf: cert}, nil
}

func (ca *CA) sign(tmpl *x509.Certificate, pub any) (*x509.Certificate, error) {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, pub, ca.key)
	if err != nil {
		return nil, fmt.Errorf("sign certificate: %w", err)
	}
	return x509.ParseCertificate(der)
}

// IssuePlatformClient 签发平台组件（控制面、Gateway）访问实例 Runtime Agent 时使用的客户端证书，
// 身份写在 URI SAN（opengent://platform/<名称>）中；私钥在本地生成。
func (ca *CA) IssuePlatformClient(name string, ttl time.Duration) (tls.Certificate, error) {
	if name == "" {
		return tls.Certificate{}, errors.New("platform client name is required")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: "opengent-" + name, Organization: []string{"OpenGent Platform"}},
		URIs:         []*url.URL{PlatformURI(name)},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cert, err := ca.sign(tmpl, key.Public())
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{cert.Raw}, PrivateKey: key, Leaf: cert}, nil
}

// PlatformURI 返回平台组件证书中的 URI SAN。
func PlatformURI(name string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "platform", Path: "/" + name}
}

// ErrNotPlatformCertificate 表示证书不是平台组件证书。
var ErrNotPlatformCertificate = errors.New("not a platform component certificate")

// PlatformNameFromCertificate 从已通过链校验的证书中取出平台组件名称（URI SAN opengent://platform/<名称>）。
// 节点证书（opengent://node/…）不满足，平台内部接口据此拒绝节点。
func PlatformNameFromCertificate(cert *x509.Certificate) (string, error) {
	if len(cert.URIs) != 1 {
		return "", ErrNotPlatformCertificate
	}
	u := cert.URIs[0]
	name := strings.TrimPrefix(u.Path, "/")
	if u.Scheme != nodeURIScheme || u.Host != "platform" || name == "" || strings.Contains(name, "/") {
		return "", ErrNotPlatformCertificate
	}
	return name, nil
}

// NodeURI 返回节点证书中的 URI SAN。
func NodeURI(nodeID string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "node", Path: "/" + nodeID}
}

// NodeIDFromCertificate 从已通过链校验的节点证书中取出节点 ID；CommonName 与 URI SAN 必须一致。
func NodeIDFromCertificate(cert *x509.Certificate) (string, error) {
	id := cert.Subject.CommonName
	if !ids.Valid(ids.Node, id) || len(cert.URIs) != 1 || cert.URIs[0].String() != NodeURI(id).String() {
		return "", ErrNotNodeCertificate
	}
	return id, nil
}

// SignInstance 为实例主动隧道签发客户端证书（需求文档 §8.8.3；M2 U3）：身份只取 instanceID（CommonName 与 URI SAN
// opengent://instance/<实例 ID>），Hub 据此只允许它打开本实例的数据流、发送本实例的事件。
func (ca *CA) SignInstance(csrDER []byte, instanceID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Instance, instanceID) {
		return nil, fmt.Errorf("invalid instance id %q", instanceID)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: instanceID, Organization: []string{"OpenGent Instance"}},
		URIs:         []*url.URL{InstanceURI(instanceID)},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	return ca.sign(tmpl, csr.PublicKey)
}

// InstanceURI 返回实例证书中的 URI SAN。
func InstanceURI(instanceID string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "instance", Path: "/" + instanceID}
}

// InstanceIDFromCertificate 从已通过链校验的实例证书中取出实例 ID；CommonName 与 URI SAN 必须一致。
func InstanceIDFromCertificate(cert *x509.Certificate) (string, error) {
	id := cert.Subject.CommonName
	if !ids.Valid(ids.Instance, id) || len(cert.URIs) != 1 || cert.URIs[0].String() != InstanceURI(id).String() {
		return "", ErrNotInstanceCertificate
	}
	return id, nil
}

// NewKeyAndCSR 在节点侧生成私钥与 CSR。
func NewKeyAndCSR(hostname string) (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: hostname},
	}, key)
	return key, csr, err
}

func randomSerial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(fmt.Sprintf("pki: read random serial: %v", err)) // crypto/rand 失败属于不可恢复的环境错误
	}
	return n
}

func publicKeysEqual(a, b any) bool {
	ea, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && ea.Equal(b)
}

// parsePrivateKey 接受 PKCS#8（平台生成的 CA）以及 PKCS#1 RSA、SEC1 EC 私钥（例如 Helm 的 genCA 与 openssl 的默认输出）。
func parsePrivateKey(block *pem.Block) (any, error) {
	switch block.Type {
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		return x509.ParseECPrivateKey(block.Bytes)
	default:
		return x509.ParsePKCS8PrivateKey(block.Bytes)
	}
}

// RelayConnectorName 是 Gateway 内中继连接器所用平台组件证书的名称（opengent://platform/relay-connector），中继只接受它。
const RelayConnectorName = "relay-connector"

// ErrNotRelayCertificate 表示证书没有合法的中继身份。
var ErrNotRelayCertificate = errors.New("certificate does not identify a relay")

// relayNameMaxLen 与 DNS 标签长度一致，名称会出现在 URI、日志与指标标签中。
const relayNameMaxLen = 63

// ValidRelayName 判断中继名称是否合法：小写字母、数字与连字符，不以连字符开头或结尾，最长 63 个字符。
func ValidRelayName(name string) bool {
	if name == "" || len(name) > relayNameMaxLen || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// RelayURI 返回中继证书中的 URI SAN。
func RelayURI(name string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "relay", Path: "/" + name}
}

// SignRelay 为公网中继签发服务端证书（D-080）。证书只有 URI SAN opengent://relay/<名称>，没有 DNS / IP SAN，
// ExtKeyUsage 只有 ServerAuth：实例、节点与 Gateway 按 tunnel.server_name 校验平台服务端证书时它通不过主机名校验，
// 各服务端要求 ClientAuth 的 mTLS 也不接受它，所以中继即使被攻破也冒充不了平台或任何客户端。
// 身份只取 name，忽略 CSR 中的主题与扩展；私钥由中继自己生成，平台只接收 CSR。
func (ca *CA) SignRelay(csrDER []byte, name string, ttl time.Duration) (*x509.Certificate, error) {
	if !ValidRelayName(name) {
		return nil, fmt.Errorf("invalid relay name %q", name)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		// CommonName 不是主机名形式（含空格）：Go 早已不把 CommonName 当作主机名，这里再避免其他实现误用。
		Subject:     pkix.Name{CommonName: "opengent relay " + name, Organization: []string{"OpenGent Relay"}},
		URIs:        []*url.URL{RelayURI(name)},
		NotBefore:   now.Add(-clockSkew),
		NotAfter:    now.Add(ttl),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	return ca.sign(tmpl, csr.PublicKey)
}

// RelayNameFromCertificate 从已通过链校验的中继证书中取出名称：必须只有一个 URI SAN opengent://relay/<名称>、
// 没有 DNS / IP / 邮件 SAN，且只用于 ServerAuth。
func RelayNameFromCertificate(cert *x509.Certificate) (string, error) {
	if len(cert.URIs) != 1 || len(cert.DNSNames) != 0 || len(cert.IPAddresses) != 0 || len(cert.EmailAddresses) != 0 {
		return "", ErrNotRelayCertificate
	}
	u := cert.URIs[0]
	name := strings.TrimPrefix(u.Path, "/")
	if u.Scheme != nodeURIScheme || u.Host != "relay" || !ValidRelayName(name) || u.String() != RelayURI(name).String() {
		return "", ErrNotRelayCertificate
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		return "", ErrNotRelayCertificate
	}
	return name, nil
}

// SPKIFingerprint 返回证书公钥（SubjectPublicKeyInfo）的 SHA-256 指纹（小写十六进制）。连接器用它固定中继：
// 续期时私钥不变，指纹也不变；换私钥后必须更新配置。
func SPKIFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// PublicKeySPKIFingerprint 与 SPKIFingerprint 相同，但直接从公钥计算（中继 init 时还没有证书）。
func PublicKeySPKIFingerprint(pub crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// NewKey 生成 ECDSA P-256 私钥，并返回 PKCS#8 PEM 编码。
func NewKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParsePrivateKeyPEM 解析 PEM 私钥（PKCS#8、PKCS#1 RSA 或 SEC1 EC），返回可用于签名的私钥。
func ParsePrivateKeyPEM(keyPEM []byte) (crypto.Signer, error) {
	b, _ := pem.Decode(keyPEM)
	if b == nil {
		return nil, errors.New("no PEM private key block")
	}
	parsed, err := parsePrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errors.New("unsupported private key type")
	}
	return key, nil
}

// NewCSR 用已有私钥生成 CSR（DER）。中继首次签发与续期都用同一把私钥。
func NewCSR(key crypto.Signer, commonName string) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: commonName}}, key)
}
