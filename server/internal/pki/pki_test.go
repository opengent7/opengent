package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestClientTLSConfigRequiresVerifier(t *testing.T) {
	cfg := PinnedClientTLSConfig("platform.example", nil)
	if cfg.InsecureSkipVerify || cfg.VerifyConnection != nil || cfg.ServerName != "platform.example" || cfg.MinVersion != tls.VersionTLS13 {
		t.Fatal("missing callback must retain standard TLS verification")
	}
	rejected := errors.New("rejected")
	cfg = PinnedClientTLSConfig("platform.example", func([]*x509.Certificate) (*x509.Certificate, error) { return nil, rejected })
	if cfg.VerifyConnection == nil || !errors.Is(cfg.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}), rejected) {
		t.Fatal("rejected trust anchor must fail the connection")
	}
}

func TestCARoundTripAndNodeCertificate(t *testing.T) {
	c := clocktest.New(time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC))
	ca, certPEM, keyPEM, err := GenerateCA("OpenGent Test CA", c)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCA(certPEM, keyPEM, c)
	if err != nil || !loaded.Certificate().Equal(ca.Certificate()) {
		t.Fatalf("reload CA: %v", err)
	}

	_, csr, err := NewKeyAndCSR("host-1")
	if err != nil {
		t.Fatal(err)
	}
	nodeID := ids.New(ids.Node)
	cert, err := ca.SignNode(csr, nodeID, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := NodeIDFromCertificate(cert); err != nil || got != nodeID {
		t.Fatalf("node id %q, %v", got, err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots: ca.Pool(), CurrentTime: c.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("node certificate must chain to the CA: %v", err)
	}
	if !cert.NotAfter.Equal(c.Now().Add(30 * 24 * time.Hour)) {
		t.Fatalf("expiry %v", cert.NotAfter)
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots: ca.Pool(), CurrentTime: c.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Fatal("node certificate must not be usable as a server certificate")
	}
}

func TestSignNodeRejectsBadInput(t *testing.T) {
	c := clocktest.New(time.Now())
	ca, _, _, _ := GenerateCA("ca", c)
	_, csr, _ := NewKeyAndCSR("h")
	if _, err := ca.SignNode(csr, "usr_x", time.Hour); err == nil {
		t.Error("non-node id must be rejected")
	}
	if _, err := ca.SignNode([]byte("garbage"), ids.New(ids.Node), time.Hour); err == nil {
		t.Error("garbage CSR must be rejected")
	}
	tampered := append([]byte{}, csr...)
	tampered[len(tampered)-3] ^= 0xff
	if _, err := ca.SignNode(tampered, ids.New(ids.Node), time.Hour); err == nil {
		t.Error("CSR with a broken signature must be rejected")
	}
}

func TestNodeIDFromCertificateRequiresConsistentIdentity(t *testing.T) {
	id := ids.New(ids.Node)
	other := ids.New(ids.Node)
	cases := map[string]*x509.Certificate{
		"no uri":     {Subject: pkix.Name{CommonName: id}},
		"mismatch":   {Subject: pkix.Name{CommonName: id}, URIs: []*url.URL{NodeURI(other)}},
		"not a node": {Subject: pkix.Name{CommonName: "usr_1"}, URIs: []*url.URL{NodeURI("usr_1")}},
		"two uris":   {Subject: pkix.Name{CommonName: id}, URIs: []*url.URL{NodeURI(id), NodeURI(id)}},
	}
	for name, cert := range cases {
		if _, err := NodeIDFromCertificate(cert); !errors.Is(err, ErrNotNodeCertificate) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestLoadCARejectsMismatchedKey(t *testing.T) {
	c := clocktest.New(time.Now())
	_, certA, _, _ := GenerateCA("a", c)
	_, _, keyB, _ := GenerateCA("b", c)
	if _, err := LoadCA(certA, keyB, c); err == nil {
		t.Fatal("mismatched key must be rejected")
	}
}

func TestPlatformClientCertificate(t *testing.T) {
	c := clocktest.New(time.Now())
	ca, _, _, _ := GenerateCA("ca", c)
	cert, err := ca.IssuePlatformClient("gateway", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if cert.Leaf.URIs[0].String() != "opengent://platform/gateway" {
		t.Fatalf("uri: %v", cert.Leaf.URIs)
	}
	if _, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: ca.Pool(), CurrentTime: c.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatalf("must chain to the CA as a client certificate: %v", err)
	}
	if _, err := NodeIDFromCertificate(cert.Leaf); err == nil {
		t.Fatal("a platform client certificate must not be accepted as a node certificate")
	}
	if _, err := ca.IssuePlatformClient("", time.Hour); err == nil {
		t.Fatal("empty name must be rejected")
	}
	if _, err := ca.IssueServer(nil, time.Hour); err == nil {
		t.Fatal("IssueServer without names must return an error, not panic")
	}
}

func TestLoadCAAcceptsPKCS1AndSEC1Keys(t *testing.T) {
	c := clocktest.New(time.Now())
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		signer crypto.Signer
		block  *pem.Block
	}{
		{"pkcs1 rsa", rsaKey, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}},
		{"sec1 ec", ecKey, &pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := &x509.Certificate{
				SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "helm ca"},
				NotBefore: c.Now().Add(-time.Hour), NotAfter: c.Now().Add(24 * time.Hour),
				IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
			}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, tc.signer.Public(), tc.signer)
			if err != nil {
				t.Fatal(err)
			}
			ca, err := LoadCA(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(tc.block), c)
			if err != nil {
				t.Fatal(err)
			}
			cert, err := ca.IssuePlatformClient("gateway", time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: ca.Pool(), CurrentTime: c.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
				t.Fatalf("issued certificate does not chain to the loaded CA: %v", err)
			}
		})
	}
}
