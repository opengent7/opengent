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

// nativeCode 以 access 的身份签发授权码并从跳回地址中取出 code。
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

// 桌面端登录（M3 P1）：授权码 + PKCE，授权码一次性、绑定 challenge 与跳回地址，重放时吊销已开始的会话。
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
	// 桌面端是独立的登录会话，出现在设备列表中。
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

	// 重放：拒绝，并吊销该授权码开始的会话。
	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(desktopAccess)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": desktopRefresh}), http.StatusUnauthorized, "UNAUTHENTICATED")
	// 浏览器中的会话不受影响。
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(access)), http.StatusOK, "")
	if n := auditCount(t, "nativeLogin", uid, "failure"); n != 1 {
		t.Fatalf("replay must be audited once, got %d", n)
	}

	// code_verifier 错误：拒绝，并作废授权码（之后用正确的也不行）。
	code = nativeCode(t, c, access, challenge)
	other, _ := pkcePair("zz")
	expect(t, exchange(c, code, other, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 跳回地址不一致。
	code = nativeCode(t, c, access, challenge)
	expect(t, exchange(c, code, verifier, "opengent://other"), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 过期。
	code = nativeCode(t, c, access, challenge)
	if _, err := db.DB().ExecContext(context.Background(), `UPDATE native_auth_codes SET expires_at = now() - interval '1 second' WHERE used_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	expect(t, exchange(c, code, verifier, nativeRedirect), http.StatusUnauthorized, "UNAUTHENTICATED")

	// 格式与不存在的授权码。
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

// 必须先修改初始密码才能为桌面端签发授权码（PASSWORD_CHANGE_REQUIRED 由认证中间件统一处理）。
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
