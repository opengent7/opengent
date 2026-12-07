package relay

import (
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/pki"
)

func LoadPlatformCA(file, fingerprint string) (*x509.Certificate, error) {
	data, err := os.ReadFile(file) //nolint:gosec // 路径来自运维配置
	if err != nil {
		return nil, fmt.Errorf("read platform CA: %w", err)
	}
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("platform CA: no PEM certificate block")
	}
	ca, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse platform CA: %w", err)
	}
	if !ca.IsCA {
		return nil, errors.New("platform CA certificate is not a CA")
	}
	if got := certFingerprint(ca); got != normalizeFingerprint(fingerprint) {
		return nil, fmt.Errorf("platform CA fingerprint mismatch: file has %s", got)
	}
	return ca, nil
}

func normalizeFingerprint(s string) string {
	out := make([]byte, 0, len(s))
	for i := range len(s) {
		c := s[i]
		switch {
		case c == ':':
		case c >= 'A' && c <= 'F':
			out = append(out, c+'a'-'A')
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

type CertStore struct {
	certFile string
	ca       *x509.Certificate
	key      crypto.Signer

	mu   sync.RWMutex
	cert *tls.Certificate
	name string
}

func LoadCertStore(certFile, keyFile string, ca *x509.Certificate, now time.Time) (*CertStore, error) {
	keyPEM, err := os.ReadFile(keyFile) //nolint:gosec // 路径来自运维配置
	if err != nil {
		return nil, fmt.Errorf("read relay key: %w", err)
	}
	key, err := pki.ParsePrivateKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("relay key: %w", err)
	}
	certPEM, err := os.ReadFile(certFile) //nolint:gosec // 路径来自运维配置
	if err != nil {
		return nil, fmt.Errorf("read relay certificate: %w", err)
	}
	b, _ := pem.Decode(certPEM)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("relay certificate: no PEM certificate block")
	}
	s := &CertStore{certFile: certFile, ca: ca, key: key}
	cert, name, err := s.verify(b.Bytes, now)
	if err != nil {
		return nil, err
	}
	s.cert, s.name = cert, name
	return s, nil
}

func (s *CertStore) verify(der []byte, now time.Time) (*tls.Certificate, string, error) {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, "", fmt.Errorf("parse relay certificate: %w", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(s.ca)
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return nil, "", fmt.Errorf("relay certificate is not valid for the platform CA: %w", err)
	}
	name, err := pki.RelayNameFromCertificate(leaf)
	if err != nil {
		return nil, "", err
	}
	pub, ok := s.key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(leaf.PublicKey) {
		return nil, "", errors.New("relay certificate does not match the relay private key")
	}
	return &tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: s.key, Leaf: leaf}, name, nil
}

func (s *CertStore) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cert, nil
}

func (s *CertStore) Name() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.name
}

func (s *CertStore) Leaf() *x509.Certificate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cert.Leaf
}

func (s *CertStore) NeedsRenewal(now time.Time) bool {
	leaf := s.Leaf()
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	return leaf.NotAfter.Sub(now) < life/3
}

func (s *CertStore) CSR() ([]byte, error) {
	return pki.NewCSR(s.key, "opengent relay "+s.Name())
}

// 要求名称与公钥（SPKI）不变且到期更晚；先原子写回 cert_file 再内存切换。
func (s *CertStore) Install(der []byte, now time.Time) error {
	cert, name, err := s.verify(der, now)
	if err != nil {
		return err
	}
	cur := s.Leaf()
	if name != s.Name() {
		return fmt.Errorf("renewed certificate names relay %q, expected %q", name, s.Name())
	}
	if !cert.Leaf.NotAfter.After(cur.NotAfter) {
		return errors.New("renewed certificate does not extend the validity")
	}
	if err := writeFileAtomic(s.certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return fmt.Errorf("save renewed certificate: %w", err)
	}
	s.mu.Lock()
	s.cert = cert
	s.mu.Unlock()
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// 仅接受 TLS 1.3 且握手期即限制为平台 CA 签发的 relay-connector 证书。
func ConnectorTLSConfig(certs *CertStore, ca *x509.Certificate) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &tls.Config{
		MinVersion:     tls.VersionTLS13,
		GetCertificate: certs.GetCertificate,
		ClientAuth:     tls.RequireAndVerifyClientCert,
		ClientCAs:      pool,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
				return errors.New("client certificate required")
			}
			return verifyConnector(cs.VerifiedChains[0][0])
		},
	}
}

var errNotConnector = errors.New("client certificate is not a relay connector certificate")

func verifyConnector(leaf *x509.Certificate) error {
	name, err := pki.PlatformNameFromCertificate(leaf)
	if err != nil || name != pki.RelayConnectorName {
		return errNotConnector
	}
	return nil
}

func certFingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}
