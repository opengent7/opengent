//go:build integration

package test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const nativeRedirect = "opengent://auth/callback"

func pkcePair(seed string) (verifier, challenge string) {
	verifier = strings.Repeat(seed, 43/len(seed)+1)[:43]
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func nativeCode(t *testing.T, c *client, access, challenge string) string {
	t.Helper()
	r := c.do(http.MethodPost, "/auth/native/authorizations", map[string]any{
		"code_challenge": challenge, "code_challenge_method": "S256", "redirect_uri": nativeRedirect, "state": "st-1",
	}, bearer(access))
	expect(t, r, http.StatusCreated, "")
	u, err := url.Parse(r.str("redirect_url"))
	if err != nil || u.Scheme != "opengent" || u.Query().Get("state") != "st-1" || !strings.HasPrefix(u.Query().Get("code"), "ogn_") {
		t.Fatalf("redirect_url: %q", r.str("redirect_url"))
	}
	return u.Query().Get("code")
}

func exchange(c *client, code, verifier, redirect string) response {
	return c.do(http.MethodPost, "/auth/native/token", map[string]any{
		"code": code, "code_verifier": verifier, "redirect_uri": redirect, "device": "OpenGent Desktop (test)",
	})
}

func TestNativeLogin(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "desktop@example.com", "desktop-password-1")
	access := c.login("desktop@example.com", "desktop-password-1").str("access_token")
	verifier, challenge := pkcePair("a1")

	code := nativeCode(t, c, access, challenge)
	r := exchange(c, code, verifier, nativeRedirect)
	expect(t, r, http.StatusOK, "")
	desktopAccess, desktopRefresh := r.str("access_token"), r.str("refresh_token")
	if desktopRefresh == "" || r.refreshCookie() != "" {
		t.Fatalf("refresh token must be returned in the body only: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(desktopAccess)), http.StatusOK, "")
	sessions := c.do(http.MethodGet, "/me/sessions", nil, bearer(access)).body["items"].([]any)
	found := false
	for _, s := range sessions {
		if s.(map[string]any)["device"] == "OpenGent Desktop (test)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("desktop session missing from %v", sessions)
	}

	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(desktopAccess)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": desktopRefresh}), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(access)), http.StatusOK, "")
	if n := auditCount(t, "nativeLogin", uid, "failure"); n != 1 {
		t.Fatalf("replay must be audited once, got %d", n)
	}

	code = nativeCode(t, c, access, challenge)
	other, _ := pkcePair("zz")
	expect(t, exchange(c, code, other, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")

	code = nativeCode(t, c, access, challenge)
	expect(t, exchange(c, code, verifier, "opengent://other"), http.StatusUnauthorized, "UNAUTHENTICATED")

	code = nativeCode(t, c, access, challenge)
	if _, err := db.DB().ExecContext(context.Background(), `UPDATE native_auth_codes SET expires_at = now() - interval '1 second' WHERE used_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")

	expect(t, exchange(c, "nope", verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, exchange(c, "ogn_unknown", verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestNativeAuthorizationValidation(t *testing.T) {
	c := newClient(t, nil)
	createUser(t, "desktop2@example.com", "desktop-password-2")
	access := c.login("desktop2@example.com", "desktop-password-2").str("access_token")
	_, challenge := pkcePair("b2")
	create := func(body map[string]any, opts ...opt) response {
		return c.do(http.MethodPost, "/auth/native/authorizations", body, opts...)
	}
	ok := map[string]any{"code_challenge": challenge, "code_challenge_method": "S256", "redirect_uri": nativeRedirect}
	expect(t, create(ok), http.StatusUnauthorized, "UNAUTHENTICATED")
	for name, patch := range map[string]map[string]any{
		"plain method":        {"code_challenge_method": "plain"},
		"short challenge":     {"code_challenge": "abc"},
		"unknown redirect":    {"redirect_uri": "https://evil.example.com/cb"},
		"redirect with query": {"redirect_uri": nativeRedirect + "?x=1"},
	} {
		body := map[string]any{}
		for k, v := range ok {
			body[k] = v
		}
		for k, v := range patch {
			body[k] = v
		}
		if r := create(body, bearer(access)); r.status != http.StatusBadRequest {
			t.Errorf("%s: got %d %s", name, r.status, r.code())
		}
	}
}

func TestNativeAuthorizationRequiresPasswordChange(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "desktop3@example.com", "desktop-password-3")
	if _, err := db.DB().ExecContext(context.Background(), `UPDATE users SET must_change_password = true WHERE id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	access := c.login("desktop3@example.com", "desktop-password-3").str("access_token")
	_, challenge := pkcePair("c3")
	expect(t, c.do(http.MethodPost, "/auth/native/authorizations", map[string]any{
		"code_challenge": challenge, "code_challenge_method": "S256", "redirect_uri": nativeRedirect,
	}, bearer(access)), http.StatusForbidden, "PASSWORD_CHANGE_REQUIRED")
}
