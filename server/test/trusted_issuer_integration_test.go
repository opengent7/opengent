//go:build integration

package test

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 受信签发方（M5 R9）：Runtime 声明 trusted_issuer 时，实例启动配置带上平台公钥，:connect 返回平台签发的连接断言。
func TestConnectIssuesAssertionForTrustedIssuerRuntime(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)

	version := "test-" + ids.New(ids.RuntimeVersion)[4:16]
	bad := map[string]any{"version": version, "image": fakeDigestImage(), "t3_version": "test", "features": []string{"teleport"}}
	expect(t, c.do(http.MethodPost, "/runtimes", bad, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := c.do(http.MethodPost, "/runtimes", map[string]any{
		"version": version, "image": fakeDigestImage(), "t3_version": "test", "features": []string{"trusted_issuer"},
	}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if f, _ := r.body["features"].([]any); len(f) != 1 || f[0] != "trusted_issuer" {
		t.Fatalf("features: %v", r.body)
	}
	rv := r.str("id")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":publish", nil, bearer(w.super)), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/runtimes/"+rv+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")

	f, _, _ := lp.setupFakeNode(t)
	cr := c.do(http.MethodPost, "/instances", map[string]any{"name": "trusted", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	id := instOf(cr)["id"].(string)
	lp.waitState(t, id, "running")

	env := f.rt.lastConfig().Env
	if env["T3CODE_OPENGENT_TRUSTED_AUDIENCE"] != id || env["T3CODE_OPENGENT_TRUSTED_ISSUER"] == "" {
		t.Fatalf("trusted issuer env: %v", env)
	}
	block, _ := pem.Decode([]byte(env["T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"]))
	if block == nil {
		t.Fatalf("public key: %q", env["T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"])
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	r = c.do(http.MethodPost, "/instances/"+id+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	cred := r.str("pairing_credential")
	if strings.HasPrefix(cred, "PAIRING-SECRET-") || !strings.HasSuffix(r.str("pairing_url"), "/pair#token="+cred) {
		t.Fatalf("connect must return an assertion: %v", r.body)
	}
	claims := jwt.MapClaims{}
	tok, err := jwt.ParseWithClaims(cred, claims, func(*jwt.Token) (any, error) { return pub, nil },
		jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithAudience(id), jwt.WithIssuer(env["T3CODE_OPENGENT_TRUSTED_ISSUER"]))
	if err != nil {
		t.Fatalf("verify assertion: %v", err)
	}
	if tok.Header["typ"] != "opengent-connect+jwt" || !strings.HasPrefix(claims["sub"].(string), "opengent:usr_") ||
		claims["scope"] != strings.Join(oginit.MemberScopes, " ") {
		t.Fatalf("assertion claims: %v", claims)
	}
	if auditCount(t, "connectInstance", id, "success") != 1 || auditParamsContaining(t, cred[:24]) != 0 {
		t.Fatal("connect must be audited without the assertion")
	}

	// 未声明能力的 Runtime 照常经 og-init 签发配对凭据。
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	cr = c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, cr, http.StatusAccepted, "")
	legacy := instOf(cr)["id"].(string)
	lp.waitState(t, legacy, "running")
	if _, ok := f.rt.lastConfig().Env["T3CODE_OPENGENT_TRUSTED_PUBLIC_KEY"]; ok {
		t.Fatal("runtimes without the feature must not get the trusted issuer env")
	}
	r = c.do(http.MethodPost, "/instances/"+legacy+":connect", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if !strings.HasPrefix(r.str("pairing_credential"), "PAIRING-SECRET-") {
		t.Fatalf("legacy connect: %v", r.body)
	}
}
