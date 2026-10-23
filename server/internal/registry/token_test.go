package registry

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/domain"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func TestSignerIssue(t *testing.T) {
	now := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
	keyPEM, certPEM, err := GenerateKeyPair("test", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSigner(keyPEM, certPEM, "opengent", "opengent-registry", fixedClock{now})
	if err != nil {
		t.Fatal(err)
	}
	access := []domain.RegistryAccess{{Type: "repository", Name: "opengent/t-x/a", Actions: []string{"pull"}}}
	tok, exp, err := s.Issue("robot", access, 10*time.Minute)
	if err != nil || !exp.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("issue: %v %v", exp, err)
	}
	c, err := s.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "robot" || len(c.Access) != 1 || c.Access[0].Name != "opengent/t-x/a" || c.ID == "" {
		t.Fatalf("claims: %+v", c)
	}
	// 头部的 x5c 是签名证书本身，仓库据此以 rootcertbundle 校验。
	parsed, _, err := jwt.NewParser().ParseUnverified(tok, &Claims{})
	if err != nil {
		t.Fatal(err)
	}
	x5c, _ := parsed.Header["x5c"].([]any)
	block, _ := pem.Decode(certPEM)
	if len(x5c) != 1 || x5c[0] != base64.StdEncoding.EncodeToString(block.Bytes) || parsed.Header["alg"] != "ES256" {
		t.Fatalf("header: %v", parsed.Header)
	}
	cert, _ := x509.ParseCertificate(block.Bytes)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		t.Fatalf("self-signed chain: %v", err)
	}
	// 空权限仍是合法令牌（access 为 []，不是 null）。
	tok, _, _ = s.Issue("robot", nil, time.Minute)
	if !strings.Contains(decodePayload(t, tok), `"access":[]`) {
		t.Fatal("nil access must encode as []")
	}
	// 过期后校验失败。
	later, _ := NewSigner(keyPEM, certPEM, "opengent", "opengent-registry", fixedClock{now.Add(11 * time.Minute)})
	tok, _, _ = s.Issue("robot", access, 10*time.Minute)
	if _, err := later.Verify(tok); err == nil {
		t.Fatal("expired token accepted")
	}
}

func decodePayload(t *testing.T, tok string) string {
	t.Helper()
	parts := strings.Split(tok, ".")
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNewSignerRejectsMismatch(t *testing.T) {
	now := time.Now()
	k1, _, _ := GenerateKeyPair("a", time.Hour, now)
	_, c2, _ := GenerateKeyPair("b", time.Hour, now)
	if _, err := NewSigner(k1, c2, "i", "s", nil); err == nil {
		t.Fatal("mismatched certificate accepted")
	}
	k, c, _ := GenerateKeyPair("a", time.Hour, now)
	if _, err := NewSigner(k, c, "", "s", nil); err == nil {
		t.Fatal("empty issuer accepted")
	}
}

func TestLoadKeyPair(t *testing.T) {
	dir := t.TempDir()
	key, cert := filepath.Join(dir, "auth", "token.key"), filepath.Join(dir, "auth", "token.crt")
	if _, _, err := LoadKeyPair(key, cert, false, time.Now()); err == nil {
		t.Fatal("missing files without generate accepted")
	}
	k1, c1, err := LoadKeyPair(key, cert, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(key); st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", st.Mode())
	}
	k2, c2, err := LoadKeyPair(key, cert, true, time.Now())
	if err != nil || string(k1) != string(k2) || string(c1) != string(c2) {
		t.Fatal("existing pair must be reused")
	}
	_ = os.Remove(cert)
	if _, _, err := LoadKeyPair(key, cert, true, time.Now()); err == nil {
		t.Fatal("half-present pair must not be regenerated")
	}
}

func TestDeleteManifest(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		if strings.Contains(r.URL.Path, "gone") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.Contains(r.URL.Path, "nodelete") {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	c := NewClient(u, nil)
	d := "sha256:" + strings.Repeat("b", 64)
	if err := c.DeleteManifest(t.Context(), "opengent/t-x/a", d, "tok"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteManifest(t.Context(), "opengent/t-x/gone", d, "tok"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteManifest(t.Context(), "opengent/t-x/nodelete", d, "tok"); err == nil {
		t.Fatal("405 must fail")
	}
	if err := c.DeleteManifest(t.Context(), "opengent/t-x/a", "latest", "tok"); err == nil {
		t.Fatal("tag accepted")
	}
	if got[0] != "DELETE /v2/opengent/t-x/a/manifests/"+d+" Bearer tok" {
		t.Fatalf("request: %v", got)
	}
}
