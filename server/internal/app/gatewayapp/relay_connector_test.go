package gatewayapp

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func TestSignRelayCSR(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := pki.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewCSR(key, "ignored subject")
	if err != nil {
		t.Fatal(err)
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr})
	signed, err := signRelayCSR(ca, "hk-1", csrPEM, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode(signed.CertPEM)
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if name, err := pki.RelayNameFromCertificate(leaf); err != nil || name != "hk-1" {
		t.Fatalf("relay name %q: %v", name, err)
	}
	want, _ := pki.PublicKeySPKIFingerprint(key.Public())
	if signed.Issued.SPKISHA256 != want || pki.SPKIFingerprint(leaf) != want || signed.Issued.Serial != leaf.SerialNumber.Text(16) {
		t.Fatalf("issued %+v", signed.Issued)
	}
	if signed.CAFingerprint != tunnel.CertificateFingerprint(ca.Certificate()) {
		t.Fatal("CA fingerprint must match the install command's fingerprint")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		relay string
		input []byte
	}{
		"bad name":    {"HK_1", csrPEM},
		"not PEM":     {"hk-1", csr},
		"certificate": {"hk-1", signed.CertPEM},
	} {
		if _, err := signRelayCSR(ca, tc.relay, tc.input, time.Hour); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
}

func TestRelayListenersOnlyWhenEnabled(t *testing.T) {
	cfg := &config.Gateway{}
	if l := newRelayListeners(cfg); l.hub != nil || l.credential != nil || extra(l.hub) != nil {
		t.Fatal("no listeners without relay peers")
	}
	cfg.Relay.Peers = []config.RelayPeer{{Name: "hk-1"}}
	if l := newRelayListeners(cfg); l.hub == nil || l.credential != nil {
		t.Fatal("hub listener only when the credential listener is off")
	}
	cfg.Tunnel.CredentialListenAddr = ":8446"
	if l := newRelayListeners(cfg); l.hub == nil || l.credential == nil || len(extra(l.credential)) != 1 {
		t.Fatal("both listeners when the credential listener is on")
	}
}
