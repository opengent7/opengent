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
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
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
