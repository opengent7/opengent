package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// M5 的真实 Runtime 检查（B4、R9）：成员与受控访问的连接凭据在实例内的 T3 上兑换，受控访问只得到只读权限，
// 吊销后 Gateway 拒绝、T3 会话按标签吊销。凭据可能是 og-init 签发的配对凭据，也可能是平台签发的连接断言
// （Runtime 声明 trusted_issuer 时）；两种都必须能兑换。
func m5(c *client, s *e2eState, expectAssertion bool) error {
	admin, err := c.login(s.AdminEmail, s.AdminPassword)
	if err != nil {
		return err
	}
	member, err := c.login(s.MemberEmail, s.MemberPass)
	if err != nil {
		return err
	}

	step("member creates an instance for the M5 checks")
	r := c.call(http.MethodPost, "/instances", map[string]any{"name": "e2e-m5", "project_id": s.Project}, as(member, s.Tenant))
	if err := expect("create instance", r, http.StatusAccepted, ""); err != nil {
		return err
	}
	inst, _ := r.body["instance"].(map[string]any)
	id, _ := inst["id"].(string)
	defer func() { _ = c.call(http.MethodDelete, "/instances/"+id+"?force=true", nil, as(admin, s.Tenant)) }()
	if err := wait("instance", 5*time.Minute, func() (bool, string) {
		r := c.call(http.MethodGet, "/instances/"+id, nil, as(member, s.Tenant))
		return r.str("state") == "running", r.str("state")
	}); err != nil {
		return err
	}

	step("member connects and exchanges the credential at the runtime")
	r = c.call(http.MethodPost, "/instances/"+id+":connect", nil, as(member, s.Tenant))
	if err := expect("connect", r, http.StatusOK, ""); err != nil {
		return err
	}
	ih, cred, err := connectTarget(r)
	if err != nil {
		return err
	}
	if err := checkCredentialKind(cred, expectAssertion); err != nil {
		return err
	}
	tok, err := exchangeAtRuntime(c, ih, member, cred)
	if err != nil {
		return err
	}
	if !strings.Contains(tok.scope, "orchestration:operate") || strings.Contains(tok.scope, "access:") {
		return fmt.Errorf("member session scopes are wrong: %q", tok.scope)
	}
	if err := expect("credential is single use", exchange(c, ih, member, cred), http.StatusUnauthorized, ""); err != nil {
		return err
	}

	step("tenant admin opens a read-only break-glass session")
	r = c.call(http.MethodPost, "/instances/"+id+"/break-glass-grants",
		map[string]any{"reason": "e2e read-only verification of break-glass", "duration_minutes": 15}, as(admin, s.Tenant))
	if err := expect("request break-glass", r, http.StatusCreated, ""); err != nil {
		return err
	}
	grant := r.str("id")
	if r.str("status") != "active" {
		return fmt.Errorf("notify-only break-glass must be active at once: %s", truncate(string(r.raw), 200))
	}
	r = c.call(http.MethodPost, "/break-glass-grants/"+grant+":connect", nil, as(admin, s.Tenant))
	if err := expect("break-glass connect", r, http.StatusOK, ""); err != nil {
		return err
	}
	bgHost, bgCred, err := connectTarget(r)
	if err != nil {
		return err
	}
	if err := checkCredentialKind(bgCred, expectAssertion); err != nil {
		return err
	}
	bg, err := exchangeAtRuntime(c, bgHost, admin, bgCred)
	if err != nil {
		return err
	}
	if bg.scope != "orchestration:read" {
		return fmt.Errorf("break-glass session must be read-only, got %q", bg.scope)
	}
	sessionAs := func(platform, t3 string) response {
		return c.do(http.MethodGet, "/api/auth/session", nil, host(bgHost),
			header("X-OpenGent-Authorization", "Bearer "+platform), header("Authorization", "Bearer "+t3))
	}
	r = sessionAs(admin, bg.token)
	if err := expect("read-only session works", r, http.StatusOK, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), "orchestration:operate") {
		return fmt.Errorf("break-glass session reports write scopes: %s", truncate(string(r.raw), 300))
	}

	step("revoking the grant disconnects the administrator")
	if err := expect("revoke", c.call(http.MethodPost, "/break-glass-grants/"+grant+":revoke", nil, as(admin, s.Tenant)), http.StatusOK, ""); err != nil {
		return err
	}
	if err := expect("gateway refuses after revoke", sessionAs(admin, bg.token), http.StatusNotFound, "NOT_FOUND"); err != nil {
		return err
	}
	// 按标签吊销是尽力而为的后台动作：用所有者的平台身份过 Gateway，携带管理员的 T3 令牌，等它在 T3 中失效。
	if err := wait("labelled T3 session revoked", 2*time.Minute, func() (bool, string) {
		r := sessionAs(member, bg.token)
		return r.status == http.StatusUnauthorized || (r.status == http.StatusOK && r.body["authenticated"] == false), fmt.Sprint(r.status)
	}); err != nil {
		return err
	}
	if err := expect("member session unaffected", c.do(http.MethodGet, "/api/auth/session", nil, host(ih),
		header("X-OpenGent-Authorization", "Bearer "+member), header("Authorization", "Bearer "+tok.token)), http.StatusOK, ""); err != nil {
		return err
	}
	return nil
}

func connectTarget(r response) (string, string, error) {
	envURL, err := url.Parse(r.str("environment_url"))
	cred := r.str("pairing_credential")
	if err != nil || envURL.Host == "" || cred == "" || !strings.HasSuffix(r.str("pairing_url"), "/pair#token="+url.QueryEscape(cred)) &&
		!strings.HasSuffix(r.str("pairing_url"), "/pair#token="+cred) {
		return "", "", fmt.Errorf("connect returned an unexpected response: %s", truncate(string(r.raw), 200))
	}
	return envURL.Host, cred, nil
}

// checkCredentialKind 确认凭据来源：声明了 trusted_issuer 的 Runtime 得到平台签发的 JWT 断言。
func checkCredentialKind(cred string, expectAssertion bool) error {
	isJWT := strings.Count(cred, ".") == 2 && strings.HasPrefix(cred, "eyJ")
	if isJWT != expectAssertion {
		return fmt.Errorf("credential kind: assertion=%v, want %v", isJWT, expectAssertion)
	}
	kind := "og-init pairing credential"
	if isJWT {
		kind = "platform connect assertion"
	}
	step("credential is a %s", kind)
	return nil
}

type runtimeToken struct{ token, scope string }

func exchange(c *client, ih, platform, cred string) response {
	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":        {cred},
		"subject_token_type":   {"urn:t3:params:oauth:token-type:environment-bootstrap"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
	}
	return c.do(http.MethodPost, "/oauth/token", rawBody{contentType: "application/x-www-form-urlencoded", data: []byte(form.Encode())},
		host(ih), header("X-OpenGent-Authorization", "Bearer "+platform))
}

func exchangeAtRuntime(c *client, ih, platform, cred string) (runtimeToken, error) {
	r := exchange(c, ih, platform, cred)
	if err := expect("exchange at the runtime", r, http.StatusOK, ""); err != nil {
		return runtimeToken{}, err
	}
	t := runtimeToken{token: r.str("access_token"), scope: r.str("scope")}
	if t.token == "" {
		return t, errors.New("the runtime returned no access token")
	}
	return t, nil
}
