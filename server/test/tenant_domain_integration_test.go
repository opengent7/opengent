//go:build integration

package test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type fakeTXTResolver struct {
	mu      sync.Mutex
	records map[string][]string
	err     error
}

func (f *fakeTXTResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 5*time.Second {
		return nil, errors.New("DNS lookup needs a five second deadline")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.records[name]...), f.err
}

func (f *fakeTXTResolver) set(d response) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := d.str("txt_record_name")
	f.records[name] = append(f.records[name], d.str("txt_record_value"))
}

func tenantDomainClient(t *testing.T, mail config.Mail) (*client, *fakeTXTResolver) {
	t.Helper()
	cfg := testConfig()
	cfg.Mode = config.ModeDevelopment
	cfg.HTTP.PublicURL = ssoPublicURL
	cfg.Mail = mail
	cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var logs syncBuffer
	built, err := app.BuildServer(context.Background(), cfg, db, fastArgon, newTestLogger(&logs))
	require.NoError(t, err)
	resolver := &fakeTXTResolver{records: make(map[string][]string)}
	built.TenantDomains.SetTXTResolver(resolver)
	t.Cleanup(func() { built.Bus.Close(); checkAuditLogs(t, &logs) })
	return &client{t: t, h: built.Handler}, resolver
}

func createDomain(t *testing.T, c *client, token, tenant, name string) response {
	t.Helper()
	d := c.do(http.MethodPost, "/tenant-domains", map[string]any{"domain": name}, bearer(token), tenantHeader(tenant))
	expect(t, d, http.StatusCreated, "")
	require.True(t, ids.Valid(ids.TenantDomain, d.str("id")))
	return d
}

func TestTenantDomainVerificationAndLogin(t *testing.T) {
	c, dns := tenantDomainClient(t, config.Mail{})
	w := setupWorld(t, c)
	name := w.slugA + ".example.com"
	d := createDomain(t, c, w.adminA, w.tenantA, strings.ToUpper(name))
	require.Equal(t, name, d.str("domain"))
	require.Equal(t, "pending", d.str("status"))
	require.Equal(t, "opengent-verification="+d.str("verification_token"), d.str("txt_record_value"))
	require.Equal(t, "_opengent-verification."+name, d.str("txt_record_name"))
	require.NotEmpty(t, strings.TrimPrefix(d.str("txt_record_value"), "opengent-verification="))
	path := "/tenant-domains/" + d.str("id")
	admin := []opt{bearer(w.adminA), tenantHeader(w.tenantA)}
	expect(t, c.do(http.MethodPost, "/tenant-domains", map[string]any{"domain": name}, admin...), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, "/tenant-domains", map[string]any{"domain": "co.uk"}, admin...), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, admin...), http.StatusConflict, "INVALID_STATE")
	fail := c.do(http.MethodPost, path+":verify", nil, admin...)
	expect(t, fail, http.StatusConflict, "INVALID_STATE")
	details := fail.body["error"].(map[string]any)["details"].(map[string]any)
	require.Equal(t, d.str("txt_record_name"), details["expected_name"])
	require.Equal(t, d.str("txt_record_value"), details["expected_value"])
	// A TXT containing the token as a substring does not prove ownership.
	dns.records[d.str("txt_record_name")] = []string{"prefix" + d.str("txt_record_value")}
	expect(t, c.do(http.MethodPost, path+":verify", nil, admin...), http.StatusConflict, "INVALID_STATE")
	dns.set(d)
	verified := c.do(http.MethodPost, path+":verify", nil, admin...)
	expect(t, verified, http.StatusOK, "")
	require.Equal(t, "verified", verified.str("status"))
	require.NotEmpty(t, verified.str("verified_at"))
	again := c.do(http.MethodPost, path+":verify", nil, admin...)
	expect(t, again, http.StatusOK, "")
	require.Equal(t, verified.str("verified_at"), again.str("verified_at"))
	// Pending claims can coexist; only verified ownership is globally exclusive.
	other := createDomain(t, c, w.super, w.tenantB, name)
	dns.set(other)
	expect(t, c.do(http.MethodPost, "/tenant-domains/"+other.str("id")+":verify", nil,
		bearer(w.super), tenantHeader(w.tenantB)), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"require_sso": true}, admin...), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, bearer(w.super), tenantHeader(w.tenantB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, path, nil, bearer(w.memberA), tenantHeader(w.tenantB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/tenant-domains", nil, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, path+":verify", nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, path+":verify", nil, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, path+":verify", nil, bearer(w.super), tenantHeader(w.tenantB)), http.StatusNotFound, "NOT_FOUND")

	routePath := "/auth/sso-route?email=" + url.QueryEscape("local@"+name)
	expect(t, c.do(http.MethodGet, routePath, nil), http.StatusNotFound, "NOT_FOUND")
	issuer := "https://login." + name
	expect(t, putSSO(t, c, w.adminA, w.slugA, issuer, nil, "member"), http.StatusOK, "")
	route := c.do(http.MethodGet, routePath, nil)
	expect(t, route, http.StatusOK, "")
	require.Equal(t, w.slugA, route.str("tenant_slug"))
	require.Equal(t, false, route.body["require_sso"])
	changed := c.do(http.MethodPatch, path, map[string]any{"auto_join": true, "require_sso": true}, admin...)
	expect(t, changed, http.StatusOK, "")
	require.Equal(t, true, changed.body["auto_join"])
	require.Equal(t, true, changed.body["require_sso"])
	// Omitted flags retain their current values; false remains an explicit update.
	changed = c.do(http.MethodPatch, path, map[string]any{"auto_join": false}, admin...)
	expect(t, changed, http.StatusOK, "")
	require.Equal(t, false, changed.body["auto_join"])
	require.Equal(t, true, changed.body["require_sso"])
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=invalid", nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=local@sub."+name, nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=local@unknown.example", nil), http.StatusNotFound, "NOT_FOUND")
	localID := createUser(t, "local@"+name, "local-password-1")
	expect(t, c.login("unknown@"+name, "any-password"), http.StatusForbidden, "SSO_REQUIRED")
	blocked := c.login("local@"+name, "local-password-1")
	expect(t, blocked, http.StatusForbidden, "SSO_REQUIRED")
	require.Equal(t, w.slugA, blocked.body["error"].(map[string]any)["details"].(map[string]any)["tenant_slug"])
	var failures int
	require.NoError(t, db.DB().QueryRowContext(context.Background(), "SELECT failed_login_count FROM users WHERE id=$1", localID).Scan(&failures))
	require.Zero(t, failures)
	_, err := db.DB().ExecContext(context.Background(), "UPDATE users SET locked_until=now()+interval '1 hour' WHERE id=$1", localID)
	require.NoError(t, err)
	expect(t, c.login("local@"+name, "local-password-1"), http.StatusForbidden, "ACCOUNT_LOCKED")
	superID := createUser(t, "super@"+name, "super-password-1")
	_, err = db.DB().ExecContext(context.Background(), "UPDATE users SET is_super_admin=true WHERE id=$1", superID)
	require.NoError(t, err)
	expect(t, c.login("super@"+name, "super-password-1"), http.StatusOK, "")

	// Read/write isolation is enforced by PostgreSQL even with a mismatched SQL tenant argument.
	ctx := context.Background()
	require.ErrorIs(t, db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.GetTenantDomain(ctx, sqlc.GetTenantDomainParams{TenantID: w.tenantA, ID: d.str("id")})
		return err
	}), pgx.ErrNoRows)
	_, err = db.Queries().GetTenantDomain(ctx, sqlc.GetTenantDomainParams{TenantID: w.tenantA, ID: d.str("id")})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	require.Error(t, db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.CreateTenantDomain(ctx, sqlc.CreateTenantDomainParams{
			ID: ids.New(ids.TenantDomain), TenantID: w.tenantA,
			Domain: "rls." + name, VerificationToken: "proof", CreatedBy: localID,
		})
		return err
	}))
	require.ErrorIs(t, db.WithTenant(ctx, w.tenantB, "", func(q *sqlc.Queries) error {
		_, err := q.DeleteTenantDomain(ctx, sqlc.DeleteTenantDomainParams{TenantID: w.tenantA, ID: d.str("id")})
		return err
	}), pgx.ErrNoRows)
	second := createDomain(t, c, w.adminA, w.tenantA, "pending."+name)
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=x@pending."+name, nil), http.StatusNotFound, "NOT_FOUND")
	listed := c.do(http.MethodGet, "/tenant-domains?page_size=1", nil, admin...)
	expect(t, listed, http.StatusOK, "")
	require.Len(t, listed.body["items"], 1)
	require.NotEmpty(t, listed.str("next_page_token"))
	next := c.do(http.MethodGet, "/tenant-domains?page_size=1&page_token="+url.QueryEscape(listed.str("next_page_token")), nil, admin...)
	expect(t, next, http.StatusOK, "")
	require.Equal(t, second.str("id"), next.body["items"].([]any)[0].(map[string]any)["id"])
	require.Empty(t, next.str("next_page_token"))
	expect(t, c.do(http.MethodGet, "/tenant-domains?page_token=invalid", nil, admin...), http.StatusBadRequest, "INVALID_ARGUMENT")
	require.Equal(t, 1, auditCount(t, "createTenantDomain", d.str("id"), "success"))
	require.Equal(t, 2, auditCount(t, "verifyTenantDomain", d.str("id"), "success"))
	disabled := map[string]any{"issuer": issuer, "client_id": "opengent", "role_mappings": []any{}, "default_role": "member", "enabled": false}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/sso", disabled, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, routePath, nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"require_sso": true}, admin...), http.StatusConflict, "INVALID_STATE")
	_, err = db.DB().ExecContext(ctx, "UPDATE users SET locked_until=NULL WHERE id=$1", localID)
	require.NoError(t, err)
	expect(t, c.login("local@"+name, "local-password-1"), http.StatusForbidden, "SSO_REQUIRED")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"require_sso": false}, admin...), http.StatusOK, "")
	expect(t, c.login("local@"+name, "local-password-1"), http.StatusOK, "")
	expect(t, c.do(http.MethodDelete, path, nil, bearer(w.memberA), tenantHeader(w.tenantA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, path, nil, admin...), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, routePath, nil), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, path, nil, admin...), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/tenant-domains/"+other.str("id")+":verify", nil,
		bearer(w.super), tenantHeader(w.tenantB)), http.StatusOK, "")
}

func TestTenantDomainSSORouteRateLimit(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.LoginRateLimit = 2 })
	for range 2 {
		expect(t, c.do(http.MethodGet, "/auth/sso-route?email=x@unknown.example", nil, fromIP("192.0.2.71")), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=x@unknown.example", nil, fromIP("192.0.2.71")), http.StatusTooManyRequests, "RATE_LIMITED")
	expect(t, c.do(http.MethodGet, "/auth/sso-route?email=x@unknown.example", nil, fromIP("192.0.2.72")), http.StatusNotFound, "NOT_FOUND")
}

// domainIDP uses the existing browser/putSSO fixtures with configurable claims,
// so every auto-join scenario has a genuinely new platform email and subject.
type domainIDP struct {
	server         *httptest.Server
	key            *rsa.PrivateKey
	mu             sync.Mutex
	email, subject string
	codes          map[string]string
}

func startDomainIDP(t *testing.T) *domainIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	idp := &domainIDP{key: key, codes: make(map[string]string)}
	idp.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"issuer": idp.server.URL, "authorization_endpoint": idp.server.URL + "/authorize",
				"token_endpoint": idp.server.URL + "/token", "jwks_uri": idp.server.URL + "/keys",
				"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
				"id_token_signing_alg_values_supported": []string{"RS256"},
			}))
		case "/keys":
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
				"kty": "RSA", "kid": "domain-test", "alg": "RS256", "use": "sig",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}}))
		case "/authorize":
			q := r.URL.Query()
			code := q.Get("state")
			idp.mu.Lock()
			idp.codes[code] = q.Get("nonce")
			idp.mu.Unlock()
			target := q.Get("redirect_uri") + "?" + url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
			http.Redirect(w, r, target, http.StatusFound)
		case "/token":
			require.NoError(t, r.ParseForm())
			idp.mu.Lock()
			nonce := idp.codes[r.Form.Get("code")]
			delete(idp.codes, r.Form.Get("code"))
			email, subject := idp.email, idp.subject
			idp.mu.Unlock()
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
				"iss": idp.server.URL, "aud": "opengent", "sub": subject,
				"email": email, "email_verified": true, "name": "Domain User", "nonce": nonce,
				"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "groups": []string{"authors"},
			})
			token.Header["kid"] = "domain-test"
			signed, err := token.SignedString(key)
			require.NoError(t, err)
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"access_token": "idp-test", "token_type": "Bearer", "id_token": signed,
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.server.Close)
	return idp
}

func (d *domainIDP) claims(email, subject string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.email, d.subject = email, subject
}

func TestTenantDomainSSOAutoJoin(t *testing.T) {
	mp := startMailpit(t)
	c, dns := tenantDomainClient(t, config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second})
	w := setupWorld(t, c)
	idp := startDomainIDP(t)
	for _, slug := range []string{w.slugA, w.slugB} {
		expect(t, putSSO(t, c, w.super, slug, idp.server.URL, nil, "member"), http.StatusOK, "")
	}
	name := w.slugA + ".example.com"
	d := createDomain(t, c, w.adminA, w.tenantA, name)
	path := "/tenant-domains/" + d.str("id")
	opts := []opt{bearer(w.adminA), tenantHeader(w.tenantA)}
	dns.set(d)
	expect(t, c.do(http.MethodPost, path+":verify", nil, opts...), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, opts...), http.StatusOK, "")
	b := &browser{t: t, c: c, mailbox: mp}
	email := "new@" + name
	idp.claims(email, "new-subject")
	cb := b.login(w.slugA, "/admin")
	require.Equal(t, ssoPublicURL+"/admin", cb.Header().Get("Location"))
	require.NotEmpty(t, (&http.Response{Header: cb.Header()}).Cookies())
	var userID string
	require.NoError(t, db.DB().QueryRowContext(context.Background(), "SELECT id FROM users WHERE email=$1", email).Scan(&userID))
	require.Equal(t, 1, auditCount(t, "autoJoinTenantDomain", d.str("id"), "success"))
	require.NoError(t, db.WithTenant(context.Background(), w.tenantA, "", func(q *sqlc.Queries) error {
		identity, err := q.GetOIDCIdentity(context.Background(), sqlc.GetOIDCIdentityParams{TenantID: w.tenantA, Issuer: idp.server.URL, Subject: "new-subject"})
		if err != nil {
			return err
		}
		require.Equal(t, userID, identity.UserID)
		member, err := q.GetMember(context.Background(), sqlc.GetMemberParams{TenantID: w.tenantA, UserID: userID})
		require.Equal(t, "member", member.Role)
		return err
	}))
	var messages struct{ Messages []any }
	require.True(t, getJSON(t, mp.apiURL+"/api/v1/messages", &messages))
	require.Empty(t, messages.Messages, "auto-join must not send an email verification")
	// Subsequent logins use the bound identity and do not repeat auto-join.
	require.Equal(t, ssoPublicURL+"/", b.login(w.slugA, "/").Header().Get("Location"))
	require.Equal(t, 1, auditCount(t, "autoJoinTenantDomain", d.str("id"), "success"))

	// A different IdP subject asserting an existing account must still prove mailbox ownership.
	existingEmail := "existing@" + name
	existingID := createUser(t, existingEmail, "existing-password-1")
	idp.claims(existingEmail, "existing-subject")
	verified, _ := b.verifyFirstLogin(w.slugA, "/admin", existingEmail)
	require.Equal(t, existingID, mustUserID(t, c, verified.str("access_token")))
	require.Equal(t, 1, auditCount(t, "autoJoinTenantDomain", d.str("id"), "success"))
	// Ownership in tenant A grants no auto-join authority to tenant B.
	idp.claims("other-tenant@"+name, "other-tenant-subject")
	b.verifyFirstLogin(w.slugB, "/", "other-tenant@"+name)
	// The switch is opt-in even after ownership has been verified.
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": false}, opts...), http.StatusOK, "")
	idp.claims("opt-out@"+name, "opt-out-subject")
	b.verifyFirstLogin(w.slugA, "/", "opt-out@"+name)
}

func TestTenantDomainSSOAutoJoinWithoutMail(t *testing.T) {
	c, dns := tenantDomainClient(t, config.Mail{})
	w := setupWorld(t, c)
	idp := startDomainIDP(t)
	expect(t, putSSO(t, c, w.adminA, w.slugA, idp.server.URL, nil, "member"), http.StatusOK, "")
	name := w.slugA + ".example.com"
	d := createDomain(t, c, w.adminA, w.tenantA, name)
	opts := []opt{bearer(w.adminA), tenantHeader(w.tenantA)}
	path := "/tenant-domains/" + d.str("id")
	dns.set(d)
	expect(t, c.do(http.MethodPost, path+":verify", nil, opts...), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, path, map[string]any{"auto_join": true}, opts...), http.StatusOK, "")
	idp.claims("new@"+name, "no-mail-subject")
	b := &browser{t: t, c: c}
	require.Equal(t, ssoPublicURL+"/", b.login(w.slugA, "/").Header().Get("Location"))
	require.Equal(t, 1, auditCount(t, "autoJoinTenantDomain", d.str("id"), "success"))
}
