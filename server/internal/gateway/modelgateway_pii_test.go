package gateway

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestPIITestEndpoint(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("opengent-test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cpLeaf, err := x509.ParseCertificate(cpCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	otherCert, err := ca.IssuePlatformClient("not-control-plane", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	otherLeaf, err := x509.ParseCertificate(otherCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	proxy := &CredentialProxy{
		Logger:       slog.New(slog.NewJSONHandler(&logBuf, nil)),
		ModelGateway: &ModelGateway{},
	}

	doReq := func(method string, leaf *x509.Certificate, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, PIITestPath, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf}}}
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		return rec
	}

	// Non-control-plane cert must be rejected with 403.
	if rec := doReq(http.MethodPost, otherLeaf, PIITestRequest{Text: "alice@example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-control-plane cert = %d, want 403", rec.Code)
	}
	// GET must return 405.
	if rec := doReq(http.MethodGet, cpLeaf, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d, want 405", rec.Code)
	}

	// Dry-run masking with IPv4 + custom term + allowlist.
	tr := true
	cfg := &domain.PIIMaskingConfig{
		IPs:            &tr,
		CustomTerms:    []string{"ProjectOmega"},
		AllowlistTerms: []string{"keep@safe.org"},
	}
	sample := "Contact alice@example.com or keep@safe.org about ProjectOmega on 10.20.30.40"
	rec := doReq(http.MethodPost, cpLeaf, PIITestRequest{Text: sample, Config: cfg})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST PIITestPath = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var out PIITestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.ReplacementCount != 3 {
		t.Fatalf("replacement_count = %d, want 3 (masked=%q, cats=%v)", out.ReplacementCount, out.MaskedText, out.CategoriesHit)
	}
	if strings.Contains(out.MaskedText, "alice@example.com") || strings.Contains(out.MaskedText, "ProjectOmega") || strings.Contains(out.MaskedText, "10.20.30.40") {
		t.Fatalf("expected sensitive tokens masked, got %q", out.MaskedText)
	}
	if !strings.Contains(out.MaskedText, "keep@safe.org") {
		t.Fatalf("expected allowlisted token preserved, got %q", out.MaskedText)
	}
	// Must never log input or output plaintext.
	if strings.Contains(logBuf.String(), "alice@example.com") || strings.Contains(logBuf.String(), "ProjectOmega") {
		t.Fatalf("PII dry-run leaked plaintext into logs: %s", logBuf.String())
	}

	// Oversized input (>16 KiB) rejected.
	tooBig := strings.Repeat("a", domain.MaxPIITestTextBytes+1)
	if rec := doReq(http.MethodPost, cpLeaf, PIITestRequest{Text: tooBig, Config: cfg}); rec.Code != http.StatusRequestEntityTooLarge && rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized text = %d, want 413/400", rec.Code)
	}
}
