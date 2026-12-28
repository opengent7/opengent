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
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

const nodeURIScheme = "opengent"

const clockSkew = 5 * time.Minute

var ErrNotNodeCertificate = errors.New("certificate does not identify a node")

var ErrNotInstanceCertificate = errors.New("certificate does not identify an instance")

// external: Enrollment receives only a CA fingerprint and D-020 uses a tunnel-bound
func PinnedClientTLSConfig(serverName string, selectRoot func([]*x509.Certificate) (*x509.Certificate, error)) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: serverName}
	if selectRoot == nil {
		return cfg
	}
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("missing server certificate")
		}
		root, err := selectRoot(cs.PeerCertificates)
		if err != nil {
			return err
		}
		if root == nil {
			return errors.New("missing pinned trust anchor")
		}
		roots := x509.NewCertPool()
		roots.AddCert(root)
		intermediates := x509.NewCertPool()
		for _, cert := range cs.PeerCertificates[1:] {
			intermediates.AddCert(cert)
		}
		_, err = cs.PeerCertificates[0].Verify(x509.VerifyOptions{
			Roots: roots, Intermediates: intermediates, DNSName: serverName,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		if err != nil {
			return fmt.Errorf("verify server certificate: %w", err)
		}
		return nil
	}
	cfg.InsecureSkipVerify = cfg.VerifyConnection != nil //nolint:gosec // G402: VerifyConnection runs x509.Verify against the pinned root.
	return cfg
}

type CA struct {
	cert  *x509.Certificate
	key   crypto.Signer
	clock clock.Clock
}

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

func (ca *CA) Certificate() *x509.Certificate { return ca.cert }

func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

func (ca *CA) signCSR(csrDER []byte, subject pkix.Name, uri *url.URL, ttl time.Duration, extKeyUsage x509.ExtKeyUsage) (*x509.Certificate, error) {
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
		Subject:      subject,
		URIs:         []*url.URL{uri},
		NotBefore:    now.Add(-clockSkew),
		NotAfter:     now.Add(ttl),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{extKeyUsage},
	}
	return ca.sign(tmpl, csr.PublicKey)
}

func (ca *CA) SignNode(csrDER []byte, nodeID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Node, nodeID) {
		return nil, fmt.Errorf("invalid node id %q", nodeID)
	}
	return ca.signCSR(csrDER, pkix.Name{CommonName: nodeID, Organization: []string{"OpenGent Node"}}, NodeURI(nodeID), ttl, x509.ExtKeyUsageClientAuth)
}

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
	return tls.Certificate{Certificate: [][]byte{cert.Raw, ca.cert.Raw}, PrivateKey: key, Leaf: cert}, nil
}

func (ca *CA) sign(tmpl *x509.Certificate, pub any) (*x509.Certificate, error) {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, pub, ca.key)
	if err != nil {
		return nil, fmt.Errorf("sign certificate: %w", err)
	}
	return x509.ParseCertificate(der)
}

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

func PlatformURI(name string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "platform", Path: "/" + name}
}

var ErrNotPlatformCertificate = errors.New("not a platform component certificate")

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

func NodeURI(nodeID string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "node", Path: "/" + nodeID}
}

func NodeIDFromCertificate(cert *x509.Certificate) (string, error) {
	id := cert.Subject.CommonName
	if !ids.Valid(ids.Node, id) || len(cert.URIs) != 1 || cert.URIs[0].String() != NodeURI(id).String() {
		return "", ErrNotNodeCertificate
	}
	return id, nil
}

func (ca *CA) SignInstance(csrDER []byte, instanceID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Instance, instanceID) {
		return nil, fmt.Errorf("invalid instance id %q", instanceID)
	}
	return ca.signCSR(csrDER, pkix.Name{CommonName: instanceID, Organization: []string{"OpenGent Instance"}}, InstanceURI(instanceID), ttl, x509.ExtKeyUsageClientAuth)
}

func InstanceURI(instanceID string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "instance", Path: "/" + instanceID}
}

func InstanceIDFromCertificate(cert *x509.Certificate) (string, error) {
	id := cert.Subject.CommonName
	if !ids.Valid(ids.Instance, id) || len(cert.URIs) != 1 || cert.URIs[0].String() != InstanceURI(id).String() {
		return "", ErrNotInstanceCertificate
	}
	return id, nil
}

var PlacementBindingOID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 63522, 1, 1}

const placementV1OU = "placement-v1"

var ErrInvalidPlacementCertificate = errors.New("invalid placement or v1 instance certificate")

type InstanceCertIdentity struct {
	InstanceID      string
	IsPlacementCert bool
	IsCertV1        bool
	BindingClaim    string
}

func PlacementURI(instanceID, placementID string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "placement", Path: "/" + instanceID + "/" + placementID}
}

func (ca *CA) SignPlacement(csrDER []byte, instanceID, placementID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Instance, instanceID) {
		return nil, fmt.Errorf("invalid instance id %q", instanceID)
	}
	if !ids.Valid(ids.Placement, placementID) {
		return nil, fmt.Errorf("invalid placement id %q", placementID)
	}
	return ca.signCSR(
		csrDER,
		pkix.Name{CommonName: instanceID, Organization: []string{"OpenGent Placement"}},
		PlacementURI(instanceID, placementID),
		ttl,
		x509.ExtKeyUsageClientAuth,
	)
}

func (ca *CA) SignInstanceWithPlacement(csrDER []byte, instanceID, certBindingID string, ttl time.Duration) (*x509.Certificate, error) {
	if !ids.Valid(ids.Instance, instanceID) {
		return nil, fmt.Errorf("invalid instance id %q", instanceID)
	}
	if _, err := domain.ParseCertBindingClaim(certBindingID); err != nil {
		return nil, fmt.Errorf("invalid cert binding claim: %w", err)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	extVal, err := asn1.MarshalWithParams(certBindingID, "utf8")
	if err != nil {
		return nil, fmt.Errorf("marshal placement binding extension: %w", err)
	}
	now := ca.clock.Now()
	tmpl := &x509.Certificate{
		SerialNumber: randomSerial(),
		Subject: pkix.Name{
			CommonName:         instanceID,
			Organization:       []string{"OpenGent Instance"},
			OrganizationalUnit: []string{placementV1OU},
		},
		URIs:        []*url.URL{InstanceURI(instanceID)},
		NotBefore:   now.Add(-clockSkew),
		NotAfter:    now.Add(ttl),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		ExtraExtensions: []pkix.Extension{{
			Id:       PlacementBindingOID,
			Critical: false,
			Value:    extVal,
		}},
	}
	return ca.sign(tmpl, csr.PublicKey)
}

func InstanceIdentityFromCertificate(cert *x509.Certificate) (InstanceCertIdentity, error) {
	if cert == nil || len(cert.URIs) != 1 {
		return InstanceCertIdentity{}, ErrNotInstanceCertificate
	}
	u := cert.URIs[0]
	if u.Scheme != nodeURIScheme {
		return InstanceCertIdentity{}, ErrNotInstanceCertificate
	}
	switch u.Host {
	case "placement":
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if len(parts) != 2 || !ids.Valid(ids.Instance, parts[0]) || !ids.Valid(ids.Placement, parts[1]) {
			return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
		}
		if cert.Subject.CommonName != parts[0] || u.String() != PlacementURI(parts[0], parts[1]).String() {
			return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
		}
		return InstanceCertIdentity{
			InstanceID:      parts[0],
			IsPlacementCert: true,
			BindingClaim:    parts[1],
		}, nil
	case "instance":
		instID := cert.Subject.CommonName
		if !ids.Valid(ids.Instance, instID) || u.String() != InstanceURI(instID).String() {
			return InstanceCertIdentity{}, ErrNotInstanceCertificate
		}
		var extValues [][]byte
		for _, ext := range cert.Extensions {
			if ext.Id.Equal(PlacementBindingOID) {
				extValues = append(extValues, ext.Value)
			}
		}
		hasV1OU := false
		for _, ou := range cert.Subject.OrganizationalUnit {
			if ou == placementV1OU {
				hasV1OU = true
			} else {
				return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
			}
		}
		if len(extValues) > 1 {
			return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
		}
		if !hasV1OU && len(extValues) == 0 {
			return InstanceCertIdentity{InstanceID: instID}, nil
		}
		if !hasV1OU || len(extValues) != 1 {
			return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
		}
		var claim string
		rest, err := asn1.Unmarshal(extValues[0], &claim)
		if err != nil || len(rest) != 0 {
			return InstanceCertIdentity{}, ErrInvalidPlacementCertificate
		}
		if _, err := domain.ParseCertBindingClaim(claim); err != nil {
			return InstanceCertIdentity{}, fmt.Errorf("%w: %w", ErrInvalidPlacementCertificate, err)
		}
		return InstanceCertIdentity{
			InstanceID:   instID,
			IsCertV1:     true,
			BindingClaim: claim,
		}, nil
	default:
		return InstanceCertIdentity{}, ErrNotInstanceCertificate
	}
}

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
		panic(fmt.Sprintf("pki: read random serial: %v", err))
	}
	return n
}

func publicKeysEqual(a, b any) bool {
	ea, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && ea.Equal(b)
}

// external: Supports PKCS#8, PKCS#1 RSA (Helm genCA), and SEC1 EC (OpenSSL default).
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

const RelayConnectorName = "relay-connector"

var ErrNotRelayCertificate = errors.New("certificate does not identify a relay")

const relayNameMaxLen = 63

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

func RelayURI(name string) *url.URL {
	return &url.URL{Scheme: nodeURIScheme, Host: "relay", Path: "/" + name}
}

func (ca *CA) SignRelay(csrDER []byte, name string, ttl time.Duration) (*x509.Certificate, error) {
	if !ValidRelayName(name) {
		return nil, fmt.Errorf("invalid relay name %q", name)
	}
	return ca.signCSR(csrDER, pkix.Name{CommonName: "opengent relay " + name, Organization: []string{"OpenGent Relay"}}, RelayURI(name), ttl, x509.ExtKeyUsageServerAuth)
}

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

func SPKIFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

func PublicKeySPKIFingerprint(pub crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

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

func NewCSR(key crypto.Signer, commonName string) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: commonName}}, key)
}
