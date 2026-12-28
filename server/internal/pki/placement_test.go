package pki

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestPlacementAndV1InstanceCertificates(t *testing.T) {
	ca, _, _, err := GenerateCA("test-ca", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	plmID := ids.New(ids.Placement)
	tgtID := ids.New(ids.Target)
	nodID := ids.New(ids.Node)

	_, csr, err := NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}

	pCert, err := ca.SignPlacement(csr, instID, plmID, time.Hour)
	if err != nil {
		t.Fatalf("SignPlacement: %v", err)
	}
	got, err := InstanceIdentityFromCertificate(pCert)
	if err != nil {
		t.Fatalf("InstanceIdentityFromCertificate(placement): %v", err)
	}
	if !got.IsPlacementCert || got.IsCertV1 || got.InstanceID != instID || got.BindingClaim != plmID {
		t.Fatalf("unexpected placement identity: %+v", got)
	}

	sbCert, err := ca.SignInstanceWithPlacement(csr, instID, "plm:"+plmID, time.Hour)
	if err != nil {
		t.Fatalf("SignInstanceWithPlacement(sandbox): %v", err)
	}
	if id, err := InstanceIDFromCertificate(sbCert); err != nil || id != instID {
		t.Fatalf("N-1 InstanceIDFromCertificate failed on v1 cert: id=%q err=%v", id, err)
	}
	got, err = InstanceIdentityFromCertificate(sbCert)
	if err != nil {
		t.Fatalf("InstanceIdentityFromCertificate(v1 sandbox): %v", err)
	}
	if got.IsPlacementCert || !got.IsCertV1 || got.InstanceID != instID || got.BindingClaim != "plm:"+plmID {
		t.Fatalf("unexpected v1 sandbox identity: %+v", got)
	}

	nodeClaim := "node:" + tgtID + ":" + nodID + ":4"
	ndCert, err := ca.SignInstanceWithPlacement(csr, instID, nodeClaim, time.Hour)
	if err != nil {
		t.Fatalf("SignInstanceWithPlacement(node): %v", err)
	}
	got, err = InstanceIdentityFromCertificate(ndCert)
	if err != nil || !got.IsCertV1 || got.BindingClaim != nodeClaim {
		t.Fatalf("unexpected v1 node identity: %+v err=%v", got, err)
	}

	legCert, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		t.Fatalf("SignInstance(legacy): %v", err)
	}
	got, err = InstanceIdentityFromCertificate(legCert)
	if err != nil || got.IsCertV1 || got.IsPlacementCert || got.BindingClaim != "" || got.InstanceID != instID {
		t.Fatalf("unexpected legacy identity: %+v err=%v", got, err)
	}

	parsedCSR, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	badNoExt, err := ca.sign(&x509.Certificate{
		SerialNumber: randomSerial(),
		Subject:      pkix.Name{CommonName: instID, Organization: []string{"OpenGent Instance"}, OrganizationalUnit: []string{placementV1OU}},
		URIs:         []*url.URL{InstanceURI(instID)},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, parsedCSR.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstanceIdentityFromCertificate(badNoExt); !errors.Is(err, ErrInvalidPlacementCertificate) {
		t.Fatalf("expected ErrInvalidPlacementCertificate for OU without extension, got %v", err)
	}

	extVal, _ := asn1.MarshalWithParams("plm:"+plmID, "utf8")
	badNoOU, err := ca.sign(&x509.Certificate{
		SerialNumber:    randomSerial(),
		Subject:         pkix.Name{CommonName: instID, Organization: []string{"OpenGent Instance"}},
		URIs:            []*url.URL{InstanceURI(instID)},
		NotBefore:       time.Now().Add(-time.Minute),
		NotAfter:        time.Now().Add(time.Hour),
		KeyUsage:        x509.KeyUsageDigitalSignature,
		ExtKeyUsage:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		ExtraExtensions: []pkix.Extension{{Id: PlacementBindingOID, Value: extVal}},
	}, parsedCSR.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstanceIdentityFromCertificate(badNoOU); !errors.Is(err, ErrInvalidPlacementCertificate) {
		t.Fatalf("expected ErrInvalidPlacementCertificate for extension without OU, got %v", err)
	}
}
