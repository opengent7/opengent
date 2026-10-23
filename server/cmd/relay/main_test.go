package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestInitGeneratesThenReusesKey(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "state", "relay-key.pem")
	var out, errOut bytes.Buffer
	if err := runInit("hk-1", keyFile, "-", &out, &errOut); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(keyFile)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file must be 0600: %v %v", st, err)
	}
	b, _ := pem.Decode(out.Bytes())
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("stdout must be a PEM CSR: %q", out.String())
	}
	if strings.Contains(out.String(), "PRIVATE KEY") || strings.Contains(errOut.String(), "PRIVATE KEY") {
		t.Fatal("the private key must never be printed")
	}
	// 控制面签发后，证书的 SPKI 指纹与 init 输出的一致。
	ca, _, _, err := pki.GenerateCA("test", clocktest.New(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignRelay(b.Bytes, "hk-1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "spki_sha256="+pki.SPKIFingerprint(cert)) || !strings.Contains(errOut.String(), "generated") {
		t.Fatalf("stderr: %q", errOut.String())
	}

	// 再次运行复用私钥，指纹不变。
	csrFile := filepath.Join(dir, "hk-1.csr")
	var errOut2 bytes.Buffer
	if err := runInit("hk-1", keyFile, csrFile, &bytes.Buffer{}, &errOut2); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(csrFile) //nolint:gosec // 测试临时目录中的文件
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := pem.Decode(data)
	csr2, err := x509.ParseCertificateRequest(b2.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	spki2, _ := pki.PublicKeySPKIFingerprint(csr2.PublicKey)
	if spki2 != pki.SPKIFingerprint(cert) || !strings.Contains(errOut2.String(), "reused") {
		t.Fatalf("re-running init must reuse the key: %q", errOut2.String())
	}
}

func TestInitRejectsBadName(t *testing.T) {
	if err := runInit("Bad/Name", filepath.Join(t.TempDir(), "k.pem"), "-", &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("invalid name must be rejected")
	}
}
