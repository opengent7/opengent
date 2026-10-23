package pki

import (
	"crypto/x509"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func relayFixture(t *testing.T) (*CA, *x509.Certificate) {
	t.Helper()
	c := clocktest.New(time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC))
	ca, _, _, err := GenerateCA("OpenGent Test CA", c)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewCSR(key, "relay.example.com")
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignRelay(csr, "hk-1", 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return ca, cert
}

func TestSignRelayHasOnlyURIIdentity(t *testing.T) {
	ca, cert := relayFixture(t)
	if got, err := RelayNameFromCertificate(cert); err != nil || got != "hk-1" {
		t.Fatalf("relay name %q, %v", got, err)
	}
	if len(cert.DNSNames) != 0 || len(cert.IPAddresses) != 0 || cert.URIs[0].String() != "opengent://relay/hk-1" {
		t.Fatalf("relay certificate must carry only the URI SAN: dns=%v ip=%v uri=%v", cert.DNSNames, cert.IPAddresses, cert.URIs)
	}
	now := ca.clock.Now()
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Fatalf("relay certificate must chain to the platform CA for server auth: %v", err)
	}
	// 反向：按 tunnel.server_name 做主机名校验时不通过，冒充不了平台的注册服务、Hub 与代换端点。
	for _, host := range []string{"tunnel.example.com", "relay.example.com", "hk-1", "opengent relay hk-1"} {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), CurrentTime: now, DNSName: host}); err == nil {
			t.Fatalf("relay certificate must not verify for host %q", host)
		}
	}
	// 反向：没有 ClientAuth，任何要求客户端证书的 mTLS 服务端都在链校验阶段拒绝它。
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
		t.Fatal("relay certificate must not be usable as a client certificate")
	}
	// 反向：其他身份解析都不接受中继证书。
	if _, err := PlatformNameFromCertificate(cert); err == nil {
		t.Fatal("relay certificate must not be a platform component certificate")
	}
	if _, err := InstanceIDFromCertificate(cert); err == nil {
		t.Fatal("relay certificate must not be an instance certificate")
	}
	if _, err := NodeIDFromCertificate(cert); err == nil {
		t.Fatal("relay certificate must not be a node certificate")
	}
}

func TestRelayNameFromCertificateRejectsOtherCertificates(t *testing.T) {
	ca, relay := relayFixture(t)
	platform, err := ca.IssuePlatformClient(RelayConnectorName, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server, err := ca.IssueServer([]string{"tunnel.example.com"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	withDNS := *relay
	withDNS.DNSNames = []string{"tunnel.example.com"}
	clientUsage := *relay
	clientUsage.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	nested := *relay
	nested.URIs = []*url.URL{{Scheme: "opengent", Host: "relay", Path: "/hk-1/x"}}
	for name, c := range map[string]*x509.Certificate{
		"platform":     platform.Leaf,
		"server":       server.Leaf,
		"dns_san":      &withDNS,
		"client_usage": &clientUsage,
		"nested_path":  &nested,
	} {
		if _, err := RelayNameFromCertificate(c); err == nil {
			t.Errorf("%s: must not be accepted as a relay certificate", name)
		}
	}
	if got, err := PlatformNameFromCertificate(platform.Leaf); err != nil || got != RelayConnectorName {
		t.Fatalf("connector certificate: %q %v", got, err)
	}
}

func TestSignRelayRejectsBadInput(t *testing.T) {
	ca, _ := relayFixture(t)
	key, _, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewCSR(key, "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "HK-1", "-a", "a-", "a/b", "a.b", "a b", string(make([]byte, 64))} {
		if _, err := ca.SignRelay(csr, name, time.Hour); err == nil {
			t.Errorf("name %q must be rejected", name)
		}
	}
	if _, err := ca.SignRelay([]byte("not a csr"), "hk-1", time.Hour); err == nil {
		t.Fatal("invalid CSR must be rejected")
	}
	tampered := append([]byte(nil), csr...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := ca.SignRelay(tampered, "hk-1", time.Hour); err == nil {
		t.Fatal("CSR with a bad signature must be rejected")
	}
}

func TestSPKIFingerprintStableAcrossRenewal(t *testing.T) {
	ca, _ := relayFixture(t)
	key, keyPEM, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParsePrivateKeyPEM(keyPEM)
	if err != nil || !publicKeysEqual(parsed.Public(), key.Public()) {
		t.Fatalf("parse key: %v", err)
	}
	sign := func() *x509.Certificate {
		csr, err := NewCSR(parsed, "relay")
		if err != nil {
			t.Fatal(err)
		}
		c, err := ca.SignRelay(csr, "hk-1", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b := sign(), sign()
	if a.SerialNumber.Cmp(b.SerialNumber) == 0 || SPKIFingerprint(a) != SPKIFingerprint(b) || len(SPKIFingerprint(a)) != 64 {
		t.Fatal("renewal with the same key must keep the SPKI fingerprint")
	}
	_, otherCert := relayFixture(t)
	if SPKIFingerprint(otherCert) == SPKIFingerprint(a) {
		t.Fatal("different keys must have different fingerprints")
	}
	if _, err := ParsePrivateKeyPEM([]byte("junk")); err == nil {
		t.Fatal("junk key must be rejected")
	}
}
