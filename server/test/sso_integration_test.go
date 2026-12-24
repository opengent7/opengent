//go:build integration

package test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	ssoPublicURL    = "http://opengent.test"
	dexFixtureValue = "opengent-dex-secret-value"
	dexEmail        = "kilgore@kilgore.trout"
)

func startDex(t *testing.T, slugs ...string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	issuer := "http://127.0.0.1:" + port + "/dex"
	var redirects []string
	for _, s := range slugs {
		redirects = append(redirects, fmt.Sprintf("'%s/api/v1/auth/oidc/%s/callback'", ssoPublicURL, s))
	}
	cfg := fmt.Sprintf(`issuer: %s
storage:
  type: memory
web:
  http: 0.0.0.0:5556
oauth2:
  skipApprovalScreen: true
connectors:
  - type: mockCallback
    id: mock
    name: Mock
staticClients:
  - id: opengent
    secret: %s
    name: OpenGent
    redirectURIs: [%s]
`, issuer, dexFixtureValue, strings.Join(redirects, ", "))
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "ghcr.io/dexidp/dex:v2.41.1",
			Cmd:          []string{"dex", "serve", "/etc/dex/opengent.yaml"},
			ExposedPorts: []string{"5556/tcp"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(cfg), ContainerFilePath: "/etc/dex/opengent.yaml", FileMode: 0o644}},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.PortBindings = network.PortMap{
					network.MustParsePort("5556/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: port}},
				}
			},
			WaitingFor: wait.ForHTTP("/dex/.well-known/openid-configuration").WithPort("5556/tcp").WithStartupTimeout(90 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start dex: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	return issuer
}

type browser struct {
	t       *testing.T
	c       *client
	mailbox *mailpit
}

func (b *browser) get(pathAndQuery string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(http.MethodGet, pathAndQuery, nil)
	rec := httptest.NewRecorder()
	b.c.h.ServeHTTP(rec, req)
	return rec
}

func (b *browser) followIDP(start string) *url.URL {
	b.t.Helper()
	var back *url.URL
	hc := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		if req.URL.Host == "opengent.test" {
			back = req.URL
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := hc.Get(start) //nolint:noctx // 测试
	if err != nil {
		b.t.Fatalf("follow idp: %v", err)
	}
	_ = resp.Body.Close()
	if back == nil {
		b.t.Fatalf("idp did not redirect back (status %d at %s)", resp.StatusCode, resp.Request.URL)
	}
	return back
}

func (b *browser) login(slug, returnTo string) *httptest.ResponseRecorder {
	b.t.Helper()
	auth := b.get("/api/v1/auth/oidc/" + slug + "/authorize?return_to=" + url.QueryEscape(returnTo))
	if auth.Code != http.StatusFound {
		b.t.Fatalf("authorize: %d %s", auth.Code, auth.Body.String())
	}
	loc := auth.Header().Get("Location")
	if strings.HasPrefix(loc, ssoPublicURL) {
		b.t.Fatalf("authorize redirected to an error page: %s", loc)
	}
	if u, _ := url.Parse(loc); u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("nonce") == "" {
		b.t.Fatalf("authorize URL must use PKCE S256 and a nonce: %s", loc)
	}
	back := b.followIDP(loc)
	return b.get(back.RequestURI())
}

func (b *browser) verifyFirstLogin(slug, returnTo, email string, previous ...string) (response, string) {
	b.t.Helper()
	tenantID := mustTenantIDBySlug(b.t, slug)
	failuresBefore := auditCount(b.t, "oidcLogin", tenantID, "failure")
	callback := b.login(slug, returnTo)
	if callback.Code != http.StatusFound || callback.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=verification_required" {
		b.t.Fatalf("first callback: %d %v", callback.Code, callback.Header())
	}
	if cookies := (&http.Response{Header: callback.Header()}).Cookies(); len(cookies) != 0 {
		b.t.Fatalf("unverified callback must not set a cookie: %v", cookies)
	}
	if got := auditCount(b.t, "oidcLogin", tenantID, "failure"); got != failuresBefore {
		b.t.Fatalf("verification-required callback recorded a failed login audit: before=%d after=%d", failuresBefore, got)
	}
	token := b.mailbox.ssoToken(b.t, email, previous...)
	info := b.c.do(http.MethodPost, "/auth/oidc:verification-info", map[string]any{"token": token})
	expect(b.t, info, http.StatusOK, "")
	if info.str("tenant_name") != slug {
		b.t.Fatalf("verification tenant = %q, want %q", info.str("tenant_name"), slug)
	}
	verified := b.c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token})
	expect(b.t, verified, http.StatusOK, "")
	if verified.str("return_to") != returnTo {
		b.t.Fatalf("verification return_to = %q, want %q", verified.str("return_to"), returnTo)
	}
	if verified.str("access_token") == "" || verified.refreshCookie() == "" || verified.body["refresh_token"] != nil {
		b.t.Fatalf("verification must start a cookie session: %v, headers %v", verified.body, verified.header)
	}
	expect(b.t, b.c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token}), http.StatusUnauthorized, "UNAUTHENTICATED")
	consumedInfo := b.c.do(http.MethodPost, "/auth/oidc:verification-info", map[string]any{"token": token})
	expect(b.t, consumedInfo, http.StatusUnauthorized, "UNAUTHENTICATED")
	if consumedInfo.body["tenant_name"] != nil {
		b.t.Fatalf("invalid verification leaked tenant: %v", consumedInfo.body)
	}
	return verified, token
}

func ssoClient(t *testing.T) (*client, *mailpit) {
	mp := startMailpit(t)
	return newSSOClient(t, config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}), mp
}

func newSSOClient(t *testing.T, mail config.Mail) *client {
	t.Helper()
	return newClient(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeDevelopment
		cfg.HTTP.PublicURL = ssoPublicURL
		cfg.Mail = mail
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
}

func putSSO(t *testing.T, c *client, token, slug, issuer string, mappings []map[string]any, defaultRole string) response {
	t.Helper()
	return c.do(http.MethodPut, "/tenants/"+slug+"/sso", map[string]any{
		"issuer": issuer, "client_id": "opengent", "client_secret": dexFixtureValue,
		"role_mappings": mappings, "default_role": defaultRole, "enabled": true,
	}, bearer(token))
}

func TestSSOConfiguration(t *testing.T) {
	c, _ := ssoClient(t)
	w := setupWorld(t, c)
	path := "/tenants/" + w.slugA + "/sso"
	expect(t, c.do(http.MethodGet, path, nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")

	body := map[string]any{"issuer": "https://login.acme.example", "client_id": "opengent", "role_mappings": []any{}, "enabled": true}
	expect(t, c.do(http.MethodPut, path, body, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	body["client_secret"] = "super-secret-1234"
	expect(t, c.do(http.MethodPut, path, body, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, path, body, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	bad := map[string]any{"issuer": "http://login.acme.example", "client_id": "x", "client_secret": "y", "role_mappings": []any{}, "enabled": true}
	expect(t, c.do(http.MethodPut, path, bad, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := c.do(http.MethodPut, path, body, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("client_secret_last4") != "1234" || r.body["client_secret"] != nil || r.str("callback_url") != ssoPublicURL+"/api/v1/auth/oidc/"+w.slugA+"/callback" {
		t.Fatalf("sso config: %v", r.body)
	}
	delete(body, "client_secret")
	body["client_id"] = "opengent-2"
	if r = c.do(http.MethodPut, path, body, bearer(w.adminA)); r.str("client_secret_last4") != "1234" || r.str("client_id") != "opengent-2" {
		t.Fatalf("update without secret: %v", r.body)
	}
	swapIssuer := map[string]any{"issuer": "https://evil-idp.example", "client_id": "opengent-2", "role_mappings": []any{}, "enabled": true}
	expect(t, c.do(http.MethodPut, path, swapIssuer, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	var raw []byte
	tx, _ := db.DB().Begin()
	_, _ = tx.Exec(`SELECT set_config('app.platform_scope', 'on', true)`)
	_ = tx.QueryRow(`SELECT client_secret_enc FROM tenant_sso_providers WHERE tenant_id = $1`, w.tenantA).Scan(&raw)
	_ = tx.Rollback()
	if len(raw) == 0 || strings.Contains(string(raw), "super-secret-1234") {
		t.Fatalf("client secret must be stored encrypted, got %d bytes", len(raw))
	}
	if n := auditCount(t, "putTenantSSO", w.tenantA, "success"); n != 2 {
		t.Fatalf("putTenantSSO audits: %d", n)
	}
	test := c.do(http.MethodPost, path+":test", nil, bearer(w.adminA))
	expect(t, test, http.StatusOK, "")
	if test.body["ok"] != false || test.str("error") == "" {
		t.Fatalf("test of unreachable issuer: %v", test.body)
	}
}

func TestSSOLoginEndToEnd(t *testing.T) {
	c, mp := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA, w.slugB)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "member"}}, ""), http.StatusOK, "")
	if r := c.do(http.MethodPost, "/tenants/"+w.slugA+"/sso:test", nil, bearer(w.adminA)); r.body["ok"] != true {
		t.Fatalf("sso test against dex: %v", r.body)
	}
	b := &browser{t: t, c: c, mailbox: mp}

	verified, tenantAToken := b.verifyFirstLogin(w.slugA, "/admin/t/"+w.slugA+"/projects", dexEmail)
	me := c.do(http.MethodGet, "/me", nil, bearer(verified.str("access_token")))
	if me.body["user"].(map[string]any)["email"] != dexEmail {
		t.Fatalf("me: %v", me.body)
	}
	userID := me.body["user"].(map[string]any)["id"].(string)
	if n := auditCount(t, "verifyOIDCEmail", userID, "success"); n != 1 {
		t.Fatalf("successful verification audits = %d, want 1", n)
	}
	if n := auditCount(t, "oidcLogin", userID, "success"); n != 1 {
		t.Fatalf("successful first-login audits = %d, want 1", n)
	}
	roles := map[string]string{}
	for _, it := range me.body["tenants"].([]any) {
		m := it.(map[string]any)
		roles[m["slug"].(string)] = m["role"].(string)
	}
	if roles[w.slugA] != "member" {
		t.Fatalf("mapped role: %v", roles)
	}
	expect(t, c.login(dexEmail, "anything-at-all"), http.StatusUnauthorized, "INVALID_CREDENTIALS")

	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "tenant_admin"}}, ""), http.StatusOK, "")
	returnTo := "/admin/t/" + w.slugA + "/projects?view=mine"
	againCallback := b.login(w.slugA, returnTo)
	if againCallback.Header().Get("Location") != ssoPublicURL+returnTo {
		t.Fatalf("bound identity return_to: %v", againCallback.Header())
	}
	again := (&http.Response{Header: againCallback.Header()}).Cookies()
	if len(again) != 1 {
		t.Fatal("second sso login must set the refresh cookie")
	}
	me = c.do(http.MethodGet, "/me", nil, bearer(c.do(http.MethodPost, "/auth/refresh", nil, cookie(again[0].Value)).str("access_token")))
	for _, it := range me.body["tenants"].([]any) {
		if m := it.(map[string]any); m["slug"] == w.slugA && m["role"] != "tenant_admin" {
			t.Fatalf("role was not synced: %v", m)
		}
	}

	expect(t, putSSO(t, c, w.adminA, w.slugB, issuer, nil, ""), http.StatusNotFound, "NOT_FOUND")
	superCfg := putSSO(t, c, w.super, w.slugB, issuer, nil, "member")
	expect(t, superCfg, http.StatusOK, "")
	execPlatform(t, `UPDATE users SET is_super_admin = true, updated_at = now() WHERE lower(email) = lower($1)`, dexEmail)
	restoreSuper := true
	t.Cleanup(func() {
		if restoreSuper {
			execPlatform(t, `UPDATE users SET is_super_admin = false, updated_at = now() WHERE lower(email) = lower($1)`, dexEmail)
		}
	})
	blocked := b.login(w.slugB, "/admin")
	if blocked.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=account_disabled" || len((&http.Response{Header: blocked.Header()}).Cookies()) != 0 {
		t.Fatalf("super admin binding must be rejected: %v", blocked.Header())
	}
	execPlatform(t, `UPDATE users SET is_super_admin = false, updated_at = now() WHERE lower(email) = lower($1)`, dexEmail)
	restoreSuper = false
	_, _ = b.verifyFirstLogin(w.slugB, "/admin/t/"+w.slugB, dexEmail, tenantAToken)

	expect(t, putSSO(t, c, w.super, w.slugB, issuer, []map[string]any{{"group": "editors", "role": "member"}}, ""), http.StatusOK, "")
	denied := b.login(w.slugB, "/admin")
	if denied.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=no_role" {
		t.Fatalf("no matching role: %v", denied.Header())
	}
	if n := auditCount(t, "oidcLogin", w.tenantB, "failure"); n != 2 {
		t.Fatalf("failed sso audits: %d", n)
	}
}

func TestSSOLoginFailures(t *testing.T) {
	c, mp := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	b := &browser{t: t, c: c, mailbox: mp}

	for _, slug := range []string{w.slugB, "no-such-tenant"} {
		r := b.get("/api/v1/auth/oidc/" + slug + "/authorize")
		if r.Code != http.StatusFound || r.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=not_configured" {
			t.Fatalf("%s: %d %v", slug, r.Code, r.Header())
		}
	}
	b.verifyFirstLogin(w.slugA, "/admin", dexEmail)

	auth := b.get("/api/v1/auth/oidc/" + w.slugA + "/authorize?return_to=" + url.QueryEscape("//evil.example/x"))
	back := b.followIDP(auth.Header().Get("Location"))
	cb := b.get(back.RequestURI())
	if cb.Header().Get("Location") != ssoPublicURL+"/" {
		t.Fatalf("external return_to must be dropped: %v", cb.Header())
	}

	replay := b.get(back.RequestURI())
	if replay.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=invalid_state" {
		t.Fatalf("replayed callback: %v", replay.Header())
	}
	forged := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?code=x&state=forged")
	if forged.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=invalid_state" {
		t.Fatalf("forged state: %v", forged.Header())
	}
	idpErr := b.get("/api/v1/auth/oidc/" + w.slugA + "/callback?error=access_denied")
	if idpErr.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=idp_denied" {
		t.Fatalf("idp error: %v", idpErr.Header())
	}

	uid := mustUserIDByEmail(t, dexEmail)
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/members/"+uid, nil, bearer(w.adminA)), http.StatusNoContent, "")
	if r := b.login(w.slugA, "/admin"); r.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=membership_disabled" {
		t.Fatalf("disabled membership: %v", r.Header())
	}
}

func TestSSOFirstLoginWithoutMailExplainsAndStoresNothing(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	b := &browser{t: t, c: c}

	failuresBefore := auditCount(t, "oidcLogin", w.tenantA, "failure")
	r := b.login(w.slugA, "/admin")
	if r.Code != http.StatusFound || r.Header().Get("Location") != ssoPublicURL+"/admin/login?sso_error=verification_unavailable" {
		t.Fatalf("first login without mail: %d %v", r.Code, r.Header())
	}
	if cookies := (&http.Response{Header: r.Header()}).Cookies(); len(cookies) != 0 {
		t.Fatalf("first login without mail must not set a cookie: %v", cookies)
	}
	if got := auditCount(t, "oidcLogin", w.tenantA, "failure"); got != failuresBefore+1 {
		t.Fatalf("failed first login audits = %d, want %d", got, failuresBefore+1)
	}
	var pending int
	tx, err := db.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tx.Exec(`SELECT set_config('app.platform_scope', 'on', true)`)
	err = tx.QueryRow(`SELECT count(*) FROM oidc_email_verifications WHERE tenant_id = $1`, w.tenantA).Scan(&pending)
	_ = tx.Rollback()
	if err != nil || pending != 0 {
		t.Fatalf("undeliverable verifications stored = %d (err %v), want 0", pending, err)
	}
}

func TestSSOVerificationDoesNotCrossEmail(t *testing.T) {
	c, _ := ssoClient(t)
	w := setupWorld(t, c)
	issuer := "https://login." + w.slugA + ".example.com"
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")

	attackerEmail := "sso-attacker-" + w.slugA + "@example.com"
	victimEmail := "sso-victim-" + w.slugA + "@example.com"
	attackerID := createUser(t, attackerEmail, "attacker-password-1")
	victimID := createUser(t, victimEmail, "victim-password-1")
	subject := "shared-subject-sequential"
	attackerToken := "ogv_attacker_sequential_" + w.slugA
	victimToken := "ogv_victim_sequential_" + w.slugA
	seedOIDCVerification(t, w.tenantA, issuer, subject, attackerEmail, attackerToken)
	seedOIDCVerification(t, w.tenantA, issuer, subject, victimEmail, victimToken)

	victim := c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": victimToken})
	expect(t, victim, http.StatusOK, "")
	if got := mustUserID(t, c, victim.str("access_token")); got != victimID {
		t.Fatalf("victim verification signed in %s, want %s", got, victimID)
	}
	expect(t, c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": attackerToken}), http.StatusUnauthorized, "UNAUTHENTICATED")

	legacyToken := "ogv_attacker_legacy_" + w.slugA
	seedOIDCVerification(t, w.tenantA, issuer, subject, attackerEmail, legacyToken)
	legacy := c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": legacyToken})
	expect(t, legacy, http.StatusUnauthorized, "UNAUTHENTICATED")
	if legacy.refreshCookie() != "" {
		t.Fatal("mismatched mailbox proof must not start a session")
	}
	if n := auditCount(t, "verifyOIDCEmail", w.tenantA, "failure"); n != 1 {
		t.Fatalf("verification failure audits = %d, want 1", n)
	}

	concurrentSubject := "shared-subject-concurrent"
	attackerConcurrent := "ogv_attacker_concurrent_" + w.slugA
	victimConcurrent := "ogv_victim_concurrent_" + w.slugA
	seedOIDCVerification(t, w.tenantA, issuer, concurrentSubject, attackerEmail, attackerConcurrent)
	seedOIDCVerification(t, w.tenantA, issuer, concurrentSubject, victimEmail, victimConcurrent)

	ctx := context.Background()
	lockTx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()
	if _, err = lockTx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err = lockTx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		'opengent.oidc_subject:' || $1::text || ':' || $2::text || ':' || $3::text, 0))`,
		w.tenantA, issuer, concurrentSubject); err != nil {
		t.Fatal(err)
	}
	var lockClassID, lockObjectID int64
	if err = lockTx.QueryRowContext(ctx, `SELECT classid, objid FROM pg_locks
		WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted`).Scan(&lockClassID, &lockObjectID); err != nil {
		t.Fatal(err)
	}

	type verificationResult struct {
		email string
		resp  response
	}
	results := make(chan verificationResult, 2)
	start := make(chan struct{})
	for email, token := range map[string]string{attackerEmail: attackerConcurrent, victimEmail: victimConcurrent} {
		go func() {
			<-start
			results <- verificationResult{email: email, resp: c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token})}
		}()
	}
	close(start)
	waitForAdvisoryWaiters(ctx, t, lockClassID, lockObjectID, 2)
	if err = lockTx.Commit(); err != nil {
		t.Fatal(err)
	}

	succeeded := 0
	for range 2 {
		result := <-results
		switch result.resp.status {
		case http.StatusOK:
			succeeded++
			wantID := attackerID
			if result.email == victimEmail {
				wantID = victimID
			}
			if got := mustUserID(t, c, result.resp.str("access_token")); got != wantID {
				t.Fatalf("%s proof signed in %s, want %s", result.email, got, wantID)
			}
		case http.StatusUnauthorized:
			if result.resp.code() != "UNAUTHENTICATED" {
				t.Fatalf("losing verification: %+v", result.resp)
			}
		default:
			t.Fatalf("concurrent verification status = %d, body %v", result.resp.status, result.resp.body)
		}
	}
	if succeeded != 1 {
		t.Fatalf("concurrent verification successes = %d, want 1", succeeded)
	}
}

func TestSSOVerificationTransientSessionFailureKeepsTokenRetryable(t *testing.T) {
	c, _ := ssoClient(t)
	w := setupWorld(t, c)
	issuer := "https://login." + w.slugA + ".example.com"
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")

	email := "sso-retry-" + w.slugA + "@example.com"
	userID := createUser(t, email, "sso-retry-password-1")
	token := "ogv_transient_retry_" + w.slugA
	subject := "transient-session-subject"
	returnTo := "/admin/t/" + w.slugA + "/projects?view=mine"
	seedOIDCVerification(t, w.tenantA, issuer, subject, email, token, returnTo)

	ctx := context.Background()
	lockTx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()
	if _, err = lockTx.ExecContext(ctx, `LOCK TABLE auth_sessions IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var blockerPID int
	if err = lockTx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}

	requestCtx, cancel := context.WithCancel(ctx)
	result := make(chan response, 1)
	go func() {
		result <- c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token}, func(r *http.Request) {
			*r = *r.WithContext(requestCtx)
		})
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var blocked bool
		if err = db.DB().QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
		)`, blockerPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("verification did not reach the session write")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	failed := <-result
	if failed.status == http.StatusUnauthorized {
		t.Fatalf("transient session failure became a permanent 401: %v", failed.body)
	}
	if failed.status < 500 {
		t.Fatalf("transient session failure status = %d, want 5xx", failed.status)
	}
	if err = lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}

	err = db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.GetOIDCVerification(ctx, auth.HashToken(token)); err != nil {
			return fmt.Errorf("verification token was consumed: %w", err)
		}
		if _, err := q.GetOIDCIdentity(ctx, sqlc.GetOIDCIdentityParams{
			TenantID: w.tenantA, Issuer: issuer, Subject: subject,
		}); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("identity survived rollback: %w", err)
		}
		if _, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: w.tenantA, UserID: userID}); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("membership survived rollback: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var sessions int
	if err = db.DB().QueryRowContext(ctx, `SELECT count(*) FROM auth_sessions WHERE user_id = $1`, userID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("sessions after rollback = %d, want 0", sessions)
	}

	retry := c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token})
	expect(t, retry, http.StatusOK, "")
	if retry.str("return_to") != returnTo {
		t.Fatalf("retry return_to = %q, want %q", retry.str("return_to"), returnTo)
	}
}

func seedOIDCVerification(t *testing.T, tenantID, issuer, subject, email, token string, returnTo ...string) {
	t.Helper()
	returnPath := "/"
	if len(returnTo) > 0 {
		returnPath = returnTo[0]
	}
	ctx := context.Background()
	err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		prov, err := q.GetTenantSSOProvider(ctx, tenantID)
		if err != nil {
			return err
		}
		return q.CreateOIDCVerification(ctx, sqlc.CreateOIDCVerificationParams{
			IdentityRevision: prov.IdentityRevision,
			TokenHash:        auth.HashToken(token), TenantID: tenantID, Issuer: issuer, Subject: subject,
			Email: email, Name: email, Groups: []byte("[]"), ReturnTo: returnPath, FlowVersion: 1,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustTenantIDBySlug(t *testing.T, slug string) string {
	t.Helper()
	var tenantID string
	ctx := context.Background()
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		tenant, err := q.GetTenantBySlug(ctx, slug)
		if err == nil {
			tenantID = tenant.ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return tenantID
}

func waitForAdvisoryWaiters(ctx context.Context, t *testing.T, classID, objectID int64, want int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting int
		if err := db.DB().QueryRowContext(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted AND classid = $1 AND objid = $2`, classID, objectID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d advisory lock waiters, got %d", want, waiting)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSSORoleSyncDoesNotResurrectDisabledMembership(t *testing.T) {
	c, mp := ssoClient(t)
	w := setupWorld(t, c)
	issuer := startDex(t, w.slugA)
	b := &browser{t: t, c: c, mailbox: mp}

	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "tenant_admin"}}, ""), http.StatusOK, "")
	b.verifyFirstLogin(w.slugA, "/admin", dexEmail)
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, []map[string]any{{"group": "authors", "role": "member"}}, ""), http.StatusOK, "")
	uid := mustUserIDByEmail(t, dexEmail)
	ctx := context.Background()
	var role, membershipStatus string
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: w.tenantA, UserID: uid})
		if err != nil {
			return err
		}
		role, membershipStatus = m.Role, m.Status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if role != "tenant_admin" || membershipStatus != "active" {
		t.Fatalf("unexpected initial membership: role=%s status=%s", role, membershipStatus)
	}

	lockTx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()
	if _, err := lockTx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('opengent.tenant_admins:' || $1::text))`, w.tenantA); err != nil {
		t.Fatal(err)
	}
	var lockClassID, lockObjectID int64
	if err := lockTx.QueryRowContext(ctx, `
		SELECT classid, objid FROM pg_locks
		WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted`).Scan(&lockClassID, &lockObjectID); err != nil {
		t.Fatal(err)
	}
	waitForLockWaiters := func(want int) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var waiting int
			if err := db.DB().QueryRowContext(ctx, `
				SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted AND classid = $1 AND objid = $2`, lockClassID, lockObjectID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting >= want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %d waiters on tenant admin lock, got %d", want, waiting)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	disableDone := make(chan error, 1)
	go func() {
		tx, err := db.DB().BeginTx(ctx, nil)
		if err != nil {
			disableDone <- err
			return
		}
		defer func() { _ = tx.Rollback() }()
		if _, err = tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
			disableDone <- err
			return
		}
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('opengent.tenant_admins:' || $1::text))`, w.tenantA); err != nil {
			disableDone <- err
			return
		}
		if _, err = tx.ExecContext(ctx, `UPDATE memberships SET status = 'disabled', updated_at = now() WHERE tenant_id = $1 AND user_id = $2`, w.tenantA, uid); err != nil {
			disableDone <- err
			return
		}
		disableDone <- tx.Commit()
	}()
	waitForLockWaiters(1)

	loginDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { loginDone <- b.login(w.slugA, "/admin") }()
	waitForLockWaiters(2)
	if err := lockTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-disableDone; err != nil {
		t.Fatal(err)
	}
	cb := <-loginDone
	if got := cb.Header().Get("Location"); got != ssoPublicURL+"/admin/login?sso_error=membership_disabled" {
		t.Fatalf("SSO must observe the concurrently disabled membership, got %q", got)
	}

	var status string
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: w.tenantA, UserID: uid})
		if err != nil {
			return err
		}
		status = m.Status
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status != "disabled" {
		t.Fatalf("membership was resurrected: %s", status)
	}
}

func mustUserIDByEmail(t *testing.T, email string) string {
	t.Helper()
	var id string
	if err := db.DB().QueryRow(`SELECT id FROM users WHERE lower(email) = lower($1)`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func requestBehindLock(t *testing.T, stmt string, args []any, request func() response) response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := db.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM set_config('app.platform_scope', 'on', true)`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, stmt, args...); err != nil {
		t.Fatal(err)
	}
	done := make(chan response, 1)
	go func() { done <- request() }()
	for {
		select {
		case result := <-done:
			t.Fatalf("request returned HTTP %d before writer committed", result.status)
		case <-time.After(10 * time.Millisecond):
		}
		var blocked bool
		if err := db.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		return r
	case <-ctx.Done():
		t.Fatal("request remained blocked after writer committed")
	}
	return response{}
}

func ssoCompletionRequest(t *testing.T, c *client, w world, issuer, uid, subject, kind, email string) func() response {
	t.Helper()
	code := w.slugA + "." + subject + "-completion"
	binding := "binding-" + subject
	_, dom, _ := strings.Cut(email, "@")
	execPlatform(t, `INSERT INTO oidc_login_states (tenant_id,state_hash,code_verifier,nonce,return_to,expires_at,
		flow_version,status,browser_binding_hash,completion_code_hash,completion_user_id,completion_kind,
		completion_issuer,completion_subject,completion_groups,completion_email,completion_domain,identity_revision)
		VALUES ($1,$2,'verifier','nonce','/',now()+interval '2 minutes',2,'pending_completion',$3,$4,NULLIF($5,''),$6,$7,$8,'[]',$9,$10,(SELECT identity_revision FROM tenant_sso_providers WHERE tenant_id=$1))`,
		w.tenantA, auth.HashToken("state-"+code), auth.HashToken(binding), auth.HashToken(code), uid, kind, issuer, subject, email, dom)
	return func() response {
		return c.do(http.MethodPost, "/auth/oidc:complete", map[string]any{"code": code}, func(req *http.Request) {
			req.AddCookie(&http.Cookie{Name: "__Host-og_sso", Value: binding, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		})
	}
}

func expectRejectedSSO(t *testing.T, r response) {
	t.Helper()
	if r.status != http.StatusUnauthorized || r.code() != "UNAUTHENTICATED" || r.refreshCookie() != "" || r.str("access_token") != "" {
		t.Fatalf("expected rejected login without session, got HTTP %d", r.status)
	}
}

func TestSSOProviderRevision(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	issuer := "https://login." + w.slugA + ".example.com"
	email := "member-" + w.slugA + "@example.com"
	configure := func(claim, role string) {
		t.Helper()
		r := c.do(http.MethodPut, "/tenants/"+w.slugA+"/sso", map[string]any{
			"issuer": issuer, "client_id": "opengent", "client_secret": dexFixtureValue,
			"groups_claim": claim, "role_mappings": []map[string]string{{"group": "admins", "role": role}},
			"default_role": "member", "enabled": true,
		}, bearer(w.adminA))
		expect(t, r, http.StatusOK, "")
	}
	configure("groups", "member")
	execPlatform(t, `INSERT INTO oidc_identities (tenant_id,issuer,subject,user_id) VALUES ($1,$2,'bound',$3)`, w.tenantA, issuer, uid)
	complete := ssoCompletionRequest(t, c, w, issuer, uid, "bound", "bound", email)
	execPlatform(t, `UPDATE oidc_login_states SET completion_groups='["admins"]' WHERE tenant_id=$1`, w.tenantA)
	configure("managed_groups", "tenant_admin")
	expectRejectedSSO(t, complete())
	if auditCount(t, "oidcLogin", uid, "success") != 0 || c.do(http.MethodGet, "/quotas", nil, bearer(w.memberA), tenantHeader(w.slugA)).status != http.StatusForbidden {
		t.Fatal("stale claims changed privileges or issued a session")
	}
	legacy := ssoCompletionRequest(t, c, w, issuer, uid, "bound", "bound", email)
	execPlatform(t, `UPDATE oidc_login_states SET identity_revision='' WHERE tenant_id=$1`, w.tenantA)
	expectRejectedSSO(t, legacy())
	current := ssoCompletionRequest(t, c, w, issuer, uid, "bound", "bound", email)
	configure("managed_groups", "member")
	if r := current(); r.status != http.StatusOK || r.refreshCookie() == "" {
		t.Fatalf("current identity rejected after role-only edit, HTTP %d", r.status)
	}
}

func TestSSOConcurrentRevocation(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	for _, tc := range []struct{ name, stmt string }{
		{"tenant", `UPDATE tenants SET status='suspended' WHERE id=$1`},
		{"provider", `UPDATE tenant_sso_providers SET enabled=false WHERE tenant_id=$1`},
		{"client", `UPDATE tenant_sso_providers SET client_id='next' WHERE tenant_id=$1`},
		{"groups", `UPDATE tenant_sso_providers SET groups_claim='new_groups', default_role='tenant_admin' WHERE tenant_id=$1`},
		{"org", `UPDATE tenant_sso_providers SET org_id='next' WHERE tenant_id=$1`},
		{"agent", `UPDATE tenant_sso_providers SET agent_id='next' WHERE tenant_id=$1`},
		{"identity", `DELETE FROM oidc_identities WHERE tenant_id=$1`},
		{"member", `UPDATE memberships SET status='disabled' WHERE tenant_id=$1 AND role='member'`},
		{"user", `UPDATE users SET status='disabled' WHERE id IN (SELECT user_id FROM memberships WHERE tenant_id=$1 AND role='member')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupWorld(t, c)
			uid := mustUserID(t, c, w.memberA)
			issuer := "https://login." + w.slugA + ".example.com"
			expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
			execPlatform(t, `INSERT INTO oidc_identities (tenant_id,issuer,subject,user_id) VALUES ($1,$2,'bound',$3)`, w.tenantA, issuer, uid)
			complete := ssoCompletionRequest(t, c, w, issuer, uid, "bound", "bound", "member-"+w.slugA+"@example.com")
			before := auditCount(t, "oidcLogin", w.tenantA, "failure")
			r := requestBehindLock(t, tc.stmt, []any{w.tenantA}, complete)
			expectRejectedSSO(t, r)
			if auditCount(t, "oidcLogin", uid, "success") != 0 || auditCount(t, "oidcLogin", w.tenantA, "failure") != before+1 {
				t.Fatal("revoked login issued a session or missed the scoped failure audit")
			}
		})
	}
}

func TestSSOVerificationDisabledMemberDoesNotBind(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	issuer := "https://login." + w.slugA + ".example.com"
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	token := "ogv_disabled_" + w.slugA
	seedOIDCVerification(t, w.tenantA, issuer, "disabled", "member-"+w.slugA+"@example.com", token)
	execPlatform(t, `UPDATE memberships SET status='disabled' WHERE tenant_id=$1 AND user_id=$2`, w.tenantA, uid)
	r := c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token})
	expect(t, r, http.StatusUnauthorized, "UNAUTHENTICATED")
	err := db.WithPlatformScope(t.Context(), func(q *sqlc.Queries) error {
		_, err := q.GetOIDCIdentity(t.Context(), sqlc.GetOIDCIdentityParams{TenantID: w.tenantA, Issuer: issuer, Subject: "disabled"})
		return err
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("identity persisted after disabled verification: %v", err)
	}
}

func TestSSOCompletionReplayAndAutoJoin(t *testing.T) {
	c, dns := tenantDomainClient(t, config.Mail{})
	w := setupWorld(t, c)
	issuer := "https://login." + w.slugA + ".example.com"
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	name := w.slugA + ".example.com"
	d := createDomain(t, c, w.adminA, w.tenantA, name)
	dns.set(d)
	path := "/tenant-domains/" + d.str("id")
	opts := []opt{bearer(w.adminA), tenantHeader(w.tenantA)}
	expect(t, c.do(http.MethodPost, path+":verify", nil, opts...), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, opts...), http.StatusOK, "")
	email := "new@" + name
	stale := ssoCompletionRequest(t, c, w, issuer, "", "stale", "auto_join", email)
	execPlatform(t, `UPDATE tenant_sso_providers SET groups_claim='new_groups' WHERE tenant_id=$1`, w.tenantA)
	execPlatform(t, `UPDATE tenant_sso_providers SET groups_claim='groups' WHERE tenant_id=$1`, w.tenantA)
	expectRejectedSSO(t, stale())
	cancelled := ssoCompletionRequest(t, c, w, issuer, "", "cancelled", "auto_join", email)
	r := requestBehindLock(t, `UPDATE tenant_domains SET auto_join=false WHERE tenant_id=$1`, []any{w.tenantA}, cancelled)
	expect(t, r, http.StatusUnauthorized, "UNAUTHENTICATED")
	if auditCount(t, "autoJoinTenantDomain", d.str("id"), "success") != 0 {
		t.Fatal("joined after domain revocation")
	}
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, opts...), http.StatusOK, "")
	complete := ssoCompletionRequest(t, c, w, issuer, "", "fresh", "auto_join", email)
	anonymous := auditCount(t, "oidcLogin", "", "failure")
	scoped := auditCount(t, "oidcLogin", w.tenantA, "failure")
	results := make(chan response, 2)
	for range 2 {
		go func() { results <- complete() }()
	}
	var accepted, denied int
	for range 2 {
		r := <-results
		switch r.status {
		case http.StatusOK:
			accepted++
		case http.StatusUnauthorized:
			denied++
		default:
			t.Fatalf("unexpected concurrent completion status %d", r.status)
		}
	}
	if accepted != 1 || denied != 1 || auditCount(t, "autoJoinTenantDomain", d.str("id"), "success") != 1 {
		t.Fatal("completion must admit exactly one auto-join")
	}
	uid := mustUserIDByEmail(t, email)
	if auditCount(t, "oidcLogin", uid, "success") != 1 {
		t.Fatal("completion must create exactly one login")
	}
	for _, slug := range []string{w.slugA, w.slugB} {
		r := c.do(http.MethodPost, "/auth/oidc:complete", map[string]any{"code": slug + ".unknown-completion"})
		expect(t, r, http.StatusUnauthorized, "UNAUTHENTICATED")
	}
	if auditCount(t, "oidcLogin", "", "failure") != anonymous || auditCount(t, "oidcLogin", w.tenantA, "failure") != scoped || auditCount(t, "oidcLogin", w.tenantB, "failure") != 0 {
		t.Fatal("consumed and forged codes must not inject audit rows into any scope")
	}
	other := ssoCompletionRequest(t, c, w, issuer, "", "other", "auto_join", email)
	expect(t, other(), http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestSSOExistingSessionAndStreamFollowRole(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	idp := startDomainIDP(t)
	idp.claims("member-"+w.slugA+"@example.com", "bound")
	execPlatform(t, `INSERT INTO oidc_identities(tenant_id,issuer,subject,user_id) VALUES ($1,$2,'bound',$3)`, w.tenantA, idp.server.URL, uid)
	b := browser{t: t, c: c}
	change := func(role string, status int) {
		t.Helper()
		expect(t, putSSO(t, c, w.adminA, w.slugA, idp.server.URL, nil, role), http.StatusOK, "")
		if r := b.login(w.slugA, "/admin"); r.Header().Get("Location") != ssoPublicURL+"/admin" {
			t.Fatal("bound login failed")
		}
		if got := c.do(http.MethodGet, "/quotas", nil, bearer(w.memberA), tenantHeader(w.slugA)).status; got != status {
			t.Fatalf("original session got %d, want %d", got, status)
		}
	}
	change("tenant_admin", http.StatusOK)
	srv := httptest.NewServer(c.h)
	t.Cleanup(srv.Close)
	stream, status := openStream(t, srv, w.memberA, w.slugA, "?scope=tenant", "")
	if status != http.StatusOK {
		t.Fatalf("stream status %d", status)
	}
	change("member", http.StatusForbidden)
	nextEvent(t, stream, 20*time.Second, func(e sseEvent) bool { return e.typ == "resync" })
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/members/"+uid, nil, bearer(w.adminA)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/quotas", nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusNotFound, "NOT_FOUND")
	select {
	case _, ok := <-stream:
		if ok {
			t.Fatal("disabled membership continued receiving events")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("stream stayed open after membership removal")
	}
}

func TestSSOV1RechecksBindingAndLocksMembership(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	w := setupWorld(t, c)
	uid := mustUserID(t, c, w.memberA)
	idp := startDomainIDP(t)
	idp.claims("member-"+w.slugA+"@example.com", "bound")
	expect(t, putSSO(t, c, w.adminA, w.slugA, idp.server.URL, nil, "member"), http.StatusOK, "")
	execPlatform(t, `INSERT INTO oidc_identities(tenant_id,issuer,subject,user_id) VALUES ($1,$2,'bound',$3)`, w.tenantA, idp.server.URL, uid)
	b := browser{t: t, c: c}
	callback := func() func() response {
		auth := b.get("/api/v1/auth/oidc/" + w.slugA + "/authorize?return_to=/admin")
		back := b.followIDP(auth.Header().Get("Location"))
		return func() response {
			r := b.get(back.RequestURI())
			return response{status: r.Code, header: r.Header()}
		}
	}
	late := callback()
	execPlatform(t, `UPDATE tenant_sso_providers SET groups_claim='other' WHERE tenant_id=$1`, w.tenantA)
	execPlatform(t, `UPDATE tenant_sso_providers SET groups_claim='groups' WHERE tenant_id=$1`, w.tenantA)
	if r := late(); r.header.Get("Location") != ssoPublicURL+"/admin/login?sso_error=invalid_state" || r.refreshCookie() != "" {
		t.Fatal("late callback accepted after identity configuration changed twice")
	}
	r := requestBehindLock(t, `SELECT user_id FROM memberships WHERE tenant_id=$1 AND user_id=$2 FOR SHARE`, []any{w.tenantA, uid}, callback())
	if r.header.Get("Location") != ssoPublicURL+"/admin" || r.refreshCookie() == "" {
		t.Fatal("valid bound login failed")
	}
	r = requestBehindLock(t, `DELETE FROM oidc_identities WHERE tenant_id=$1 AND user_id=$2`, []any{w.tenantA, uid}, callback())
	if r.header.Get("Location") != ssoPublicURL+"/admin/login?sso_error=invalid_state" || r.refreshCookie() != "" || auditCount(t, "oidcLogin", uid, "success") != 1 {
		t.Fatal("removed identity must fail as invalid state without issuing a session")
	}
}

func TestSSOVerificationConcurrentRevocation(t *testing.T) {
	c := newSSOClient(t, config.Mail{})
	for _, tc := range []struct{ name, stmt string }{
		{"tenant", `UPDATE tenants SET status='suspended' WHERE id=$1`},
		{"issuer", `UPDATE tenant_sso_providers SET issuer='https://replacement.example.com' WHERE tenant_id=$1`},
		{"client", `UPDATE tenant_sso_providers SET client_id='next' WHERE tenant_id=$1`},
		{"groups", `UPDATE tenant_sso_providers SET groups_claim='new_groups', default_role='tenant_admin' WHERE tenant_id=$1`},
		{"org", `UPDATE tenant_sso_providers SET org_id='next' WHERE tenant_id=$1`},
		{"agent", `UPDATE tenant_sso_providers SET agent_id='next' WHERE tenant_id=$1`},
		{"identity", `DELETE FROM oidc_identities WHERE tenant_id=$1`},
		{"user", `UPDATE users SET status='disabled' WHERE id IN (SELECT user_id FROM memberships WHERE tenant_id=$1 AND role='member')`},
		{"member", `UPDATE memberships SET status='disabled' WHERE tenant_id=$1 AND role='member'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := setupWorld(t, c)
			uid := mustUserID(t, c, w.memberA)
			issuer := "https://login." + w.slugA + ".example.com"
			expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
			token := "ogv_verification_" + w.slugA
			if tc.name == "identity" {
				execPlatform(t, `INSERT INTO oidc_identities (tenant_id,issuer,subject,user_id) VALUES ($1,$2,'pending',$3)`, w.tenantA, issuer, uid)
			}
			seedOIDCVerification(t, w.tenantA, issuer, "pending", "member-"+w.slugA+"@example.com", token)
			r := requestBehindLock(t, tc.stmt, []any{w.tenantA}, func() response {
				return c.do(http.MethodPost, "/auth/oidc:verify", map[string]any{"token": token})
			})
			if r.status != http.StatusUnauthorized || r.refreshCookie() != "" || auditCount(t, "oidcLogin", uid, "success") != 0 {
				t.Fatal("revoked verification started a session")
			}
		})
	}
}
