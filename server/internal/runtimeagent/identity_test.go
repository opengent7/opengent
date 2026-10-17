package runtimeagent

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestIdentityRenewsThroughTheCredentialEndpoint(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instanceID := ids.New(ids.Instance)
	key, csr, _ := pki.NewKeyAndCSR(instanceID)
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{dir: t.TempDir(), CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	if err := writeIdentity(id.dir, id.crt, ca.Certificate()); err != nil {
		t.Fatal(err)
	}
	var presented string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented = r.TLS.PeerCertificates[0].SerialNumber.Text(16)
		body, _ := io.ReadAll(r.Body)
		cert, err := ca.SignInstance(body, instanceID, 2*time.Hour)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(cert.Raw)
	}))
	serverCert, _ := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()}
	srv.StartTLS()
	defer srv.Close()

	client, err := id.CredentialClient("credentials.test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := id.renew(context.Background(), client, strings.TrimPrefix(srv.URL, "https://")); err != nil {
		t.Fatal(err)
	}
	renewed, _ := id.Certificate()
	if presented != leaf.SerialNumber.Text(16) || renewed.Leaf.SerialNumber.Cmp(leaf.SerialNumber) == 0 {
		t.Fatalf("renewal presented %s, got serial %s", presented, renewed.Leaf.SerialNumber.Text(16))
	}
	// 新证书写入目录，Runtime Agent 重启后读到的是续期后的证书。
	if loaded, err := loadIdentity(id.dir, instanceID); err != nil || loaded.crt.Leaf.SerialNumber.Cmp(renewed.Leaf.SerialNumber) != 0 {
		t.Fatalf("reload after renewal: %v", err)
	}
	// 续期后的客户端自动使用新证书。
	if err := id.renew(context.Background(), client, strings.TrimPrefix(srv.URL, "https://")); err != nil || presented != renewed.Leaf.SerialNumber.Text(16) {
		t.Fatalf("second renewal presented %s: %v", presented, err)
	}
}
