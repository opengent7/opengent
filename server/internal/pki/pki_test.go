package pki

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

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
	tampered[len(tampered)-3] ^= 0xff // 破坏签名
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
